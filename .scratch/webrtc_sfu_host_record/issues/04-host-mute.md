# 04: Host-mute (collaborative mic/camera disable)

**What to build:** Host disables a Member’s mic, camera, or both from the Tile hover rail via WebSocket (not a new DataChannel kind). Target replaces uplink with black canvas and/or silent audio, broadcasts `state`, and sees a temporary tip under the meeting title (theme colours, auto-dismiss, dismissible). Target may turn mic/camera back on from the dock. Non-Host mute attempts rejected.

**Blocked by:** 03

**Status:** resolved

- [x] Host can mute audio-only, video-only, or both; Signaling rejects non-Host mute
- [x] Target publishes black and/or silence via replaceTrack and updates `state`
- [x] Ephemeral tip under title: theme-consistent, auto-hides, closable; mute itself persists until self-restore
- [x] Target can self-restore by enabling mic/camera again
- [x] Mute authorization and relay covered at the WebSocket seam; tip/restore observable on the front-end seam

## Answer

Host 从 Tile 悬停轨用 WebSocket `host_mute` 静音他人的麦、摄或两者。非 Host 被拒绝。目标端 `replaceTrack` 成静音轨和/或黑画布，并用已有 DataChannel `state` 广播 `audio_muted` / `video_muted`。标题下临时提示用会议主题色，可关，会自动消失；禁麦本身保持到对方从底栏自己打开。

提交 `cb442e9b`。`go test ./internal/sfu/ ./internal/room/` 通过。`__sfuTestHostMute` 覆盖提示与自行恢复。没有邀请弹出层。已快进合入 `feature/webrtc-sfu-host-record`。
