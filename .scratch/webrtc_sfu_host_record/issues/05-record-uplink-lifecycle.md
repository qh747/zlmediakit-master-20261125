# 05: Uplink recording lifecycle

**What to build:** Host starts/stops a single Room recording of one Member’s uplink (including self) from the Tile hover rail. Gates: target present, Seat `resolved`, mic and camera both enabled in recent `state`, media recording available. While recording: canvas capsule, other record targets disabled, Host leave blocked with theme tip. Target leave stops recording. Media calls use server secret; failure when recording disabled surfaces a theme tip.

**Blocked by:** 03

**Status:** resolved

- [x] Only Host can start/stop; at most one recording per Room; self may be the target
- [x] Start refused when target unresolved or mic/camera not both enabled; refused when media recording disabled (visible tip)
- [x] Active recording shows capsule; Host leave refused until stop; target leave stops recording
- [x] Fake media plane (or media client tests) sees start/stop against the target’s MediaTuple
- [x] Non-Host has no usable start-record control

## Answer

Host 从 Tile 悬停轨对一名 Member（含自己）的上行做一路 MP4。非 Host 不能开始。同时最多一路。目标须在场、Seat `resolved`、最近状态里麦和摄都开着。媒体面关闭录制时有主题色提示。录制中画布有胶囊，其它录制入口不可用，Host 离开被拒绝并提示；目标离开会 `stopRecord`。secret 留在信令服务。

提交 `4d67f835`，与禁麦的合并是 `881ea19a`。合并后 `go test ./internal/sfu/ ./internal/media/ ./internal/room/ ./internal/config/` 通过。预览托盘留给 06。已快进合入 `feature/webrtc-sfu-host-record`。
