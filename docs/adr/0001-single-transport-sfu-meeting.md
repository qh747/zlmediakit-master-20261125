# 单 Transport 承载 SFU 视频会议

> **修订（2026-12-10）**：SFU 上行不按 rid 分流。offer 让 answer 带上 `rtp_rids` 或 `rtp_ssrc_sim` 时，DTLS 完成后、写上行 SDP 之前用与 `WebRtcTalk` / `WebRtcPlayerClient` 相同的 `CHECK(!_answer_sdp->supportSimulcast())` 拒绝，收包路径关掉这条会话。多层 RTP 不写入同一颗上行源。

9 人以内的视频会议，每个参会者只建一条 `RTCPeerConnection`：自己的上行与全部下行复用同一条 BUNDLE 连接，入会时一次协商固定到会议结束，中途换座不重新协商（换源由 `RtpSwitchCorrector` 抹平 seq/ts）。选它是因为单连接省去多连接的 ICE/DTLS 开销，且与「mid 即座位」的模型天然吻合。

## Considered Options

- **每路下行一条独立连接**：协商次数与连接数随人数平方增长，浏览器端管理复杂，否决。
- **一条 video m-line 承载多路（多 SSRC）**：与「mid 即座位」的换座模型冲突，且改动最大，否决（9 人是硬上限，暂不需要该合并模型）。
- **MCU 混流**：有 CPU 与画质代价，且是独立议题，本次非目标。

## Consequences

- 上限 9 人写死在信令服务；超出需重新评估（合并模型或跨实例级联）。
- SDP 体积随人数线性增长（约 `2 x max_peers` 条 m-line），对 `[http] maxReqSize` 有硬依赖，见 ADR-0002 与设计文档 §10.2。
