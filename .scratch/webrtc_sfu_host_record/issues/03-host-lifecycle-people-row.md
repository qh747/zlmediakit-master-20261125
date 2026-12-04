# 03: Host lifecycle + transfer + participant row

**What to build:** Exactly one Host per occupied Room: first Member is Host; Host leave passes to next still-present Member in join order; Takeover keeps Host; Host can transfer to an in-room Member. Snapshot carries `host_user_id`. UI shows Host badge on Tile and Sidebar; transfer on Tile hover rail (Host only). Sidebar participants are one row each: host badge, name, mic, camera, signal-bar quality.

**Blocked by:** 01

**Status:** ready-for-agent

- [ ] First joiner is Host; empty Room clears Host; leave succession follows join order
- [ ] Takeover preserves Host for that `user_id`; transfer only Host → in-room Member; non-Host cannot transfer
- [ ] Clients receive `host_user_id` in the room snapshot and update badges
- [ ] Tile hover rail exposes transfer for Host; non-Host has no transfer control
- [ ] Sidebar row shows mic, camera (from `state.video_muted`), and `SfuQuality.iconFor` bars on one line
- [ ] Host rules covered at the WebSocket + fake media-plane seam
