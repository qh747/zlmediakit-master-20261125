# 信令服务内部分层

模块是 `github.com/qh747/zlmediakit-master-20261125/golang/signaling`。进程从 `main.go` 读配置、起日志，然后 `server.Serve`。房间状态只活在这个进程里。见 [ADR 0004](../../adr/0004-room-state-owned-by-signaling-service.md)。

| 路径 | 做什么 |
| --- | --- |
| `internal/protocol` | 方法名、信封、错误码。没有行为 |
| `internal/layout` | 入会时发出的那份 m-line 清单，含尾部 Share Slot |
| `internal/sdp` | 解析 m-line，并在调用媒体面之前 lint 会议 offer 与共享 offer |
| `internal/room` | Room、Member、Seat、共享槽、口令、Host、录制槽。不做 I/O |
| `internal/media` | 对媒体面的 HTTP 客户端。控制面 10 秒、下载 300 秒预算，超时按失败返回 |
| `internal/server` | WebSocket、事务（含共享事务）、hook、静态文件、`/record/` |
| `internal/config` | 只从 `-c` 指向的 ini 读配置 |
| `internal/logger` | 标准错误和 `log/signaling` 下的按日切片 |
| `internal/fakeplane`、`internal/testkit`、`test/e2e` | 测试。生产代码不引用 `testkit` |

同一源上的路由在 `internal/server/server.go` 的 `handler`。`/ws`、三条 `/hook/on_*`、占位的 `/hook/`（404）、`/record/`，以及 `signaling.www` 的静态文件。`/`、`.html`、`.js`、`.css` 带 `Cache-Control: no-cache`。

线协议的字段表在 [信令协议](../reference/signaling-protocol.md)。

## join

`handleJoin` 在 offer 之前就把 Member 放进房间。`internal/server/signaling.go` 的 `handleJoin`。

`handleOffer` 再做这些事。

1. 还没入会，或这条连接已经协商过，就拒绝。
2. 在两把房间锁里取 Layout 和计划。新来的人排第一张。其他已经有 transport id 的 Member 按座位号跟在后面。还没有传输的人跳过。计划里的 Layout 尾部带 Share Slot 一对；这里的绑定计划只用于取 Layout 做 lint，真正整表绑定在协商后按锁内最新状态重算。
3. `sdp.Lint`。失败则回 `error`，不调用媒体面，座位留着，可以再发一次 offer。
4. `POST /index/api/webrtc?type=room`。`app` 是房间 id，`stream` 是 `user_id`。
5. answer 的 m-line 条数必须和 offer 相同，application 也算。
6. 拿到该 Room 的共享迁移锁后，再在 Room 锁下重算整表计划：新来者排第一，其他仍有 transport id 的 Member 按座位号跟在后面；每张整表末尾含保留的 `share` 行，有共享时非共享者指向当前共享者的 `<user_id>.share`，共享者自己仍是空声明。逐张 bind，`resolved=false` 不是失败。
7. 全部 bind 成功后才 `CommitTransport`，置 `negotiated`，放开共享迁移锁，写 `answer`，再 `publishSeatTables`。进入的人先拿到自己的表，并且不进随后那一轮广播；接管清空共享时如果其他成员已经收到即时更新，这里只发新连接自己的表。

任一步媒体调用失败，`failJoin` 在同一把共享迁移锁内尽力删掉刚得到的传输，把新 Member 移出房间。若这是最后一人，房间删除。其余仍有传输的人按当前 Room 状态的整表再 bind 一次。然后清掉这条连接的 `joined` 和 `negotiated`，让它还能再 `join`。调用者收到 `ZLM_ERROR`。

## share

共享状态在 `Room` 锁下：`shareUserID`、`shareResolved`、`shareGen`，以及录制槽的 `recordingUserID` / `recordingShare`；`Member` 在会议传输凭据之外另存 `ShareTransportID` / `ShareToken`；`Snapshot` 带 `ShareUserID`、`ShareResolved` 与 `RecordingShare`。`shareGen` 在共享槽每次变化时递增，用来识别锁外飞行的旧开始请求。共享状态变化同时结束录制时，Room 通过 `ShareTransition.StoppedRecording`、`DeposeResult.StoppedRecording` 或 `LeaveEvent.StopRecordShare` 把要停的目标与是否交预览带出锁外；`DeposeResult.ShareTransition` 在接管清掉共享槽时同时带出清空后的快照与剩余有传输 Member 的空共享整表重绑计划。

`handleShareStart`：

1. 要求这条连接已经 `joined` 且 `negotiated`（两者在同一 `session.mu` 临界区读取），否则 `INVALID_ARGUMENT`，不占槽、不碰媒体面。
2. `ClaimShare` 在 Room 锁下占槽并返回本轮代数；已有共享（包括调用者自己重复开始）是 `SHARE_BUSY`，先于 offer 形状检查，不触达媒体面。槽先占再协商，因此 `PublishGate` 只放行占槽者的 `.share`，后到者在槽上就被拒。
3. `sdp.LintShare`：恰好一条视频 sendonly、零或一条音频 sendonly、最多一条 application，非 application 的 mid 从 `"0"` 连续；形状错 `BAD_LAYOUT`，方向错 `BAD_DIRECTION`。失败只 `ReleaseShareClaim` 放回仍归本轮代数的槽，不调用媒体面；槽正指着这次占槽者的 Share Source 录制时（例如 `share_resolved` 被迟到事件翻过），同时清录制槽、先停录并把清空后的快照与 Host 预览广播出去。
4. `media.Negotiate(roomID, userID+".share", offer)`。失败收窄回滚：`RollbackShareStartState` 同时返回回滚前的就绪标志，清掉仍归本轮代数的槽与凭据，回 `ZLM_ERROR`；没有写过整表且共享此前未就绪时不重绑；槽正指着这路 Share 录制时一并返回 `StoppedRecording`，先停录并交预览。
5. 复核 answer 与 offer 的 m-line 条数相等，不等同样回滚并删掉这时新建的共享传输。
6. 拿到该 Room 的共享迁移锁后，在 `session.mu` 临界区里复核连接未被接管或离开，再 `CommitShare` 复核共享槽仍归本轮代数，记下共享凭据并生成每个有传输 Member 的整表绑定；槽已易主或连接已死就只删自己刚建的传输。
7. 逐张 bind 整表。任一失败（媒体面可能已写进部分传输）走 `failShareStart(restore=true)`：先 `RollbackShareStartState` 清槽和凭据，若录制槽正指着这路 Share 先停录并准备预览，再删共享传输、把恢复后的空共享行整表重绑、回 `ZLM_ERROR`；有连带停录时把清空后的快照（Host 那一帧带 `record_file`）推给所有人，否则按下面的回滚规则推给除仍登记请求者之外的人。
8. 全部 bind 成功后再复核一次会话与槽归属；此时若连接已被接管或离开，或槽已不再属于本轮，按「整表已经写过」回滚：删共享传输、清槽与凭据、把空共享行整表重绑并广播回滚快照。回滚快照只在请求者仍是当前登记的会话时排除它；同 `user_id` 的接管顶掉旧连接后，新连接也收到空共享快照。
9. 通过复核后写 `share_answer`（回显 `share_start` 的 `transaction_id`），再 `broadcastSeatUpdate`。

`handleShareStop` 要求已入会，拿到该 Room 的共享迁移锁后，Room 锁下 `StopShare` 只接受当前共享者，否则 `NOT_SHARING`。清槽、就绪标志与该 Member 的共享凭据后，若录制槽正指向这路 Share 则同时清掉录制槽并返回 `StoppedRecording`；释放 Room 锁后先按它 `stopRecord(<shared>.share)` 并在需要预览时列文件，再删除共享传输（失败只记日志），把所有有传输的 Member 重绑回空共享行并广播 `seat_update`（`broadcastSeatUpdateExceptNote` 把 `record_file` 只放进 Host 的帧）；成功没有直接应答帧。共享停止尝试进行期间收到自己的旧 `share_user_id` 快照由前端忽略，服务端不保存共享代数到线上帧。

每个 Room 的共享状态迁移与随后的整表重绑按分片锁串行（`server.shareLocks`，按 `room_id` 哈希分片）：开始成功、停止、失败回滚、离开时的清槽与重绑、接管清掉共享槽时的重绑与广播，以及入会 offer 的整表绑定、提交与失败回滚，都在这把锁内完成；共享协商本身和入会 offer 的协商仍在锁外。这样停止、回滚、离开或接管的旧绑定都不会落在后来开始的共享新绑定之后，旧失败也不会盖过新共享已写下的 `share` 行；入会 offer 绑定前在锁内重算，不会写回协商前抓到的过期共享行。只清仍归本轮代数的槽；槽属于别人时旧失败只删自己新建的共享传输，不重绑、不广播。若离开或接管已经清空槽并递增代数，已经写过整表的旧开始回滚只要槽仍为空就按当前 Room 重绑回空共享行；槽已是别人的新共享时仍不碰。

`handleHostShareStop` 是只属于 Host 停别人共享的中继事务，和 `host_mute` 一样在调用者 goroutine 里直接写目标连接，不碰 Room 状态与媒体面：先要求调用者已入会（否则 `INVALID_ARGUMENT`），读 Room 快照（Room 不在是 `INVALID_ARGUMENT`），调用者不是 `HostUserID` 回 `NOT_HOST`（reason 含 `share`），`ShareUserID` 为空回 `NOT_SHARING`（reason `no one is sharing in the room`），`msg.UserID` 为空或不等于 `ShareUserID` 回 `NOT_SHARING`（reason `host_share_stop target is not sharing`），`msg.UserID` 就是调用者自己（Host 指向自己且自己正在共享）回 `INVALID_ARGUMENT`（reason 说明用自己的停止共享结束自己的共享），再按 `sessionFor` 找目标连接，找不到回 `INVALID_ARGUMENT`（reason `host_share_stop target is not connected`）。通过后只在目标连接上写一帧 `host_share_stop`（回显 `transaction_id`，带目标 `user_id`），写失败回 `INVALID_ARGUMENT`；成功后调用者没有回执，其他 Member 收不到帧。目标端收到后自己结束共享并发 `share_stop`，才走 `handleShareStop` 清槽、删共享传输、重绑并广播；若正录着这路 Share，同样在那一步先停录并把预览交给 Host，中继本身不碰录制槽。

`PublishGate` 只放行 Room 已声明的 `user_id` 与当前占着共享槽且仍是本 Room Member 的 `<userID>.share`；`user_id` 字符集不含点。`on_stream_changed` 传入的流名以 `.share` 结尾时，`SetResolution` 只翻转 `shareResolved` 且只看当前共享者（仍为 Member）的 `<userID>.share`，不碰 `Member.Resolved`；翻转时返回快照，由 hook 广播 `seat_update`。普通流仍走原 Seat Resolution 路径。

共享状态只在 Room 锁下改，媒体面的协商在共享迁移锁之外；共享开始/停止/回滚、接管清共享与广播，以及入会 offer 的整表绑定、提交和失败回滚都在共享迁移锁内。锁序是共享迁移锁最先，然后 `session.mu -> Registry.mu -> Room.mu`；HTTP 调用在 Registry/Room 锁之外，可在共享迁移锁内（与离开、停止共享的既有顺序一致）。

## leave

显式 `leave` 先问 `RecordingBlocksLeave`。只有「调用者是当前 Host 且 `recordingUserID` 非空」才拒绝，码是 `LEAVE_BLOCKED`。`internal/server/signaling.go` 的 `handleLeave`。

套接字读失败或对端关掉时不经过 `handleLeave`，直接 `leave`。Host 的浏览器被关掉时，进行中的录制由信令停掉，槽清空，Host 传给下一位。下一位看不到这路录制，也不能靠 `record_stop` 接管它。

`Leave` 在两把锁里做。房间或 Member 已经不在就返回，重复离开不会把座位放两次。`removeMemberLocked` 把这个人移出 `members` 和 `joinOrder`。离开者是录制目标，或是正在录制的 Host 时，清掉录制槽并带出目标种类 `StopRecordShare`（录 Share 时 `StopRecordUserID` 是共享者）；`DeliverRecordPreview` 只在离开者不是 Host 时为真。若他是 Host，Host 变成 `joinOrder` 的第一位。这个顺序是加入顺序，不是座位号。离开者若正占着共享槽，同一处清空共享槽、`share_resolved` 与该 Member 的共享凭据，共享代数递增，旧代数的回滚失效；`LeaveEvent` 把会议传输和共享传输两套凭据都带出来，`Snapshot` 的 `ShareUserID` 为空。`RollbackJoin` 移除 Member 走同一份清理；最后一位离开时 Room 连同共享状态一起销毁。Takeover 不走这条离开，录制槽留在同一位 Host 身上（被接管者占着共享槽且槽正录着这路 Share 时除外，见下）；Host 的录制离开拦截与停录/预览语义不变。

锁放开之后，离开仍会尽力做完下面几步。某一步 HTTP 失败只打日志。离开的清槽与随后的删除、整表重绑和广播全程持有该 Room 的共享迁移锁（锁先于 `session.mu`），所以别人在离开清槽后立刻开始的新共享必须等离开的空共享绑定写完才落，反之也不会被旧绑定盖掉。

1. 若他是录制目标，或他是正在录制的 Host，先 `stopRecord`：`StopRecordShare` 为真时流名是 `<shared>.share`，否则是 `<user>`。被录的人离开且 Host 还在时才准备预览（共享者离开、Host 还在时列 `<shared>.share` 并把预览交给还在的 Host；Host 同时也是共享者并自己离开时不给预览）。Host 自己离开时不准备预览。先停再删传输，避免源看起来已经没了；共享录制也按同一顺序在删两条传输之前停掉。
2. 有会议 transport id 就 `delete_webrtc`；若 `LeaveEvent` 带着共享传输凭据，再为共享传输调用一次 `delete_webrtc`。两条删除都在任何重绑之前。
3. 给每个还有传输的剩余 Member 再 bind：空出的座位与末尾 `share` 行都是空声明。
4. 发 `seat_update`：`share_user_id` 省略、`share_resolved` 为 false，共享槽空闲可被其他人重新占用。若有预览且还有 Host，Host 那一帧多一个 `record_file`，其他人没有。

## takeover

`Join` 在口令已经比对通过之后返回 `DUPLICATE_USER` 时，`handleJoin` 调用 `adoptTakeover`，不把这个码写成 `join_reject`。`internal/server/signaling.go` 的 `handleJoin`。

入会事务整段被一把按 `room_id + user_id` 的闸门挡住，全新入会与接管共用它。同一 user 的第二条连接因此在第一条的登记落地之前不会继续，`sessionFor` 必能找到它，接管方也就不会在「已入会、还没登记」的间隙里把凭据清空；两条接管并发时被串行化，`DeposeWithShare` 不会对同一成员二次成立。闸门按引用计数，第一个持有者创建、归零即删，不随用户数增长。锁序是闸门 → 共享迁移锁 → 会话锁 → 注册表/房间注册表，媒体面 HTTP 调用仍在会话锁与房间锁外。

`DeposeWithShare` 留着 Member、Seat、Host、录制槽和加入顺序，清掉会议 transport id、删除用的 token 和 `resolved`，并返回旧会议传输的凭据。若被接管者正占着共享槽，它同时通过共享槽清理辅助函数清掉共享槽、`share_resolved` 与该 Member 的共享传输凭据并递增共享代数，把旧共享传输的 id/token 一并交回调用方；结果里 `ShareCleared` 为真，`ShareTransition` 带出清空后的快照与剩余有传输 Member 的空共享整表重绑计划；录制槽正指着这路 Share 时还清掉录制槽并通过 `DeposeResult.StoppedRecording` 报告，预览仍归 `HostUserID`（Host 自己换连接重建也算仍在，由新连接收下）。旧连接还在时，`DeposeWithShare` 与旧连接的字段切换在旧连接自己的锁的同一临界区里完成：`joined`、`negotiated` 清零，标上 `deposed`，摘掉注册，然后断开连接。旧连接自己的读循环并发跑到一半时，leave 见到 `deposed` 提前终止，不再放座位；在飞 offer 在 negotiate 返回后回滚——删掉刚建的传输、回一帧 error、不 `CommitTransport`；迟到的 `share_stop` 在自己的 session 锁内复核 `joined`/`deposed` 后才调用 `StopShare`，迟到的 `share_start` 在 session 锁内占槽且提交时再复核 `deposed`，都碰不到新连接之后建立的共享。先于临界区完成的 leave 会让 `DeposeWithShare` 找不到 Member，接管退回全新入会。

旧会议传输与旧共享传输的 `delete_webrtc` 都在新协商之前发出，失败只打日志，Takeover 继续；`DeposeResult.StoppedRecording` 非空时先 `stopRecord(<sharer>.share)` 并在需要预览时列文件，再删共享传输。接管实际清掉活动 Share 时（`ShareCleared` 为真），不等新连接 offer，立即在同一把共享迁移锁内把剩余有传输 Member 的整表重绑为空 `share` 行，并向剩余成员广播不带 `share_user_id`、`share_resolved` 为 false 的 `seat_update`。仍在线的 Host 若不是被接管的新连接（普通 Member 被接管），停录预览直接随这次广播交给当前 Host 的在线连接；若被接管者就是 Host 自己，预览留在新连接的 `pendingRecordNote` 上，等新连接完成 offer 绑定时随它自己的初始表交给它，同时其他成员仍已立即收到空共享重绑与广播。新连接随后带着原 Seat 的 Layout 走和普通入会一样的 `join_accept` 与 join/offer 绑定；offer 的整表计划在共享迁移锁内按当前 Room 状态重算，看到的是已清空的共享槽，留下的每个 Member 的空共享行按当前状态绑定。若接管清空共享时已经广播过，新连接 offer 成功后只给新连接自己发 `seat_update`，不重复广播也不重复交预览；若被接管者没有活动 Share/录制，保持原有行为，在新连接 offer 绑定完成后只通知其他人一次。新连接从空共享行开始，不会自动恢复旧捕获或开始共享；共享槽空闲后可被任何 Member 重新 `share_start`。新连接还没走到 offer 绑定之前，旧共享槽在 Room 里已经为空且共享传输已删，其他成员的表与预览也已经就位，新连接不发 offer 或 offer 失败也不会丢 Host 的预览。

offer 阶段若媒体面回 `already publishing`，每隔 100 毫秒重试，预算 2 秒。其他错误立即返回。预算用尽时删掉新传输（如果已经有），不释放座位，清掉这条连接的入会标记，回 `ZLM_ERROR`。Member 仍在房间里，只是传输凭据是空的。若接管清掉了活动 Share，其他人已在接管时收到空共享更新；否则要等 bind 成功后的那一次 `seat_update` 才知道这次换了连接。

## 锁

房间突变先拿 `Registry` 的锁，再拿 `Room` 的锁。媒体面 HTTP 在 Registry/Room 两把锁都放开之后才发；共享迁移锁持有期间的 HTTP 绑定/删除是既有顺序。共享开始/停止/回滚/离开清槽、接管清共享与广播、以及入会 offer 的整表绑定/提交/失败回滚共用一层按 Room 分片的共享迁移锁：它最先拿，之后才进 `session.mu` 或 `Registry`；持有 `session.mu`、注册表或房间锁时不会反向拿它。入会 offer 的 negotiate 仍在锁外，绑定前才进锁重算共享行。

`session.mu` 保护 `joined`、`negotiated`、`takeover`、`deposed`、`takeoverShareAnnounced` 与 `pendingRecordNote`。接管从另一条连接改的是旧连接上的 `joined`、`negotiated`、`deposed`，不读也不写旧连接的 `roomID` / `userID`。这两个字段只由本连接的读循环在入会成功时写入。`joined` 被清掉之后，同一次连接再入会会再写一次，房间和用户都可以换成另一对。读循环里锁外读它们是安全的，因为没有别的写者；cleanup 读它们时仍拿锁。锁序统一为先 `session.mu`、再进 sessions 注册表或 `Registry`，没有反向路径，媒体面 HTTP 也不在 `session.mu` 里发。takeover 的「`DeposeWithShare` + 字段切换」、leave 的「座位去留」、offer 的「凭据写回 + `negotiated` 置位」各构成一段临界区，两两互斥。会话对自己 Member 的移除（`Leave`、`RollbackJoin`）都在自己的临界区内完成，注册条目活到移除之后——takeover 才总能通过注册表找到旧会话，用它的锁与在飞的移除互斥，不会出现「Member 还在、旧连接已查无此人」的窗口。

每条连接的读循环跑在 HTTP 的那个 goroutine 上。`seat_update` 的写出在另一条 `drainOutbox` 上。`session.writeMu` 保证套接字上同时只有一个写者。

hook 处理本身不调用媒体面，应答也不等任何 WebSocket 对端。三条 hook 路由都套了来源闸门：回环（`127.0.0.1`、`::1`）直接放行。没配 hook secret 时，其他来源一律 403，状态不动；配了之后，非回环来源要带上同一个 `hook_secret`，不对或没带同样 403。正文限长 131072 字节，超限按无效正文处理。`on_stream_changed` 在这次调用里翻转 `Resolved` 并广播。`on_server_started` 清空房间表（共享槽、共享就绪标志与共享凭据随 Room 一起消失，旧 `.share` 的发布准入随之关闭），然后遍历注册表里还入着会的会话：每条在自己的 goroutine 里先收到一帧 `SERVER_RESTARTED` 的 `error`（原因是「媒体面已重启，请重新入会」），随后连接被服务端关闭。关闭让读循环退出、走正常清理——`joined` 清零、注册条目摘除——不再有对着空房间表还 `joined` 为 true 的僵尸会话，客户端也不再困在 offer 得 `INVALID_ARGUMENT`、再 join 得 already joined 的双死路里。仍不发 `seat_update`：该收到它的会话都在被断开。

## 媒体面调用预算

`internal/media` 的每个 HTTP 请求都带自己的 context 预算：控制面调用（negotiate、bind、delete_webrtc、start/stopRecord、getMP4RecordFile、getServerConfig）10 秒；downloadFile 300 秒，且覆盖从发请求到读完整个文件的全程。预算耗尽时错误写明操作与等待时长，如 `negotiate: media plane did not answer within 10s`。

客户端可见形态：offer 回一帧 `ZLM_ERROR`。帧里的 `reason` 是脱敏后的说明（超时则仍是 `negotiate: media plane did not answer within 10s` 这种句子；查询参数 `secret` 和 `hook_secret` 的值换成 `redacted`）。页面不展示这句，状态行是「视频服务出错，请稍后重试」。`record_start` / `record_stop` 同理，且 start 失败会清掉录制槽；getServerConfig 超时只让 `join_accept` 的 `ice_servers` 为空，入会不失败；`/record/` 下载 300 秒后对浏览器回 502。离开与回滚里的 delete、rebind 失败只打日志，照常继续。

WS 读空闲（默认 75 秒）只管 `ReadMessage` 里等下一帧的连接，管不住阻塞在 HTTP 调用里的 goroutine，预算才是那道界。主动退出的等待仍是 5 秒：控制面预算比它长，到点放弃剩余会话。

## outbox

每个会话一个队列，深度 64（`internal/server/outbox.go` 的 `outboxLimit`）。只缓冲 `seat_update`。`join_accept`、`answer`、`pong`、`error` 和 `host_mute` / `host_unmute` / `host_share_stop` 中继都在调用者的 goroutine 里直接写。

队列已满或已经关闭时，这一帧不入队。`sendSeatUpdate` 关掉套接字。读循环退出后走 `leave`，座位被放开。已经排在队列里的帧仍会写完。深度不是配置项。

## Host、禁止和录制

这些都在 `internal/server` 里，房间规则在 `internal/room`。

- 第一位 Member 成为 Host。转让只有 Host 能发，目标必须是房间里的另一位。成功是一次 `seat_update`，没有单独的应答帧。
- `host_mute` 和 `host_unmute` 要求调用者是 Host，目标是另一位还连着的 Member，并且 `audio` 或 `video` 至少一个为 true。服务器不保存禁止状态，只把一帧转给目标。房间里其他人要等目标自己的 `publish_state` 才看见开关；它们只换目标的上行轨，不碰 Room 的共享槽、共享传输或目标页面的共享连接。
- `host_share_stop` 是 Host 停别人共享的中继事务（`internal/server/host_share_stop_tx.go`）：调用者已入会且是当前 Host，目标 `user_id` 是当前共享者且不能是 Host 自己，目标连接仍登记在 `sessions` 里。服务器不保存请求、不广播、不调用媒体面，只在目标连接上写一帧 `host_share_stop`；目标端自行停止并发 `share_stop` 后才由 `handleShareStop` 清槽广播。Host 指向自己且自己正是当前共享者时回 `INVALID_ARGUMENT`，提示用自己的停止共享结束；Host 指向自己而自己没在共享是 `NOT_SHARING`。
- `publish_state` 的两个布尔都必须在。存在 Member 上。没有应答，也不发 `seat_update`。还没上报过不等于未静音。
- `record_start` 要求 Host 且当前没有任何录制（槽被 Uplink 或 Share 占用时统一 `RECORDING_BUSY`，不换目标）。`share` 省略或 false 时目标是 Member、Seat 已 `resolved`、并且最近一次自报里麦和摄像头都开着；`share: true` 时目标是当前共享者，要求 `shareUserID` 非空且 `shareResolved` 为 true，不检查共享者的麦、摄像头或 Seat 解析，`user_id` 被忽略。`BeginRecording(room, host, target, share)` 在 Room 锁下预留槽并返回带 `RecordingUserID`/`RecordingShare` 的快照。媒体流名由 `recordingStream(target, share)` 给出：Uplink 是 `<target>`，Share 是 `<target>.share`。然后 `startRecord`，`type=1`。媒体调用失败会把槽放掉。媒体面明确拒绝时是 `RECORDING_DISABLED`。`startRecord` 落地后锁内复核槽位仍归同一目标且同一目标种类——目标在调用飞行期间离开、共享停止或换人都会清掉或改掉槽位，失配就把刚开的录立即停掉、回 `ZLM_ERROR`，不广播一场房间里已不存在的录制。成功广播时 `seat_update` 的 `recording_share` 只在 Host 帧里出现，非 Host 连 `recording_user_id` 也不带。
- `record_stop` 先由 `RecordingTarget(room, host)` 取目标 `user_id` 与种类，按同一流名 `stopRecord`，再清槽并把停止后的预览交给 Host；停止失败不清槽。预览 URL 是 `/record/` 加上 16 字节随机数的十六进制，URL 里是 32 个字符。`previewNote(room, target, share)` 用同一个目标流名调 `getMP4RecordFile`，`record_file.user_id` 仍是目标 `user_id`。secret 和磁盘路径留在服务器上（`record_tx.go` 的 `recordPath` / `handleRecordFile`）。`GET` 和 `HEAD` 才提供文件，token 里不能有 `/`。
- 共享结束连带停录统一走 `stopEndedRecording(room, StoppedRecording)`：先 `stopRecord`，需要预览时列文件，再由 `handleShareStop` / `leaveFanOut` / `adoptTakeover` / `failShareStart` / lint 回滚在删共享传输之前调用并把 `record_file` 只交付给当前 Host（`broadcastSeatUpdateExceptNote` 把 note 传下去，`sendSeatUpdate` 对非 Host 剥掉 `recordingUserID`、`recordingShare` 与 `record_file`）。Host 离开时 `StoppedRecording.DeliverPreview` / `LeaveEvent.DeliverRecordPreview` 为 false，不把文件交给下一位 Host。被接管者不是 Host 时，`adoptTakeover` 立即把 `record_file` 随空共享广播交给仍在线的 Host；被接管者就是 Host 时预览记在新连接的 `pendingRecordNote` 上，新连接 offer 成功后随自己的初始表收下。

关进程时，`SIGINT` 或 `SIGTERM` 让 `Serve` 返回。每个已经协商的传输会被删除。还没入会的连接只关掉，不删传输。某一次删除卡住时，等待上限是 5 秒，然后放弃剩余会话。
