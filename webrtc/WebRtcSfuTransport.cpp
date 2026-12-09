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

// 按房间 tuple 解析座位要读的源。
// 关键在于不缓存源对象身份：同一 (vhost, app, stream) 在 [rtsp] directProxy=0（解复用）
// 时由 muxer 内另一颗 RtspMediaSource 承载媒体，在 directProxy=1 时由 push 的
// RtspMediaSourceImp 自身承载；只有查全局表能同时覆盖两种模式（ADR 0003）。
// Resolve the source a seat reads, by the room tuple.
// The point is not to cache source identity: the same (vhost, app, stream) is carried by
// another RtspMediaSource inside the muxer when [rtsp] directProxy=0 (demultiplexing),
// and by the pushed RtspMediaSourceImp itself when directProxy=1. Only the global table
// covers both modes (ADR 0003).
static RtspMediaSource::Ptr resolveSeatSource(const MediaTuple &self, const std::string &target_stream) {
    if (self.app.empty() || target_stream.empty()) {
        return nullptr;
    }
    // MediaSource::find 内部会按 enableVhost 自行回落 DEFAULT_VHOST，与 vhostMatches 用的是同一套
    // 归一化，两处口径必须一致，否则会出现"事件匹配上、解析却查到别的 vhost"。
    // MediaSource::find falls back to DEFAULT_VHOST by enableVhost itself, the same
    // normalization vhostMatches applies. The two must agree, or an event can match a seat
    // while resolution queries a different vhost.
    return dynamic_pointer_cast<RtspMediaSource>(
        MediaSource::find(RTSP_SCHEMA, self.vhost, self.app, target_stream));
}

// 两个 vhost 是否指同一颗源表分区。enableVhost=0（默认）时所有 vhost 都并进
// DEFAULT_VHOST，因此事件里的原值与本 transport 记下的值不能直接比较。
// 归一化必须与 MediaSource 构造时那一处完全一致（src/Common/MediaSource.cpp:80-82）。
// Whether two vhosts denote the same source-table partition. With enableVhost=0 (the
// default) every vhost collapses into DEFAULT_VHOST, so the raw value an event carries
// cannot be compared directly against the one this transport recorded. The normalization
// must match the one used when MediaSource is constructed (src/Common/MediaSource.cpp:80-82).
static bool vhostMatches(const std::string &lhs, const std::string &rhs) {
    auto normalize = [](const std::string &vhost) -> std::string {
        GET_CONFIG(bool, enableVhost, General::kEnableVhost);
        return (!enableVhost || vhost.empty()) ? std::string(DEFAULT_VHOST) : vhost;
    };
    return normalize(lhs) == normalize(rhs);
}

// 剥离上游会话协商的 RTP header extensions（transport-cc / audio-level /
// abs-send-time 等）：SFU 上下游是两个独立会话，extmap 编号互不相干，直接转发会让
// 下游按本会话编号解析时错位读进负载。与 play 路径的 ext id 重映射不同，
// directProxy=0 解复用模式下重映射的映射关系在上游侧无从取得，因此选择剥离——它是
// 模式无关的。mid 扩展无需处理：收包侧（WebRtcTransport.cpp onRtp）发现原始 mid 与
// 目标 mid 不一致时已就地剥离，此处不要重蹈"重映射 mid"的无效功。
// 无扩展位的包直接原样返回，零开销快路径；有扩展位时才克隆后清零，环形缓存扇出的
// 是共享包，克隆后修改不会污染其他座位与其他 transport。按 RFC 8285 把扩展数据区
// 整体清零：清零后每个元素 id=0 即 padding，接收端解析时全部跳过。保留
// reserved/ext_len 字段与包布局，不搬移负载，避免移动 payload 引入边界 bug。
// Strip the RTP header extensions negotiated by the upstream session
// (transport-cc / audio-level / abs-send-time etc.): the SFU's upstream and downstream
// are two independent sessions whose extmap ids are unrelated, so forwarding as-is
// would make the receiver parse shifted ids into the payload. Unlike the play path's
// ext id remapping, under directProxy=0 (demux mode) the upstream side offers nothing
// to remap from, so stripping is the mode-independent choice. The mid extension needs
// no handling here: the receive side (WebRtcTransport.cpp onRtp) already strips it in
// place when the original mid differs from the target.
// Packets without the ext bit are returned as-is: zero-overhead fast path. Packets
// carrying extensions are cloned first — the ring fans out shared packets, so the
// clone keeps other seats and other transports unaffected — then the whole extension
// data area is zeroed per RFC 8285: with every element id cleared to 0 the block reads
// as padding and receivers skip it entirely. Keep the reserved/ext_len fields and the
// packet layout; never move the payload, to avoid boundary bugs.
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

// 声明侧已被同一宏 guard（WebRtcSfuTransport.h）。宏关闭时 RTC::SctpAssociation
// 类型整个不存在，定义也必须一并隐藏，否则没有 libusrsctp 的环境整个 webrtc
// 目标编不过；此时 datachannel 不存在，中继自然不参与编译。
// The declaration side is guarded by the same macro (WebRtcSfuTransport.h).
// With the macro off the RTC::SctpAssociation type does not exist at all, so
// the definition must be hidden as well, or environments without libusrsctp
// cannot build the webrtc target; with no datachannel there is nothing for the
// relay to do, so it simply does not participate in the build.
#ifdef ENABLE_SCTP
void WebRtcSfuTransport::OnSctpAssociationMessageReceived(RTC::SctpAssociation *sctpAssociation,
                                                          uint16_t streamId, uint32_t ppid,
                                                          const uint8_t *msg, size_t len) {
    // 基类实现不调用：它做的是 datachannel_echo 回显，而会议里一帧回显给发送者
    // 既无意义，也会让发送方把自己发的消息当成别人的消息收一遍。
    // The base implementation is deliberately not called: it performs the
    // datachannel_echo behaviour, and echoing a conference frame back to its sender
    // is both meaningless and would make the sender see its own message as somebody
    // else's.

    // 信封：前端发的原样 JSON 文本，只认 kind 与它对应的字段。发送人一律用服务端
    // 已知的 _media_info.stream（即 user_id）覆盖，客户端自带的 from 完全不读。
    // Envelope: the raw JSON text the front end sends; only kind and its matching
    // fields are read. The sender is always overwritten with the server-known
    // _media_info.stream (the user_id); any client-provided from is ignored.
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
    // 投递给房间里其他成员：广播自己的上行源，其他成员的座位 reader 就会收到
    // （RingBuffer::sendMessage 遍历每个 poller 上的每个 reader）。不需要房间
    // 成员表——谁在看我的流，谁就是房间里的其他人。
    //
    // 必须先判 ring 存在。RtspMediaSource::broadcastMessage 里是 assert(_ring)，
    // 而 ZLM 的 assert 是会抛 AssertFailedException 的宏，release 下也生效，
    // 未捕获就 terminate。ring 只在首个 RTP 包到达时才创建（RtspMediaSourceImp
    // 的 onWrite），所以「不发任何媒体、只发文字」的客户端会走到这里且 ring 为空。
    // 实测过：ring 为空时直接调用会让进程以 exit 134 终止。
    //
    // Deliver to the other Room members: broadcast on our own uplink source and their
    // seat readers receive it (RingBuffer::sendMessage walks every reader on every
    // poller). No Room member table is needed — whoever watches my stream is the rest
    // of the Room.
    //
    // The ring must be checked first. RtspMediaSource::broadcastMessage is
    // assert(_ring), and ZLM's assert is a macro that throws AssertFailedException
    // even in release builds, so an uncaught one terminates the process. The ring is
    // only created when the first RTP packet arrives (RtspMediaSourceImp::onWrite), so
    // a client that publishes no media but sends text reaches this point with no ring.
    // Verified: calling with a null ring exits the process with code 134.
    if (_uplink_src && _uplink_src->getRing()) {
        Buffer::Ptr buffer = std::make_shared<BufferLikeString>(wire);
        Any any;
        any.set(std::move(buffer));
        _uplink_src->broadcastMessage(any);
    } else {
        // 没有上行流就没有房间里的其他人能收到这条消息。这是设计约束而非崩溃点：
        // 会议成员本来就该发布媒体。记一行日志，让「文字发不出去」可排查。
        // No uplink means nobody in the Room can receive this message. It is a design
        // constraint, not a crash site: a conference member is expected to publish
        // media. Log one line so "my text does not arrive" is diagnosable.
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

    // 整条 transport 只挂一个源注册监听（tag==this）。多个座位共用同一 tag 会互相覆盖，
    // 导致后绑定座位的 reader 永远挂不上。必须在 onCreate 里注册：构造函数中
    // shared_from_this() 尚不可用（对象还没被 shared_ptr 接管）。
    // Register exactly one source-registration listener per transport (tag == this).
    // Multiple seats sharing one tag would overwrite each other and leave the reader of
    // the later-bound seat attached forever. It must be registered here in onCreate
    // because shared_from_this() is not usable yet inside the constructor (the object is
    // not owned by a shared_ptr at that point).
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    NoticeCenter::Instance().addListener(this, Broadcast::kBroadcastMediaChanged,
        [weak_self](BroadcastMediaChangedArgs) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            // 只按值拷出 tuple、schema 与事件类型，绝不把 sender 的引用或
            // shared_from_this() 带进异步任务：注销事件是在 ~MediaSource 里发出的，
            // 那一刻对象引用计数已归零，shared_from_this() 会抛 bad_weak_ptr。schema 与
            // tuple 一样在两种时机都可靠：构造时赋值，注销事件从析构函数体的 unregist()
            // 发出，成员此时仍存活。不拷 schema 的话，兄弟源（hls/rtmp/ts/fmp4…）按
            // tuple 同名发出的注销事件无法与 RTSP 源之死区分开。
            // Capture only the tuple, the schema and the event kind by value; never
            // carry the sender reference or shared_from_this() into the async task.
            // The deregistration event is emitted from ~MediaSource, when the
            // object's refcount is already zero and shared_from_this() throws
            // bad_weak_ptr. Like the tuple, the schema holds at both moments:
            // it is assigned in the constructor, and the deregistration event is
            // emitted from unregist() inside the destructor body, where the member
            // is still alive. Without copying the schema, a sibling source's
            // (hls/rtmp/ts/fmp4...) same-tuple deregistration event cannot be told
            // apart from the RTSP source dying.
            auto tuple = sender.getMediaTuple();
            auto schema = sender.getSchema();
            // bRegist 是宏展开出来的引用式形参，按值拷一份再进异步任务，避免引用悬垂
            // bRegist is a reference-like macro parameter; copy it by value before entering
            // the async task so the reference cannot dangle
            bool regist = bRegist;
            // 本回调在推流端线程触发（MediaSource::regist()/unregist() 里 NOTICE_EMIT），
            // 而挂/断 reader 会走 ring->attach 与 reader 析构，二者都要求线程亲和，
            // 跨线程会抛异常并穿过 NOTICE_EMIT 落进推流/销毁链路。因此派发回 transport 线程。
            // This callback fires on the publisher's thread (NOTICE_EMIT inside
            // MediaSource::regist()/unregist()), while attaching and detaching readers goes
            // through ring->attach and reader destruction, both of which require thread
            // affinity: a cross-thread call throws and would propagate through NOTICE_EMIT
            // into the publishing or teardown path. So the work is dispatched back onto the
            // transport thread.
            strong_self->getPoller()->async([weak_self, tuple, schema, regist]() {
                if (auto self = weak_self.lock()) {
                    self->onRoomSourceChanged(tuple, schema, regist);
                }
            }, false);
        });
}

bool WebRtcSfuTransport::close(MediaSource &sender) {
    // 不在这里写 _uplink_src。MediaSource::close 从调用方线程进来，而 onRecvRtp
    // 与 DataChannel 在 poller 上读这颗非原子 shared_ptr。onShutdown 不在本线程时
    // 经 safeShutdown 转回 poller，并在那里置空，主动关闭因此也不会走延时注销。
    // Do not write _uplink_src here. MediaSource::close enters on the caller's
    // thread, while onRecvRtp and the DataChannel path read this non-atomic
    // shared_ptr on the poller. onShutdown hops back via safeShutdown when it is
    // not already on that thread and nulls the pointer there, so a deliberate
    // close still skips delayed deregistration.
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
    // 全部上行 m-line 的包写入自己的源；下行 m-line 是 sendonly，不会有收包
    // Packets from every uplink m-line go to this transport's own source; downlink
    // m-lines are sendonly and therefore receive nothing
    if (_uplink_src) {
        _uplink_src->onWrite(rtp, false);
    }
}

void WebRtcSfuTransport::onStartWebRTC() {
    WebRtcTransportImp::onStartWebRTC();
    // 不支持simulcast。只 CHECK 的话异常只关掉当前套接字，传输仍留在管理器里，
    // 下一次 STUN 会重新绑上，onRecvRtp 继续把多层包写进同一颗源。
    // 先 onShutdown：清上行源、置 _ex、从管理器摘掉，随后的包进不来。
    // Simulcast is not supported. A bare CHECK only shuts down the current socket.
    // The transport stays in the manager, the next STUN binding reattaches it, and
    // onRecvRtp keeps writing every layer into one source. onShutdown first: drop
    // the uplink, set _ex, and leave the manager, so later packets cannot enter.
    bool is_simulcast = _answer_sdp->supportSimulcast();
    if (is_simulcast) {
        onShutdown(SockException(Err_shutdown, "simulcast is not supported"));
    }

    CHECK(!is_simulcast);
    
    if (canRecvRtp() && _uplink_src) {
        _uplink_src->setSdp(_answer_sdp->toRtspSdp());
    }
    // MediaTrack 在上面的基类调用里才建好（需要 DTLS 完成）。座位若在协商后、
    // DTLS 完成前就绑定，那时挂不上 reader，这里统一补挂。
    // MediaTrack objects are only created by the base-class call above, which needs
    // DTLS to complete. A seat bound after negotiation but before DTLS completes could
    // not attach its readers back then, so they are all attached here.
    for (auto &pr : _seats) {
        attachReadersLocked(pr.second);
    }
}

void WebRtcSfuTransport::onDestory() {
    auto duration = getDuration();
    auto bytes_usage = getBytesUsage();
    // 流量统计事件广播
    // Broadcast the flow statistics event
    GET_CONFIG(uint32_t, iFlowThreshold, General::kFlowThreshold);

    if (getSession()) {
        WarnL << "RTC会议传输(" << _media_info.shortUrl() << ")结束,耗时(s):" << duration;
        if (bytes_usage >= iFlowThreshold * 1024) {
            NOTICE_EMIT(BroadcastFlowReportArgs, Broadcast::kBroadcastFlowReport, _media_info, bytes_usage, duration, false, *getSession());
        }
    }

    if (_uplink_src && _continue_push_ms) {
        // 取消所有权
        // Release ownership
        _uplink_src_ownership = nullptr;
        // 延时注销流，允许重连续推
        // Deregister the stream after a delay, allowing a publisher reconnection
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
    // The publisher was closed deliberately, so do not wait for reconnection
    _uplink_src = nullptr;
    WebRtcTransportImp::OnDtlsTransportClosed(dtlsTransport);
}

void WebRtcSfuTransport::onShutdown(const SockException &ex) {
    // 座位表只在 transport 自己的 poller 线程上读写。基类在 SDP 解析失败时会从信令线程
    // 直接调用本函数，C API mk_media_source_close 也会从调用方线程经 close() 进来，
    // 所以不在本线程时先切回 poller。
    // The seat table is only read and written on this transport's own poller thread. The
    // base class calls this directly from the signaling thread on SDP parse failure, and
    // the C API mk_media_source_close reaches close() on the caller's thread, so hop back
    // onto the poller when we are not already there.
    if (!getPoller()->isCurrentThread()) {
        safeShutdown(ex);
        return;
    }
    // 连接关闭时解绑全部下行座位：断开 reader 并通知校正器，再清表
    // On connection close, unbind every downlink seat: detach the readers, notify
    // the corrector, then clear the table
    NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);
    for (auto &pr : _seats) {
        detachSeatLocked(pr.second);
    }
    _seats.clear();
    // close() 不在调用方线程置空。这里已经在 poller 上，置空后 onDestory 不会延时注销。
    // close() does not null on the caller thread. This runs on the poller; nulling here
    // keeps onDestory from delaying deregistration.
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
    // 一个座位的 video/audio 是一条原子通路：换源须同时重置两条 track 的归属与校正基准
    // A seat's video/audio m-lines form one atomic path: switching the source must reset
    // both tracks' ownership and correction baseline together
    for (auto &mid : {binding.video_mid, binding.audio_mid}) {
        if (auto track = findSendTrackByMid(mid)) {
            track->rtp_id = rtp_id;
            track->switch_corrector.onSourceSwitch();
        }
    }
}

// 拆掉一个座位的两条 reader，并清掉消息中继标记。标记留着的话，reader 已经没了，
// 下次挂上时会以为中继还在、谁也不装，这条座位上的聊天就停了。
// Drop both readers of a seat and clear the message-relay flag. Leaving the flag
// set after the readers are gone makes the next attach believe the relay is still
// live and install it on nobody, so chat on this seat stops.
static void dropSeatReaders(WebRtcSfuTransport::SeatBinding &binding) {
    binding.video_reader.reset();
    binding.audio_reader.reset();
    binding.message_relay = false;
}

void WebRtcSfuTransport::detachSeatLocked(SeatBinding &binding) {
    // 先断读，再通知校正器：下一次绑定源的首包才会被当作“源切换”
    // Detach the readers first, then notify the corrector, so that the first packet of
    // the next bound source is treated as a source switch
    dropSeatReaders(binding);
    binding.source.reset();
    // 声明一并清掉：这是"座位空出去"，与源注销时只清缓存不同（见 reconcileSeatLocked）
    // The declaration goes too: this is "the seat emptied out", unlike a source
    // deregistration, which only drops the cache (see reconcileSeatLocked)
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
        // 源尚无 ring：推流方还没发出首个 RTP 包（RtspMediaSource 的 ring 在首包时才创建，
        // setSdp 也只在 ring 存在时才 regist）。等它注册后再补挂，见 onRoomSourceChanged。
        // The source has no ring yet: the publisher has not sent its first RTP packet
        // (RtspMediaSource creates the ring on that first packet, and setSdp only calls
        // regist() when the ring already exists). Attach once it registers; see
        // onRoomSourceChanged.
        return;
    }

    auto attach_track = [&](TrackType type, const std::string &mid,
                            RtspMediaSource::RingType::RingReader::Ptr &reader, const std::string &rtp_id) {
        if (reader || !findSendTrackByMid(mid)) {
            return;
        }
        reader = ring->attach(getPoller(), true);
        weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
        // 回调里重新按 mid 取 track。这里是双重保险：
        // 防串流的真正机制是换人/解绑时 detachSeatLocked 里断开了 reader，
        // 下面这个 rtp_id 比对只是兜住"reader 尚未释放但归属已变"的窗口期，
        // 不能把它当成唯一防线（改了断读逻辑就必须同时保留或加强这里）。
        // Re-resolve the track by mid inside the callback as a second line of defense.
        // The real cross-talk prevention is detachSeatLocked tearing the reader down on
        // occupant change or unbind; the rtp_id comparison below only covers the window
        // where the reader has not been released yet but its ownership already changed.
        // It must not be treated as the only guard: if the detach logic changes, this
        // check must be kept or strengthened accordingly.
        reader->setReadCB([weak_self, mid, type, rtp_id](const RtspMediaSource::RingDataType &pkt) {
            auto strong_self = weak_self.lock();
            if (!strong_self) {
                return;
            }
            auto track = strong_self->findSendTrackByMid(mid);
            if (!track) {
                // 座位对应的 track 已不存在（解绑或 m-line 变更）
                // The seat's track no longer exists (unbound or its m-line changed)
                return;
            }
            if (!track->rtp_id.empty() && track->rtp_id != rtp_id) {
                // 座位已换人：track 已归属别的 rtp_id，丢弃这批包
                // The seat changed occupant: the track already belongs to another rtp_id, so drop this batch
                return;
            }
            if (track->rtp_id.empty()) {
                // track 还没被任何源占用。先绑定后开流的路径上，bindSeats 时刻 MediaTrack
                // 尚未建好，预置 rtp_id 落空，这里补上，onSendRtp 才能把它记成该座位的流。
                // The track is not claimed by any source yet. On the bind-before-publish path,
                // MediaTrack did not exist at bindSeats time so the preset rtp_id was lost;
                // claim it here so onSendRtp records this stream for the seat.
                track->rtp_id = rtp_id;
            }
            // flush 标记的计数必须在按轨道类型过滤**之前**：批内末包落在哪个 reader，
            // 哪个 reader 就恰好随批发出一次 flush。若在过滤之后才计数，混排批次
            // （含另一轨的包）里本 reader 的计数永远追不上 pkt->size()，flush 恒为
            // false，已入队的数据只能等下一次 flushAll 或周期 SR。语义与 Talk/Player
            // 的"批次末包 flush"对齐（WebRtcTalk.cpp / WebRtcPlayer.cpp 的
            // ++i == pkt->size() 计数与批次长度同源，无类型过滤）。
            // The flush flag must be counted BEFORE the per-track-type filter:
            // whichever reader owns the batch's last packet emits exactly one flush
            // with it. Counting after the filter would leave this reader's count
            // always short of pkt->size() on a mixed batch (one that also carries
            // the other track's packets), so flush would never fire and the queued
            // data would wait for the next flushAll or the periodic SR. This aligns
            // with Talk/Player's end-of-batch flush semantics (their
            // ++i == pkt->size() counts against the full batch, with no type filter).
            size_t i = 0;
            pkt->for_each([&](const RtpPacket::Ptr &rtp) {
                bool flush = ++i == pkt->size();
                if (rtp->type != type) {
                    // 一个座位的 video/audio reader 共用同一颗源，按轨道类型过滤
                    // A seat's video/audio readers share one source, so filter by track type
                    return;
                }
                // 剥离上游扩展（含共享包克隆决策），细节见 stripUpstreamRtpExt
                // Strip the upstream extensions (incl. the shared-packet clone decision); see stripUpstreamRtpExt
                RtpPacket::Ptr out = stripUpstreamRtpExt(rtp);
                // 显式传 track 与 mid，绕过 onSendRtp 按类型自动挑 track 的逻辑
                // Pass track and mid explicitly to bypass onSendRtp's automatic track selection by type
                strong_self->onSendRtp(out, flush, false, track, nullptr, &rtp_id, &mid);
            });
        });
        // 会议 datachannel 中继只装在该座位一个活着的 reader 上（docs/webrtc_sfu/internals/media-plane.md「DataChannel 中继」）。
        // sendMessage 会调用每一个 reader 的 onMessage，视频和音频都装就会把同一条
        // 聊天或状态自报 sendDatachannel 两次。先挂上的 reader 拿走中继；后补上的
        // 另一条轨不再装，它的 onMessage 保持 RingReader 的默认空函数。RTP 的
        // setReadCB 仍是两条各管各的。
        // The conference datachannel relay lives on one live reader of this seat
        // (docs/webrtc_sfu/internals/media-plane.md "DataChannel 中继"). sendMessage invokes every reader's onMessage, so
        // installing it on both video and audio would sendDatachannel the same chat
        // or state frame twice. The reader that attaches first takes the relay; a
        // track attached later does not, and its onMessage stays the RingReader
        // default no-op. Each track still has its own setReadCB for RTP.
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
                // PPID 51 是 RFC 8831 §8 的 WebRTC String：浏览器据此把 onmessage 的
                // 载荷当字符串给出，前端才能直接 JSON.parse。仓库里 WebRtcTalk.cpp 与
                // WebRtcPlayer.cpp 用的是同一个值。
                // PPID 51 is WebRTC String from RFC 8831 §8: the browser uses it to
                // hand onmessage a string, which the front end can JSON.parse directly.
                // WebRtcTalk.cpp and WebRtcPlayer.cpp in this repo use the same value.
                strong_self->sendDatachannel(0, 51, buffer.data(), buffer.size());
            });
        }
    };

    attach_track(TrackVideo, binding.video_mid, binding.video_reader, binding.rtp_id);
    attach_track(TrackAudio, binding.audio_mid, binding.audio_reader, binding.rtp_id);
}

void WebRtcSfuTransport::onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist) {
    // 房间 ID 就是 app；vhost 也要匹配，否则同名流在另一个 vhost 上的注册/注销会动到本房间的座位。
    // The room id is the app, and vhost must match too: otherwise a registration or
    // deregistration of a same-named flow under another vhost would disturb this room's seats.
    if (tuple.app != _media_info.app || !vhostMatches(tuple.vhost, _media_info.vhost)) {
        return;
    }
    // 座位只读 RTSP 源，对账也只认 RTSP schema 的事件。兄弟源（hls/rtmp/ts/fmp4…）与
    // RTSP 源共享 tuple、各自注册注销（如 startRecord/stopRecord 差量启停一种录制），
    // 只按 tuple 匹配会把兄弟源的注销当成座位那颗源的死讯，拆掉仍然有效的 reader，
    // 远端画面定格。守卫放入口而非 reconcileSeatLocked 内：后者还有绑定直连这条
    // 调用路径，其解析（resolveSeatSource）本就只查 RTSP 表，不该被 schema 过滤。
    // Seats only read RTSP sources, so reconciliation only honors RTSP-schema events.
    // Sibling sources (hls/rtmp/ts/fmp4...) share the tuple and register/deregister on
    // their own (e.g. startRecord/stopRecord toggling one recording type); matching by
    // tuple alone would read a sibling's deregistration as the seat's source dying and
    // tear down readers that are still valid, freezing the remote picture. The guard
    // lives at this entry, not inside reconcileSeatLocked: that function also serves
    // the bind-time direct path, whose resolution (resolveSeatSource) queries only the
    // RTSP table to begin with and must not be schema-filtered.
    if (schema != RTSP_SCHEMA) {
        return;
    }
    // 整条 transport 只注册一个监听（tag==this），避免多座位共用 tag 互相覆盖。
    // 对账只在"声明存在且这次事件确实能改善/恶化它"时动座位：注册时补解析尚未可用的源，
    // 注销时断读并清缓存。两者都不重打 source_switch，源切已在 bindSeats 时刻留痕；
    // 唯一例外是重解析到**另一个源实例**，那属于真的换源，见 reconcileSeatLocked。
    // Only one listener is registered per transport (tag == this), so multiple seats cannot
    // overwrite each other's tag. Reconcile only touches a declared seat that this event can
    // actually improve or spoil: registration resolves a source that was not usable yet,
    // deregistration detaches the readers and drops the cache. Neither re-logs source_switch,
    // which already happened at bindSeats time. The one exception is resolving a *different*
    // source instance, which is a real source switch; see reconcileSeatLocked.
    for (auto &pr : _seats) {
        if (pr.second.stream == tuple.stream) {
            reconcileSeatLocked(pr.first, pr.second, regist);
        }
    }
}

void WebRtcSfuTransport::reconcileSeatLocked(const std::string &seat_id, SeatBinding &binding, bool regist) {
    // 空位没有声明，不参与对账。判据必须是 rtp_id：绑定入口对 rtp_id 为空的行只跳过
    // 声明校验，仍会写入 stream，所以"stream 非空"不代表有占用者。
    // A vacant seat has no declaration and takes no part in reconciliation. The criterion
    // must be rtp_id: the bind entry point only skips validation for rows with an empty
    // rtp_id but still stores their stream, so a non-empty stream does not imply an occupant.
    if (binding.rtp_id.empty()) {
        return;
    }
    if (!regist) {
        // 源注销：断 reader、丢掉解析缓存，但保留声明（rtp_id / stream / mids）。
        // 座位不能继续挂在一颗再也不会被写入的源上，否则画面会永久定格；
        // 也不能强引用住它，否则重连续推的发布者会查到旧对象而被判 already publishing。
        // 这里不调 detachSeatLocked：那会清掉 rtp_id 并从校正器视角"解绑"一个仍被
        // 声明的座位，而声明并没有变。断读即断开媒体通路，等源重新注册后重解析。
        // Deregistration: drop the readers and the resolution cache, keep the declaration
        // (rtp_id / stream / mids). A seat must not stay attached to a source that will
        // never be written again, or the picture freezes forever; it also must not hold a
        // strong reference, or a reconnecting publisher would find the old object and be
        // told "already publishing". detachSeatLocked is deliberately not used here: it
        // also clears rtp_id, which would read as unbinding a seat that is still declared.
        dropSeatReaders(binding);
        binding.source.reset();
        return;
    }
    // 源注册：重新解析，并在实例变化时按一次换源处理。已经解析到同一实例且 ring 就绪的
    // 座位不动，避免无谓地重挂 reader（重挂会把当前 GOP 缓存再灌一遍）。
    // Registration: resolve again, and treat a changed instance as one source switch. A seat
    // already resolved to the same instance with a ready ring is left alone, so readers are
    // not needlessly re-attached (re-attaching replays the whole cached GOP).
    auto current = binding.source.lock();
    auto src = resolveSeatSource(_media_info, binding.stream);
    if (!src) {
        // 注册事件的源解析不到自己：可能是本 transport 的 vhost/app/stream 与事件不完全一致，
        // 保持现状，不做破坏性改动。
        // The event's source does not resolve for this seat: the transport's
        // vhost/app/stream may not line up exactly with the event. Keep the status quo
        // rather than making a destructive change.
        return;
    }
    if (src.get() == current.get() && current->getRing() && binding.video_reader && binding.audio_reader) {
        return;
    }
    if (src.get() != current.get()) {
        // 解析到的是另一个实例（重连续推新建的源），它的 seq/ts 重新编号，
        // 必须当作一次换源，否则接收端 jitter buffer 会把编号回退判成丢包/乱序。
        // A different instance was resolved (a source recreated by a reconnecting
        // publisher): its seq/ts restarts, so this must count as a source switch, or the
        // receiver's jitter buffer reads the renumbering as loss or reordering.
        // The substitution must leave a trace: a Takeover always replaces the instance,
        // and without this line it is only inferable from ssrc/packets. The wording
        // deliberately avoids the "[seat=N] source_switch" prefix that existing
        // integration tests count as a substring.
        WarnL << "[seat=" << seat_id << "] reconcile source_switch rtp_id=" << binding.rtp_id;
        switchSeatTracksLocked(binding, binding.rtp_id);
        dropSeatReaders(binding);
    }
    binding.source = src;
    attachReadersLocked(binding);
}

// transport 已析构（HTTP 请求在析构后到达的竞态窗口）时的统一错误对象。
// 这里不能回空数组/空座位表：那两者都是合法的成功语义，回它等于把故障伪装成成功。
// -500 与 server 层 API::NotFound 对应；webrtc 层不反向依赖 server 头文件，只对齐数值。
// The uniform error object for the race window where the transport is already destroyed
// when an HTTP request arrives. An empty array / empty seat list is not acceptable here:
// both are legitimate success shapes, so returning one would disguise the failure as
// success. -500 corresponds to API::NotFound in the server layer; the webrtc layer does
// not depend on server headers, it only aligns the value.
static Json::Value makeTransportGoneError() {
    Json::Value err;
    err["code"] = -500;
    err["msg"] = "webrtc sfu transport destroyed";
    return err;
}

void WebRtcSfuTransport::bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb) {
    // HTTP 接口线程与 transport 线程不同。ring->attach 要求待在源所属 poller 线程
    // （ZLToolKit RingBuffer.h 里 attach 有 isCurrentThread 断言），因此在 transport
    // 线程上执行绑定，并让 cb 也在该线程回调。
    // The HTTP thread is not the transport thread, and ring->attach requires the source's
    // own poller thread (attach asserts isCurrentThread in ZLToolKit RingBuffer.h). The
    // binding therefore runs on the transport thread and cb is invoked on that same thread.
    weak_ptr<WebRtcSfuTransport> weak_self = static_pointer_cast<WebRtcSfuTransport>(shared_from_this());
    getPoller()->async([weak_self, seats, cb]() {
        auto strong_self = weak_self.lock();
        if (!strong_self) {
            // transport 已析构，错误对象由 makeTransportGoneError 统一构造
            // The transport is gone; the error object is built uniformly by makeTransportGoneError
            cb(makeTransportGoneError());
            return;
        }
        Json::Value result;
        try {
            result = strong_self->bindSeatsOnTransportThread(seats);
        } catch (std::exception &ex) {
            // 参数校验失败（CHECK 抛 ApiRetException）需要把错误带回 HTTP 调用方
            // Argument validation failed (CHECK throws ApiRetException); propagate the error to the HTTP caller
            Json::Value err;
            // -400 与 server 层 API::Exception 一致；webrtc 层不反向依赖 server 头文件
            // -400 matches API::Exception in the server layer; the webrtc layer does not depend on server headers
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
            // transport 已析构，错误对象由 makeTransportGoneError 统一构造
            // The transport is gone; the error object is built uniformly by makeTransportGoneError
            cb(makeTransportGoneError());
        }
    }, false);
}

// 座位声明与解析状态的公共回显字段。两个回显接口必须口径一致，否则调用方无法用一个
// 接口的结果去校验另一个。
// The echo fields shared by both seat-reporting endpoints. They must agree, or a caller
// cannot use one endpoint's response to check the other's.
static void fillSeatState(Json::Value &item, const std::string &seat_id, const std::string &rtp_id,
                          const std::string &stream, bool resolved) {
    item["seat_id"] = seat_id;
    item["rtp_id"] = rtp_id.empty() ? Json::Value(Json::nullValue) : Json::Value(rtp_id);
    // bound 表示"声明式绑定已生效"（该座位有占用者），不表示源已能解析、更不表示媒体已在流动：
    // 绑定允许在 DTLS 之前、源首个 RTP 包之前下发。resolved 表示声明已解析到一颗实际存在的
    // 源（Seat Resolution）。两者正交：成员断线会保留声明(bound=true)而清缓存(resolved=false)。
    // 见 GLOSSARY.md 与 ADR 0003。
    // bound means the declarative binding is in effect (the seat has an occupant). It does
    // not mean the source is resolvable, let alone that media is flowing: a binding may
    // arrive before DTLS and before the source's first RTP packet. resolved means the
    // declaration has been resolved to a source that exists (Seat Resolution). They are
    // orthogonal: a member going offline keeps the declaration (bound=true) while dropping
    // the cache (resolved=false). See GLOSSARY.md and ADR 0003.
    item["bound"] = !rtp_id.empty();
    item["resolved"] = resolved;
    // 回显声明的 stream，让调用方能核对拼写：源解析失败时这是唯一的排查线索
    // （ADR 0003：拼错 stream 不再当场报错）。
    // Echo the declared stream so the caller can verify the spelling: when resolution
    // fails this is the only clue left (ADR 0003: a misspelled stream is no longer
    // rejected outright).
    item["stream"] = stream.empty() ? Json::Value(Json::nullValue) : Json::Value(stream);
}

Json::Value WebRtcSfuTransport::bindSeatsOnTransportThread(const Json::Value &seats) {
    // 1. 校验整表：mid 必须存在于本 transport 的 answer，且 video/audio 类型匹配。
    // 校验以 SDP 为准而非运行时 MediaTrack：MediaTrack 要等 DTLS 建连后（onStartWebRTC）
    // 才会建好，而座位绑定可能在协商完成、媒体尚未建连时下发。
    // 1. Validate the whole table: each mid must exist in this transport's answer and match
    // its video/audio type. Validation is based on the SDP rather than on runtime MediaTrack
    // objects, because MediaTrack is only created after DTLS completes (onStartWebRTC) while
    // seat bindings may arrive as soon as negotiation finishes, before media is connected.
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
        // 座位只能占用可发送（answer 里为 sendonly）的 m-line。上行 m-line 是 recvonly，
        // 传进来时 findSendTrackByMid 找不到 track、reader 也挂不上，若放过会在
        // 回显里谎报 bound=true，让调用方把失败当成功。
        // A seat may only occupy a sendable m-line (sendonly in the answer). An uplink
        // m-line is recvonly: findSendTrackByMid finds no track and no reader can attach,
        // yet accepting it would echo bound=true and let the caller mistake failure for success.
        CHECK(canSendRtp(*video), "video_mid is not a sendable m-line: " + d.video_mid);
        CHECK(canSendRtp(*audio), "audio_mid is not a sendable m-line: " + d.audio_mid);
        desired.emplace_back(std::move(d));
    }

    // 整表内不允许两个座位声明同一对 mid：否则后一个会静默覆盖前一个的绑定
    // Two seats may not declare the same mid pair, or the later one would silently
    // overwrite the earlier one's binding
    {
        std::set<std::string> used_mids;
        for (auto &d : desired) {
            CHECK(used_mids.insert(d.video_mid).second, "video_mid used by more than one seat: " + d.video_mid);
            CHECK(used_mids.insert(d.audio_mid).second, "audio_mid used by more than one seat: " + d.audio_mid);
        }
    }

    // 2. 声明校验：rtp_id 非空时必须给出 stream。这里不再解析源，也不再因源缺失而
    //    整表失败：源可能尚未注册（成员还没发首个 RTP 包），绑定必须照样生效，
    //    由 onRoomSourceChanged 在源注册后补解析（ADR 0003）。
    // 2. Validate the declaration: a non-empty rtp_id requires a stream. Sources are no
    //    longer resolved here, and a missing source no longer fails the whole call: the
    //    source may not be registered yet (the member has not sent its first RTP packet),
    //    and the binding must take effect anyway; onRoomSourceChanged resolves it once the
    //    source registers (ADR 0003).
    for (auto &d : desired) {
        if (d.rtp_id.empty()) {
            // 空置座位。rtp_id 为空即无声明，此时 stream 一律忽略，避免出现
            // "bound=false 却 resolved=true" 这种自相矛盾的回显。
            // A vacant seat: an empty rtp_id means no declaration, so any stream is ignored
            // outright, which rules out the self-contradictory echo of bound=false with
            // resolved=true.
            d.stream.clear();
            continue;
        }
        CHECK(!d.stream.empty(), "stream is required when rtp_id is set");
    }

    Json::Value result(Json::arrayValue);

    // 3. 按差量应用：只动新增/变化/需解绑的座位，未变的座位不触碰
    // 3. Apply as a diff: only added, changed and to-be-unbound seats are touched;
    // unchanged seats are left alone
    std::set<std::string> wanted;
    for (auto &d : desired) {
        wanted.insert(d.seat_id);
        auto it = _seats.find(d.seat_id);
        // 差量判定只看声明，不看源：源是否已解析由注册事件驱动，与调用方的意图无关。
        // 若把源纳入比较，一次源注销就会让整张表看起来"变了"，逐座位重打 source_switch。
        // The diff compares declarations only, never the source: whether a source is
        // resolved is driven by registration events, not by the caller's intent.
        // Folding the source into the comparison would make one deregistration look
        // like a change on every seat and re-log source_switch for each of them.
        bool unchanged = it != _seats.end()
                         && it->second.rtp_id == d.rtp_id
                         && it->second.video_mid == d.video_mid
                         && it->second.audio_mid == d.audio_mid
                         && it->second.stream == d.stream;
        if (unchanged) {
            // 声明没变，但源可能在此期间注册或重建了。交给与注册事件同一条对账路径，
            // 免得两处各写一遍"解析 + 挂读"并且规则分叉。
            // The declaration is unchanged, but the source may have registered or been
            // recreated meanwhile. Hand it to the same reconciliation path the
            // registration event uses, so "resolve then attach" is not written twice
            // with drifting rules.
            reconcileSeatLocked(it->first, it->second, true);
            continue;
        }

        // 先拆旧的，再挂新的；m-line 保持 sendonly，只是不再有包
        // Tear down the old binding before attaching the new one; the m-line stays
        // sendonly, it simply stops carrying packets
        if (it != _seats.end()) {
            detachSeatLocked(it->second);
        }

        SeatBinding binding;
        binding.rtp_id = d.rtp_id;
        binding.video_mid = d.video_mid;
        binding.audio_mid = d.audio_mid;
        binding.stream = d.stream;
        // 源切换在 bind 时刻生效，不是等首包到达才生效；解绑同样要重置基准，
        // 这样下一次绑定源的首包才会被当作一次新的源切换。
        // The switch takes effect at bind time, not when the first packet arrives.
        // Unbinding resets the baseline the same way, so the first packet of the next
        // bound source is treated as a fresh source switch.
        WarnL << "[seat=" << d.seat_id << "] source_switch rtp_id=" << binding.rtp_id;
        switchSeatTracksLocked(binding, binding.rtp_id);
        binding.source = resolveSeatSource(_media_info, binding.stream);
        // 先入表再挂读：onRoomSourceChanged 只在表里找座位，
        // 顺序颠倒会让“源注册时补挂”找不到这个刚绑定的座位
        // Insert into the table before attaching readers: onRoomSourceChanged only
        // searches the table, so reversing the order would hide this freshly bound
        // seat from the late source-registration attach
        auto &stored = _seats[d.seat_id] = std::move(binding);
        attachReadersLocked(stored);
    }

    // 4. 未出现在整表里的已绑定座位视为空置
    // 4. Any bound seat absent from the declared table is treated as vacant
    for (auto it = _seats.begin(); it != _seats.end();) {
        if (wanted.count(it->first)) {
            ++it;
            continue;
        }
        detachSeatLocked(it->second);
        it = _seats.erase(it);
    }

    // 5. 回显应用结果
    // 5. Echo the applied result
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
