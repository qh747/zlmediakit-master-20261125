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
 * 单 Transport 的 SFU 会议传输（ADR 0001）：上行生命周期沿用 WebRtcPusher，下行换人不重新协商。
 */
class WebRtcSfuTransport : public WebRtcTransportImp, public MediaSourceEvent {
public:
    using Ptr = std::shared_ptr<WebRtcSfuTransport>;
    static Ptr create(const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src,
                      const std::shared_ptr<void> &ownership, const MediaInfo &info, const ProtocolOption &option,
                      WebRtcTransport::Role role, WebRtcTransport::SignalingProtocols signaling_protocols);

    // 一对 video/audio m-line 绑同一颗源（ADR 0003）。
    struct SeatBinding {
        // 上游 userId。
        std::string rtp_id;
        std::string video_mid, audio_mid;
        // 源可能尚未注册，重解析与回显只认这份声明（ADR 0003）。
        std::string stream;
        // 弱引用：续命会让解复用重连查到旧对象并报 already publishing（ADR 0003）。
        std::weak_ptr<RtspMediaSource> source;
        RtspMediaSource::RingType::RingReader::Ptr video_reader, audio_reader;
        // 只让一个 reader 带走中继，否则同一条聊天投递两次；两条 reader 拆光前不能清，否则下次谁也不装。
        bool message_relay = false;
    };

    /**
     * 整表按差量声明座位（ADR 0003），缺席的已绑定座位视为空置。
     * 在本 transport 的 poller 上改表并回调：ring->attach 只能在源所属 poller 上调用。
     * @param seats 每项含 seat_id、video_mid、audio_mid、rtp_id、stream；rtp_id 为空表示空置
     * @param cb 在 transport 线程回调每个座位的 seat_id / rtp_id / bound
     */
    void bindSeatsAsync(const Json::Value &seats, const std::function<void(Json::Value)> &cb);

    // 回显座位绑定与发送统计，同样在 transport 线程回调（ADR 0003）。
    void getSeatInfoListAsync(const std::function<void(Json::Value)> &cb);

protected:
    ///////WebRtcTransportImp override///////
    void onCreate() override;
    void onStartWebRTC() override;
    void onDestory() override;
    void onRecvRtp(MediaTrack &track, const std::string &rid, RtpPacket::Ptr rtp) override;
    void onShutdown(const toolkit::SockException &ex) override;
    void OnDtlsTransportClosed(const RTC::DtlsTransport *dtlsTransport) override;

#ifdef ENABLE_SCTP
    // 不调用基类，避免 datachannel_echo 把会议帧回给发送者（docs/webrtc_sfu/internals/media-plane.md「DataChannel 中继」）。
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
    toolkit::EventPoller::Ptr getOwnerPoller(MediaSource &sender) override;
    float getLossRate(MediaSource &sender, TrackType type) override;

private:
    WebRtcSfuTransport(const toolkit::EventPoller::Ptr &poller, const RtspMediaSource::Ptr &src,
                       const std::shared_ptr<void> &ownership, const MediaInfo &info, const ProtocolOption &option);

protected:
    // 只在 transport poller 上读写，转发回调同线程无锁读 rtp_id。
    std::map<std::string /*seat_id*/, SeatBinding> _seats;

private:
    // 仅 transport poller 线程。
    MediaTrack *findSendTrackByMid(const std::string &mid);
    // 换源须同时重置两条 track，调用方须在 transport poller 线程。
    void switchSeatTracksLocked(const SeatBinding &binding, const std::string &rtp_id);
    // 调用方须在 transport poller 线程。
    void detachSeatLocked(SeatBinding &binding);
    // 源未解析或无 ring 时跳过；调用方须在 transport poller 线程。
    void attachReadersLocked(SeatBinding &binding);
    // 只认 RTSP schema，否则兄弟源注销会拆掉仍有效的 reader；绑定直连不经过这里。
    void onRoomSourceChanged(const MediaTuple &tuple, const std::string &schema, bool regist);
    Json::Value bindSeatsOnTransportThread(const Json::Value &seats);
    Json::Value getSeatInfoListOnTransportThread();
    // 注销只断读并清缓存、保留声明；seat_id 只用于 reconcile 日志；调用方须在 transport poller 线程。
    void reconcileSeatLocked(const std::string &seat_id, SeatBinding &binding, bool regist);

private:
    uint32_t _continue_push_ms = 0;
    MediaInfo _media_info;
    RtspMediaSource::Ptr _uplink_src;
    // 释放后重连方才能拿走这颗源。
    std::shared_ptr<void> _uplink_src_ownership;
};

}// namespace mediakit
#endif //ZLMEDIAKIT_WEBRTCSFUTRANSPORT_H
