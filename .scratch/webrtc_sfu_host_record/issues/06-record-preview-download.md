# 06: Recording preview tray + download proxy

**What to build:** After Host stops a recording, a Sidebar bottom tray shows preview of that Member’s uplink MP4 and optional download. Browser never sees media-plane `secret`; Signaling proxies list/download. Copy states the file is one Member’s uplink, not a mixed room. Tray does not cover the tile grid.

**Blocked by:** 05

**Status:** resolved

- [x] Stop recording opens Sidebar bottom tray with preview and download/close actions
- [x] Download/list go through Signaling with server-held secret; client gets only a safe URL or proxied bytes
- [x] UI copy clarifies single-Member uplink semantics
- [x] Tiles remain unobstructed (no full-screen modal over the grid)

## Answer

Host 停录后，只有 Host 的 `seat_update` 带 `record_file`：成员 id、文件名，以及不含 query、不含 secret 的同源路径 `/record/<token>`。信令服务用这个 token 向媒体面 `getMP4RecordFile` / `downloadFile` 取字节。侧栏底部托盘播放该地址，可下载、可关闭；文案写明这是该成员的上行，不是整场混流。托盘在侧栏内，不盖窗格。新的录制开始时托盘关掉，胶囊与托盘不同时出现。

提交 `3079aa37`。`go test ./internal/sfu/ ./internal/media/ ./internal/fakeplane/ ./internal/room/` 通过。已快进合入 `feature/webrtc-sfu-host-record`。
