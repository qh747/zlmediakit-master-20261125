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
#include <cstring>
#include <set>

using namespace std;
using namespace toolkit;

namespace mediakit {

static void fillSeatState(Json::Value &item, const std::string &seat_id, const std::string &rtp_id, const std::string &stream, bool resolved) {
    item["seat_id"] = seat_id;
    item["rtp_id"] = rtp_id.empty() ? Json::Value(Json::nullValue) : Json::Value(rtp_id);
    // bound 只表示有人占着这个座位，resolved 表示要看的那路流已经存在。人断线时 bound 仍为真，resolved 变为假。
    // bound means someone occupies the seat. resolved means the stream to watch exists. When that person drops, bound stays true and resolved becomes false.
    item["bound"] = !rtp_id.empty();
    item["resolved"] = resolved;
    // 回显 stream。名字拼错不再当场报错，这是找不到流时唯一的排查线索。
    // Echo stream. A misspelled name is no longer an immediate error; it is the only clue when the stream cannot be found.
    item["stream"] = stream.empty() ? Json::Value(Json::nullValue) : Json::Value(stream);
}

class WebRtcSfuTransport::SeatBinding {
public:
    SeatBinding(std::string id, std::string video, std::string audio, std::string name)
        : rtp_id(std::move(id))
        , video_mid(std::move(video))
        , audio_mid(std::move(audio))
        , stream(std::move(name)) { }

    ~SeatBinding() {}
    
    // 检查声明是否相同
    // Check if the declaration is the same
    bool sameDeclaration(const std::string &id, const std::string &video, const std::string &audio, const std::string &name) const {
        return rtp_id == id && video_mid == video && audio_mid == audio && stream == name;
    }
   
    // 检查是否在观看指定流
    // Check if the seat is watching the specified stream
    bool watches(const std::string &name) const { 
        return stream == name; 
    }
    
    // 断开读取器
    // Detach the reader
    void detach(WebRtcSfuTransport &self) {
        // 先断读再通知校正器，下一次绑定源的首包才会被当成源切换。调用方须在 transport poller 线程。
        // Detach the reader before telling the corrector. Then the first packet of the next bound source counts as a source switch. The caller must be on the
        // transport poller thread.
        dropReader();
        source.reset();
    
        // 声明一并清掉：这是座位空出去，与源注销只清缓存不同（见 reconcile）。
        // Clear the declaration as well. This vacates the seat. Unregistering a source only clears the cache. See reconcile.
        rtp_id.clear();
        stream.clear();
        switchTracks(self, "");
    }
    
    // 切换源
    // Switch source
    void switchSource(WebRtcSfuTransport &self, const std::string &seat_id) {
        // 源切换在 bind 时生效而不是等首包。
        // The source switch takes effect at bind time, not when the first packet arrives.
        WarnL << "[seat=" << seat_id << "] source_switch rtp_id=" << rtp_id;
        switchTracks(self, rtp_id);
        // 不缓存源对象。directProxy=0 和 1 拿着的不是同一种对象，只有查全局表两种都能找到。
        // find 自带 enableVhost 归一化，和 onRoomSourceChanged 里的比较必须同一套，否则事件能匹配上、这里却查到别的 vhost。
        // Do not cache the source object. directProxy=0 and 1 hold different objects; only a global-table lookup finds both.
        // find normalizes vhost with enableVhost. The comparison in onRoomSourceChanged must use the same rule, or the event can match while this lookup finds
        // another vhost.
        source = dynamic_pointer_cast<RtspMediaSource>(MediaSource::find(RTSP_SCHEMA, self._media_info.vhost, self._media_info.app, stream));
    }
    
    // 挂载读取器
    // Attach readers
    void attachReaders(WebRtcSfuTransport &self) {
        // 源未解析或无 ring 时直接返回。调用方须在 transport poller 线程。
        // Return when the source is not resolved or has no ring. The caller must be on the transport poller thread.
        auto src = source.lock();
        if (!src) {
            return;
        }
        auto ring = src->getRing();
        if (!ring) {
            // ring 在首个 RTP 才创建，setSdp 也只在 ring 已存在时 regist，等 onRoomSourceChanged 再补挂。
            // The ring is created on the first RTP packet. setSdp registers only when the ring already exists. onRoomSourceChanged attaches later.
            return;
        }
    
        if (reader) {
            return;
        }
        if (!self.findSendTrackByMid(video_mid) && !self.findSendTrackByMid(audio_mid)) {
            return;
        }
    
        reader = ring->attach(self.getPoller(), true);
        weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(self.shared_from_this());
        auto video = video_mid;
        auto audio = audio_mid;
        auto owner = rtp_id;
        // rtp_id 比对只兜住 reader 还在、座位上的人已经换了的窗口。真正防串流靠 detach，改断读逻辑时这里必须留下。
        // The rtp_id check only covers the window where the reader is still attached and the person on the seat has changed. detach is what actually stops the
        // mix-up; keep this check if that detach changes.
        reader->setReadCB([weak_self, video, audio, owner](const RtspMediaSource::RingDataType &pkt) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            // flush 按整批计数，跟包是视频还是音频无关。缺发送轨或对不上人的包跳过。
            // 这一批能发出去的最后一包带 flush；最后一包被跳过时，flush 落在这一批里前一个发出去的包上。
            // 显式传 track，避免 onSendRtp 按类型自动挑 track。轨指针已经在手，mid 不再传。
            // Flush counts the whole batch, whether the packet is video or audio. A packet with no send track, or one that does not match the person, is skipped.
            // The last packet of the batch that can actually be sent carries flush. When the last packet is skipped, flush moves to the previous packet sent in
            // this batch. Pass track explicitly, so onSendRtp does not pick a track by packet type. The track pointer is already in hand, so mid is not passed.
            RtpPacket::Ptr pending;
            MediaTrack *pending_track = nullptr;
            pkt->for_each([&](const RtpPacket::Ptr &rtp) {
                const std::string &mid = (rtp->type == TrackVideo) ? video : audio;
                auto track = strong_self->findSendTrackByMid(mid);
                if (!track || (!track->rtp_id.empty() && track->rtp_id != owner)) {
                    return;
                }
                if (track->rtp_id.empty()) {
                    // 先绑定后开流时 MediaTrack 还没建好，预置的 rtp_id 落空。这里补上，onSendRtp 才能把包记到这个座位。
                    // When the seat is bound before the stream starts, the MediaTrack does not exist yet and the preset rtp_id is lost. Fill it here so onSendRtp
                    // counts the packet for this seat.
                    track->rtp_id = owner;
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
        // 环上每来一条聊天，每个 reader 都会收到一次。一个座位只挂这一个 reader，所以每条聊天只转发一次。
        // Every reader on the ring receives each chat message. A seat attaches only this one reader, so each chat message is forwarded once.
        reader->setMessageCB([weak_self](const toolkit::Any &data) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            if (!data.is<toolkit::Buffer>()) {
                WarnL << "datachannel from " << strong_self->_media_info.shortUrl() << " dropped: unexpected payload type " << data.type_name();
                return;
            }
            auto &buffer = data.get<toolkit::Buffer>();
            // PPID 51 是 RFC 8831 的 WebRTC String，浏览器才会把载荷当字符串。WebRtcTalk、WebRtcPlayer 用的也是这个值。
            // PPID 51 is the WebRTC String from RFC 8831; the browser treats the payload as a string only then. WebRtcTalk and WebRtcPlayer use the same value.
            strong_self->sendDatachannel(0, 51, buffer.data(), buffer.size());
        });
    }
    
    // 校正座位
    // Reconcile seat
    void reconcile(WebRtcSfuTransport &self, const std::string &seat_id, bool regist) {
        // 判据必须是 rtp_id：绑定入口对空 rtp_id 仍会写入 stream，stream 非空不代表有占用者。调用方须在 transport poller 线程。
        // The check has to be rtp_id. Bind still writes stream when rtp_id is empty, so a non-empty stream does not mean the seat is occupied. The caller must be
        // on the transport poller thread.
        if (rtp_id.empty()) {
            return;
        }
        if (!regist) {
            // 注销只断读并清缓存、保留声明：不能挂在不会再被写的源上，也不能强引用，且不能走 detach 以免清掉 rtp_id。
            // Unregister only detaches the reader and clears the cache, and it keeps the declaration. Do not stay attached to a source that will not be written
            // again. Do not hold a strong reference. Do not call detach, because that clears rtp_id.
            dropReader();
            source.reset();
            return;
        }
    
        // 同一实例且 ring 就绪则不重挂，重挂会把 GOP 缓存再灌一遍。
        // When it is the same instance and the ring is ready, do not attach again. Attaching again replays the GOP cache.
        auto current = source.lock();
        // 不缓存源对象。directProxy=0 和 1 拿着的不是同一种对象，只有查全局表两种都能找到。
        // find 自带 enableVhost 归一化，和 onRoomSourceChanged 里的比较必须同一套，否则事件能匹配上、这里却查到别的 vhost。
        // Do not cache the source object. directProxy=0 and 1 hold different objects; only a global-table lookup finds both.
        // find normalizes vhost with enableVhost. The comparison in onRoomSourceChanged must use the same rule, or the event can match while this lookup finds
        // another vhost.
        auto src = dynamic_pointer_cast<RtspMediaSource>(MediaSource::find(RTSP_SCHEMA, self._media_info.vhost, self._media_info.app, stream));
        if (!src) {
            // 解析不到就保持现状，事件的 vhost/app/stream 可能与本 transport 不完全一致。
            // When lookup fails, leave the seat as it is. The event vhost, app, and stream may not match this transport exactly.
            return;
        }
        if (src.get() == current.get() && current->getRing() && reader) {
            return;
        }
        if (src.get() != current.get()) {
            // 重连新建的源 seq/ts 重新编号，不按换源处理会被 jitter buffer 当成丢包；日志留痕且避开测试按子串计数的 "[seat=N] source_switch" 前缀。
            // A reconnected source starts seq and timestamp numbers over. If that is not handled as a source switch, the jitter buffer treats it as packet loss.
            // The log records it and avoids the "[seat=N] source_switch" prefix, because tests count that substring.
            WarnL << "[seat=" << seat_id << "] reconcile source_switch rtp_id=" << rtp_id;
            switchTracks(self, rtp_id);
            dropReader();
        }
        source = src;
        attachReaders(self);
    }  

    // 填充状态
    // Fill state
    void fillState(Json::Value &item, const std::string &seat_id) const { 
        fillSeatState(item, seat_id, rtp_id, stream, (bool)source.lock()); 
    }
    
    // 填充发送统计
    // Fill send statistics
    void fillSendStats(Json::Value &item, WebRtcSfuTransport &self) const {
        for (auto &kv : std::vector<std::pair<const char *, std::string>> { { "video", video_mid }, { "audio", audio_mid } }) {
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
    // 切换轨道
    // Switch tracks
    void switchTracks(WebRtcSfuTransport &self, const std::string &rtp_id) {
        // video/audio 是一条通路，换源须同时重置两条 track 的归属与校正基准。调用方须在 transport poller 线程。
        // Video and audio are one path. A source change must reset both tracks' owner and correction base together. The caller must be on the transport poller
        // thread.
        for (auto &mid : { video_mid, audio_mid }) {
            if (auto track = self.findSendTrackByMid(mid)) {
                track->rtp_id = rtp_id;
                track->switch_corrector.onSourceSwitch();
            }
        }
    } 
   
    // 丢弃读取器
    // Drop reader
    void dropReader() { 
        reader.reset(); 
    }

private:
    // 上游 userId。
    // Upstream userId.
    std::string rtp_id;
    // 视频 m-line 的 mid
    // Video m-line mid
    std::string video_mid;
    // 音频 m-line 的 mid
    // Audio m-line mid
    std::string audio_mid;
    // 要看的流的名字。流还没注册时也留着，重找和回显都认它。
    // Name of the stream to watch. Kept even before that stream is registered; lookup and the echo both use it.
    std::string stream;
    // 弱引用。握成强引用的话，解复用重连会撞上旧对象并报 already publishing。
    // Weak reference. A strong reference makes a demux reconnect hit the old object and report already publishing.
    std::weak_ptr<RtspMediaSource> source;
    // 从这路流的环上取包的那一个 reader。视频包和音频包都从这里进来。
    // The one reader that takes packets off this stream's ring. Video and audio both arrive here.
    RtspMediaSource::RingType::RingReader::Ptr reader;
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

#ifdef ENABLE_SCTP
void WebRtcSfuTransport::OnSctpAssociationMessageReceived(
    RTC::SctpAssociation *sctpAssociation, uint16_t streamId, uint32_t ppid, const uint8_t *msg, size_t len) {
    
    try {
        CHECK(_uplink_src && _uplink_src->getRing(), "dropped: no uplink ring yet (publish media first)");

        Json::Value root;
        Json::Reader reader;
    
        const char *msg_str = reinterpret_cast<const char *>(msg);
        CHECK(root.isObject() && reader.parse(msg_str, msg_str + len, root), "dropped: not a json object");
    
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

    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    NoticeCenter::Instance().addListener(this, Broadcast::kBroadcastMediaChanged, [weak_self](BroadcastMediaChangedArgs) {
        auto strong_self = weak_self.lock();
        if (!strong_self) {
            return;
        }
        
        auto tuple = sender.getMediaTuple();
        auto schema = sender.getSchema();

        strong_self->getPoller()->async([weak_self, tuple, schema, bRegist]() {
            if (auto self = weak_self.lock()) {
                self->onRoomSourceChanged(tuple, schema, bRegist);
            }
        }, false);
    });
}

bool WebRtcSfuTransport::close(MediaSource &sender) {
    SockException ex(Err_shutdown, "close media: " + sender.getUrl());
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());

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
    if (!getPoller()->isCurrentThread()) {
        safeShutdown(ex);
        return;
    }
    
    _uplink_src = nullptr;
    NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);

    for (auto &pr : _seats) {
        pr.second->detach(*this);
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

void WebRtcSfuTransport::onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist) {
    // 房间 ID 是 app。enableVhost=0 时各 vhost 并进 DEFAULT_VHOST，比较必须和 MediaSource::find 同一套归一化，否则事件能匹配上、查找却落到别的 vhost。
    // The room id is the app. When enableVhost is 0, every vhost is folded into DEFAULT_VHOST. The comparison must use the same normalization as
    // MediaSource::find, or the event can match while lookup lands on another vhost.
    GET_CONFIG(bool, enableVhost, General::kEnableVhost);
    auto foldVhost = [&](const std::string &vhost) -> std::string { return (!enableVhost || vhost.empty()) ? std::string(DEFAULT_VHOST) : vhost; };
    if (tuple.app != _media_info.app || foldVhost(tuple.vhost) != foldVhost(_media_info.vhost)) {
        return;
    }

    // 只处理 RTSP。同一条流还会按 HLS 等协议再注册一份，名字相同。
    // 那些份注销时如果也拆掉正在读的人，画面会停，但 RTSP 这份还在。
    // Handle RTSP only. The same stream is also registered again under HLS and other protocols, with the same name.
    // Detaching viewers when those copies unregister stops the picture while this RTSP copy is still there.
    if (schema != RTSP_SCHEMA) {
        return;
    }

    // 只更新 stream 名字和这次事件相同的座位。换人在绑定里已经做过；这里要认的是同一个名字换成了另一个对象。
    // Update only seats whose stream name matches this event. Changing who is on the seat is done at bind time; 
    // here the same name has been replaced by another object.
    for (auto &pr : _seats) {
        if (pr.second->watches(tuple.stream)) {
            pr.second->reconcile(*this, pr.first, regist);
        }
    }
}

void WebRtcSfuTransport::bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb) {
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, seats, cb]() {
        auto strong_self = weak_self.lock();
        Json::Value result;

        try {
            CHECK(strong_self, "webrtc sfu transport destroyed");
            result = strong_self->bindSeatsOnTransportThread(seats);
        } catch (std::exception &ex) {
            result["code"] = -400;
            result["msg"] = ex.what();
        }

        cb(result);
    }, false);
}

void WebRtcSfuTransport::getSeatInfoListAsync(const std::function<void(Json::Value)> &cb) {
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, cb]() {
        auto strong_self = weak_self.lock();
        Json::Value result;

        try {
            CHECK(strong_self, "webrtc sfu transport destroyed");
            result = strong_self->getSeatInfoListOnTransportThread();
        } catch (std::exception &ex) {
            result["code"] = -400;
            result["msg"] = ex.what();
        }

        cb(result);
    }, false);
}

Json::Value WebRtcSfuTransport::bindSeatsOnTransportThread(const Json::Value &seats) {
    // 按 SDP 校验而非 MediaTrack：轨道要等 DTLS 后才建好，绑定可能在那之前到达。
    // Check the SDP, not MediaTrack. Tracks are created only after DTLS, and bind may arrive before that.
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

        auto find_media = [this](const std::string &mid) -> const RtcMedia * { return _answer_sdp ? _answer_sdp->getMediaByMid(mid) : nullptr; };
        auto video = find_media(d.video_mid);
        auto audio = find_media(d.audio_mid);
        CHECK(video, "unknown video_mid: " + d.video_mid);
        CHECK(audio, "unknown audio_mid: " + d.audio_mid);
        CHECK(video->type == TrackVideo, "video_mid is not a video m-line: " + d.video_mid);
        CHECK(audio->type == TrackAudio, "audio_mid is not an audio m-line: " + d.audio_mid);

        // 上行 m-line 是 recvonly，放过会回显 bound=true，调用方会把失败当成功。
        // The uplink m-line is recvonly. Letting it through echoes bound=true, and the caller treats the failure as success.
        CHECK(canSendRtp(*video), "video_mid is not a sendable m-line: " + d.video_mid);
        CHECK(canSendRtp(*audio), "audio_mid is not a sendable m-line: " + d.audio_mid);

        desired.emplace_back(std::move(d));
    }

    // 两个座位声明同一 mid 时后者会静默覆盖前者。
    // When two seats declare the same mid, the later seat silently overwrites the earlier one.
    {
        std::set<std::string> used_mids;
        for (auto &d : desired) {
            CHECK(used_mids.insert(d.video_mid).second, "video_mid used by more than one seat: " + d.video_mid);
            CHECK(used_mids.insert(d.audio_mid).second, "audio_mid used by more than one seat: " + d.audio_mid);
        }
    }

    // rtp_id 非空必须有 stream。流还没注册也不让整次调用失败：第一包到来之前，流可能还不在全局表里。
    // A non-empty rtp_id requires a stream. A stream that is not registered yet does not fail the whole call: before the first packet, the stream may not be in
    // the global table.
    for (auto &d : desired) {
        if (d.rtp_id.empty()) {
            // 空 rtp_id 无声明，stream 必须丢掉，否则会出现 bound=false 且 resolved=true。
            // An empty rtp_id means there is no declaration. Drop stream, or the echo shows bound=false and resolved=true.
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
        // The diff compares declarations only. If the source is included, one unregister logs source_switch for every seat.
        bool unchanged = it != _seats.end() && it->second->sameDeclaration(d.rtp_id, d.video_mid, d.audio_mid, d.stream);
        if (unchanged) {
            // 声明没变也走这同一个函数。流可能刚注册，或同一个名字换成了新对象。两处各写一套规则会分叉。
            // An unchanged declaration still goes through this function. The stream may have just registered, or the same name may now point at a new object. A
            // second copy of the rules would drift.
            it->second->reconcile(*this, it->first, true);
            continue;
        }

        if (it != _seats.end()) {
            it->second->detach(*this);
        }

        std::unique_ptr<SeatBinding> binding(new SeatBinding(d.rtp_id, d.video_mid, d.audio_mid, d.stream));
        binding->switchSource(*this, d.seat_id);
        // 先入表再挂读：onRoomSourceChanged 只查表，顺序反了就补挂不到这个刚绑定的座位。
        // Put the seat in the table before attaching the reader. onRoomSourceChanged only searches the table. The reverse order cannot attach this seat that
        // was just bound.
        auto &stored = *(_seats[d.seat_id] = std::move(binding));
        stored.attachReaders(*this);
    }

    for (auto it = _seats.begin(); it != _seats.end();) {
        if (wanted.count(it->first)) {
            ++it;
            continue;
        }
        it->second->detach(*this);
        it = _seats.erase(it);
    }

    for (auto &d : desired) {
        auto it = _seats.find(d.seat_id);
        Json::Value item;
        if (it != _seats.end()) {
            it->second->fillState(item, d.seat_id);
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
        Json::Value item;
        pr.second->fillState(item, pr.first);
        pr.second->fillSendStats(item, *this);
        result.append(std::move(item));
    }
    return result;
}

void WebRtcSfuTransport::onBeforeEncryptRtp(const char *buf, int &len, void *ctx) {
    WebRtcTransportImp::onBeforeEncryptRtp(buf, len, ctx);
    
    auto header = (RtpHeader *)buf;
    if (header->ext) {
        memset(header->getExtData(), 0, header->getExtSize());
    }
}

} // namespace mediakit
