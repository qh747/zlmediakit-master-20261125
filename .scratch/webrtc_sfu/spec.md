# webrtc_sfu: 单 Transport WebRTC SFU 视频会议

Spec: [docs/webrtc_sfu/design.md](../../docs/webrtc_sfu/design.md)（已评审，评审决策已并入该文档修订）。

## 范围

本次交付 ZLMediaKit 侧三个单元（PR 1 文档、PR 2 媒体面骨架、PR 3 座位绑定接口）。Go 信令（PR 4）与前端（PR 5）见 design.md §11，不在本期。

## 关键决策（相对设计初稿的修订）

1. m-line 清单补全：每人 offer = `2 x max_peers` 条（上行 audio+video，下行每 Seat 一对），9 人满员约 48 KB。
2. Seat = 一个下行参会者槽位 = video+audio 一对 m-line，绑定/换人/解绑以 Seat 为原子单位。
3. `[http] maxReqSize` 目标 131072（conf/config.ini 留 PR 6 正式改）。
4. `type=sfu` 的 `/index/api/webrtc` 响应附加 `token`，供 Go 调 `DELETE /index/api/delete_webrtc`。
5. 座位源按 `(vhost, app, stream)` 查 `MediaSource` 全局表，不自建注册表；座位拆成 Seat Declaration 与 Seat Resolution 两个正交状态，回显分别为 `bound` / `resolved`（ADR 0003）。

## Issues

- [issues/01-media-plane.md](issues/01-media-plane.md) — PR 2 媒体面骨架
- [issues/02-seat-bind-api.md](issues/02-seat-bind-api.md) — PR 3 座位绑定接口
- [issues/03-seat-source-resolution.md](issues/03-seat-source-resolution.md) — 删除自建 roomSource 注册表，按 tuple 解析
