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
#include "Rtsp/RtspMediaSource.h"
#include "WebRtcTransport.h"

namespace mediakit {

class WebRtcSfuTransport : public WebRtcTransportImp, public MediaSourceEvent {
public:
    using Ptr = std::shared_ptr<WebRtcSfuTransport>;

    static Ptr create(
        const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src, const std::shared_ptr<void> &ownership, const MediaInfo &info,
        const ProtocolOption &option, WebRtcTransport::Role role, WebRtcTransport::SignalingProtocols signaling_protocols);

    ~WebRtcSfuTransport() override = default;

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
    void OnSctpAssociationMessageReceived(RTC::SctpAssociation *sctpAssociation, uint16_t streamId, uint32_t ppid, const uint8_t *msg, size_t len) override;
#endif

protected:
    ///////MediaSourceEvent override///////
    // 关闭
    // Close
    bool close(MediaSource &sender) override;
    // 播放总人数
    // Total number of players
    int totalReaderCount(MediaSource &sender) override;
    // 获取媒体源类型
    // Get media source type
    MediaOriginType getOriginType(MediaSource &sender) const override;
    // 获取媒体源url或者文件路径
    // Get media source url or file path
    std::string getOriginUrl(MediaSource &sender) const override;
    // 获取媒体源客户端相关信息
    // Get media source client related information
    std::shared_ptr<toolkit::SockInfo> getOriginSock(MediaSource &sender) const override;
    // 获取媒体源所属poller
    // Get media source所属poller
    toolkit::EventPoller::Ptr getOwnerPoller(MediaSource &sender) override;
    // 获取丢包率
    // Get loss rate
    float getLossRate(MediaSource &sender, TrackType type) override;

private:
    WebRtcSfuTransport(const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src, const std::shared_ptr<void> &ownership, 
        const MediaInfo &info, const ProtocolOption &option);

private:
    MediaTrack *findSendTrackByMid(const std::string &mid);

private:
    // 座位绑定列表
    // Seat binding list
    class SeatBinding;
    std::map<std::string /*seat_id*/, std::unique_ptr<SeatBinding>> _seats;
    // 断连续推延时
    // Discontinuous pushing delay
    uint32_t _continue_push_ms = 0;
    // 媒体相关元数据
    // Media related metadata
    MediaInfo _media_info;
    // 推流的rtsp源
    // Rtsp source of the stream
    RtspMediaSource::Ptr _uplink_src;
    // 推流所有权
    // Stream ownership
    std::shared_ptr<void> _uplink_src_ownership;
    // 关闭动作只执行一遍。close() 排队的一次、DTLS close notify 的一次、超时定时器的一次
    // 都进 onShutdown，后到者只该看着。
    // The shutdown runs once. The task close() queues, the DTLS close notify, and the timeout timer
    // all reach onShutdown, and the later ones must only look on.
    bool _shutdown_done = false;
};

} // namespace mediakit
#endif // ZLMEDIAKIT_WEBRTCSFUTRANSPORT_H
