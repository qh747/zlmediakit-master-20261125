/*
 * Copyright (c) 2016-present The ZLMediaKit project authors. All Rights Reserved.
 *
 * This file is part of ZLMediaKit(https://github.com/ZLMediaKit/ZLMediaKit).
 *
 * Use of this source code is governed by MIT-like license that can be found in the
 * LICENSE file in the root of the source tree. All contributing project authors
 * may be found in the AUTHORS file in the root of the source tree.
 */

#include "WebRtcSfuTransport.h"
#include "Common/config.h"
#include <set>

using namespace std;
using namespace toolkit;

namespace mediakit {

// 不缓存源对象：directProxy=0 与 1 的承载对象不同，只有查全局表能覆盖两种模式（ADR 0003）。
static RtspMediaSource::Ptr resolveSeatSource(const MediaTuple &self, const std::string &target_stream) {
    if (self.app.empty() || target_stream.empty()) {
        return nullptr;
    }
    // find 与 vhostMatches 必须同一套 enableVhost 归一化，否则事件能匹配上、解析却查到别的 vhost。
    return dynamic_pointer_cast<RtspMediaSource>(
        MediaSource::find(RTSP_SCHEMA, self.vhost, self.app, target_stream));
}

// enableVhost=0 时各 vhost 并进 DEFAULT_VHOST，归一化须与 MediaSource 构造处一致（src/Common/MediaSource.cpp:80-82）。
static bool vhostMatches(const std::string &lhs, const std::string &rhs) {
    auto normalize = [](const std::string &vhost) -> std::string {
        GET_CONFIG(bool, enableVhost, General::kEnableVhost);
        return (!enableVhost || vhost.empty()) ? std::string(DEFAULT_VHOST) : vhost;
    };
    return normalize(lhs) == normalize(rhs);
}

// 上下游 extmap 编号无关，原样转发会把扩展错读进负载；directProxy=0 无从重映射，故克隆后按 RFC 8285 清零扩展区且不搬负载，mid 已由收包侧剥离。
static RtpPacket::Ptr stripUpstreamRtpExt(const RtpPacket::Ptr &rtp) {
    auto header = rtp->getHeader();
    if (!header->ext) {
        return rtp;
    }
    auto copy = RtpPacket::create();
    copy->clone(*rtp);
    memset(copy->getHeader()->getExtData(), 0, copy->getHeader()->getExtSize());
    return copy;
}

WebRtcSfuTransport::Ptr WebRtcSfuTransport::create(const EventPoller::Ptr &poller,
                                                   const RtspMediaSource::Ptr &src,
                                                   const std::shared_ptr<void> &ownership,
                                                   const MediaInfo &info,
                                                   const ProtocolOption &option,
                                                   WebRtcTransport::Role role,
                                                   WebRtcTransport::SignalingProtocols signaling_protocols) {
    WebRtcSfuTransport::Ptr transport(new WebRtcSfuTransport(poller, src, ownership, info, option),
        [](WebRtcSfuTransport *ptr) {
            ptr->onDestory();
            delete ptr;
        });

    transport->setRole(role);
    transport->setSignalingProtocols(signaling_protocols);
    transport->onCreate();

    return transport;
}

WebRtcSfuTransport::WebRtcSfuTransport(const EventPoller::Ptr &poller,
                                       const RtspMediaSource::Ptr &src,
                                       const std::shared_ptr<void> &ownership,
                                       const MediaInfo &info,
                                       const ProtocolOption &option) : WebRtcTransportImp(poller) {
    _media_info = info;
    _uplink_src = src;
    _uplink_src_ownership = ownership;
    _continue_push_ms = option.continue_push_ms;

    CHECK(_uplink_src);
}

// 声明侧同一宏；关掉时没有 SctpAssociation 类型，定义不藏起来则无 libusrsctp 的环境编不过。
#ifdef ENABLE_SCTP
void WebRtcSfuTransport::OnSctpAssociationMessageReceived(RTC::SctpAssociation *sctpAssociation,
                                                          uint16_t streamId, uint32_t ppid,
                                                          const uint8_t *msg, size_t len) {
    // 不调基类：datachannel_echo 会把会议帧回给发送者，对方会当成别人的消息。

    // 发送人只认服务端的 _media_info.stream，客户端自带的 from 不读。
    Json::Value root;
    Json::Reader reader;
    if (!reader.parse(reinterpret_cast<const char *>(msg), reinterpret_cast<const char *>(msg) + len, root) ||
        !root.isObject()) {
        WarnL << "datachannel from " << _media_info.shortUrl() << " dropped: not a JSON object";
        return;
    }

    auto kind = root["kind"];
    if (!kind.isString()) {
        WarnL << "datachannel from " << _media_info.shortUrl() << " dropped: missing kind";
        return;
    }

    Json::Value out;
    out["kind"] = kind;
    out["from"] = _media_info.stream;
    if (kind.asString() == "chat") {
        auto text = root["text"];
        if (!text.isString() || text.asString().empty()) {
            WarnL << "datachannel from " << _media_info.shortUrl() << " dropped: chat without text";
            return;
        }
        out["text"] = text;
    } else if (kind.asString() == "state") {
        auto audio_muted = root["audio_muted"];
        auto video_muted = root["video_muted"];
        if (!audio_muted.isBool() || !video_muted.isBool()) {
            WarnL << "datachannel from " << _media_info.shortUrl() << " dropped: state without both bools";
            return;
        }
        out["audio_muted"] = audio_muted;
        out["video_muted"] = video_muted;
    } else {
        WarnL << "datachannel from " << _media_info.shortUrl() << " dropped: unknown kind " << kind.asString();
        return;
    }

    auto wire = Json::writeString(Json::StreamWriterBuilder(), out);
    // 必须先看 ring：broadcastMessage 的 assert 在 release 也会抛，只发文字时 ring 尚未创建，直接调会 exit 134。
    if (_uplink_src && _uplink_src->getRing()) {
        Buffer::Ptr buffer = std::make_shared<BufferLikeString>(wire);
        Any any;
        any.set(std::move(buffer));
        _uplink_src->broadcastMessage(any);
    } else {
        // 无上行 ring 时无人能收到，记一行即可，不要当成崩溃。
        WarnL << "datachannel from " << _media_info.shortUrl()
              << " dropped: no uplink ring yet (publish media first)";
    }

    try {
        NOTICE_EMIT(BroadcastRtcSctpReceivedArgs, Broadcast::kBroadcastRtcSctpReceived, *this, streamId, ppid, msg, len);
    } catch (std::exception &ex) {
        WarnL << "Exception occurred: " << ex.what();
    }
}
#endif // ENABLE_SCTP

void WebRtcSfuTransport::onCreate() {
    WebRtcTransportImp::onCreate();

    // 整条 transport 只挂一个监听（tag==this），多座位共用 tag 会互相覆盖；必须在 onCreate 注册，构造期 shared_from_this() 还不可用。
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    NoticeCenter::Instance().addListener(this, Broadcast::kBroadcastMediaChanged,
        [weak_self](BroadcastMediaChangedArgs) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            // 注销事件在 ~MediaSource 引用计数已归零时发出，不能把 sender 或 shared_from_this() 带进异步任务；不拷 schema 则兄弟源注销无法与 RTSP 源之死区分。
            auto tuple = sender.getMediaTuple();
            auto schema = sender.getSchema();
            // bRegist 是宏展开的引用形参，按值拷贝以免异步任务里悬垂。
            bool regist = bRegist;

            // 本回调在推流线程，ring->attach 与 reader 析构要求 poller 亲和，跨线程抛出会穿过 NOTICE_EMIT。
            strong_self->getPoller()->async([weak_self, tuple, schema, regist]() {
                if (auto self = weak_self.lock()) {
                    self->onRoomSourceChanged(tuple, schema, regist);
                }
            }, false);
        });
}

bool WebRtcSfuTransport::close(MediaSource &sender) {
    // 不在调用方线程写 _uplink_src：它不是原子量，收包与 DataChannel 在 poller 上读；置空留在 onShutdown 转回 poller 之后，主动关闭才不会走延时注销。
    onShutdown(SockException(Err_shutdown, "close media: " + sender.getUrl()));
    return true;
}

int WebRtcSfuTransport::totalReaderCount(MediaSource &sender) {
    return _uplink_src ? _uplink_src->totalReaderCount() : 0;
}

MediaOriginType WebRtcSfuTransport::getOriginType(MediaSource &sender) const {
    return MediaOriginType::rtc_push;
}

string WebRtcSfuTransport::getOriginUrl(MediaSource &sender) const {
    return _media_info.full_url;
}

std::shared_ptr<SockInfo> WebRtcSfuTransport::getOriginSock(MediaSource &sender) const {
    return static_pointer_cast<SockInfo>(getSession());
}

toolkit::EventPoller::Ptr WebRtcSfuTransport::getOwnerPoller(MediaSource &sender) {
    return getPoller();
}

void WebRtcSfuTransport::onRecvRtp(MediaTrack &track, const string &rid, RtpPacket::Ptr rtp) {
    // 下行 m-line 是 sendonly，不会有收包。
    if (_uplink_src) {
        _uplink_src->onWrite(rtp, false);
    }
}

void WebRtcSfuTransport::onStartWebRTC() {
    WebRtcTransportImp::onStartWebRTC();
    // 只 CHECK 只会关掉当前套接字，传输仍留在管理器里，下次 STUN 会重新绑上并继续把多层写进同一颗源。
    bool is_simulcast = _answer_sdp->supportSimulcast();
    if (is_simulcast) {
        onShutdown(SockException(Err_shutdown, "simulcast is not supported"));
    }

    CHECK(!is_simulcast);

    if (canRecvRtp() && _uplink_src) {
        _uplink_src->setSdp(_answer_sdp->toRtspSdp());
    }

    // MediaTrack 要等上面的基类调用在 DTLS 完成后才建好，此前绑定的座位当时挂不上 reader。
    for (auto &pr : _seats) {
        attachReadersLocked(pr.second);
    }
}

void WebRtcSfuTransport::onDestory() {
    auto duration = getDuration();
    auto bytes_usage = getBytesUsage();
    GET_CONFIG(uint32_t, iFlowThreshold, General::kFlowThreshold);

    if (getSession()) {
        WarnL << "RTC会议传输(" << _media_info.shortUrl() << ")结束,耗时(s):" << duration;
        if (bytes_usage >= iFlowThreshold * 1024) {
            NOTICE_EMIT(BroadcastFlowReportArgs, Broadcast::kBroadcastFlowReport, _media_info, bytes_usage, duration, false, *getSession());
        }
    }

    if (_uplink_src && _continue_push_ms) {
        // 先放所有权再延时注销，重连方才能在宽限内认领这颗源。
        _uplink_src_ownership = nullptr;
        auto uplink_src = std::move(_uplink_src);
        getPoller()->doDelayTask(_continue_push_ms, [uplink_src]() { return 0; });
    }

    WebRtcTransportImp::onDestory();
}

float WebRtcSfuTransport::getLossRate(MediaSource &sender, TrackType type) {
    return WebRtcTransportImp::getLossRate(type);
}

void WebRtcSfuTransport::OnDtlsTransportClosed(const RTC::DtlsTransport *dtlsTransport) {
    // 主动关闭不等待重推。
    _uplink_src = nullptr;
    WebRtcTransportImp::OnDtlsTransportClosed(dtlsTransport);
}

void WebRtcSfuTransport::onShutdown(const SockException &ex) {
    // 座位表只在本 poller 上读写；SDP 失败时基类从信令线程进来，mk_media_source_close 也会从调用方线程经 close() 进来。
    if (!getPoller()->isCurrentThread()) {
        safeShutdown(ex);
        return;
    }

    NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);
    for (auto &pr : _seats) {
        detachSeatLocked(pr.second);
    }
    _seats.clear();
    // close() 不在调用方线程置空；此处已在 poller 上，置空后 onDestory 不会延时注销。
    _uplink_src = nullptr;
    WebRtcTransportImp::onShutdown(ex);
}

MediaTrack *WebRtcSfuTransport::findSendTrackByMid(const std::string &mid) {
    for (auto &pr : _ssrc_to_track_send) {
        auto &track = pr.second;
        if (track->media && track->media->mid == mid) {
            return track.get();
        }
    }
    return nullptr;
}

void WebRtcSfuTransport::switchSeatTracksLocked(const SeatBinding &binding, const std::string &rtp_id) {
    // video/audio 是一条通路，换源须同时重置两条 track 的归属与校正基准。
    for (auto &mid : {binding.video_mid, binding.audio_mid}) {
        if (auto track = findSendTrackByMid(mid)) {
            track->rtp_id = rtp_id;
            track->switch_corrector.onSourceSwitch();
        }
    }
}

// 标记留着的话，reader 已空，下次挂上会以为中继还在、谁也不装，这条座位的聊天就停了。
static void dropSeatReaders(WebRtcSfuTransport::SeatBinding &binding) {
    binding.video_reader.reset();
    binding.audio_reader.reset();
    binding.message_relay = false;
}

void WebRtcSfuTransport::detachSeatLocked(SeatBinding &binding) {
    // 先断读再通知校正器，下一次绑定源的首包才会被当成源切换。
    dropSeatReaders(binding);
    binding.source.reset();

    // 声明一并清掉：这是座位空出去，与源注销只清缓存不同（见 reconcileSeatLocked）。
    binding.rtp_id.clear();
    binding.stream.clear();
    switchSeatTracksLocked(binding, "");
}

void WebRtcSfuTransport::attachReadersLocked(SeatBinding &binding) {
    auto src = binding.source.lock();
    if (!src) {
        return;
    }
    auto ring = src->getRing();
    if (!ring) {
        // ring 在首个 RTP 才创建，setSdp 也只在 ring 已存在时 regist，等 onRoomSourceChanged 再补挂。
        return;
    }

    auto attach_track = [&](TrackType type, const std::string &mid,
                            RtspMediaSource::RingType::RingReader::Ptr &reader, const std::string &rtp_id) {
        if (reader || !findSendTrackByMid(mid)) {
            return;
        }
        reader = ring->attach(getPoller(), true);
        weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
        // rtp_id 比对只兜住 reader 未释放但归属已变的窗口，防串流靠 detachSeatLocked，改断读逻辑时这里必须留下。
        reader->setReadCB([weak_self, mid, type, rtp_id](const RtspMediaSource::RingDataType &pkt) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            auto track = strong_self->findSendTrackByMid(mid);
            if (!track) {
                return;
            }
            if (!track->rtp_id.empty() && track->rtp_id != rtp_id) {
                return;
            }
            if (track->rtp_id.empty()) {
                // 先绑定后开流时 MediaTrack 尚未建好，预置 rtp_id 落空，这里补上 onSendRtp 才能记成该座位的流。
                track->rtp_id = rtp_id;
            }

            // flush 必须在按类型过滤之前计数，否则混排批永远追不上 pkt->size()，已入队数据只能等周期 SR；这与 Talk/Player 的批次末包计数同一口径。
            size_t i = 0;
            pkt->for_each([&](const RtpPacket::Ptr &rtp) {
                bool flush = ++i == pkt->size();
                if (rtp->type != type) {
                    // 同一颗源上 video/audio reader 按轨道类型过滤。
                    return;
                }
                RtpPacket::Ptr out = stripUpstreamRtpExt(rtp);
                // 显式传 track 与 mid，避免 onSendRtp 按类型自动挑 track。
                strong_self->onSendRtp(out, flush, false, track, nullptr, &rtp_id, &mid);
            });
        });
        // sendMessage 会走进每个 reader，两条轨都装就把同一条聊天发两次；后挂的轨保持默认空 onMessage（docs/webrtc_sfu/internals/media-plane.md「DataChannel 中继」）。
        if (!binding.message_relay) {
            binding.message_relay = true;
            reader->setMessageCB([weak_self](const toolkit::Any &data) {
                auto strong_self = weak_self.lock();
                if (!strong_self) {
                    return;
                }
                if (!data.is<toolkit::Buffer>()) {
                    WarnL << "datachannel from " << strong_self->_media_info.shortUrl()
                          << " dropped: unexpected payload type " << data.type_name();
                    return;
                }
                auto &buffer = data.get<toolkit::Buffer>();
                // PPID 51 是 RFC 8831 的 WebRTC String，浏览器才会把载荷当字符串，与 WebRtcTalk、WebRtcPlayer 同一取值。
                strong_self->sendDatachannel(0, 51, buffer.data(), buffer.size());
            });
        }
    };

    attach_track(TrackVideo, binding.video_mid, binding.video_reader, binding.rtp_id);
    attach_track(TrackAudio, binding.audio_mid, binding.audio_reader, binding.rtp_id);
}

void WebRtcSfuTransport::onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist) {
    // 房间 ID 是 app，vhost 不匹配时同名流的注册注销会动到本房间座位。
    if (tuple.app != _media_info.app || !vhostMatches(tuple.vhost, _media_info.vhost)) {
        return;
    }

    // 只认 RTSP：兄弟源共享 tuple，其注销若当成座位源之死会拆掉仍有效的 reader；守卫放入口，绑定直连路径不该被 schema 过滤。
    if (schema != RTSP_SCHEMA) {
        return;
    }

    // 对账只动这次事件能改善或恶化的声明；源切已在 bind 时留痕，另一个源实例才是真换源。
    for (auto &pr : _seats) {
        if (pr.second.stream == tuple.stream) {
            reconcileSeatLocked(pr.first, pr.second, regist);
        }
    }
}

void WebRtcSfuTransport::reconcileSeatLocked(const std::string &seat_id, SeatBinding &binding, bool regist) {
    // 判据必须是 rtp_id：绑定入口对空 rtp_id 仍会写入 stream，stream 非空不代表有占用者。
    if (binding.rtp_id.empty()) {
        return;
    }
    if (!regist) {
        // 注销只断读并清缓存、保留声明：不能挂在不会再被写的源上，也不能强引用，且不能走 detachSeatLocked 以免清掉 rtp_id。
        dropSeatReaders(binding);
        binding.source.reset();
        return;
    }

    // 同一实例且 ring 就绪则不重挂，重挂会把 GOP 缓存再灌一遍。
    auto current = binding.source.lock();
    auto src = resolveSeatSource(_media_info, binding.stream);
    if (!src) {
        // 解析不到就保持现状，事件的 vhost/app/stream 可能与本 transport 不完全一致。
        return;
    }
    if (src.get() == current.get() && current->getRing() && binding.video_reader && binding.audio_reader) {
        return;
    }
    if (src.get() != current.get()) {
        // 重连新建的源 seq/ts 重新编号，不按换源处理会被 jitter buffer 当成丢包；日志留痕且避开测试按子串计数的 "[seat=N] source_switch" 前缀。
        WarnL << "[seat=" << seat_id << "] reconcile source_switch rtp_id=" << binding.rtp_id;
        switchSeatTracksLocked(binding, binding.rtp_id);
        dropSeatReaders(binding);
    }
    binding.source = src;
    attachReadersLocked(binding);
}

// 不能回空数组：那是合法成功；-500 对齐 API::NotFound，webrtc 层不依赖 server 头文件。
static Json::Value makeTransportGoneError() {
    Json::Value err;
    err["code"] = -500;
    err["msg"] = "webrtc sfu transport destroyed";
    return err;
}

void WebRtcSfuTransport::bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb) {
    // ring->attach 断言在源所属 poller，HTTP 线程必须切过来，cb 也在这条线程。
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, seats, cb]() {
        auto strong_self = weak_self.lock();
        if (!strong_self) {
            cb(makeTransportGoneError());
            return;
        }
        Json::Value result;
        try {
            result = strong_self->bindSeatsOnTransportThread(seats);
        } catch (std::exception &ex) {
            // CHECK 抛 toolkit::AssertFailedException；-400 对齐 API::Exception，且不依赖 server 头文件。
            Json::Value err;
            err["code"] = -400;
            err["msg"] = ex.what();
            cb(err);
            return;
        }
        cb(result);
    }, false);
}

void WebRtcSfuTransport::getSeatInfoListAsync(const std::function<void(Json::Value)> &cb) {
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, cb]() {
        if (auto strong_self = weak_self.lock()) {
            cb(strong_self->getSeatInfoListOnTransportThread());
        } else {
            cb(makeTransportGoneError());
        }
    }, false);
}

// 两个回显接口口径必须一致，否则无法用一个的结果校验另一个。
static void fillSeatState(Json::Value &item, const std::string &seat_id, const std::string &rtp_id,
                          const std::string &stream, bool resolved) {
    item["seat_id"] = seat_id;
    item["rtp_id"] = rtp_id.empty() ? Json::Value(Json::nullValue) : Json::Value(rtp_id);
    // bound 只表示有占用者，resolved 表示源已存在，成员断线时前者仍真、后者转假（ADR 0003）。
    item["bound"] = !rtp_id.empty();
    item["resolved"] = resolved;
    // 回显 stream：拼错不再当场报错，这是解析失败时唯一的排查线索（ADR 0003）。
    item["stream"] = stream.empty() ? Json::Value(Json::nullValue) : Json::Value(stream);
}

Json::Value WebRtcSfuTransport::bindSeatsOnTransportThread(const Json::Value &seats) {
    // 按 SDP 校验而非 MediaTrack：轨道要等 DTLS 后才建好，绑定可能在那之前到达。
    struct Desired {
        std::string seat_id, video_mid, audio_mid, rtp_id, stream;
    };
    std::vector<Desired> desired;
    for (const auto &item : seats) {
        Desired d;
        d.seat_id = item["seat_id"].asString();
        d.video_mid = item["video_mid"].asString();
        d.audio_mid = item["audio_mid"].asString();
        d.rtp_id = item["rtp_id"].isNull() ? "" : item["rtp_id"].asString();
        d.stream = item["stream"].isNull() ? "" : item["stream"].asString();

        CHECK(!d.seat_id.empty(), "seat_id is required");
        CHECK(!d.video_mid.empty() && !d.audio_mid.empty(), "video_mid/audio_mid are required");
        CHECK(d.video_mid != d.audio_mid, "video_mid and audio_mid must differ");

        auto find_media = [this](const std::string &mid) -> const RtcMedia * {
            return _answer_sdp ? _answer_sdp->getMediaByMid(mid) : nullptr;
        };
        auto video = find_media(d.video_mid);
        auto audio = find_media(d.audio_mid);
        CHECK(video, "unknown video_mid: " + d.video_mid);
        CHECK(audio, "unknown audio_mid: " + d.audio_mid);
        CHECK(video->type == TrackVideo, "video_mid is not a video m-line: " + d.video_mid);
        CHECK(audio->type == TrackAudio, "audio_mid is not an audio m-line: " + d.audio_mid);

        // 上行 m-line 是 recvonly，放过会回显 bound=true，调用方会把失败当成功。
        CHECK(canSendRtp(*video), "video_mid is not a sendable m-line: " + d.video_mid);
        CHECK(canSendRtp(*audio), "audio_mid is not a sendable m-line: " + d.audio_mid);

        desired.emplace_back(std::move(d));
    }

    // 两个座位声明同一 mid 时后者会静默覆盖前者。
    {
        std::set<std::string> used_mids;
        for (auto &d : desired) {
            CHECK(used_mids.insert(d.video_mid).second, "video_mid used by more than one seat: " + d.video_mid);
            CHECK(used_mids.insert(d.audio_mid).second, "audio_mid used by more than one seat: " + d.audio_mid);
        }
    }

    // rtp_id 非空必须有 stream，但源缺失不失败整次调用：首包之前源可能尚未注册（ADR 0003）。
    for (auto &d : desired) {
        if (d.rtp_id.empty()) {
            // 空 rtp_id 无声明，stream 必须丢掉，否则会出现 bound=false 且 resolved=true。
            d.stream.clear();
            continue;
        }
        CHECK(!d.stream.empty(), "stream is required when rtp_id is set");
    }

    Json::Value result(Json::arrayValue);

    std::set<std::string> wanted;
    for (auto &d : desired) {
        wanted.insert(d.seat_id);
        auto it = _seats.find(d.seat_id);
        // 差量只比声明：把源算进去的话，一次注销会让每个座位都重打 source_switch。
        bool unchanged = it != _seats.end()
                         && it->second.rtp_id == d.rtp_id
                         && it->second.video_mid == d.video_mid
                         && it->second.audio_mid == d.audio_mid
                         && it->second.stream == d.stream;
        if (unchanged) {
            // 声明没变也要走同一条对账，源可能刚注册或重建，避免两处规则分叉。
            reconcileSeatLocked(it->first, it->second, true);
            continue;
        }

        if (it != _seats.end()) {
            detachSeatLocked(it->second);
        }

        SeatBinding binding;
        binding.rtp_id = d.rtp_id;
        binding.video_mid = d.video_mid;
        binding.audio_mid = d.audio_mid;
        binding.stream = d.stream;
        // 源切换在 bind 时生效而不是等首包；解绑也要重置基准，下一次首包才会被当成新的切换。
        WarnL << "[seat=" << d.seat_id << "] source_switch rtp_id=" << binding.rtp_id;
        switchSeatTracksLocked(binding, binding.rtp_id);
        binding.source = resolveSeatSource(_media_info, binding.stream);
        // 先入表再挂读：onRoomSourceChanged 只查表，顺序反了就补挂不到这个刚绑定的座位。
        auto &stored = _seats[d.seat_id] = std::move(binding);
        attachReadersLocked(stored);
    }

    for (auto it = _seats.begin(); it != _seats.end();) {
        if (wanted.count(it->first)) {
            ++it;
            continue;
        }
        detachSeatLocked(it->second);
        it = _seats.erase(it);
    }

    for (auto &d : desired) {
        auto it = _seats.find(d.seat_id);
        Json::Value item;
        if (it != _seats.end()) {
            fillSeatState(item, d.seat_id, it->second.rtp_id, it->second.stream,
                          (bool)it->second.source.lock());
        } else {
            fillSeatState(item, d.seat_id, "", "", false);
        }
        result.append(std::move(item));
    }
    return result;
}

Json::Value WebRtcSfuTransport::getSeatInfoListOnTransportThread() {
    Json::Value result(Json::arrayValue);
    for (auto &pr : _seats) {
        auto &binding = pr.second;
        Json::Value item;
        fillSeatState(item, pr.first, binding.rtp_id, binding.stream, (bool)binding.source.lock());

        for (auto &kv : std::vector<std::pair<const char *, std::string>>{
                 {"video", binding.video_mid}, {"audio", binding.audio_mid}}) {
            Json::Value mid_item;
            mid_item["mid"] = kv.second;
            auto track = findSendTrackByMid(kv.second);
            if (track) {
                mid_item["ssrc"] = track->answer_ssrc_rtp;
                mid_item["rtp_id"] = track->rtp_id;
                if (track->rtcp_context_send) {
                    mid_item["bytes"] = (Json::UInt64)track->rtcp_context_send->getBytes();
                    mid_item["packets"] = (Json::UInt64)track->rtcp_context_send->getPackets();
                } else {
                    mid_item["bytes"] = (Json::UInt64)0;
                    mid_item["packets"] = (Json::UInt64)0;
                }
            }
            item[kv.first] = mid_item;
        }
        result.append(std::move(item));
    }
    return result;
}


}// namespace mediakit
