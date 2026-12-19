# WebSocket 信令

客户端连 `ws://<信令主机>/ws` 或 `wss://`。升级时不校验口令。口令在第一条 `join` 里。方法名和错误码的常量在 `golang/signaling/internal/protocol/protocol.go`。

每帧是一个 JSON 对象，用 `method` 自报类型。错误码全是字符串。

## 客户端发来的方法

| method | 成功时服务器做什么 | 失败时 |
| --- | --- | --- |
| `join` | `join_accept` | `join_reject`。口令正确且 `user_id` 已在房间里时不拒绝，改为 Takeover。`internal/server/signaling.go` 的 `handleJoin` |
| `offer` | `answer`，然后 `seat_update` | `error` |
| `leave` | 无应答。若离开者是当前共享者，同时删除会议传输与共享传输、清空共享槽并给其他人发不带 `share_user_id` 的 `seat_update` | Host 正在录制时 `error` / `LEAVE_BLOCKED` |
| `transfer_host` | 给所有人 `seat_update` | `error` 只回给调用者。录制进行中是 `TRANSFER_BLOCKED`，其余照旧 |
| `publish_state` | 记下该 Member 的麦和摄像头开关，无应答，也不发 `seat_update` | `error` |
| `record_start` | `seat_update`。可选 `share: true` 把唯一的录制槽指向当前 Share Source；否则指向 `user_id` 那个 Member 的上行 | `error`。非 Host `NOT_HOST`；槽已占用（无论录 Uplink 还是 Share）`RECORDING_BUSY`；录 Uplink 时目标未解析、未上报或麦/摄像头未全开，录 Share 时房间没有 Share 或 `share_resolved` 不为 true，都是 `RECORDING_GATE`；媒体面拒绝 `RECORDING_DISABLED` / `ZLM_ERROR` |
| `record_stop` | `seat_update`。按槽里的目标种类停掉 `user_id` 的 Uplink 或 `<user_id>.share` 那一路 Share 录制，预览只出现在 Host 那一帧的 `record_file` | `error` |
| `host_mute` | 给目标连接一帧 `host_mute`。不给调用者回执，也不广播 | `error` 只回给调用者 |
| `host_unmute` | 给目标连接一帧 `host_unmute`。同样不回执、不广播 | `error` 只回给调用者 |
| `host_share_stop` | 给当前共享者的连接一帧 `host_share_stop`。不保存、不广播、不改 Room 槽位、不调用媒体面；目标端自己结束后发 `share_stop` 才清槽并广播 | `error` 只回给调用者：未入会、目标连接找不到，或 Host 指向自己且自己正在共享 `INVALID_ARGUMENT`（reason 说明使用自己的停止共享），不是 Host `NOT_HOST`，没人共享或目标不是当前共享者 `NOT_SHARING` |
| `share_start` | `share_answer`，然后给全房间 `seat_update`。开始共享连接，失败只收窄到这一路 | `error`：未入会或未协商 `INVALID_ARGUMENT`，槽已占 `SHARE_BUSY`，共享 offer 形状 `BAD_LAYOUT`/`BAD_DIRECTION`，媒体面失败 `ZLM_ERROR` |
| `share_stop` | 无应答；删除共享传输、重绑整表并广播 `seat_update` | `error`：不是当前共享者 `NOT_SHARING`，未入会 `INVALID_ARGUMENT` |
| `ping` | `pong`。不要求已经入会 | 未知方法走 `error` |

未知 `method` 是 `INVALID_ARGUMENT`。不是合法 JSON 的帧也是 `INVALID_ARGUMENT`，`transaction_id` 为空，原因是 `message is not valid JSON`。

## 客户端帧的字段

字段都是扁平的，空值省略。定义在 `protocol.go` 的 `ClientMessage`。

| 字段 | 谁读 |
| --- | --- |
| `method` | 分发 |
| `transaction_id` | 原样回到带这个头的应答。`leave` 不读它。`share_start`、`share_stop` 的失败按它回显；共享事务的错误帧靠它与主连接错误区分 |
| `room_id` | 只有 `join` |
| `user_id` | `join` 表示自己。`transfer_host`、`host_mute`、`host_unmute`、`host_share_stop`、`record_start`、`record_stop` 表示目标；`record_start` 带 `share: true` 时被忽略，目标固定为当前共享者 |
| `token` | 只有 `join`。这是 Room password，不是媒体面 secret |
| `sdp` | `offer` 是会议连接 offer；`share_start` 是共享连接 offer |
| `share` | 只有 `record_start`。`true` 表示录当前 Share Source；省略或 `false` 表示录 `user_id` 的 Uplink。其他方法忽略它 |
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
| `share_answer` | `sdp`、`transport_id`、`token`，形状与 `answer` 相同，回显 `share_start` 的 `transaction_id`。只在共享传输协商成功、凭据记下且全员整表 bind 完成后发。随后发 `seat_update` |
| `error` | `code`、`reason` |
| `pong` | 只有头 |
| `host_mute`、`host_unmute` | `user_id`、`audio`、`video`。`false` 也会出现 |
| `host_share_stop` | 只定向给目标连接：`user_id` 是目标共享者，回显请求的 `transaction_id`。不带其他字段 |
| `seat_update` | 见下文。不带 `transaction_id` |

## 错误码

| code | 何时 |
| --- | --- |
| `ROOM_FULL` | 人数已经达到 `max_peers` |
| `DUPLICATE_USER` | `Join` 发现 `user_id` 已在。`handleJoin` 把它转成 Takeover，不作为这次 `join_reject` 送出。`protocol.go` 的 `ErrCodeDuplicateUser` |
| `INVALID_ARGUMENT` | id 不合法、创建房间时口令格式不对、同一连接第二次 `join`、未知方法、已经协商过再 `offer`、`share_start` 时还没入会或会议连接还没协商完、`share_stop` 或 `host_share_stop` 时还没入会、`host_share_stop` 找不到目标连接或 Host 指向自己且自己正在共享 |
| `AUTH_FAILED` | 房间已存在，token 缺失、错误或字符不合法。这三种共用原因 `room password is missing or incorrect` |
| `BAD_LAYOUT` | 会议 offer 的 m-line 数量或 mid 集合与 Layout 不一致，或 application m-line 超过一条，或 application 的 mid 撞上 Layout；共享 offer 不是恰好一条视频加零或一条音频、出现其他类型、application 超过一条、mid 不从 0 连续或 application 的 mid 撞上媒体 mid |
| `BAD_DIRECTION` | 某条 Layout mid 的方向与会议 offer 不一致，或共享 offer 的媒体 m-line 不是 `sendonly`。没有方向属性时按 `sendrecv` 解析，因而落在这个码上 |
| `ZLM_ERROR` | 会议或共享的协商、bind、answer 条数不对，或 Takeover 的重试预算用尽 |
| `SHARE_BUSY` | 房间已有一路共享，又收到一次 `share_start`；包括当前共享者自己重复开始。先于 `BAD_LAYOUT`/`BAD_DIRECTION` 判定，不触达媒体面，会议状态、原共享与所有人的摄像头/麦克风不变 |
| `NOT_SHARING` | 当前共享者之外的人发 `share_stop`，`host_share_stop` 的目标不是当前共享者（包括 Host 指向自己而自己没在共享），或房间里没有共享 |
| `NOT_HOST` | 非 Host 做转让、禁止、恢复、停止别人的共享（`host_share_stop`）或录制 |
| `RECORDING_BUSY` | 房间里已经有一路录制；录 Uplink 或录 Share 都算占用 |
| `RECORDING_GATE` | 录 Uplink：目标 Seat 尚未 `resolved`，或最近一次自报里麦和摄像头没有都开着。录 Share：房间没有当前共享者，或 Share Source 的 `share_resolved` 还不是 true；录 Share 不看共享者的麦、摄像头或 Seat 解析 |
| `RECORDING_DISABLED` | 媒体面拒绝录制 |
| `LEAVE_BLOCKED` | Host 在录制进行中发了显式 `leave`，录的是 Uplink 还是 Share 都拦。套接字断开不受这一条限制 |
| `TRANSFER_BLOCKED` | Host 在录制进行中转主持，录的是 Uplink 还是 Share 都拦。一场录制只有 Host 能停，转走后原 Host 可以径直离开，录制就没人管了。停录后可再转 |
| `SERVER_RESTARTED` | 服务端主动告知，不回应任何请求：媒体面重启，`on_server_started` 清空了房间，这条连接入会的房间连同传输都没了。这帧 `error` 之后服务端关闭连接，原因是「媒体面已重启，请重新入会」，客户端回入会屏重新入会 |

创建房间时口令不是 4 到 32 位字母或数字，用 `INVALID_ARGUMENT`，原因是 `room password must be 4-32 letters or digits`。已有房间的口令问题一律 `AUTH_FAILED`。见 [ADR 0008](../../adr/0008-room-password-owned-by-room.md)。

## 入会检查顺序

`handleJoin` 然后 `Registry.Join`（`internal/server/signaling.go` 的 `handleJoin`，`internal/room/room.go` 的 `Registry.Join`）。

1. 这条连接已经入会。`INVALID_ARGUMENT`，原因 `connection has already joined a room`。
2. `room_id` 非空时必须匹配 `^[A-Za-z0-9_-]+$`，且不能含 `/`。空的 `room_id` 稍后生成，形如 `room-` 加 8 位十六进制。
3. `user_id` 非空，字符规则与房间名相同。
4. 房间已存在时，用常量时间比较口令。不匹配则 `AUTH_FAILED`，此时还没看人数。
5. 口令通过后，先看 `user_id` 是否已在，再看人数，再取 `1..max_peers` 里最小的空 Seat。第一位成为 Host。
6. 房间不存在时，先检查口令格式，再创建。创建者的 token 写成这间房的口令。

协商开始后，媒体面会再打一次 `on_room_join`。这一次不看口令，只看 `PublishGate`。放行的流名只有两种：已声明 Member 自己的 `user_id`，以及当前占着共享槽且仍在这间 Room 里的 Member 的 `<user_id>.share`。未知房间、未登记的 `user_id`、不是当前共享者的 `.share`，以及已满且没有空位的房间，都拒绝。已经占着 Seat 的 Member 在满员时仍放行；当前共享者的 `.share` 在满员时也放行，其他 Member 的 `.share` 一律拒绝。`share_start` 在向媒体面协商之前就占住槽，所以协商中途的 `on_room_join` 会放行占槽者的 `.share`，后到的开始请求在槽上就拿到 `SHARE_BUSY`、不会走到这条 hook。`user_id` 的合法字符集不含点，所以 `.share` 冒充不了任何 Member。hook 的 HTTP `code` 为 0 表示允许，业务拒绝是 `-400`。这不是 WebSocket 错误码。

## Layout

`join_accept.layout` 在入会时给出，之后不变。`golang/signaling/internal/layout/layout.go` 的 `Layout`。

`layout` 含 `mids` 和 `max_peers`。每个 mid 含：

| 字段 | 值 |
| --- | --- |
| `mid` | 从 `"0"` 连续的十进制字符串 |
| `kind` | `uplink`、`downlink` 或 `share` |
| `seat_id` | 上行与 Share Slot 是 JSON `null`。下行是座位号的十进制字符串 |
| `type` | `audio` 或 `video` |
| `direction` | 上行 `sendonly`，下行与 Share Slot `recvonly` |

生成顺序固定。`layout.Build`

1. mid `"0"`，上行，音频，`sendonly`。
2. mid `"1"`，上行，视频，`sendonly`。
3. 座位 `1..max_peers` 里跳过自己的座位，按座位号升序。每个座位先视频后音频，都是 `recvonly`。
4. 尾部 Share Slot：先视频后音频，都是 `recvonly`，`seat_id` 为 `null`。

m-line 条数是 `2 * max_peers + 2`。自己的座位是 `1..max_peers` 里没有任何 m-line 点名的那个 `seat_id`；Share Slot 的 `seat_id` 是 `null`，不是 Seat，也不出现在 `seat_update.seats` 里。

`sdp.Lint` 在调用媒体面之前执行（`internal/sdp/sdp.go` 的 `Lint`）

- 最多一条 `m=application`。它的方向不检查。它的 mid 不能占用 Layout 的 mid。
- 去掉 application 之后，条数必须等于 Layout，mid 集合必须相同。
- 每条 Layout mid 的方向必须一致。
- 不检查 m-line 的先后顺序，也不检查 SDP 里的 `audio` / `video` 是否等于 Layout 的 `type`。

协商之后，answer 的 m-line 条数（含 application）必须等于 offer。少了是 `ZLM_ERROR`，不是 `BAD_LAYOUT`。不合格的 offer 不收回座位。这条连接的 `joined` 仍为真，可以再发一次 `offer`。已经拿到 `answer` 之后再发 `offer`，是 `INVALID_ARGUMENT`，原因 `connection has already negotiated`。

### 共享 offer 的 lint 与协商

`share_start.sdp` 与会议 Layout 无关，走单独一条 lint（`sdp.LintShare`），也在调用媒体面之前执行：

- 恰好一条 `video` 和零条或一条 `audio`，都必须是 `sendonly`。
- 最多一条 `m=application`；它的方向不检查，mid 不得与媒体 section 撞。
- 非 application 的媒体 section 按出现顺序 mid 从 `"0"` 连续（`video` 是 `"0"`，有 `audio` 时是 `"1"`）；出现其他媒体类型、数量不对或 mid 有洞/重复都是 `BAD_LAYOUT`。
- 方向不对是 `BAD_DIRECTION`。

形状检查不过时不碰媒体面，刚占的槽放回。通过后向媒体面协商 `stream=<user_id>.share`；answer 的 m-line 总条数必须和 offer 相同，不等按 `ZLM_ERROR` 处理：删掉这次新建的共享传输、放回槽、会议传输不动。共享连接没有 DataChannel，客户端仍不会为它新建第二条 WebSocket。

## Share

一个 Room 同时至多一路共享。开始顺序是：确认调用者已经入会且会议连接已经协商完成（否则 `INVALID_ARGUMENT`，不占槽、不触达媒体面），在 Room 锁下占住共享槽（占槽前已有共享，包括自己重复开始，返回 `SHARE_BUSY`；槽忙先于 offer 形状检查），做共享 offer lint，再向媒体面协商 `<user_id>.share`，成功才保存共享传输凭据、给每个有传输的 Member 重绑整表、回 `share_answer`，最后广播带 `share_user_id` 的 `seat_update`。占槽在协商之前，所以后到的开始请求在槽上就被拒绝，媒体面的 `on_room_join` 也只放行占槽者的 `.share`；`SHARE_BUSY` 不改变会议连接、摄像头/麦克风、原有 publish 状态，也不破坏已在进行的共享。共享开始/停止都不产生会议连接的新 offer/answer。

整表绑定末尾的 `seat_id:"share"` 行：无共享或接收者是共享者本人时为空声明；有共享时其他 Member 的 `row.rtp_id` 和 `row.stream` 都是 `<共享者 user_id>.share`。共享者自己的观看连接因此不订阅自己的 Share Source。入会 offer 的整表绑定、提交与失败回滚和共享开始/停止/回滚在同一按 Room 的共享迁移锁内串行；绑定前在锁内按当前 Room 状态重算整表，协商前抓到的共享行不会写回。共享开始后才入会的人因此拿到当前共享行，无需再协商会议连接。

成功后 Room 记住当前共享者、Share 是否就绪、该 Member 的共享传输凭据，以及录制槽是否正指向这路 Share（`recordingShare`）。`share_stop` 只有当前共享者能发；不是当前共享者（含没人共享）返回 `NOT_SHARING`。成功无直接应答：尽力删共享传输、把每个有传输的 Member 重绑回空共享行、广播 `seat_update`。若录制槽正指向这路 Share，服务端先 `stopRecord(<sharer>.share)` 再删共享传输，停录后的 `record_file` 交给仍在的 Host（Host 自己就是共享者且仍在房里时也交给他）；其他人只看到共享与录制字段清空，拿不到文件。

Host 可以用 `host_share_stop {user_id}` 停掉别人正在进行的 Share。校验顺序：调用者已入会（否则 `INVALID_ARGUMENT`）；是当前 Host（否则 `NOT_HOST`，reason 含 `share`）；目标 `user_id` 非空且是当前共享者，房间确实有一路共享（否则 `NOT_SHARING`）；目标连接存在（否则 `INVALID_ARGUMENT`）。校验通过后只在目标那条 WebSocket 上写一帧 `host_share_stop {user_id, transaction_id}`：不给调用者回执，不保存，不广播，不调用媒体面，也不改 Room 槽位或快照。目标端只处理指名自己的帧（缺 `user_id`、别人的或伪造的 `user_id` 忽略），收到后自行停止共享并发 `share_stop`；服务端到收到 `share_stop` 时才清槽、重绑并广播 `seat_update`。目标端不在共享时收到帧安全忽略；目标不理睬中继时槽位与录制留到对方离开或捕获轨道结束（与 Host-muted 同理）。若录制槽正指向这路 Share，同样到 `handleShareStop` 那一步先停录并把预览交给仍在的 Host，中继本身不碰录制槽。Host 指向自己且自己正是当前共享者时被明确拒绝：`INVALID_ARGUMENT`，reason 说明使用自己的停止共享结束自己的共享，不中继、不改槽位；Host 指向自己而自己没在共享则是 `NOT_SHARING`。Host 的 `host_mute` / `host_unmute` 只作用于会议上行，不影响 Share，也不能代替 `host_share_stop`。

失败收窄：lint 失败只放回槽（若录制槽正指着这次占槽者的 Share Source，同时清录制槽、先停录并把清空后的快照与 Host 预览广播出去）；协商失败、answer 条数不符或绑定失败删除这次新建的共享传输、放回槽并（绑定失败或整表写过时）把已经写过的整表重绑回空共享行，不能留下指向失败共享的 `share` 行；录制槽若正指向被放回的 Share 也同样先停录再删共享传输并交预览。回报 `ZLM_ERROR` 给请求者，其他人收到回滚后的表。会议传输与既有座位行不受影响。共享槽用代数标识每一次占槽，旧请求的回滚不会清掉并发期间别人建立的共享，也不会删除别人的共享传输。同一 Room 的共享状态迁移、整表重绑与入会 offer 的整表绑定/提交/失败回滚按顺序生效：停止或回滚的旧绑定不会落在后来开始的共享新绑定之后，回滚后的空共享行不会盖过新共享的 `share` 行，入会 offer 也不会把协商期间已过期或已删掉的共享行写回。被同 `user_id` 的 Takeover 顶掉的旧开始回滚时，回滚快照也送给接管后的新连接。

共享者离开或断线时，离开路径与 Takeover 都会删掉会议传输和共享传输、清空共享槽、`share_resolved` 与该 Member 的共享凭据。共享者显式 `leave` 与 WebSocket 断开走同一条离开路径：剩余 Member 的整表重绑回空 `share` 行，随后收到不带 `share_user_id`、`share_resolved` 为 false 的 `seat_update`，槽位空闲可供其他人重新 `share_start`。若录制槽正指向这路 Share，离开路径先 `stopRecord(<sharer>.share)` 再删两条传输；共享者离开且 Host 还在时预览交给还在的 Host。若离开的是 Host 本人（无论是否共享者），停录、清槽，文件不交给下一位 Host。若共享者也是 Host，Host 按加入顺序交给下一位，录制拦截、停录与预览语义按上一句处理；最后一人离开时 Room 连同共享状态销毁，没有可重绑的人也照样删除两条传输。`RollbackJoin` 移除 Member 走同一份共享清理。

Takeover 在 `DeposeWithShare` 时同时没收会议传输与共享传输凭据、清空共享槽与 `share_resolved`、递增共享代数；若录制槽正指向被接管者的 Share，同时清掉录制槽并在删共享传输之前 `stopRecord(<sharer>.share)`。实际清掉活动 Share 时不等新连接 offer：立即在同一共享迁移锁内把剩余有传输 Member 的整表重绑为空 `share` 行，并向剩余成员广播不带 `share_user_id`、`share_resolved` 为 false 的 `seat_update`。被接管者不是 Host 时，预览随这次广播直接交给仍在线的 Host；被接管者就是 Host 时，预览记在新连接上，等新连接 offer 绑定完成后随它自己的初始表收下。两条 `delete_webrtc` 都在新协商之前发出。新连接从空 `share` 行重新协商绑定，其他 Member 已收到即时更新；若这次接管已经清掉并广播了活动 Share，新连接 offer 成功后只向新连接发自己的初始表，不重复广播和预览。若被接管者没有活动共享或录制，保持原有通知一次的行为。新页面不会自动开始共享；新连接不发 offer 或 offer 失败时，其他成员的空 Share 更新与仍在线的 Host 预览已经落地。旧连接在 `DeposeWithShare` 之后迟到的 `leave`、`share_stop`、`share_start` 与错误都不能停掉新连接之后建立的共享或改动新连接；Host 与加入顺序保留不变。

媒体面重启时 `on_server_started` 清空全部 Room，Share 状态与共享槽随 Room 一起消失，旧 `.share` 的发布准入也变为未知房间拒绝；旧连接先收到 `SERVER_RESTARTED` 再被关闭。

## 录制

一间 Room 只有一路录制。`record_start` 先看调用者是 Host（否则 `NOT_HOST`），再看槽是否已占（否则 `RECORDING_BUSY`，无论请求录 Uplink 还是 Share，都不换目标）。然后分两种目标：

- `share` 省略或 false：目标是 `user_id` 的 Member，必须 Seat 已 `resolved`，且最近一次自报里麦和摄像头都开着，否则 `RECORDING_GATE`。录制流名是 `<user_id>`。
- `share: true`：目标是当前共享者，忽略帧里的 `user_id`；要求 `share_user_id` 存在且 `share_resolved` 为 true，否则 `RECORDING_GATE`。不检查共享者的麦、摄像头或 Seat 解析。录制流名是 `<user_id>.share`。

`startRecord` 使用 `type=1`。媒体面拒绝时放掉刚预留的槽；媒体面 `RECORDING_DISABLED` 映射到同名错误码。`startRecord` 在房间锁外飞行，落地后复核槽里仍是同一目标且同一目标种类；失配就立即 `stopRecord` 刚开的流并回 `ZLM_ERROR`，不广播录制。成功广播的 `seat_update` 里 `recording_user_id` 指向目标（录 Share 时是共享者 `user_id`），`recording_share: true` 只在 Host 帧的 Share 录制里出现；非 Host 帧两字段都没有。

`record_stop` 由 Host 发，`user_id` 可省略或必须是当前目标。服务端按槽里的目标种类停 `<user_id>` 或 `<user_id>.share`，成功后清槽并把 `record_file` 交给 Host；媒体面失败保留槽。只有 Host 知道录制，其他 Member 的 `seat_update` 不带 `recording_user_id`、`recording_share` 或 `record_file`。

Share 以任何方式结束（共享者 `share_stop`、Host 停掉后目标发回 `share_stop`、共享者离开或断线、Takeover、共享开始窄回滚）且槽正指向这路 Share 时，服务端先 `stopRecord(<sharer>.share)` 再删共享传输并清槽，停录后的 `record_file` 交给仍在的 Host；Host 自己离开时不交给下一位；Host 自身 Takeover 算 Host 仍在。离开拦截与转让主持拦截都看槽是否被占用，与目标种类无关；显式 `leave` / `transfer_host` 的拒绝码分别是 `LEAVE_BLOCKED` / `TRANSFER_BLOCKED`。

## seat_update

整份快照，不是增量。座位范围是 `1..max_peers`，不含接收者自己，按座位号升序。`internal/server/seat_update_tx.go` 的 `seatUpdateMessage`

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
| `recording_user_id` | 正在录的目标 `user_id`：录 Uplink 时是 Member，录 Share 时是当前共享者。只出现在 Host 的这一帧上。没在录，或接收者不是 Host，就省略 |
| `recording_share` | 只在 Host 且录制槽指向当前 Share Source 时出现，值为 true。非 Host 的帧与录 Uplink 时省略；缺省或 false 表示录的是 Uplink |
| `share_user_id` | 当前共享者的 `user_id`。所有接收者都能看到；没有共享时省略 |
| `share_resolved` | Share Source 是否已经登记。总是出现 |
| `seats` | 上表 |
| `record_file` | 只有 Host 在停止之后的那一帧里才有。含 `user_id`、`url`、`name`；录 Share 时 `user_id` 是共享者 `user_id`。`url` 形如 `/record/<token>`，没有查询串。其他 Member 的帧永远不带它 |

Share Slot 不是 Seat，不出现在 `seats` 里。`share_resolved` 只由以 `.share` 结尾的流事件翻转，而且只有当前共享者的 `<user_id>.share` 能翻转它；它不改该 Member 的 `resolved`（Seat Resolution）。旧共享迟到的 `.share` 注销事件不会改新共享的标志。

发出时机是入会或 Takeover 的 bind 完成、接管清掉活动共享（立即广播，不等新连接 offer）、`resolved` 翻转、离开、转让 Host、开始录制、停止录制、共享开始、共享停止、共享开始回滚连带停录、共享结束或 Takeover 清掉共享并连带停录，以及 Share Source 的 `.share` 流注册或注销导致 `share_resolved` 翻转。共享者离开或被 Takeover 时 `share_user_id` 省略且 `share_resolved` 为 false。`record_start` 失败或 `record_stop` 失败不改快照，不广播（共享结束连带停录时 `handleShareStop` 或回滚仍广播清空后的快照）。

## ping 与读超时

服务器不发 ping。任何一次成功读都会把读截止时间刷新为现在加上 `read_timeout_sec`。默认 75 秒。客户端什么都不发就会被断开，断开走和 `leave` 相同的清理。`ping` 不检查口令、房间或座位。

写截止时间是 5 秒，写在代码里，不是配置项。服务器不限制单帧字节数。
