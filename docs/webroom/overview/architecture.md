# 一次协商，房间状态不进媒体面

每个 Member 只建一条 `RTCPeerConnection`。自己的 Uplink 和全部下行 Seat 走同一条 BUNDLE。入会时协商一次，换座不再协商。理由见 [ADR 0001](../../adr/0001-single-transport-webroom.md)。

Room、Seat、Layout 和 Host 由 Signaling Service 持有。媒体面只知道某个 `mid` 该读哪一个 `MediaSource`。理由见 [ADR 0004](../../adr/0004-room-state-owned-by-signaling-service.md)。术语见 [GLOSSARY.md](../../../GLOSSARY.md)。

## 三个进程

```mermaid
flowchart LR
  page[会议页]
  sig[Signaling Service]
  zlm[MediaServer]
  page -->|WebSocket /ws| sig
  page -->|一条 RTCPeerConnection| zlm
  sig -->|webrtc、bind、delete、startRecord| zlm
  zlm -->|on_room_join 等 hook| sig
```

会议页和 `/ws` 在信令服务的同一个源上。媒体 RTP 不经过信令进程。信令进程用 HTTP 驱动媒体面。媒体面用 hook 把入会鉴权、流注册和进程启动通知回信令服务。

## 信令面与媒体面

| 问题 | 谁回答 |
| --- | --- |
| 这间 Room 的口令、人数、Host、谁坐哪个 Seat | Signaling Service |
| 这份 offer 的 m-line 数量、mid 集合、方向是否等于 Layout | Signaling Service，在调用媒体面之前 |
| offer 换成 answer、座位声明绑到传输、删传输、录 MP4 | MediaServer |
| 一个 Seat 的 `bound` 和 `resolved` | 媒体面计算，信令服务只保存 `resolved` 并广播 |

`mid` 从 0 连续编号，不表示座位。座位只看 `seat_id`。Layout 尾部有一对不属于任何 Seat 的 Share Slot（`seat_id` 为 `null`，先视频后音频，都是 `recvonly`）。见 [ADR 0005](../../adr/0005-contiguous-mid-layout.md)。

## 入会

1. 客户端发 `join`。信令服务先校验 id，再对上 Room password，再分配 Seat，然后回 `join_accept` 和 Layout。同一 `user_id` 且口令正确时走 Takeover，不占新 Seat。
2. 客户端按 Layout 的数组顺序建 transceiver（包括尾部 Share Slot 的 `recvonly` 两条），DataChannel 放在最前，只发一次 `offer`。
3. 信令服务用 `sdp.Lint` 检查 offer。不合格直接 `BAD_LAYOUT` 或 `BAD_DIRECTION`，不碰媒体面。
4. 合格则 `POST /index/api/webrtc?type=room`。媒体面在 `room_plugin` 里发 `on_room_join`。信令服务的 `PublishGate` 只放行本房间已经登记的 `user_id`。
5. answer 的 m-line 数量必须和 offer 一致。然后按整表 `webRoomBinding`。整表末尾有保留的 `seat_id:"share"` 行，没有共享时是空声明。`resolved=false` 仍算成功。
6. 全部 bind 成功后才发 `answer`，接着发整份 `seat_update`。Share Slot 不是 Seat，不出现在 `seat_update.seats` 里。

失败时信令服务删掉刚协商出的传输，把新 Member 移出房间，并给还在的人一份 `seat_update`。同一条连接可以再 `join`。

## 离开

显式 `leave` 在 Host 正在录制时被拒绝，码是 `LEAVE_BLOCKED`。套接字断开不走这条拒绝。断开仍离开，信令停止进行中的录制，Host 按加入顺序交给下一位。下一位不继承这路录制。

离开会删传输、把该 Seat 从其他人的表里清掉，并再 bind 一次。最后一位离开时房间删除。

## 换人与 Takeover

Seat 不被某个人占有。下一位 Occupant 绑到同一对 `mid` 上，不重新协商。媒体面用 `RtpSwitchCorrector` 把 seq 和 timestamp 接上。见 [媒体面内部](../internals/media-plane.md)。

Takeover 是同一 `user_id` 带着正确口令再入会。旧传输被删，Seat、Host 和加入顺序保留。媒体面若仍报 `already publishing`，信令服务在 2 秒内每隔 100 毫秒重试一次协商。预算用尽则回 `ZLM_ERROR`，房间里的 Member 还在。细节见 [信令服务内部](../internals/signaling-service.md)。

## 并发与生命周期

房间表的锁序是先 `Registry`，再 `Room`。对媒体面的 HTTP 调用发生在这两把锁放开之后。

每个连接有一个读循环，另有一个 goroutine 按顺序写出 `seat_update`。这条队列每个 Member 最多 64 帧。满了就关掉这个套接字，并走离开路径。

媒体面的座位表只在该传输自己的 poller 上读写。`bind` 和 `info` 都切到这条线程再回调。`close` 从调用方线程进来只把 shutdown 交回这条 poller，自己不写上行源指针；置空发生在 poller 上的 `onShutdown`。收包和 DataChannel 使用前允许它为空。

信令进程收到 `on_server_started` 会清空全部房间，并给每条还入着会的连接先发一帧 `SERVER_RESTARTED` 错误再关掉它，客户端由此回到入会屏。媒体面重启后，旧的 transport id 不再可用，需要重新入会。
