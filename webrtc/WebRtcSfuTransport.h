/*
 * Copyright (c) 2016-present The ZLMediaKit project authors. All Rights Reserved.
 *
 * This file is part of ZLMediaKit(https://github.com/ZLMediaKit/ZLMediaKit).
 *
 * Use of this source code is governed by MIT-like license that can be found in the
 * LICENSE file in the root of the source tree. All contributing project authors
 * may be found in the AUTHORS file in the root of the source tree.
 */

#ifndef ZLMEDIAKIT_WEBRTCSFUTRANSPORT_H
#define ZLMEDIAKIT_WEBRTCSFUTRANSPORT_H

#include <map>
#include "WebRtcTransport.h"
#include "Rtsp/RtspMediaSource.h"

namespace mediakit {

/**
 * 单 Transport 承载的 SFU 会议 transport（ADR 0001；docs/webrtc_sfu/overview/architecture.md「信令面与媒体面」）。
 * 上行与 push 链路完全同构：_uplink_src 是参会者自己的 RtspMediaSource，
 * 生命周期沿用 WebRtcPusher（含断连续推认领与延迟注销）。
 * 下行由座位表承担：每个 Seat 是一对 m-line（video+audio），绑定同一颗源，
 * 换人/解绑不重新协商，由 RtpSwitchCorrector 抹平 seq/ts。
 */
/*
 * SFU conference transport carried over a single Transport (ADR 0001; docs/webrtc_sfu/overview/architecture.md "信令面与媒体面").
 * The uplink is structurally identical to the push path: _uplink_src is the
 * participant's own RtspMediaSource, with the same lifetime as WebRtcPusher
 * (including publisher-reconnection ownership claiming and delayed deregistration).
 * The downlink is handled by the seat table: each Seat is a pair of m-lines
 * (video+audio) bound to one source. Swapping occupants or unbinding never
 * renegotiates; RtpSwitchCorrector smooths seq/ts across the switch.
 */
class WebRtcSfuTransport : public WebRtcTransportImp, public MediaSourceEvent {
public:
    using Ptr = std::shared_ptr<WebRtcSfuTransport>;
    static Ptr create(const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src,
                      const std::shared_ptr<void> &ownership, const MediaInfo &info, const ProtocolOption &option,
                      WebRtcTransport::Role role, WebRtcTransport::SignalingProtocols signaling_protocols);

    // 一个下行座位：video/audio 一对 m-line 绑定同一颗源（ADR 0003）
    // One downlink seat: a video/audio pair of m-lines bound to one source (ADR 0003)
    struct SeatBinding {
        // 上游标识，userId
        // Upstream identity, the userId
        std::string rtp_id;
        // 该座位一对 m-line
        // The m-line pair of this seat
        std::string video_mid, audio_mid;
        // 声明的目标 stream：座位要读的是 (房间 vhost, app, 这个 stream) 那条流。
        // 源可能还没注册，所以这里只记声明，重解析与回显都以它为准（ADR 0003）。
        // Declared target stream: this seat reads the flow at (room vhost, app, this
        // stream). The source may not be registered yet, so only the declaration is stored
        // here; re-resolution and echo both key off it (ADR 0003).
        std::string stream;
        // 声明解析出来的源（Seat Resolution）。弱引用：源注销后座位不能把它续命，
        // 否则解复用模式下重连的发布者会查到旧对象而被判 "already publishing"（ADR 0003）。
        // The source a declaration resolved to (Seat Resolution). Weak on purpose: a seat
        // must not keep a deregistered source alive, or in the demultiplexing path a
        // reconnecting publisher would find the old object and be told "already publishing".
        std::weak_ptr<RtspMediaSource> source;
        RtspMediaSource::RingType::RingReader::Ptr video_reader, audio_reader;
        // 该座位是否已有一个活着的 reader 带走 datachannel 中继。sendMessage 会走进
        // 每一个 reader，两条轨都装回调就会把同一条聊天投递两次。只在两条 reader
        // 都被拆掉时清掉，否则下次挂上时会以为中继还在、谁也不装。
        // Whether one live reader of this seat already carries the datachannel relay.
        // sendMessage walks every reader, so a callback on both tracks delivers one
        // chat line twice. Cleared only when both readers are dropped; otherwise the
        // next attach would believe the relay is still live and install it on nobody.
        bool message_relay = false;
    };

    /**
     * 整表声明座位绑定，按差量应用（ADR 0003）。
     * 未出现在 seats 里的已绑定座位视为空置。
     *
     * 注意：本方法会切到 transport 自己的 poller 线程执行后回调 cb。
     * 原因是 ring->attach 只能在源所属的 poller 线程调用（见 ZLToolKit RingBuffer.h 的断言），
     * 而 HTTP 接口线程与 transport 线程不是同一个。 cb 也在 transport 线程执行。
     * @param seats 每项含 seat_id、video_mid、audio_mid、rtp_id、stream；rtp_id 为空表示该座位空置
     * @param cb 在 transport 线程回调，参数为每个座位的应用结果（seat_id / rtp_id / bound）
     */
    /*
     * Declare the whole seat table; apply it as a diff (ADR 0003).
     * Any bound seat absent from `seats` is treated as vacant.
     *
     * Note: this method hops to the transport's own poller thread before invoking
     * cb, because ring->attach may only be called on the source's poller thread
     * (see the assertion in ZLToolKit RingBuffer.h) and the HTTP thread is not
     * the transport thread. cb also runs on the transport thread.
     * @param seats each item carries seat_id, video_mid, audio_mid, rtp_id, stream;
     *        an empty rtp_id means the seat is vacant
     * @param cb invoked on the transport thread with per-seat results (seat_id / rtp_id / bound)
     */
    void bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb);

    // 回显当前座位表的绑定与发送统计（docs/webrtc_sfu/overview/architecture.md「入会」、ADR 0003），同样切到 transport 线程后回调
    // Echo the current seat bindings and send statistics (docs/webrtc_sfu/overview/architecture.md "入会", ADR 0003); also hops to the transport thread
    void getSeatInfoListAsync(const std::function<void(Json::Value)> &cb);

protected:
    ///////WebRtcTransportImp override///////
    void onCreate() override;
    void onStartWebRTC() override;
    void onDestory() override;
    void onRecvRtp(MediaTrack &track, const std::string &rid, RtpPacket::Ptr rtp) override;
    void onShutdown(const toolkit::SockException &ex) override;
    //  dtls相关的回调
    //  DTLS-related callbacks
    void OnDtlsTransportClosed(const RTC::DtlsTransport *dtlsTransport) override;

#ifdef ENABLE_SCTP
    // 覆写 datachannel 收包：不调用基类实现，因此既有的回显对本 transport 不再
    // 生效，改为按会议中继规则转发（docs/webrtc_sfu/internals/media-plane.md「DataChannel 中继」）。
    // Override the datachannel receive hook: the base implementation is not called,
    // so the built-in echo no longer applies to this transport; frames are instead
    // relayed by the conference rule (docs/webrtc_sfu/internals/media-plane.md "DataChannel 中继").
    void OnSctpAssociationMessageReceived(RTC::SctpAssociation *sctpAssociation, uint16_t streamId,
                                          uint32_t ppid, const uint8_t *msg, size_t len) override;
#endif

protected:
    ///////MediaSourceEvent override///////
    // 关闭
    // Close the source
    bool close(MediaSource &sender) override;
    // 播放总人数
    // Total reader count
    int totalReaderCount(MediaSource &sender) override;
    // 获取媒体源类型
    // Get the media origin type
    MediaOriginType getOriginType(MediaSource &sender) const override;
    // 获取媒体源url或者文件路径
    // Get the media source URL or file path
    std::string getOriginUrl(MediaSource &sender) const override;
    // 获取媒体源客户端相关信息
    // Get the client information of the media origin
    std::shared_ptr<toolkit::SockInfo> getOriginSock(MediaSource &sender) const override;
    // 由于支持断连续推，存在OwnerPoller变更的可能
    // The owner poller may change because publisher reconnection is supported
    toolkit::EventPoller::Ptr getOwnerPoller(MediaSource &sender) override;
    // 获取丢包率
    // Get the packet loss rate
    float getLossRate(MediaSource &sender, TrackType type) override;

private:
    WebRtcSfuTransport(const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src,
                       const std::shared_ptr<void> &ownership, const MediaInfo &info, const ProtocolOption &option);

protected:
    // 下行座位表：seat_id -> 一对 m-line 与当前绑定源。
    // 所有读写只在 transport poller 线程进行，不加锁：转发回调在同线程上无锁地读
    // MediaTrack::rtp_id，串行化靠 poller，不靠互斥量。
    // Downlink seat table: seat_id -> an m-line pair and its currently bound source.
    // All reads and writes happen only on the transport poller thread, with no mutex:
    // the forward callback reads MediaTrack::rtp_id lock-free on that same thread, so
    // serialization comes from the poller, not a lock.
    std::map<std::string /*seat_id*/, SeatBinding> _seats;

private:
    // 按 mid 在发送映射里找 MediaTrack；仅 transport poller 线程
    // Look up send-side MediaTrack by mid; transport poller thread only
    MediaTrack *findSendTrackByMid(const std::string &mid);
    // 置一个座位两条 track 的 rtp_id 并通知校正器建立新基准；调用方须在 transport poller 线程调用
    // Set both tracks' rtp_id for a seat and signal the corrector for a new baseline;
    // the caller must invoke this on the transport poller thread
    void switchSeatTracksLocked(const SeatBinding &binding, const std::string &rtp_id);
    // 断开一个座位的读取并通知校正器换源；调用方须在 transport poller 线程调用
    // Detach a seat's readers and signal the corrector; the caller must invoke this on
    // the transport poller thread
    void detachSeatLocked(SeatBinding &binding);
    // 给一个座位挂上源的 video/audio 读取（源尚未解析或无 ring 时跳过）；调用方须在 transport poller 线程调用
    // Attach the source's video/audio readers to a seat (skipped when the source is not
    // resolved yet or has no ring); the caller must invoke this on the transport poller thread
    void attachReadersLocked(SeatBinding &binding);
    // 源注册/注销时按 tuple 对账：注册则重新解析并补挂，注销则断开并清缓存。
    // 只认 RTSP schema 的事件：兄弟源（hls/rtmp/ts/fmp4…）按 tuple 发同名事件，
    // 不按 schema 过滤会把兄弟源的注销当成 RTSP 源之死，拆掉仍然有效的 reader。
    // 入口守卫同时覆盖注册与注销两分支；绑定直连路径不经过这里（见 bindSeats）。
    // Reconcile seats against a source registration/deregistration, matched by tuple:
    // re-resolve and attach on registration, detach and drop the cache on deregistration.
    // Only RTSP-schema events are honored: sibling sources (hls/rtsp/ts/fmp4...) emit
    // same-tuple events, and without a schema filter a sibling's deregistration would
    // read as the RTSP source dying and tear down readers that are still valid. The
    // entry guard covers both the regist and the unregist branch; the bind-time direct
    // path does not go through here (see bindSeats).
    // Invoked by the kBroadcastMediaChanged listener.
    void onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist);
    // bindSeatsAsync / getSeatInfoListAsync 在 transport 线程上的实际实现
    // The actual implementations of bindSeatsAsync / getSeatInfoListAsync on the transport thread
    Json::Value bindSeatsOnTransportThread(const Json::Value &seats);
    Json::Value getSeatInfoListOnTransportThread();
    // 对账单个座位。regist 为 true 表示源刚注册、false 表示源已注销：后者断开并清缓存，
    // 前者重新解析并在实例变化时按一次换源处理。调用方须在 transport poller 线程调用
    // Reconcile one seat. regist == true means the source just registered and false means it
    // deregistered: the latter detaches and drops the cache, the former re-resolves and treats
    // a changed instance as one source switch. The caller must invoke this on the transport
    // poller thread. seat_id only names the seat in the reconcile source_switch log line.
    void reconcileSeatLocked(const std::string &seat_id, SeatBinding &binding, bool regist);

private:
    // 断连续推延时
    // Publisher-reconnection grace period, in milliseconds
    uint32_t _continue_push_ms = 0;
    // 媒体相关元数据
    // Media metadata
    MediaInfo _media_info;
    // 上行的rtsp源（参会者自己的流）
    // The uplink RTSP source (the participant's own stream)
    RtspMediaSource::Ptr _uplink_src;
    // 上行推流所有权
    // 上行源的归属
    // Ownership of the uplink publisher
    std::shared_ptr<void> _uplink_src_ownership;
};

}// namespace mediakit
#endif //ZLMEDIAKIT_WEBRTCSFUTRANSPORT_H
