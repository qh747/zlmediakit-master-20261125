# webroom 的四套名字

媒体面那条连接叫 `WebRtcRoomPeer`：一个 Member 的 Uplink 加 Seat 表，不是 Member，也不是一间 Room。插件键和入会 hook 用 `room`（`type=room`、`on_room_join`），和 `push`、`play`、`talk` 一样是一个词。页面和文档用 `webroom`。Go 进程叫 `signaling`，因为这台信令服务以后还会加别的业务，不能用会议产品的名字当模块名。

## Considered Options

- **一个词干换到底**（`push_player` 或 `webroom` 覆盖类、插件键、目录和 Go 进程）：插件键会变得不像 `push` / `play` / `talk`，信令进程也被绑死在当前这一个业务上。否决。
- **保留 `type=sfu` 和旧 HTTP、旧 hook 作别名**：代码里继续留着要退役的词。否决。

## Consequences

- 已经部署、写着 `on_sfu_join=` 的配置要改成 `on_room_join`，否则入会闸门会当成没配置。
- 术语表里 Member 的禁用词 peer 仍然有效。`WebRtcRoomPeer` 只指这条媒体面连接。
