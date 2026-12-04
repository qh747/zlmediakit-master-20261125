# 06: Recording preview tray + download proxy

**What to build:** After Host stops a recording, a Sidebar bottom tray shows preview of that Member’s uplink MP4 and optional download. Browser never sees media-plane `secret`; Signaling proxies list/download. Copy states the file is one Member’s uplink, not a mixed room. Tray does not cover the tile grid.

**Blocked by:** 05

**Status:** ready-for-agent

- [ ] Stop recording opens Sidebar bottom tray with preview and download/close actions
- [ ] Download/list go through Signaling with server-held secret; client gets only a safe URL or proxied bytes
- [ ] UI copy clarifies single-Member uplink semantics
- [ ] Tiles remain unobstructed (no full-screen modal over the grid)
