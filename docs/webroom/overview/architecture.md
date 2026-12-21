# 一次协商，房间状态不进媒体面

每个 Member 有一条会议 `RTCPeerConnection`：自己的 Uplink 和全部下行 Seat 走同一条 BUNDLE，入会时协商一次，换座不再协商。理由见 [ADR 0001](../../adr/0001-single-transport-webroom.md)。屏幕共享是**同一条信令上按需另建的一条短命第二连接**：一条视频 sendonly、零条或一条音频 sendonly，无 DataChannel；开始或停止共享都不重新协商会议连接。Share 的设计见 [ADR 0015](../../adr/0015-webroom-screen-share.md)。

Room、Seat、Layout 和 Host 由 Signaling Service 持有。媒体面只知道某个 `mid` 该读哪一个 `MediaSource`。理由见 [ADR 0004](../../adr/0004-room-state-owned-by-signaling-service.md)。术语见 [GLOSSARY.md](../../../GLOSSARY.md)。

## 三个进程

```mermaid
flowchart LR
  page[会议页]
  sig[Signaling Service]
  zlm[MediaServer]
  page -->|WebSocket /ws| sig
  page -->|会议 RTCPeerConnection + 共享时第二条短命连接| zlm
  sig -->|webrtc、bind、delete、startRecord| zlm
  zlm -->|on_room_join 等 hook| sig
```

会议页和 `/ws` 在信令服务的同一个源上。媒体 RTP 不经过信令进程。信令进程用 HTTP 驱动媒体面。媒体面用 hook 把入会鉴权、流注册和进程启动通知回信令服务。

## 信令面与媒体面

| 问题 | 谁回答 |
| --- | --- |
| 这间 Room 的口令、人数、Host、谁坐哪个 Seat、当前共享者与共享就绪标志 | Signaling Service |
| 这份 offer 的 m-line 数量、mid 集合、方向是否等于 Layout | Signaling Service，在调用媒体面之前 |
| 共享 offer 是否恰好 1 视频 + 0/1 音频 sendonly、mid 从 0 连续 | Signaling Service，在调用媒体面之前 |
| 共享能否发布 `<user_id>.share` | Signaling Service 的 `PublishGate`，在 `on_room_join` 里 |
| offer 换成 answer、座位声明绑到传输、删传输、录 MP4 | MediaServer |
| 一个 Seat 或 Share 行的 `bound` 和 `resolved` / 共享就绪 | 媒体面计算，信令服务保存并广播 |

`mid` 从 0 连续编号，不表示座位。座位只看 `seat_id`。Layout 尾部有一对不属于任何 Seat 的 Share Slot（`seat_id` 为 `null`，先视频后音频，都是 `recvonly`）。见 [ADR 0005](../../adr/0005-contiguous-mid-layout.md)。

## 入会

1. 客户端发 `join`。信令服务先校验 id，再对上 Room password，再分配 Seat，然后回 `join_accept` 和 Layout。同一 `user_id` 且口令正确时走 Takeover，不占新 Seat。
2. 客户端按 Layout 的数组顺序建 transceiver（包括尾部 Share Slot 的 `recvonly` 两条），DataChannel 放在最前，只发一次 `offer`。
3. 信令服务用 `sdp.Lint` 检查 offer。不合格直接 `BAD_LAYOUT` 或 `BAD_DIRECTION`，不碰媒体面。
4. 合格则 `POST /index/api/webrtc?type=room`。媒体面在 `room_plugin` 里发 `on_room_join`。信令服务的 `PublishGate` 放行本房间已声明 Member 自己的 `user_id`，以及当前共享者的 `<user_id>.share`；其他流一律拒绝。
5. answer 的 m-line 数量必须和 offer 一致。然后拿到该 Room 的共享迁移锁，在锁内按当前 Room 状态重算整表并 `webRoomBinding`：共享开始/停止/回滚与入会 offer 的整表绑定、提交和失败回滚在同一个串行域里，协商前抓到的过期共享行不会写回。整表末尾有保留的 `seat_id:"share"` 行：没有共享或接收者是共享者本人时是空声明；有共享时其他 Member 的 `rtp_id` 与 `stream` 都是 `<共享者 user_id>.share`。`resolved=false` 仍算成功。
6. 全部 bind 成功后才提交凭据并发 `answer`，接着发整份 `seat_update`。Share Slot 不是 Seat，不出现在 `seat_update.seats` 里；共享状态用 `share_user_id` 和 `share_resolved` 带到每个 Member。失败回滚在同一把共享迁移锁内把 touched Member 的整表恢复。

失败时信令服务删掉刚协商出的传输，把新 Member 移出房间，并给还在的人一份 `seat_update`。同一条连接可以再 `join`。

## Share

共享者必须已经入会且会议连接协商完成。信令服务先在 Room 锁下占住唯一的共享槽：槽已被占（含共享者自己重复开始）是 `SHARE_BUSY`。占槽发生在媒体面协商之前，所以后到的开始请求在槽上就被拒绝，媒体面的 `on_room_join` 也只放行占槽者的 `.share`。

占槽后做共享 offer 的专用 lint，再向媒体面协商 `stream=<user_id>.share`。成功后 Member 记下共享传输凭据，每个有传输的 Member 的整表重绑一次（共享者自己的 share 行保持空声明，所以共享者的观看连接不订阅自己的 Share Source），回 `share_answer`，再广播 `seat_update`。共享开始后才入会的人，`PlanJoin` 算出的整表已带当前共享行，不需要再协商。`.share` 流的注册/注销只翻转 `share_resolved`，不改该 Member 的 Seat `resolved`。

共享者停共享时删除共享传输（尽力而为）、清掉共享槽与凭据、全员重绑为空共享行并广播 `seat_update`。共享协商失败、answer 条数不符或绑定失败时只收窄回滚这一次开始：删除这次新建的共享传输、放回仍属于这次占槽的槽、需要时重绑空共享行；会议传输不动。`share_start` / `share_stop` 都不产生会议连接的新 offer/answer。Host 可用 `record_start {share:true}` 把房间唯一的录制槽指向当前 Share Source（流名 `<user_id>.share`），不要求共享者的摄像头和麦克风开着；槽已被任何录制占用时回 `RECORDING_BUSY`，不换目标。Share 以任何方式结束且槽正指向它时，信令先停录再把文件预览交给仍在的 Host；Host 自己离开不交给下一位。

共享状态和 Room 一起只活在信令进程里；`on_server_started` 清房时随 Room 消失，旧连接收到 `SERVER_RESTARTED` 后被关闭，页面的本地捕获与共享连接随退会清理。共享迁移锁也覆盖接管清掉共享槽的那一步：实际清掉活动 Share 时，不等新连接 offer 就在锁内把剩余有传输 Member 的整表重绑为空 `share` 行并广播清空快照。

## 离开

显式 `leave` 在 Host 正在录制时被拒绝，码是 `LEAVE_BLOCKED`。套接字断开不走这条拒绝。断开仍离开，信令停止进行中的录制，Host 按加入顺序交给下一位。下一位不继承这路录制。

离开会删传输、把该 Seat 从其他人的表里清掉，并再 bind 一次。若离开者正占着共享槽，同一条路径还会删除他的共享传输、清空共享槽与 `share_resolved`，其他 Member 的整表重绑回空 `share` 行并收到不带 `share_user_id` 的 `seat_update`；共享槽空闲，可被其他人重新开始共享。录制槽正指向被结束的 Share 时，离开路径先停 `<sharer>.share` 再删共享传输，文件预览交给还在的 Host；Host 自己离开则不交下一位。最后一位离开时房间连同共享状态一起删除。回滚入会移除 Member 走同一份共享清理。

## 换人与 Takeover

Seat 不被某个人占有。下一位 Occupant 绑到同一对 `mid` 上，不重新协商。媒体面用 `RtpSwitchCorrector` 把 seq 和 timestamp 接上。见 [媒体面内部](../internals/media-plane.md)。

Takeover 是同一 `user_id` 带着正确口令再入会。旧的会议传输与共享传输都被删，Seat、Host 和加入顺序保留。若被接管者正共享，共享槽、共享就绪标志与共享传输凭据同时清空；录制槽正指向这路 Share 时一并停录。接管实际清掉活动 Share 时立即重绑剩余有传输成员的整表为空 `share` 行，并向剩余成员广播不带 `share_user_id` 的 `seat_update`，不等新连接 offer：被接管者不是 Host 时停录预览立即随广播交给仍在线的 Host；被接管者就是 Host 时预览留给新连接，在它 offer 成功后的初始表里收下。启动时的旧连接迟到的 `leave`、`share_stop` 或 `share_start` 不能停掉或占走新连接之后的共享。新连接重新协商时从空共享行开始；若接管时已经广播过，新连接 offer 成功后只发它自己的初始表，不重复广播或预览；没有被接管 Share 时保持原有的一次通知。新页面不会自动恢复旧捕获或开始共享。媒体面若仍报 `already publishing`，信令服务在 2 秒内每隔 100 毫秒重试一次协商。预算用尽则回 `ZLM_ERROR`，房间里的 Member 还在。细节见 [信令服务内部](../internals/signaling-service.md)。

## 并发与生命周期

房间表的锁序是先 `Registry`，再 `Room`。对媒体面的 HTTP 调用发生在这两把锁放开之后。共享槽的每次变化递增一个代数；协商在共享迁移锁之外，落地时用代数加会话状态复核，窄回滚只清仍属于这一次占槽的状态，不会清掉并发期间另一个人建立的共享。同一 Room 的共享开始/停止/回滚、离开或接管时的清槽重绑广播，以及入会 offer 的整表绑定/提交/失败回滚，都在按 Room 分片的共享迁移锁内串行：入会 offer 绑定前在锁内按当前 Room 状态重算，停止或回滚的旧绑定不会盖过后来开始的共享新绑定，整表已经写过而被接管打断的旧开始会把空共享行重绑回去。锁序是共享迁移锁先于会话锁、注册表和房间锁。

每个连接有一个读循环，另有一个 goroutine 按顺序写出 `seat_update`。这条队列每个 Member 最多 64 帧。满了就关掉这个套接字，并走离开路径。

媒体面的座位表只在该传输自己的 poller 上读写。`bind` 和 `info` 都切到这条线程再回调。`close` 从调用方线程进来只把 shutdown 交回这条 poller，自己不写上行源指针；置空发生在 poller 上的 `onShutdown`。收包和 DataChannel 使用前允许它为空。

信令进程收到 `on_server_started` 会清空全部房间（含各房间的共享状态与共享槽），并给每条还入着会的连接先发一帧 `SERVER_RESTARTED` 错误再关掉它，客户端由此回到入会屏并停掉本地共享捕获与共享连接。媒体面重启后，旧的 transport id 不再可用，需要重新入会。
