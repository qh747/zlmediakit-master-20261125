/*
 * Copyright (c) 2016-present The ZLMediaKit project authors. All Rights Reserved.
 *
 * This file is part of ZLMediaKit(https://github.com/ZLMediaKit/ZLMediaKit).
 *
 * Use of this source code is governed by MIT-like license that can be found in the
 * LICENSE file in the root of the source tree. All contributing project authors
 * may be found in the AUTHORS file in the root of the source tree.
 */

#include <cstring>
#include "Common/config.h"
#include "WebRtcSfuTransport.h"

using namespace toolkit;

namespace mediakit {

class WebRtcSfuTransport::SeatBinding {
public:
    class SeatInfo {
    public:
        static std::map<std::string, SeatInfo> getSeatInfos(const Json::Value &seats, RtcSession::Ptr sdp, WebRtcTransportImp::Ptr impl) {
            std::set<std::string> used_mids;
            std::map<std::string, SeatInfo> fmtSeats;
            
            for (const auto &item : seats) {
                auto seat_id = item["seat_id"].asString();
                CHECK(!seat_id.empty(), "seat_id is required");
    
                auto rtp_id = item["rtp_id"].isNull() ? "" : item["rtp_id"].asString();
    
                auto stream_id = item["stream"].isNull() || rtp_id.empty() ? "" : item["stream"].asString();
                CHECK(rtp_id.empty() || (!rtp_id.empty() && !stream_id.empty()), "stream is required when rtp_id is set");
    
                auto video_mid = item["video_mid"].asString();
                CHECK(!video_mid.empty(), "video_mid are required");
                CHECK(used_mids.insert(video_mid).second, "video_mid used by more than one seat: " + video_mid);
    
                const RtcMedia *video = sdp ? sdp->getMediaByMid(video_mid) : nullptr;
                CHECK(video, "unknown video_mid: " + video_mid);
                CHECK(video->type == TrackVideo, "video_mid is not a video m-line: " + video_mid);
                CHECK(impl->canSendRtp(*video), "video_mid is not a sendable m-line: " + video_mid);
    
                auto audio_mid = item["audio_mid"].asString();
                CHECK(!audio_mid.empty(), "audio_mid are required");
                CHECK(video_mid != audio_mid, "video_mid and audio_mid must differ");
                CHECK(used_mids.insert(audio_mid).second, "audio_mid used by more than one seat: " + audio_mid);
    
                const RtcMedia *audio = sdp ? sdp->getMediaByMid(audio_mid) : nullptr;
                CHECK(audio, "unknown audio_mid: " + audio_mid);
                CHECK(audio->type == TrackAudio, "audio_mid is not an audio m-line: " + audio_mid);
                CHECK(impl->canSendRtp(*audio), "audio_mid is not a sendable m-line: " + audio_mid);
                
                auto ret = fmtSeats.emplace(seat_id, SeatInfo(std::move(rtp_id), std::move(video_mid), std::move(audio_mid), std::move(stream_id)));
                CHECK(ret.second, "duplicate seat_id: " + seat_id);
            }
            
            return fmtSeats;
        }

    public:
        SeatInfo(std::string id, std::string video, std::string audio, std::string name)
            : _rtp_id(std::move(id))
            , _audio_mid(std::move(audio))
            , _video_mid(std::move(video))
            , _stream_id(std::move(name)) { }

        ~SeatInfo() = default;

        bool operator==(const SeatInfo &rhs) const {
            return _rtp_id == rhs._rtp_id && _video_mid == rhs._video_mid && _audio_mid == rhs._audio_mid && _stream_id == rhs._stream_id;
        }

        std::set<std::string> getMids() const {
            return { _audio_mid, _video_mid };
        }

    public:
        std::string _rtp_id;
        std::string _audio_mid;
        std::string _video_mid;
        std::string _stream_id;
    };

public:
    SeatBinding(std::string rtpId, std::string videoMid, std::string audioMid, std::string streamId) 
        : _seat_info(std::move(rtpId), std::move(videoMid), std::move(audioMid), std::move(streamId)) { }

    ~SeatBinding() {}

    const SeatInfo& getSeatInfo() const {
        return _seat_info;
    }

    // 只把两条发送轨的归属和校正基准一起换到新的 rtp_id，不打日志。调用方须在本传输 poller 线程。
    // 三个调用方语义不同，日志因此由它们各自打：bind 差量打 source_switch，源重新注册打
    // reconcile source_switch，座位空出去不打。把日志抽在这里会把这三种混成一种，还会让
    // 空座位多出一条座位号为空串的噪声。
    // Switch both send tracks' owner and correction base to a new rtp_id, without logging. The caller
    // must be on this transport's poller. The three callers differ in meaning and log on their own:
    // a bind delta logs source_switch, a source re-registration logs reconcile source_switch, and
    // vacating a seat logs nothing. A log inside this helper would merge all three and add a stray
    // line with an empty seat id when a seat is vacated.
    void switchTracks(WebRtcSfuTransport &self, const std::string &rtp_id) {
        auto mids = _seat_info.getMids();
        for (auto &mid : mids) {
            if (auto track = self.findSendTrackByMid(mid)) {
                track->rtp_id = rtp_id;
                track->switch_corrector.onSourceSwitch();
            }
        }
    }

    void switchSource(WebRtcSfuTransport &self, const std::string &seat_id) {
        WarnL << "[seat=" << seat_id << "] source_switch rtp_id=" << _seat_info._rtp_id;
        switchTracks(self, _seat_info._rtp_id);
        _source = std::dynamic_pointer_cast<RtspMediaSource>(
            MediaSource::find(RTSP_SCHEMA, self._media_info.vhost, self._media_info.app, _seat_info._stream_id));
    }
    
    void attachReaders(WebRtcSfuTransport &self) {
        auto src = _source.lock();
        if (!src) {
            return;
        }
        auto ring = src->getRing();
        if (!ring) {
            return;
        }
    
        if (_reader) {
            return;
        }
        if (!self.findSendTrackByMid(_seat_info._video_mid) && !self.findSendTrackByMid(_seat_info._audio_mid)) {
            return;
        }
    
        _reader = ring->attach(self.getPoller(), true);
        std::weak_ptr<WebRtcSfuTransport> weak_self = std::dynamic_pointer_cast<WebRtcSfuTransport>(self.shared_from_this());

        auto video_id = _seat_info._video_mid;
        auto audio_id = _seat_info._audio_mid;
        auto rtp_id = _seat_info._rtp_id;
        
        // flush 对整批计数，跟包是视频还是音频无关。缺发送轨或对不上人的包跳过。
        // 这一批能发出去的最后一包带 flush；最后一包被跳过时，flush 落在这一批里前一个发出去的包上。
        // flush 必须随批：ICE 选中五元组之后 socket 的自动 flush 被关掉，常态发送路径里
        // 能触发它的只有这条批末 flush，NACK 重传要以客户端已经收到过包为前提，救不了滞留的批尾；
        // 批末 flush 失效时，兜底只剩每 5 秒一次的周期 SR。
        // Flush counts the whole batch, whether the packet is video or audio. A packet with no send
        // track, or one bound to someone else, is skipped. The last packet of the batch that can be
        // sent carries flush; when that packet is skipped, flush moves to the previous packet sent in
        // this batch. Flush has to travel with the batch: the socket's automatic flush is turned off
        // once ICE selects the tuple, this end-of-batch flush is the only thing the normal send path
        // triggers, and NACK retransmissions presuppose the peer has already received packets. With
        // this flush broken, the only fallback left is the periodic SR, once every 5 seconds.
        _reader->setReadCB([weak_self, video_id, audio_id, rtp_id](const RtspMediaSource::RingDataType &pkt) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }

            RtpPacket::Ptr pending;
            MediaTrack *pending_track = nullptr;
            pkt->for_each([&](const RtpPacket::Ptr &rtp) {
                const std::string &mid = (rtp->type == TrackVideo) ? video_id : audio_id;
                auto track = strong_self->findSendTrackByMid(mid);
                if (!track || (!track->rtp_id.empty() && track->rtp_id != rtp_id)) {
                    return;
                }

                if (track->rtp_id.empty()) {
                    track->rtp_id = rtp_id;
                }

                if (pending) {
                    strong_self->onSendRtp(pending, false, false, pending_track, nullptr, nullptr, nullptr);
                }

                pending = rtp;
                pending_track = track;
            });

            if (pending) {
                strong_self->onSendRtp(pending, true, false, pending_track, nullptr, nullptr, nullptr);
            }
        });

        _reader->setMessageCB([weak_self](const toolkit::Any &data) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }

            if (!data.is<toolkit::Buffer>()) {
                WarnL << "datachannel from " << strong_self->_media_info.shortUrl() << " dropped: unexpected payload type " << data.type_name();
                return;
            }
            
            auto &buffer = data.get<toolkit::Buffer>();
            strong_self->sendDatachannel(0, 51, buffer.data(), buffer.size());
        });
    }

    void detachReaders(WebRtcSfuTransport &self) {
        _reader.reset();
        _source.reset();
    
        _seat_info._rtp_id.clear();
        _seat_info._stream_id.clear();

        // 座位空出去不是换源，不打任何换源日志。清空轨上的 rtp_id 只是让下一路包重新占位。
        // Vacating a seat is not a source switch, so no source_switch line is emitted here. Clearing
        // the track rtp_id only lets the next stream's packets claim it again.
        switchTracks(self, "");
    }
    
    void reconcile(WebRtcSfuTransport &self, const std::string &seat_id, bool regist) {
        if (_seat_info._rtp_id.empty()) {
            return;
        }

        if (!regist) {
            _reader.reset();
            _source.reset();
            return;
        }
    
        auto current = _source.lock();
        auto src = std::dynamic_pointer_cast<RtspMediaSource>(
            MediaSource::find(RTSP_SCHEMA, self._media_info.vhost, self._media_info.app, _seat_info._stream_id));
        if (!src) {
            return;
        }

        if (src.get() == current.get() && current->getRing() && _reader) {
            return;
        }

        if (src.get() != current.get()) {
            // 座位盯的那路流自己重新注册上来，与主持人改座位表不是一回事，日志要分开。
            // The stream this seat watches re-registered by itself, which is not the host rewriting
            // the seat table, so the log line must tell them apart.
            WarnL << "[seat=" << seat_id << "] reconcile source_switch rtp_id=" << _seat_info._rtp_id;
            switchTracks(self, _seat_info._rtp_id);
            _reader.reset();
        }

        _source = src;
        attachReaders(self);
    }  

    void fillState(Json::Value &item, const std::string &seat_id) const { 
        item["seat_id"] = seat_id;
        item["rtp_id"] = _seat_info._rtp_id.empty() ? Json::Value(Json::nullValue) : Json::Value(_seat_info._rtp_id);
        
        item["bound"] = !_seat_info._rtp_id.empty();
        item["resolved"] = (bool)_source.lock();
        
        item["stream"] = _seat_info._stream_id.empty() ? Json::Value(Json::nullValue) : Json::Value(_seat_info._stream_id);
    }

    void fillSendState(Json::Value &item, WebRtcSfuTransport &self) const {
        for (auto &kv : std::vector<std::pair<const char *, std::string>> { { "video", _seat_info._video_mid }, { "audio", _seat_info._audio_mid } }) {
            Json::Value mid_item;
            mid_item["mid"] = kv.second;

            auto track = self.findSendTrackByMid(kv.second);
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
    }

private:
    // 座位信息
    // Seat information
    SeatInfo _seat_info;
    // 弱引用。握成强引用的话，解复用重连会撞上旧对象并报 already publishing。
    // Weak reference. A strong reference makes a demux reconnect hit the old object and report already publishing.
    std::weak_ptr<RtspMediaSource> _source;
    // 从这路流的环上取包的那一个 reader。视频包和音频包都从这里进来。
    // The one reader that takes packets off this stream's ring. Video and audio both arrive here.
    RtspMediaSource::RingType::RingReader::Ptr _reader;
};

WebRtcSfuTransport::Ptr WebRtcSfuTransport::create(
    const EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src, const std::shared_ptr<void> &ownership, const MediaInfo &info,
    const ProtocolOption &option, WebRtcTransport::Role role, WebRtcTransport::SignalingProtocols signaling_protocols) {
    WebRtcSfuTransport::Ptr transport(new WebRtcSfuTransport(poller, src, ownership, info, option), [](WebRtcSfuTransport *ptr) {
        ptr->onDestory();
        delete ptr;
    });

    transport->setRole(role);
    transport->setSignalingProtocols(signaling_protocols);
    transport->onCreate();

    return transport;
}

WebRtcSfuTransport::WebRtcSfuTransport(
    const EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src, const std::shared_ptr<void> &ownership, const MediaInfo &info,
    const ProtocolOption &option)
    : WebRtcTransportImp(poller) {
    _media_info = info;
    _uplink_src = src;
    _uplink_src_ownership = ownership;
    _continue_push_ms = option.continue_push_ms;

    CHECK(_uplink_src);
}

// 定义放源文件：这里的 seat 表元素类型 SeatBinding 只有前向声明、定义就在本文件。
// 头文件里 = default 时，析构一旦从别的编译单元或换了删除器就会对不完整类型做 delete。
// Keep the definition here: the SeatBinding elements of the seat table are only forward-declared in
// the header and defined in this file. A header-side = default would delete an incomplete type as
// soon as destruction happened from another translation unit or through a different deleter.
WebRtcSfuTransport::~WebRtcSfuTransport() = default;

#ifdef ENABLE_SCTP
void WebRtcSfuTransport::OnSctpAssociationMessageReceived(
    RTC::SctpAssociation *sctpAssociation, uint16_t streamId, uint32_t ppid, const uint8_t *msg, size_t len) {
    
    try {
        CHECK(_uplink_src && _uplink_src->getRing(), "dropped: no uplink ring yet (publish media first)");

        // Json::Value 默认构造是 null。先判类型再解析的话，类型判断恒为假，解析永远不执行。
        // 解析先跑，返回值与「是对象」各判一次，两者都成立才继续。数组、数字、纯文本仍走同一条丢弃告警。
        // A default-constructed Json::Value is null, so a type check placed before the parse is always
        // false and the parse never runs. Parse first, then check the return value and the object type
        // separately; only when both hold does the frame continue. Arrays, numbers and plain text still
        // take the same drop path.
        Json::Value root;
        Json::Reader reader;

        const char *msg_str = reinterpret_cast<const char *>(msg);
        auto parsed = reader.parse(msg_str, msg_str + len, root);
        CHECK(parsed && root.isObject(), "dropped: not a json object");
    
        auto kind = root["kind"];
        CHECK(kind.isString(), "dropped: missing kind");

        Json::Value out;
        out["kind"] = kind;
        out["from"] = _media_info.stream;

        if (kind.asString() == "chat") {
            auto text = root["text"];
            CHECK(text.isString() && !text.asString().empty(), "dropped: chat without text");

            out["text"] = text;
        } else if (kind.asString() == "state") {
            auto audio_muted = root["audio_muted"];
            auto video_muted = root["video_muted"];
            CHECK(audio_muted.isBool() && video_muted.isBool(), "dropped: state without both bools");

            out["audio_muted"] = audio_muted;
            out["video_muted"] = video_muted;
        } else {
            CHECK(false, StrPrinter << "dropped: unknown kind " << kind.asString());
        }

        auto wire = Json::writeString(Json::StreamWriterBuilder(), out);
        Buffer::Ptr buffer = std::make_shared<BufferLikeString>(wire);
    
        Any any;
        any.set(std::move(buffer));
        _uplink_src->broadcastMessage(any);

        NOTICE_EMIT(BroadcastRtcSctpReceivedArgs, Broadcast::kBroadcastRtcSctpReceived, *this, streamId, ppid, msg, len);
    } catch (std::exception &ex) {
        WarnL << "datachannel from " << _media_info.shortUrl() << ex.what();
    }
}
#endif // ENABLE_SCTP

void WebRtcSfuTransport::onCreate() {
    WebRtcTransportImp::onCreate();

    std::weak_ptr<WebRtcSfuTransport> weak_self = std::static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    NoticeCenter::Instance().addListener(this, Broadcast::kBroadcastMediaChanged, [weak_self](BroadcastMediaChangedArgs) {
        auto self = weak_self.lock();
        if (!self) {
            return;
        }
        
        auto tuple = sender.getMediaTuple();
        auto schema = sender.getSchema();

        // 按值捕获 bRegist 与 tuple、schema：事件类型是宏展开出来的引用形参，回调返回后引用
        // 就悬垂了，带进异步任务会读到已经变了的栈。tuple 与 schema 同理，而且注销发生在
        // ~MediaSource 里，sender 的引用在那里已经不能带出去。
        // Capture bRegist, tuple and schema by value: the event flag is a reference parameter expanded
        // from a macro, so it dangles once the callback returns and would read a changed stack slot
        // inside the async task. tuple and schema are the same, and a deregistration runs inside
        // ~MediaSource, where the sender reference must not be carried out either.
        self->getPoller()->async([weak_self, tuple, schema, bRegist]() {
            auto self = weak_self.lock();
            if (!self) {
                return;
            }

            GET_CONFIG(bool, enableVhost, General::kEnableVhost);
            // 归一化口径必须与 MediaSource 构造一致：关闭虚拟主机或 vhost 为空才折叠成默认 vhost。
            // 座位查找（MediaSource::find）用的是同一套规则；两边不一致时事件能匹配上、查找却落到别的 vhost。
            // The normalization must match the MediaSource constructor: fold into the default vhost only when
            // virtual hosts are disabled or the vhost is empty. Seat lookup (MediaSource::find) applies the same
            // rule; when the two disagree, an event matches while the lookup lands on a different vhost.
            auto sender_vhost = enableVhost && !tuple.vhost.empty() ? tuple.vhost : std::string(DEFAULT_VHOST);
            auto self_vhost = enableVhost && !self->_media_info.vhost.empty() ? self->_media_info.vhost : std::string(DEFAULT_VHOST);

            if (sender_vhost != self_vhost || tuple.app != self->_media_info.app || schema != RTSP_SCHEMA) {
                return;
            }
        
            for (auto &pr : self->_seats) {
                if (pr.second->getSeatInfo()._stream_id == tuple.stream) {
                    pr.second->reconcile(*self, pr.first, bRegist);
                }
            }
        }, false);
    });
}

bool WebRtcSfuTransport::close(MediaSource &sender) {
    SockException ex(Err_shutdown, "close media: " + sender.getUrl());
    std::weak_ptr<WebRtcSfuTransport> weak_self = std::static_pointer_cast<WebRtcSfuTransport>(shared_from_this());

    getPoller()->async([weak_self, ex]() {
        if (auto self = weak_self.lock()) {
            self->onShutdown(ex);
        }
    }, false);

    return true;
}

int WebRtcSfuTransport::totalReaderCount(MediaSource &sender) {
    return _uplink_src ? _uplink_src->totalReaderCount() : 0;
}

MediaOriginType WebRtcSfuTransport::getOriginType(MediaSource &sender) const {
    return MediaOriginType::rtc_push;
}

std::string WebRtcSfuTransport::getOriginUrl(MediaSource &sender) const {
    return _media_info.full_url;
}

std::shared_ptr<SockInfo> WebRtcSfuTransport::getOriginSock(MediaSource &sender) const {
    return std::static_pointer_cast<SockInfo>(getSession());
}

toolkit::EventPoller::Ptr WebRtcSfuTransport::getOwnerPoller(MediaSource &sender) {
    return getPoller();
}

void WebRtcSfuTransport::onRecvRtp(MediaTrack &track, const std::string &rid, RtpPacket::Ptr rtp) {
    if (_uplink_src) {
        _uplink_src->onWrite(rtp, false);
    }
}

void WebRtcSfuTransport::onStartWebRTC() {
    WebRtcTransportImp::onStartWebRTC();
    
    bool is_simulcast = _answer_sdp->supportSimulcast();
    if (is_simulcast) {
        onShutdown(SockException(Err_shutdown, "simulcast is not supported"));
    }
    // 先 onShutdown 再断言。只断言的话只会关掉当前套接字，传输仍留在管理器里；下一次 STUN
    // 会把它重新绑上，继续把多层 rid 写进同一颗上行源。onShutdown 顺手清上行指针、从管理器摘掉。
    // Shut down before asserting. A bare CHECK only closes the current socket while the transport
    // stays in the manager; the next STUN binds it again and keeps writing several layers into the
    // same uplink source. The onShutdown above clears the uplink pointer and removes it from the
    // manager.
    CHECK(!is_simulcast);

    if (canRecvRtp() && _uplink_src) {
        _uplink_src->setSdp(_answer_sdp->toRtspSdp());
    }

    for (auto &pr : _seats) {
        pr.second->attachReaders(*this);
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
        // 先放掉推流所有权，再延时注销：重连方才能在这个宽限期内认领这颗源。
        // Release the ownership before the delayed unregister, so a reconnecting peer can claim this
        // source during the grace period.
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
    _uplink_src = nullptr;
    WebRtcTransportImp::OnDtlsTransportClosed(dtlsTransport);
}

void WebRtcSfuTransport::onShutdown(const SockException &ex) {
    // 座位表只在本 poller 上读写。信令线程进来时先排回这条线程，再判下面的守卫。
    // The seat table is read and written only on this poller. A call from another thread hops here
    // first, so the guard below is evaluated on the owning thread.
    if (!getPoller()->isCurrentThread()) {
        safeShutdown(ex);
        return;
    }

    // 三个入口都会进来：关流排队的一次、DTLS close notify 的一次、超时定时器的一次。
    // 后到的那几次只该看着，不该把后到者的错误原因覆盖掉，也不该重复打告警、重复拆座位。
    // Three entries lead here: the one close() queues, the one from the DTLS close notify, and the
    // one from the timeout timer. Only the first may act; the later ones must not overwrite the
    // error with their own or repeat the warning and the seat teardown.
    if (_shutdown_done) {
        return;
    }
    _shutdown_done = true;

    // 先把上行指针清空，onDestory 才不会按断连续推再留一段时间。
    // Clear the uplink pointer first, so onDestory does not keep the stream alive for continue-push.
    _uplink_src = nullptr;
    NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);

    for (auto &pr : _seats) {
        pr.second->detachReaders(*this);
    }
    _seats.clear();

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

void WebRtcSfuTransport::bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb) {
    std::weak_ptr<WebRtcSfuTransport> weak_self = std::static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, seats, cb]() {
        Json::Value result(Json::arrayValue);

        try {
            auto self = weak_self.lock();
            CHECK(self, "webrtc sfu transport destroyed");

            auto fmtSeats = SeatBinding::SeatInfo::getSeatInfos(seats, self->_answer_sdp, self);

            std::set<std::string> wanted;
            for (auto &pr : fmtSeats) {
                const auto &seat_id = pr.first;
                const auto &info = pr.second;

                wanted.insert(seat_id);

                auto it = self->_seats.find(seat_id);
                if (it != self->_seats.end()) {
                    if (it->second->getSeatInfo() == info) {
                        it->second->reconcile(*self, seat_id, true);
                        continue;
                    }

                    it->second->detachReaders(*self);
                }

                std::unique_ptr<SeatBinding> binding(new SeatBinding(info._rtp_id, info._video_mid, info._audio_mid, info._stream_id));
                binding->switchSource(*self, seat_id);
                auto &stored = *(self->_seats[seat_id] = std::move(binding));
                stored.attachReaders(*self);
            }

            for (auto it = self->_seats.begin(); it != self->_seats.end();) {
                if (wanted.count(it->first)) {
                    ++it;
                    continue;
                }
                it->second->detachReaders(*self);
                it = self->_seats.erase(it);
            }
            
            for (auto &pr : fmtSeats) {
                Json::Value item;
                self->_seats.at(pr.first)->fillState(item, pr.first);
                result.append(std::move(item));
            }
        } catch (std::exception &ex) {
            result = Json::Value();
            result["code"] = -400;
            result["msg"] = ex.what();
        }

        cb(result);
    }, false);
}

void WebRtcSfuTransport::getSeatInfoListAsync(const std::function<void(Json::Value)> &cb) {
    std::weak_ptr<WebRtcSfuTransport> weak_self = std::static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, cb]() {
        auto strong_self = weak_self.lock();
        // 成功是数组、失败是带 code 的对象，调用方按这个形状判错。没有座位时也要交空数组，
        // 不能留 null——null 会被当成失败。
        // Success is an array and failure is an object carrying code; the caller tells them apart by shape.
        // A transport with no seats still answers an empty array, never null, since null reads as a failure.
        Json::Value result(Json::arrayValue);

        try {
            CHECK(strong_self, "webrtc sfu transport destroyed");

            for (auto &pr : strong_self->_seats) {
                Json::Value item;
                pr.second->fillState(item, pr.first);
                pr.second->fillSendState(item, *strong_self);

                result.append(std::move(item));
            }
        } catch (std::exception &ex) {
            result = Json::Value(Json::objectValue);
            result["code"] = -400;
            result["msg"] = ex.what();
        }

        cb(result);
    }, false);
}

void WebRtcSfuTransport::onBeforeEncryptRtp(const char *buf, int &len, void *ctx) {
    WebRtcTransportImp::onBeforeEncryptRtp(buf, len, ctx);
    
    auto header = (RtpHeader *)buf;
    if (header->ext) {
        memset(header->getExtData(), 0, header->getExtSize());
    }
}

} // namespace mediakit
