# 资料

决策理由在 ADR 里。这篇只给入口，不重复论证。

## ADR

- [ADR 0001](../../adr/0001-single-transport-webroom.md)。每个参会者一条 `RTCPeerConnection`，入会时协商一次。上行拒绝 simulcast。
- [ADR 0002](../../adr/0002-webroom-auth-boundary.md)。人数上限仍归信令服务。入会和 bind 的鉴权方式以 ADR 0010 为准。
- [ADR 0003](../../adr/0003-webroom-seat-source-resolution.md)。座位按 `(vhost, app, stream)` 查全局 `MediaSource`，不自建注册表。
- [ADR 0004](../../adr/0004-room-state-owned-by-signaling-service.md)。房间状态只在信令服务里。
- [ADR 0005](../../adr/0005-contiguous-mid-layout.md)。`mid` 从 0 连续编号，座位只看 `seat_id`。
- [ADR 0006](../../adr/0006-signaling-config-file.md)。信令服务只从 `sigConf.ini` 读配置，启动参数只有 `-c`。
- [ADR 0007](../../adr/0007-side-column-and-adaptive-grid.md)。左边网格，右边常驻栏。900px 以下收成抽屉。固定 320px 已被 ADR 0009 修订。
- [ADR 0008](../../adr/0008-room-password-owned-by-room.md)。口令属于 Room，不来自部署配置。
- [ADR 0009](../../adr/0009-sidebar-user-resizable.md)。侧栏宽度可拖，并记在 localStorage。
- [ADR 0010](../../adr/0010-webroom-join-auth-and-bind-secret.md)。入会走 `on_room_join`。座位绑定走 `CHECK_SECRET`。
- [ADR 0011](../../adr/0011-webroom-one-ring-reader-per-seat.md)。每个座位只挂一个 ring reader。
- [ADR 0012](../../adr/0012-webroom-hook-loopback-auth.md)。hook 正文限长 131072 字节。只认回环、不引入共享密钥已被 ADR 0013 取代。
- [ADR 0013](../../adr/0013-webroom-hook-secret.md)。分机 hook 用 hook secret。回环免检。密钥为空时仍只认回环。
- [ADR 0014](../../adr/0014-webroom-names.md)。类、插件键、页面文档、信令进程各用各的名字。
- [ADR 0015](../../adr/0015-webroom-screen-share.md)。屏幕共享按需再建一条短命第二传输；会议连接不重协商。单共享槽、Layout 尾部 Share Slot、整表保留 `share` 行、`.share` 流名与窄回滚。
- [ADR 0016](../../adr/0016-webroom-share-quality-tiers.md)。共享画质三档「高清 / 超清 / 原画」；原画不设分辨率封顶，采集只限帧率，推翻整屏 4K 收成 1080p 的旧取舍。

术语表是仓库根目录的 [GLOSSARY.md](../../../GLOSSARY.md)。

## 源码入口

- 媒体面传输是 `webrtc/WebRtcRoomPeer.h` 与 `webrtc/WebRtcRoomPeer.cpp`。插件注册在 `webrtc/WebRtcTransport.cpp` 的 `room_plugin`。
- HTTP 路由在 `server/WebApi.cpp`。`on_room_join` 的 HTTP hook 在 `server/WebHook.cpp`。
- 信令模块根是 `golang/signaling/`。线协议在 `internal/protocol`。Layout 在 `internal/layout`。房间与共享状态在 `internal/room`（`room.go`、`seat.go`、`share.go`）。HTTP 客户端在 `internal/media`。事务在 `internal/server`（含 `share_tx.go`）。
- 会议页在 `www/webroom/`。入口脚本是 `js/client.js`；共享画面的真全屏与缩放平移在 `js/share-view.js`。
- 配置模板是 `conf/config.ini` 和 `golang/signaling/conf/sigConf.ini`。

## 外部标准

- [RFC 8829](https://www.rfc-editor.org/rfc/rfc8829) 是 JSEP，规定一次 offer 和 answer 如何协商。
- [RFC 8843](https://www.rfc-editor.org/rfc/rfc8843) 是 BUNDLE。本会议的全部 m-line 共用一条传输。
- [RFC 8831](https://www.rfc-editor.org/rfc/rfc8831) 是 WebRTC DataChannel。聊天使用 negotiated channel，id 为 0。
