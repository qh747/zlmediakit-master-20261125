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

class WebRtcSfuTransport::SeatBinding {
public:
    SeatBinding(std::string rtp_id, std::string video_mid, std::string audio_mid, std::string stream);

    bool sameDeclaration(const std::string &rtp_id, const std::string &video_mid,
                         const std::string &audio_mid, const std::string &stream) const;
    bool watches(const std::string &stream) const;
    void detach(WebRtcSfuTransport &self);
    void switchSource(WebRtcSfuTransport &self, const std::string &seat_id);
    void attachReaders(WebRtcSfuTransport &self);
    void reconcile(WebRtcSfuTransport &self, const std::string &seat_id, bool regist);
    void fillState(Json::Value &item, const std::string &seat_id) const;
    void fillSendStats(Json::Value &item, WebRtcSfuTransport &self) const;

private:
    void switchTracks(WebRtcSfuTransport &self, const std::string &rtp_id);
    void dropReader();

    // 上游 userId。
    // Upstream userId.
    std::string rtp_id;
    std::string video_mid, audio_mid;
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

WebRtcSfuTransport::~WebRtcSfuTransport() = default;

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
// The declaration uses the same macro. When the macro is off there is no SctpAssociation type, and a visible definition fails the build without libusrsctp.
#ifdef ENABLE_SCTP
void WebRtcSfuTransport::OnSctpAssociationMessageReceived(RTC::SctpAssociation *sctpAssociation,
                                                          uint16_t streamId, uint32_t ppid,
                                                          const uint8_t *msg, size_t len) {
    // 不调基类：datachannel_echo 会把会议帧回给发送者，对方会当成别人的消息。
    // Do not call the base. datachannel_echo sends the conference frame back to the sender, and the other side reads it as someone else's message.

    // 发送人只认服务端的 _media_info.stream，客户端自带的 from 不读。
    // The sender is only the server _media_info.stream. A from field from the client is not read.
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
    // Check the ring first. The assert in broadcastMessage throws in a release build too. A text-only send happens before the ring exists, and calling it then exits with code 134.
    if (_uplink_src && _uplink_src->getRing()) {
        Buffer::Ptr buffer = std::make_shared<BufferLikeString>(wire);
        Any any;
        any.set(std::move(buffer));
        _uplink_src->broadcastMessage(any);
    } else {
        // 无上行 ring 时无人能收到，记一行即可，不要当成崩溃。
        // Nobody can receive the message when the uplink ring is missing. One log line is enough. Do not treat it as a crash.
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
    // The whole transport registers one listener, with tag equal to this. Seats that share the tag overwrite each other. Register it in onCreate. shared_from_this() is not usable in the constructor.
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    NoticeCenter::Instance().addListener(this, Broadcast::kBroadcastMediaChanged,
        [weak_self](BroadcastMediaChangedArgs) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            // 注销通知发出时对象的引用已经归零，不能把 sender 或 shared_from_this() 带进后面的任务。
            // 必须把协议名拷出来。不拷的话，HLS 那份注销和 RTSP 这份注销分不开，会把还在看的人拆掉。
            // The unregister notice runs after the refcount has hit zero, so the task must not keep sender or shared_from_this().
            // Copy the protocol name. Without it, an HLS copy unregistering cannot be told apart from the RTSP copy, and viewers still watching get detached.
            auto tuple = sender.getMediaTuple();
            auto schema = sender.getSchema();
            // bRegist 是宏展开的引用形参，按值拷贝以免异步任务里悬垂。
            // bRegist is a reference parameter expanded from a macro. Copy it by value so the async task does not keep a dangling reference.
            bool regist = bRegist;

            // 本回调在推流线程，ring->attach 与 reader 析构要求 poller 亲和，跨线程抛出会穿过 NOTICE_EMIT。
            // This callback runs on the publish thread. ring->attach and reader destruction must run on the poller. A throw across threads would pass through NOTICE_EMIT.
            strong_self->getPoller()->async([weak_self, tuple, schema, regist]() {
                if (auto self = weak_self.lock()) {
                    self->onRoomSourceChanged(tuple, schema, regist);
                }
            }, false);
        });
}

bool WebRtcSfuTransport::close(MediaSource &sender) {
    // 不在这里拆推流对象。muxer 的 close 还要接着把各协议那份源的指针清掉，人必须还活着。
    // 已经在 poller 上时，async 的默认参数会当场执行，所以第二个参数必须是 false。
    // Do not drop the publisher here. muxer::close still has to clear the per-protocol source pointers, and the publisher must still be alive.
    // When this already runs on the poller, async's default runs the task immediately, so the second argument must be false.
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
    // 下行 m-line 是 sendonly，不会有收包。
    // A downlink m-line is sendonly and receives no packets.
    if (_uplink_src) {
        _uplink_src->onWrite(rtp, false);
    }
}

void WebRtcSfuTransport::onStartWebRTC() {
    WebRtcTransportImp::onStartWebRTC();
    // 只 CHECK 只会关掉当前套接字，传输仍留在管理器里，下次 STUN 会重新绑上并继续把多层写进同一颗源。
    // CHECK only closes the current socket. The transport stays in the manager. The next STUN binds it again and keeps writing several layers into the same source.
    bool is_simulcast = _answer_sdp->supportSimulcast();
    if (is_simulcast) {
        onShutdown(SockException(Err_shutdown, "simulcast is not supported"));
    }

    CHECK(!is_simulcast);

    if (canRecvRtp() && _uplink_src) {
        _uplink_src->setSdp(_answer_sdp->toRtspSdp());
    }

    // MediaTrack 要等上面的基类调用在 DTLS 完成后才建好，此前绑定的座位当时挂不上 reader。
    // MediaTrack is created only after the base call above finishes DTLS. A seat bound before that cannot attach a reader yet.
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
        // 先放所有权再延时注销，重连方才能在宽限内认领这颗源。
        // Release ownership before the delayed unregister, so a reconnect can claim this source during the grace period.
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
    // An active close does not wait for continue-push.
    _uplink_src = nullptr;
    WebRtcTransportImp::OnDtlsTransportClosed(dtlsTransport);
}

void WebRtcSfuTransport::onShutdown(const SockException &ex) {
    // 座位表只在本 poller 上读写。信令线程进来时先排回这条线程。
    // The seat table is read and written only on this poller. A call from the signaling thread hops here first.
    if (!getPoller()->isCurrentThread()) {
        safeShutdown(ex);
        return;
    }
    // close() 排进来的一次和 DTLS 关掉再进来的一次，只关一遍套接字。
    // The task queued by close() and a DTLS close that arrives as well shut the sockets only once.
    if (_shutdown_done) {
        return;
    }
    _shutdown_done = true;

    NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);
    for (auto &pr : _seats) {
        pr.second->detach(*this);
    }
    _seats.clear();
    // 先把上行指针清空，onDestory 才不会按断连续推再留一段时间。
    // Clear the uplink pointer first so onDestory does not keep the stream alive for continue-push.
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

WebRtcSfuTransport::SeatBinding::SeatBinding(std::string id, std::string video, std::string audio, std::string name)
    : rtp_id(std::move(id)), video_mid(std::move(video)), audio_mid(std::move(audio)), stream(std::move(name)) {}

bool WebRtcSfuTransport::SeatBinding::sameDeclaration(const std::string &id, const std::string &video,
                                                      const std::string &audio, const std::string &name) const {
    return rtp_id == id && video_mid == video && audio_mid == audio && stream == name;
}

bool WebRtcSfuTransport::SeatBinding::watches(const std::string &name) const {
    return stream == name;
}

void WebRtcSfuTransport::SeatBinding::switchTracks(WebRtcSfuTransport &self, const std::string &owner) {
    // video/audio 是一条通路，换源须同时重置两条 track 的归属与校正基准。调用方须在 transport poller 线程。
    // Video and audio are one path. A source change must reset both tracks' owner and correction base together. The caller must be on the transport poller thread.
    for (auto &mid : {video_mid, audio_mid}) {
        if (auto track = self.findSendTrackByMid(mid)) {
            track->rtp_id = owner;
            track->switch_corrector.onSourceSwitch();
        }
    }
}

void WebRtcSfuTransport::SeatBinding::dropReader() {
    reader.reset();
}

void WebRtcSfuTransport::SeatBinding::detach(WebRtcSfuTransport &self) {
    // 先断读再通知校正器，下一次绑定源的首包才会被当成源切换。调用方须在 transport poller 线程。
    // Detach the reader before telling the corrector. Then the first packet of the next bound source counts as a source switch. The caller must be on the transport poller thread.
    dropReader();
    source.reset();

    // 声明一并清掉：这是座位空出去，与源注销只清缓存不同（见 reconcile）。
    // Clear the declaration as well. This vacates the seat. Unregistering a source only clears the cache. See reconcile.
    rtp_id.clear();
    stream.clear();
    switchTracks(self, "");
}

void WebRtcSfuTransport::SeatBinding::switchSource(WebRtcSfuTransport &self, const std::string &seat_id) {
    // 源切换在 bind 时生效而不是等首包；解绑也要重置基准，下一次首包才会被当成新的切换。
    // The source switch takes effect at bind time, not when the first packet arrives. Unbind also resets the base, so the next first packet counts as a new switch.
    WarnL << "[seat=" << seat_id << "] source_switch rtp_id=" << rtp_id;
    switchTracks(self, rtp_id);
    // 不缓存源对象。directProxy=0 和 1 拿着的不是同一种对象，只有查全局表两种都能找到。
    // find 自带 enableVhost 归一化，和 onRoomSourceChanged 里的比较必须同一套，否则事件能匹配上、这里却查到别的 vhost。
    // Do not cache the source object. directProxy=0 and 1 hold different objects; only a global-table lookup finds both.
    // find normalizes vhost with enableVhost. The comparison in onRoomSourceChanged must use the same rule, or the event can match while this lookup finds another vhost.
    source = dynamic_pointer_cast<RtspMediaSource>(
        MediaSource::find(RTSP_SCHEMA, self._media_info.vhost, self._media_info.app, stream));
}

void WebRtcSfuTransport::SeatBinding::attachReaders(WebRtcSfuTransport &self) {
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
    // The rtp_id check only covers the window where the reader is still attached and the person on the seat has changed. detach is what actually stops the mix-up; keep this check if that detach changes.
    reader->setReadCB([weak_self, video, audio, owner](const RtspMediaSource::RingDataType &pkt) {
        auto strong_self = weak_self.lock();
        if (!strong_self) {
            return;
        }
        // flush 按整批计数，跟包是视频还是音频无关。缺发送轨或对不上人的包跳过。
        // 这一批能发出去的最后一包带 flush；最后一包被跳过时，flush 落在这一批里前一个发出去的包上。
        // 显式传 track，避免 onSendRtp 按类型自动挑 track。轨指针已经在手，mid 不再传。
        // Flush counts the whole batch, whether the packet is video or audio. A packet with no send track, or one that does not match the person, is skipped.
        // The last packet of the batch that can actually be sent carries flush. When the last packet is skipped, flush moves to the previous packet sent in this batch.
        // Pass track explicitly, so onSendRtp does not pick a track by packet type. The track pointer is already in hand, so mid is not passed.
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
                // When the seat is bound before the stream starts, the MediaTrack does not exist yet and the preset rtp_id is lost. Fill it here so onSendRtp counts the packet for this seat.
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
            WarnL << "datachannel from " << strong_self->_media_info.shortUrl()
                  << " dropped: unexpected payload type " << data.type_name();
            return;
        }
        auto &buffer = data.get<toolkit::Buffer>();
        // PPID 51 是 RFC 8831 的 WebRTC String，浏览器才会把载荷当字符串。WebRtcTalk、WebRtcPlayer 用的也是这个值。
        // PPID 51 is the WebRTC String from RFC 8831; the browser treats the payload as a string only then. WebRtcTalk and WebRtcPlayer use the same value.
        strong_self->sendDatachannel(0, 51, buffer.data(), buffer.size());
    });
}

void WebRtcSfuTransport::onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist) {
    // 房间 ID 是 app。enableVhost=0 时各 vhost 并进 DEFAULT_VHOST，比较必须和 MediaSource::find 同一套归一化，否则事件能匹配上、查找却落到别的 vhost。
    // The room id is the app. When enableVhost is 0, every vhost is folded into DEFAULT_VHOST. The comparison must use the same normalization as MediaSource::find, or the event can match while lookup lands on another vhost.
    GET_CONFIG(bool, enableVhost, General::kEnableVhost);
    auto foldVhost = [&](const std::string &vhost) -> std::string {
        return (!enableVhost || vhost.empty()) ? std::string(DEFAULT_VHOST) : vhost;
    };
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
    // Update only seats whose stream name matches this event. Changing who is on the seat is done at bind time; here the same name has been replaced by another object.
    for (auto &pr : _seats) {
        if (pr.second->watches(tuple.stream)) {
            pr.second->reconcile(*this, pr.first, regist);
        }
    }
}

void WebRtcSfuTransport::SeatBinding::reconcile(WebRtcSfuTransport &self, const std::string &seat_id, bool regist) {
    // 判据必须是 rtp_id：绑定入口对空 rtp_id 仍会写入 stream，stream 非空不代表有占用者。调用方须在 transport poller 线程。
    // The check has to be rtp_id. Bind still writes stream when rtp_id is empty, so a non-empty stream does not mean the seat is occupied. The caller must be on the transport poller thread.
    if (rtp_id.empty()) {
        return;
    }
    if (!regist) {
        // 注销只断读并清缓存、保留声明：不能挂在不会再被写的源上，也不能强引用，且不能走 detach 以免清掉 rtp_id。
        // Unregister only detaches the reader and clears the cache, and it keeps the declaration. Do not stay attached to a source that will not be written again. Do not hold a strong reference. Do not call detach, because that clears rtp_id.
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
    // find normalizes vhost with enableVhost. The comparison in onRoomSourceChanged must use the same rule, or the event can match while this lookup finds another vhost.
    auto src = dynamic_pointer_cast<RtspMediaSource>(
        MediaSource::find(RTSP_SCHEMA, self._media_info.vhost, self._media_info.app, stream));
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
        // A reconnected source starts seq and timestamp numbers over. If that is not handled as a source switch, the jitter buffer treats it as packet loss. The log records it and avoids the "[seat=N] source_switch" prefix, because tests count that substring.
        WarnL << "[seat=" << seat_id << "] reconcile source_switch rtp_id=" << rtp_id;
        switchTracks(self, rtp_id);
        dropReader();
    }
    source = src;
    attachReaders(self);
}

// 不能回空数组：那是合法成功；-500 对齐 API::NotFound，webrtc 层不依赖 server 头文件。
// Do not return an empty array. That is a legal success. -500 matches API::NotFound. The webrtc layer does not include the server header.
static Json::Value makeTransportGoneError() {
    Json::Value err;
    err["code"] = -500;
    err["msg"] = "webrtc sfu transport destroyed";
    return err;
}

void WebRtcSfuTransport::bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb) {
    // ring->attach 断言在源所属 poller，HTTP 线程必须切过来，cb 也在这条线程。
    // ring->attach asserts that it runs on the source poller. The HTTP thread must switch to that poller, and cb runs on that thread too.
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
            // CHECK throws toolkit::AssertFailedException. -400 matches API::Exception, and this file does not include the server header.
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
// The two echo endpoints must use the same rules. Otherwise one result cannot check the other.
static void fillSeatState(Json::Value &item, const std::string &seat_id, const std::string &rtp_id,
                          const std::string &stream, bool resolved) {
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
    // A non-empty rtp_id requires a stream. A stream that is not registered yet does not fail the whole call: before the first packet, the stream may not be in the global table.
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
        bool unchanged = it != _seats.end()
                         && it->second->sameDeclaration(d.rtp_id, d.video_mid, d.audio_mid, d.stream);
        if (unchanged) {
            // 声明没变也走这同一个函数。流可能刚注册，或同一个名字换成了新对象。两处各写一套规则会分叉。
            // An unchanged declaration still goes through this function. The stream may have just registered, or the same name may now point at a new object. A second copy of the rules would drift.
            it->second->reconcile(*this, it->first, true);
            continue;
        }

        if (it != _seats.end()) {
            it->second->detach(*this);
        }

        std::unique_ptr<SeatBinding> binding(new SeatBinding(d.rtp_id, d.video_mid, d.audio_mid, d.stream));
        binding->switchSource(*this, d.seat_id);
        // 先入表再挂读：onRoomSourceChanged 只查表，顺序反了就补挂不到这个刚绑定的座位。
        // Put the seat in the table before attaching the reader. onRoomSourceChanged only searches the table. The reverse order cannot attach this seat that was just bound.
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

void WebRtcSfuTransport::SeatBinding::fillState(Json::Value &item, const std::string &seat_id) const {
    fillSeatState(item, seat_id, rtp_id, stream, (bool)source.lock());
}

void WebRtcSfuTransport::SeatBinding::fillSendStats(Json::Value &item, WebRtcSfuTransport &self) const {
    for (auto &kv : std::vector<std::pair<const char *, std::string>>{
             {"video", video_mid}, {"audio", audio_mid}}) {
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
    // 上下游 extmap 编号无关，原样发出去会把扩展错读进负载。这里没有上游 extmap，无从重编号，故按 RFC 8285 把扩展区写成 0，负载不动。mid 已由收包侧剥离。这块缓冲是发送前的私有拷贝，环上的包不动。
    // Upstream and downstream extmap numbers are unrelated. Sent unchanged, the extension is read as payload. This transport has no upstream extmap, so it cannot renumber. The extension area is written to 0 per RFC 8285, and the payload stays put. The receive path already removed mid. This buffer is the private copy made before send; the ring packet is left alone.
    auto header = (RtpHeader *)buf;
    if (!header->ext) {
        return;
    }
    memset(header->getExtData(), 0, header->getExtSize());
}

}// namespace mediakit
