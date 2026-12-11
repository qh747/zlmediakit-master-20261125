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

// 一条传输撑起一场会议：上行沿用推流那条生命周期，换人时不重新协商。
// One transport carries a conference: the uplink keeps the publish lifetime, and swapping who is on a seat does not renegotiate.
class WebRtcSfuTransport : public WebRtcTransportImp, public MediaSourceEvent {
public:
    using Ptr = std::shared_ptr<WebRtcSfuTransport>;
    static Ptr create(const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src,
                      const std::shared_ptr<void> &ownership, const MediaInfo &info, const ProtocolOption &option,
                      WebRtcTransport::Role role, WebRtcTransport::SignalingProtocols signaling_protocols);

    // 一对视频和音频 m-line 绑同一路要看的流。
    // One video m-line and one audio m-line bound to the same stream to watch.
    struct SeatBinding {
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

    // 按整张表声明座位。表里没出现的已绑定座位视为空出来。
    // 改表和回调都在本传输的 poller 上，因为 ring->attach 只能在源所属的 poller 上调用。
    // @param seats 每项含 seat_id、video_mid、audio_mid、rtp_id、stream；rtp_id 为空表示这个座位没有人
    // @param cb 在本传输的线程上回调每个座位的 seat_id、rtp_id、bound
    // Declare seats from the whole table. A bound seat missing from the table is vacated.
    // The table and the callback both run on this transport's poller, because ring->attach may only run on the source's poller.
    // @param seats each item has seat_id, video_mid, audio_mid, rtp_id, stream; an empty rtp_id means the seat is vacant
    // @param cb invoked on this transport's thread with each seat's seat_id, rtp_id, and bound
    void bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb);

    // 回显座位绑定和发送统计，回调同样在本传输的线程上。
    // Echo the seat bindings and send stats. The callback runs on this transport's thread too.
    void getSeatInfoListAsync(const std::function<void(Json::Value)> &cb);

protected:
    ///////WebRtcTransportImp override///////
    void onCreate() override;
    void onStartWebRTC() override;
    void onDestory() override;
    void onRecvRtp(MediaTrack &track, const std::string &rid, RtpPacket::Ptr rtp) override;
    void onShutdown(const toolkit::SockException &ex) override;
    void onBeforeEncryptRtp(const char *buf, int &len, void *ctx) override;
    void OnDtlsTransportClosed(const RTC::DtlsTransport *dtlsTransport) override;

#ifdef ENABLE_SCTP
    // 不调用基类。基类会按 datachannel_echo 把会议帧回给发送者。
    // Do not call the base. The base echoes conference frames back to the sender when datachannel_echo is on.
    void OnSctpAssociationMessageReceived(RTC::SctpAssociation *sctpAssociation, uint16_t streamId,
                                          uint32_t ppid, const uint8_t *msg, size_t len) override;
#endif

protected:
    ///////MediaSourceEvent override///////
    bool close(MediaSource &sender) override;
    int totalReaderCount(MediaSource &sender) override;
    MediaOriginType getOriginType(MediaSource &sender) const override;
    std::string getOriginUrl(MediaSource &sender) const override;
    std::shared_ptr<toolkit::SockInfo> getOriginSock(MediaSource &sender) const override;
    // 断连续推会换 OwnerPoller。
    // Continue-push after a disconnect replaces the OwnerPoller.
    toolkit::EventPoller::Ptr getOwnerPoller(MediaSource &sender) override;
    float getLossRate(MediaSource &sender, TrackType type) override;

private:
    WebRtcSfuTransport(const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src,
                       const std::shared_ptr<void> &ownership, const MediaInfo &info, const ProtocolOption &option);

protected:
    // 只在 transport poller 上读写，转发回调同线程无锁读 rtp_id。
    // Read and write only on the transport poller. The forward callback reads rtp_id on that same thread, with no lock.
    std::map<std::string /*seat_id*/, SeatBinding> _seats;

private:
    // 仅 transport poller 线程。
    // Transport poller thread only.
    MediaTrack *findSendTrackByMid(const std::string &mid);
    // 换源须同时重置两条 track，调用方须在 transport poller 线程。
    // A source change must reset both tracks. The caller must be on the transport poller thread.
    void switchSeatTracksLocked(const SeatBinding &binding, const std::string &rtp_id);
    // 调用方须在 transport poller 线程。
    // The caller must be on the transport poller thread.
    void detachSeatLocked(SeatBinding &binding);
    // 源未解析或无 ring 时跳过；调用方须在 transport poller 线程。
    // Skip when the source is not resolved or has no ring. The caller must be on the transport poller thread.
    void attachReadersLocked(SeatBinding &binding);
    // 只处理 RTSP。同一条流还会按别的协议再注册一份，名字相同；那些份注销时不能拆掉正在读 RTSP 的人。绑定座位时自己找源，不走这里。
    // Handle RTSP only. The same stream is also registered under other protocols with the same name; tearing readers down when those copies unregister stops the picture while RTSP is still there. Seat binding looks the source up itself and does not come through here.
    void onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist);
    Json::Value bindSeatsOnTransportThread(const Json::Value &seats);
    Json::Value getSeatInfoListOnTransportThread();
    // 注销只断读并清缓存、保留声明；seat_id 只用于 reconcile 日志；调用方须在 transport poller 线程。
    // Unregister only detaches the reader and clears the cache, and it keeps the declaration. seat_id is only for the reconcile log. The caller must be on the transport poller thread.
    void reconcileSeatLocked(const std::string &seat_id, SeatBinding &binding, bool regist);

private:
    uint32_t _continue_push_ms = 0;
    MediaInfo _media_info;
    RtspMediaSource::Ptr _uplink_src;
    // 释放后重连方才能拿走这颗源。
    // After the source is released, a reconnect can take it.
    std::shared_ptr<void> _uplink_src_ownership;
    // close() 把真正的关闭排到调用栈返回之后。这个标志让 onShutdown 只跑一遍。
    // close() defers the real shutdown until the call stack returns. This flag makes onShutdown run once.
    bool _shutdown_done = false;
};

}// namespace mediakit
#endif //ZLMEDIAKIT_WEBRTCSFUTRANSPORT_H
