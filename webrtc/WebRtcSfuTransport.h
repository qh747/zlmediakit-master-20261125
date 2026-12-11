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

#include "Rtsp/RtspMediaSource.h"
#include "WebRtcTransport.h"
#include <map>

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
    // 不调用基类。基类会按 datachannel_echo 把会议帧回给发送者。
    // Do not call the base. The base echoes conference frames back to the sender when datachannel_echo is on.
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
    // 仅 transport poller 线程。
    // Transport poller thread only.
    MediaTrack *findSendTrackByMid(const std::string &mid);
    // 只处理 RTSP。同一条流还会按别的协议再注册一份，名字相同；那些份注销时不能拆掉正在读 RTSP 的人。绑定座位时自己找源，不走这里。
    // Handle RTSP only. The same stream is also registered under other protocols with the same name; tearing readers down when those copies unregister stops
    // the picture while RTSP is still there. Seat binding looks the source up itself and does not come through here.
    void onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist);
    // 绑定座位
    // Bind seats
    Json::Value bindSeatsOnTransportThread(const Json::Value &seats);
    // 获取座位信息
    // Get seat information
    Json::Value getSeatInfoListOnTransportThread();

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
};

} // namespace mediakit
#endif // ZLMEDIAKIT_WEBRTCSFUTRANSPORT_H
