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

// 房间成员上行源登记表。
// 参会者可能还没发出首个 RTP 包就已被别人绑定，此时源尚未注册进 MediaSource 全局表
// （RtspMediaSource 的 ring 在首包到达时才创建，setSdp 也只在 ring 存在时才 regist）。
// 因此 SFU 自己按 (app, stream) 维护一份弱引用表，让绑定不依赖媒体是否已开流。
static std::mutex s_room_src_mtx;
static std::map<std::pair<std::string, std::string>, std::weak_ptr<RtspMediaSource>> s_room_src;

static void registerRoomSource(const std::string &app, const std::string &stream, const RtspMediaSource::Ptr &src) {
    if (app.empty() || stream.empty() || !src) {
        return;
    }
    std::lock_guard<std::mutex> lock(s_room_src_mtx);
    s_room_src[{app, stream}] = src;
}

static void unregisterRoomSource(const std::string &app, const std::string &stream, const RtspMediaSource::Ptr &src) {
    std::lock_guard<std::mutex> lock(s_room_src_mtx);
    auto it = s_room_src.find({app, stream});
    if (it != s_room_src.end()) {
        auto current = it->second.lock();
        if (!current || current == src) {
            s_room_src.erase(it);
        }
    }
}

static RtspMediaSource::Ptr findRoomSource(const std::string &vhost, const std::string &app, const std::string &stream) {
    {
        std::lock_guard<std::mutex> lock(s_room_src_mtx);
        auto it = s_room_src.find({app, stream});
        if (it != s_room_src.end()) {
            if (auto src = it->second.lock()) {
                return src;
            }
        }
    }
    // 退化为按媒体注册表查找（成员已开流的情形）
    return dynamic_pointer_cast<RtspMediaSource>(MediaSource::find(RTSP_SCHEMA, vhost, app, stream));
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
    // 登记为房间成员的上行源，供其他成员按 (app, stream) 绑定
    registerRoomSource(_media_info.app, _media_info.stream, _uplink_src);
}

void WebRtcSfuTransport::onCreate() {
    WebRtcTransportImp::onCreate();
    // 整条 transport 只挂一个源注册监听（tag==this）。多个座位共用同一 tag 会互相覆盖，
    // 导致后绑定座位的 reader 永远挂不上。必须在 onCreate 里注册：构造函数中
    // shared_from_this() 尚不可用（对象还没被 shared_ptr 接管）。
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    NoticeCenter::Instance().addListener(this, Broadcast::kBroadcastMediaChanged,
        [weak_self](BroadcastMediaChangedArgs) {
            if (!bRegist) {
                return;
            }
            auto strong_self = weak_self.lock();
            if (strong_self) {
                strong_self->onRoomSourceRegistered(sender);
            }
        });
}

bool WebRtcSfuTransport::close(MediaSource &sender) {
    onShutdown(SockException(Err_shutdown, "close media: " + sender.getUrl()));
    // 主动关闭上行，那么不延时注销
    _uplink_src = nullptr;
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
    // 全部上行 m-line 的包写入自己的源；下行 m-line 是 sendonly，不会有收包
    if (_uplink_src) {
        _uplink_src->onWrite(rtp, false);
    }
}

void WebRtcSfuTransport::onStartWebRTC() {
    WebRtcTransportImp::onStartWebRTC();
    if (canRecvRtp() && _uplink_src) {
        _uplink_src->setSdp(_answer_sdp->toRtspSdp());
    }
    {
        // MediaTrack 在上面的基类调用里才建好（需要 DTLS 完成）。座位若在协商后、
        // DTLS 完成前就绑定，那时挂不上 reader，这里统一补挂。
        std::lock_guard<std::mutex> lock(_seats_mtx);
        for (auto &pr : _seats) {
            attachReadersLocked(pr.second);
        }
    }
}

void WebRtcSfuTransport::onDestory() {
    auto duration = getDuration();
    auto bytes_usage = getBytesUsage();
    // 流量统计事件广播
    GET_CONFIG(uint32_t, iFlowThreshold, General::kFlowThreshold);
    // 本 transport 不再作为成员源提供者
    unregisterRoomSource(_media_info.app, _media_info.stream, _uplink_src);
    // 注销源注册监听，避免 tag 悬垂
    NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);

    if (getSession()) {
        WarnL << "RTC会议传输(" << _media_info.shortUrl() << ")结束,耗时(s):" << duration;
        if (bytes_usage >= iFlowThreshold * 1024) {
            NOTICE_EMIT(BroadcastFlowReportArgs, Broadcast::kBroadcastFlowReport, _media_info, bytes_usage, duration, false, *getSession());
        }
    }

    if (_uplink_src && _continue_push_ms) {
        // 取消所有权
        _uplink_src_ownership = nullptr;
        // 延时注销流，允许重连续推
        auto uplink_src = std::move(_uplink_src);
        getPoller()->doDelayTask(_continue_push_ms, [uplink_src]() { return 0; });
    }
    WebRtcTransportImp::onDestory();
}

float WebRtcSfuTransport::getLossRate(MediaSource &sender, TrackType type) {
    return WebRtcTransportImp::getLossRate(type);
}

void WebRtcSfuTransport::OnDtlsTransportClosed(const RTC::DtlsTransport *dtlsTransport) {
    // 主动关闭推流，那么不等待重推
    _uplink_src = nullptr;
    WebRtcTransportImp::OnDtlsTransportClosed(dtlsTransport);
}

void WebRtcSfuTransport::onRtcpBye() {
    WebRtcTransportImp::onRtcpBye();
}

void WebRtcSfuTransport::onShutdown(const SockException &ex) {
    {
        // 连接关闭时解绑全部下行座位：断开 reader 并通知校正器，再清表
        NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);
        std::lock_guard<std::mutex> lock(_seats_mtx);
        for (auto &pr : _seats) {
            detachSeatLocked(pr.second);
        }
        _seats.clear();
    }
    _uplink_src = nullptr;
    WebRtcTransportImp::onShutdown(ex);
}

void WebRtcSfuTransport::detachSeatLocked(SeatBinding &binding) {
    // 先断读，再通知校正器：下一次绑定源的首包才会被当作“源切换”
    binding.video_reader.reset();
    binding.audio_reader.reset();
    binding.source = nullptr;
    binding.rtp_id.clear();
    for (auto &mid : {binding.video_mid, binding.audio_mid}) {
        if (auto track = getSendTrackByMid(mid)) {
            track->rtp_id.clear();
            track->switch_corrector.onSourceSwitch();
        }
    }
}

void WebRtcSfuTransport::attachReadersLocked(SeatBinding &binding) {
    auto src = binding.source;
    if (!src) {
        return;
    }
    auto ring = src->getRing();
    if (!ring) {
        // 源尚无 ring：推流方还没发出首个 RTP 包（RtspMediaSource 的 ring 在首包时才创建，
        // setSdp 也只在 ring 存在时才 regist）。等它注册后再补挂，见 onRoomSourceRegistered。
        return;
    }

    auto attach_track = [&](TrackType type, const std::string &mid,
                            RtspMediaSource::RingType::RingReader::Ptr &reader, const std::string &rtp_id) {
        if (reader || !getSendTrackByMid(mid)) {
            return;
        }
        reader = ring->attach(getPoller(), true);
        weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
        // 回调里重新按 mid 取 track。这里是双重保险：
        // 防串流的真正机制是换人/解绑时 detachSeatLocked 里断开了 reader，
        // 下面这个 rtp_id 比对只是兜住"reader 尚未释放但归属已变"的窗口期，
        // 不能把它当成唯一防线（改了断读逻辑就必须同时保留或加强这里）。
        reader->setReadCB([weak_self, mid, type, rtp_id](const RtspMediaSource::RingDataType &pkt) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            auto track = strong_self->getSendTrackByMid(mid);
            if (!track || track->rtp_id != rtp_id) {
                // 座位已换人或已解绑，丢弃这批包
                return;
            }
            size_t i = 0;
            pkt->for_each([&](const RtpPacket::Ptr &rtp) {
                if (rtp->type != type) {
                    // 一个座位的 video/audio reader 共用同一颗源，按轨道类型过滤
                    return;
                }
                // 显式传 track 与 mid，绕过 onSendRtp 按类型自动挑 track 的逻辑
                strong_self->onSendRtp(rtp, ++i == pkt->size(), false, track, nullptr, &rtp_id, &mid);
            });
        });
    };

    attach_track(TrackVideo, binding.video_mid, binding.video_reader, binding.rtp_id);
    attach_track(TrackAudio, binding.audio_mid, binding.audio_reader, binding.rtp_id);
}

void WebRtcSfuTransport::onRoomSourceRegistered(MediaSource &sender) {
    // 整条 transport 只注册一个监听（tag==this），避免多座位共用 tag 互相覆盖。
    // 回调里只补挂 reader，不再记 source_switch、不再置切换信号：
    // 源切已经在 bindSeats 时刻生效，重复设置会让日志与校正器基准出现两次切换。
    std::lock_guard<std::mutex> lock(_seats_mtx);
    for (auto &pr : _seats) {
        auto &binding = pr.second;
        if (binding.source && binding.source.get() == &sender
            && (!binding.video_reader || !binding.audio_reader)) {
            attachReadersLocked(binding);
        }
    }
}

void WebRtcSfuTransport::bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb) {
    // HTTP 接口线程与 transport 线程不同。ring->attach 要求待在源所属 poller 线程
    // （ZLToolKit RingBuffer.h 里 attach 有 isCurrentThread 断言），因此在 transport
    // 线程上执行绑定，并让 cb 也在该线程回调。
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, seats, cb]() {
        auto strong_self = weak_self.lock();
        if (!strong_self) {
            cb(Json::Value(Json::arrayValue));
            return;
        }
        Json::Value result;
        try {
            result = strong_self->bindSeatsLocked(seats);
        } catch (std::exception &ex) {
            // 参数校验失败（CHECK 抛 ApiRetException）需要把错误带回 HTTP 调用方
            Json::Value err;
            // -400 与 server 层 API::Exception 一致；webrtc 层不反向依赖 server 头文件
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
            cb(strong_self->getSeatInfoListLocked());
        } else {
            cb(Json::Value(Json::arrayValue));
        }
    }, false);
}

Json::Value WebRtcSfuTransport::bindSeatsLocked(const Json::Value &seats) {
    // 1. 校验整表：mid 必须存在于本 transport 的 answer，且 video/audio 类型匹配。
    // 校验以 SDP 为准而非运行时 MediaTrack：MediaTrack 要等 DTLS 建连后（onStartWebRTC）
    // 才会建好，而座位绑定可能在协商完成、媒体尚未建连时下发。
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
        desired.emplace_back(std::move(d));
    }

    // 整表内不允许两个座位声明同一对 mid：否则后一个会静默覆盖前一个的绑定
    {
        std::set<std::string> used_mids;
        for (auto &d : desired) {
            CHECK(used_mids.insert(d.video_mid).second, "video_mid used by more than one seat: " + d.video_mid);
            CHECK(used_mids.insert(d.audio_mid).second, "audio_mid used by more than one seat: " + d.audio_mid);
        }
    }

    // 2. 锁外取源：任一失败整表不生效（先取齐再动座位表）
    std::map<std::string /*seat_id*/, RtspMediaSource::Ptr> resolved;
    for (auto &d : desired) {
        if (d.rtp_id.empty()) {
            // 空置座位
            continue;
        }
        CHECK(!d.stream.empty(), "stream is required when rtp_id is set");
        auto rtsp_src = findRoomSource(DEFAULT_VHOST, _media_info.app, d.stream);
        CHECK(rtsp_src, "media source not found: " + _media_info.app + "/" + d.stream);
        resolved[d.seat_id] = rtsp_src;
    }

    Json::Value result(Json::arrayValue);
    {
        std::lock_guard<std::mutex> lock(_seats_mtx);

        // 3. 按差量应用：只动新增/变化/需解绑的座位，未变的座位不触碰
        std::set<std::string> wanted;
        for (auto &d : desired) {
            wanted.insert(d.seat_id);
            auto it = _seats.find(d.seat_id);
            auto new_src = resolved.count(d.seat_id) ? resolved[d.seat_id] : nullptr;
            bool unchanged = it != _seats.end()
                             && it->second.rtp_id == d.rtp_id
                             && it->second.video_mid == d.video_mid
                             && it->second.audio_mid == d.audio_mid
                             && it->second.source.get() == new_src.get();
            if (unchanged) {
                continue;
            }

            // 先拆旧的，再挂新的；m-line 保持 sendonly，只是不再有包
            if (it != _seats.end()) {
                detachSeatLocked(it->second);
            }

            SeatBinding binding;
            binding.rtp_id = d.rtp_id;
            binding.video_mid = d.video_mid;
            binding.audio_mid = d.audio_mid;
            if (new_src) {
                // 先记 source_switch、置切换信号（源切换在 bind 时刻生效）
                WarnL << "[seat=" << d.seat_id << "] source_switch rtp_id=" << binding.rtp_id;
                for (auto &mid : {binding.video_mid, binding.audio_mid}) {
                    if (auto track = getSendTrackByMid(mid)) {
                        track->rtp_id = binding.rtp_id;
                        track->switch_corrector.onSourceSwitch();
                    }
                }
                binding.source = new_src;
            } else {
                // 解绑：清 rtp_id 并置切换信号，为下次换源建立新基准；m-line 保持 sendonly 但不再有包
                WarnL << "[seat=" << d.seat_id << "] source_switch rtp_id=";
                for (auto &mid : {binding.video_mid, binding.audio_mid}) {
                    if (auto track = getSendTrackByMid(mid)) {
                        track->rtp_id.clear();
                        track->switch_corrector.onSourceSwitch();
                    }
                }
            }
            // 先入表再挂读：onRoomSourceRegistered 只在表里找座位，
            // 顺序颠倒会让“源注册时补挂”找不到这个刚绑定的座位
            auto &stored = _seats[d.seat_id] = std::move(binding);
            attachReadersLocked(stored);
        }

        // 4. 未出现在整表里的已绑定座位视为空置
        for (auto it = _seats.begin(); it != _seats.end();) {
            if (wanted.count(it->first)) {
                ++it;
                continue;
            }
            detachSeatLocked(it->second);
            it = _seats.erase(it);
        }

        // 5. 回显应用结果
        for (auto &d : desired) {
            auto it = _seats.find(d.seat_id);
            Json::Value item;
            item["seat_id"] = d.seat_id;
            item["rtp_id"] = (it != _seats.end() && !it->second.rtp_id.empty())
                                 ? Json::Value(it->second.rtp_id) : Json::Value(Json::nullValue);
            item["bound"] = it != _seats.end() && (bool)it->second.source;
            result.append(std::move(item));
        }
    }
    return result;
}

Json::Value WebRtcSfuTransport::getSeatInfoListLocked() {
    Json::Value result(Json::arrayValue);
    std::lock_guard<std::mutex> lock(_seats_mtx);
    for (auto &pr : _seats) {
        auto &binding = pr.second;
        Json::Value item;
        item["seat_id"] = pr.first;
        item["rtp_id"] = binding.rtp_id.empty() ? Json::Value(Json::nullValue) : Json::Value(binding.rtp_id);
        item["stream"] = binding.source ? Json::Value(binding.source->getMediaTuple().stream)
                                        : Json::Value(Json::nullValue);
        item["bound"] = (bool)binding.source;

        for (auto &kv : std::vector<std::pair<const char *, std::string>>{
                 {"video", binding.video_mid}, {"audio", binding.audio_mid}}) {
            Json::Value mid_item;
            mid_item["mid"] = kv.second;
            auto track = getSendTrackByMid(kv.second);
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
