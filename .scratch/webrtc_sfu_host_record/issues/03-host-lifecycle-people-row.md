# 03: Host lifecycle + transfer + participant row

**What to build:** Exactly one Host per occupied Room: first Member is Host; Host leave passes to next still-present Member in join order; Takeover keeps Host; Host can transfer to an in-room Member. Snapshot carries `host_user_id`. UI shows Host badge on Tile and Sidebar; transfer on Tile hover rail (Host only). Sidebar participants are one row each: host badge, name, mic, camera, signal-bar quality.

**Blocked by:** 01

**Status:** resolved

- [x] First joiner is Host; empty Room clears Host; leave succession follows join order
- [x] Takeover preserves Host for that `user_id`; transfer only Host → in-room Member; non-Host cannot transfer
- [x] Clients receive `host_user_id` in the room snapshot and update badges
- [x] Tile hover rail exposes transfer for Host; non-Host has no transfer control
- [x] Sidebar row shows mic, camera (from `state.video_muted`), and `SfuQuality.iconFor` bars on one line
- [x] Host rules covered at the WebSocket + fake media-plane seam

## Answer

在会房间始终一位 Host。第一位 Member 成为 Host；Host 离开后按 `joinOrder` 交给下一位仍在场的 Member，不按 Seat 号。Takeover 保留该 `user_id` 的 Host。`transfer_host` 只允许 Host 转给仍在房间里的另一位 Member，其他人得到 `NOT_HOST`。`seat_update` 带 `host_user_id`。Tile 悬停轨有转让（仅本地 Host，且不在自己的 Tile 上）；Sidebar 一行是主持徽标、名字、麦、摄（`state.video_muted`）、信号格。

提交 `9e229e4a`，合入合并提交 `b78a717d`，已快进到 `feature/webrtc-sfu-host-record`。`go test ./internal/sfu/ ./internal/room/` 通过。Playwright 未跑。
