# 排障与容量

日志先分清是哪一个进程。容量数字以当前代码和样本配置为准。没有单独的性能基准。

## 日志

信令服务的级别是 0 Trace 到 4 Error。一行的形状是 `YYYY-MM-DD HH:MM:SS.mmm L file:line msg`。文件在 `log/signaling/YYYY-MM-DD_NN.log`，不要和 MediaServer 的 `log/` 混放。

写文件不逐行 fsync，与媒体面 ZLToolKit FileChannel 的实际行为一致——它唯一的 flush 在 60 秒节流一次的文件检查里。代价是进程异常退出后文件末尾可能缺最后几行，还在页缓存里的内容不保证落盘。写文件失败会在 stderr 报一句 `signaling: log file: ...`（带底层错误与文件路径），同一串失败只报第一句防错误风暴，写成功后再失败会重新报。

排障时先看这些句：

- `hook on_room_join ... allow` 或 `deny`。畸形正文仍回 `code` 0，避免媒体面重试把入会拖死。
- `join rejected` 后面是 WebSocket 的 `reason`。
- `delete_webrtc failed`、`rebind ... failed`。离开和回滚会继续，座位仍会放开。
- `did not answer within` 表示媒体面在这次调用的预算内没有回包（控制面 10 秒、下载 300 秒），调用已按失败处理。
- `seat_update` 行里带有 reason、host 和 recording。
- `recording disabled` 表示媒体面没开录制。
- `shutdown: deadline exceeded` 表示 5 秒内还有会话没删完，进程放弃剩余会话并退出等待。

媒体面的 webroom 传输用 `WarnL`，没有单独的 webroom 分类。DataChannel 被丢掉时会写 `dropped`，原因包括不是 JSON 对象、没有 `kind`、聊天没有 `text`、状态帧缺了布尔、未知 `kind`，以及还没有上行环。没有上行环时，房间里谁都收不到这条 DataChannel 消息。

换源有两句。bind 差量是 `[seat=<id>] source_switch`。后来登记上来的另一颗源是 `[seat=<id>] reconcile source_switch`。

## 常见故障

入会按钮一直停在连接。信令服务没听 `sigConf.ini` 的 `http.addr`，或页面不是从信令服务打开的。10 秒后前端写「连接信令服务超时，请确认服务已启动后重试」。连接已经建立、但 10 秒内没有 `join_accept`，也是这一句；这 10 秒从连接建立重新计。

`AUTH_FAILED`，页面写「房间口令不正确」。已有房间的 token 缺失、错误、字符不对，都是这一句。创建房间时格式不对是另一句，`INVALID_ARGUMENT`。

`ROOM_FULL`。这间房的 Member 数已经达到 `max_peers`。Takeover 不受这一条限制。

offer 发出去连接直接断了，没有 JSON 错误。多半是 `[http] maxReqSize` 仍是代码默认的 `40960`。样本配置是 `131072`。超限时媒体面直接关掉连接，文案在日志里是 `http post content is too huge`，不回 HTTP 错误。`conf/config.ini:445`

`BAD_LAYOUT`。offer 的非 application m-line 数量或 mid 集合和 `join_accept.layout` 不一致，或 application m-line 超过一条。浏览器必须按 Layout 数组顺序建 transceiver，DataChannel 只能有一条。

`resolved` 一直是 false，Tile 停在「接入中」。`on_stream_changed` 没指到信令服务，或 `[hook] enable` 仍是 0。座位声明可以是 `bound=true`。源登记是另一件事。

`on_room_join` 返回拒绝，协商 `code` 为 `-400`。`PublishGate` 不认识这个 `app` / `stream`。流名必须是已经入会的 `user_id`。

bind 回 `-100`。`media.secret` 和媒体面 `[api] secret` 不一致。

bind 回 `-500`。`id` 不是 webroom 传输，或传输已经销毁。媒体面若刚重启，信令服务应已收到 `on_server_started` 并清空房间。没配这个 hook 时，旧 transport id 会一直失败。

媒体面进程假死——端口还在、请求收下、不回包。控制面调用 10 秒超时：offer 回一帧 `ZLM_ERROR`，帧里的 reason 形如 `negotiate: media plane did not answer within 10s`，页面只显示「视频服务出错，请稍后重试」，这句 reason 在信令日志和浏览器控制台里。查询参数 `secret`、`hook_secret` 的值在日志和控制台里都是 `redacted`。`record_start` / `record_stop` 同理，start 失败会清掉录制槽。入会本身不失败，`join_accept` 的 `ice_servers` 是空数组。录制文件下载 300 秒后对浏览器回 502。日志里同一句 reason 出现在 `join failed`、`record start`、`record file` 这些行里。

Host 点录制得到「录制功能未开启」。这是 `RECORDING_DISABLED`，不是静默成功。「对方尚未就绪」是 `RECORDING_GATE`。

Host 之前拿到的录制下载链接打不开了，回 404。链接发出起 24 小时过期；房间销毁——最后一人离开，或媒体面重启清房——后也随之回收。条目在下一次请求时删除，日志没有对应一行。

聊天发不出去，但能收。入会时音频轨和视频轨都没有。这是「从未上行」，不是会中把麦关掉。

## 容量与限制

| 项 | 值 | 出处 |
| --- | --- | --- |
| 每间房 Seat | `max_peers`，闭区间 2 到 9，默认 9 | `sigConf.ini` 与 `internal/config/config.go:69` |
| Layout 的 m-line | `2 * max_peers + 2`（含尾部 Share Slot 一对）。offer 可以再加 1 条 application | `internal/layout/layout.go:62` |
| offer 正文 | `[http] maxReqSize=131072`。代码默认 `40960` | `conf/config.ini:445` |
| `seat_update` 队列 | 每个 Member 64 帧。再满就断开这个人并离开 | `internal/server/outbox.go:24` |
| 口令 | 创建时 4 到 32 位字母或数字 | `internal/room/room.go` |
| 读空闲 | `read_timeout_sec`，默认 75，最小 1。服务器不发 ping | `sigConf.ini` |
| 写超时 | 5 秒，写死 | `internal/server/signaling.go` |
| 媒体面调用 | 控制面 10 秒，下载 300 秒 | `internal/media/media.go` |
| Takeover 重试 | 只针对 `already publishing`。间隔 100 毫秒，预算 2 秒 | `internal/server/takeover_tx.go` |
| 关闭等待 | 5 秒 | `internal/server/server.go` |
| 同时录制 | 每间房 1 路 | `internal/room` |
| 录制下载 token | 发出起 24 小时过期；房间销毁后回收，失效请求回 404 | `internal/server/record_tx.go` |
| DataChannel | SCTP 单消息上限 262144 字节。聊天文本的 2000 字上限在页面里 | `webrtc/WebRtcTransport.cpp` 创建 SCTP 处 |
| WebSocket 帧长 | 信令服务不设上限 | `internal/server/server.go` 的 Upgrader |
| 房间个数 | 不设上限 | `Registry.rooms` |

`[rtc]` 里的 `maxRtpCacheMS`、`nackMaxMS` 等是通用 WebRTC 队列，不是会议人数上限。

头文件 `webrtc/WebRtcRoomPeer.h` 与 [ADR 0003](../../adr/0003-webroom-seat-source-resolution.md) 一致：取源失败不失败这次 bind。参数不合法仍在改表之前失败，整次不生效。排障时见 [媒体面接口](../reference/media-plane-api.md)。

代码、配置和测试注释自己把理由写完，不引用文档路径或 ADR 编号。
