# WebSocket 信令

客户端连 `ws://<信令主机>/ws` 或 `wss://`。升级时不校验口令。口令在第一条 `join` 里。方法名和错误码的常量在 `golang/signaling/internal/protocol/protocol.go:14`。

每帧是一个 JSON 对象，用 `method` 自报类型。错误码全是字符串。

## 客户端发来的方法

| method | 成功时服务器做什么 | 失败时 |
| --- | --- | --- |
| `join` | `join_accept` | `join_reject`。口令正确且 `user_id` 已在房间里时不拒绝，改为 Takeover。`signaling.go:123` |
| `offer` | `answer`，然后 `seat_update` | `error` |
| `leave` | 无应答 | Host 正在录制时 `error` / `LEAVE_BLOCKED` |
| `transfer_host` | 给所有人 `seat_update` | `error` 只回给调用者。录制进行中是 `TRANSFER_BLOCKED`，其余照旧 |
| `publish_state` | 记下该 Member 的麦和摄像头开关，无应答，也不发 `seat_update` | `error` |
| `record_start` | `seat_update` | `error` |
| `record_stop` | `seat_update`。预览只出现在停止者那一帧的 `record_file` | `error` |
| `host_mute` | 给目标连接一帧 `host_mute`。不给调用者回执，也不广播 | `error` 只回给调用者 |
| `host_unmute` | 给目标连接一帧 `host_unmute`。同样不回执、不广播 | `error` 只回给调用者 |
| `ping` | `pong`。不要求已经入会 | 未知方法走 `error` |

未知 `method` 是 `INVALID_ARGUMENT`。不是合法 JSON 的帧也是 `INVALID_ARGUMENT`，`transaction_id` 为空，原因是 `message is not valid JSON`。

## 客户端帧的字段

字段都是扁平的，空值省略。定义在 `protocol.go:93`。

| 字段 | 谁读 |
| --- | --- |
| `method` | 分发 |
| `transaction_id` | 原样回到带这个头的应答。`leave` 不读它 |
| `room_id` | 只有 `join` |
| `user_id` | `join` 表示自己。`transfer_host`、`host_mute`、`host_unmute`、`record_start`、`record_stop` 表示目标 |
| `token` | 只有 `join`。这是 Room password，不是媒体面 secret |
| `sdp` | 只有 `offer` |
| `audio_muted`、`video_muted` | 只有 `publish_state`。缺任何一个都不是「未静音」 |
| `audio`、`video` | 只有 `host_mute` 和 `host_unmute`。两路都是 false 时拒绝，不当成清除 |

帧上没有 secret。

## 服务器发出的帧

公共头是 `method` 和可选的 `transaction_id`。

| method | 字段 |
| --- | --- |
| `join_accept` | `room_id`、`user_id`、`layout`、`ice_servers`。ICE 关闭时 `ice_servers` 是空数组 |
| `join_reject` | `code`、`reason` |
| `answer` | `sdp`、`transport_id`、`token`。`token` 是该 transport 的媒体面随机串，取自入会事务里已经保存的值，供 `webRoomInfo` 使用。它不是 `join` 上的房间口令。前端可以忽略。每张座位表都 bind 成功之后才发 |
| `error` | `code`、`reason` |
| `pong` | 只有头 |
| `host_mute`、`host_unmute` | `user_id`、`audio`、`video`。`false` 也会出现 |
| `seat_update` | 见下文。不带 `transaction_id` |

## 错误码

| code | 何时 |
| --- | --- |
| `ROOM_FULL` | 人数已经达到 `max_peers` |
| `DUPLICATE_USER` | `Join` 发现 `user_id` 已在。`handleJoin` 把它转成 Takeover，不作为这次 `join_reject` 送出。`protocol.go:46` |
| `INVALID_ARGUMENT` | id 不合法、创建房间时口令格式不对、同一连接第二次 `join`、未知方法、已经协商过再 `offer` |
| `AUTH_FAILED` | 房间已存在，token 缺失、错误或字符不合法。这三种共用原因 `room password is missing or incorrect` |
| `BAD_LAYOUT` | m-line 数量或 mid 集合与 Layout 不一致，或 application m-line 超过一条，或 application 的 mid 撞上 Layout |
| `BAD_DIRECTION` | 某条 Layout mid 的方向不一致。没有方向属性时按 `sendrecv` 解析，因而落在这个码上 |
| `ZLM_ERROR` | 协商、bind 或 answer 条数不对。Takeover 的重试预算用尽也是这个码 |
| `NOT_HOST` | 非 Host 做转让、禁止、恢复或录制 |
| `RECORDING_BUSY` | 房间里已经有一路录制 |
| `RECORDING_GATE` | 目标 Seat 尚未 `resolved`，或最近一次自报里麦和摄像头没有都开着 |
| `RECORDING_DISABLED` | 媒体面拒绝录制 |
| `LEAVE_BLOCKED` | Host 在录制进行中发了显式 `leave`。套接字断开不受这一条限制 |
| `TRANSFER_BLOCKED` | Host 在录制进行中转主持。一场录制只有 Host 能停，转走后原 Host 可以径直离开，录制就没人管了。停录后可再转 |
| `SERVER_RESTARTED` | 服务端主动告知，不回应任何请求：媒体面重启，`on_server_started` 清空了房间，这条连接入会的房间连同传输都没了。这帧 `error` 之后服务端关闭连接，原因是「媒体面已重启，请重新入会」，客户端回入会屏重新入会 |

创建房间时口令不是 4 到 32 位字母或数字，用 `INVALID_ARGUMENT`，原因是 `room password must be 4-32 letters or digits`。已有房间的口令问题一律 `AUTH_FAILED`。见 [ADR 0008](../../adr/0008-room-password-owned-by-room.md)。

## 入会检查顺序

`handleJoin` 然后 `Registry.Join`。`signaling.go:108`，`room.go:108`。

1. 这条连接已经入会。`INVALID_ARGUMENT`，原因 `connection has already joined a room`。
2. `room_id` 非空时必须匹配 `^[A-Za-z0-9_-]+$`，且不能含 `/`。空的 `room_id` 稍后生成，形如 `room-` 加 8 位十六进制。
3. `user_id` 非空，字符规则与房间名相同。
4. 房间已存在时，用常量时间比较口令。不匹配则 `AUTH_FAILED`，此时还没看人数。
5. 口令通过后，先看 `user_id` 是否已在，再看人数，再取 `1..max_peers` 里最小的空 Seat。第一位成为 Host。
6. 房间不存在时，先检查口令格式，再创建。创建者的 token 写成这间房的口令。

协商开始后，媒体面会再打一次 `on_room_join`。这一次不看口令，只看 `PublishGate`。未知房间、未登记的 `user_id`、人或已满，都拒绝。已经占着 Seat 的 Member 在满员时仍放行。hook 的 HTTP `code` 为 0 表示允许，业务拒绝是 `-400`。这不是 WebSocket 错误码。

## Layout

`join_accept.layout` 在入会时给出，之后不变。`golang/signaling/internal/layout/layout.go:19`。

`layout` 含 `mids` 和 `max_peers`。每个 mid 含：

| 字段 | 值 |
| --- | --- |
| `mid` | 从 `"0"` 连续的十进制字符串 |
| `kind` | `uplink`、`downlink` 或 `share` |
| `seat_id` | 上行与 Share Slot 是 JSON `null`。下行是座位号的十进制字符串 |
| `type` | `audio` 或 `video` |
| `direction` | 上行 `sendonly`，下行与 Share Slot `recvonly` |

生成顺序固定。`layout.go:62`

1. mid `"0"`，上行，音频，`sendonly`。
2. mid `"1"`，上行，视频，`sendonly`。
3. 座位 `1..max_peers` 里跳过自己的座位，按座位号升序。每个座位先视频后音频，都是 `recvonly`。
4. 尾部 Share Slot：先视频后音频，都是 `recvonly`，`seat_id` 为 `null`。

m-line 条数是 `2 * max_peers + 2`。自己的座位是 `1..max_peers` 里没有任何 m-line 点名的那个 `seat_id`；Share Slot 的 `seat_id` 是 `null`，不是 Seat，也不出现在 `seat_update.seats` 里。

`sdp.Lint` 在调用媒体面之前执行。`sdp.go:72`

- 最多一条 `m=application`。它的方向不检查。它的 mid 不能占用 Layout 的 mid。
- 去掉 application 之后，条数必须等于 Layout，mid 集合必须相同。
- 每条 Layout mid 的方向必须一致。
- 不检查 m-line 的先后顺序，也不检查 SDP 里的 `audio` / `video` 是否等于 Layout 的 `type`。

协商之后，answer 的 m-line 条数（含 application）必须等于 offer。少了是 `ZLM_ERROR`，不是 `BAD_LAYOUT`。不合格的 offer 不收回座位。这条连接的 `joined` 仍为真，可以再发一次 `offer`。已经拿到 `answer` 之后再发 `offer`，是 `INVALID_ARGUMENT`，原因 `connection has already negotiated`。

## seat_update

整份快照，不是增量。座位范围是 `1..max_peers`，不含接收者自己，按座位号升序。`seat_update_tx.go:25`

每个座位：

| 字段 | 含义 |
| --- | --- |
| `seat_id` | 十进制座位号 |
| `user_id` | Occupant。空座是 JSON `null` |
| `stream` | 有人时与 `user_id` 相同。服务器不用别的流名。空座是 `null` |
| `resolved` | 该 Occupant 的源是否已经登记。空座是 false |

帧上还有：

| 字段 | 含义 |
| --- | --- |
| `host_user_id` | 总是在 |
| `recording_user_id` | 正在录的 `user_id`。只出现在 Host 的这一帧上。没在录，或接收者不是 Host，就省略 |
| `seats` | 上表 |
| `record_file` | 只有 Host 在停止之后的那一帧里才有。含 `user_id`、`url`、`name`。`url` 形如 `/record/<token>`，没有查询串 |

发出时机是入会或 Takeover 的 bind 完成、`resolved` 翻转、离开、转让 Host、开始录制、停止录制。

## ping 与读超时

服务器不发 ping。任何一次成功读都会把读截止时间刷新为现在加上 `read_timeout_sec`。默认 75 秒。客户端什么都不发就会被断开，断开走和 `leave` 相同的清理。`ping` 不检查口令、房间或座位。

写截止时间是 5 秒，写在代码里，不是配置项。服务器不限制单帧字节数。
