# webrtc_sfu_go: 单 Transport SFU 会议的信令服务（Go）

本目录是 Go **Signaling Service** 的 spec 与实施票。媒体面（C++）依据见
[design.md](../../docs/webrtc_sfu/design.md)，该文档由票 02 修订到与本目录一致。
## 依据

- 域词汇：[GLOSSARY.md](../../GLOSSARY.md)（Conference plane 一节）
- 决策：ADR [0001](../../docs/adr/0001-single-transport-sfu-meeting.md)、
  [0002](../../docs/adr/0002-sfu-auth-boundary.md)、
  [0003](../../docs/adr/0003-sfu-seat-source-resolution.md)、
  [0004](../../docs/adr/0004-room-state-owned-by-signaling-service.md)
- 规格：[spec.md](spec.md)

## 范围

Room / Seat / Layout 状态、WebSocket 协议、媒体面 HTTP 客户端、五个 hook 端点、静态页托管。
媒体面只改一条日志（票 01）。前端实现与满员压测不在本期。
## 票

依赖顺序：01 与 02 与 03 可并行起步，之后 04 → 05 → 06 / 07 → 08 → 09。

| # | 票 | Blocked by |
| --- | --- | --- |
| 01 | [Reconcile source switch is logged](issues/01-reconcile-source-switch-log.md) | — |
| 02 | [Design document matches the Seat model being built](issues/02-design-doc-seat-model.md) | — |
| 03 | [A Room can be joined and its Layout issued](issues/03-room-join-and-layout.md) | — |
| 04 | [A joining Member negotiates and everyone's Seat table is bound](issues/04-negotiate-and-bind.md) | 03 |
| 05 | [The media plane's events feed back into Room state](issues/05-media-plane-hooks.md) | 04 |
| 06 | [Clients learn which Seats have a source behind them](issues/06-seat-update-with-resolution.md) | 04, 05 |
| 07 | [Leaving frees the Seat and unbinds everyone else](issues/07-eager-leave.md) | 04 |
| 08 | [A reconnecting Member takes their old Seat back](issues/08-takeover.md) | 05, 07 |
| 09 | [The contract with a real media plane is verified in CI](issues/09-e2e-and-ci.md) | 01, 08 |

## 相邻目录

[`../webrtc_sfu/`](../webrtc_sfu/spec.md) 是媒体面那期（PR 1–3，已交付），本目录不重复其内容。
