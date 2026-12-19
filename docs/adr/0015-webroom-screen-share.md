# webroom 屏幕共享：按需第二传输与单共享槽

会议连接仍遵守 [ADR 0001](0001-single-transport-webroom.md)：每位 Member 入会时协商一次，静音、关摄像头、换座、切换分辨率与起停屏幕共享都不重新协商它。屏幕共享走**同一条信令连接上按需再建的一条短命 `RTCPeerConnection`**：一条视频 `sendonly`、零条或一条音频 `sendonly`，没有 DataChannel；停止共享就关掉这条连接。共享者自己的摄像头与麦克风继续走上行，两者互不替换。

## 决定

- **Layout 尾部预留一对 Share Slot**：在所有 Seat 之后追加先视频后音频两条 `recvonly` m-line，`seat_id` 为空（JSON `null`）。它不是 Seat，不影响 `OwnSeat` 的推算，也不进座位名单；Layout 总条数为 `2 * max_peers + 2`。见 [ADR 0005](0005-contiguous-mid-layout.md) 的修订。
- **整表绑定保留 `share` 行**：媒体面整表绑定末尾有一行 `seat_id:"share"`，对应 Share Slot 那对 m-line。没有共享时它是空声明；有共享时非共享者这一行的 `rtp_id` 与 `stream` 都是 `<userId>.share`，共享者自己的这一行仍为空声明，因此共享者的观看连接不会订阅自己的 Share Source。
- **单共享槽由 Room 持有**：Room 记住当前共享者、Share 是否就绪和当前录制目标（目标种类见下），Member 在会议传输凭据之外另记共享传输凭据。开始共享在协商前先占槽；槽被占用（包括共享者自己重复开始）返回 `SHARE_BUSY`，未入会或未协商完成返回 `INVALID_ARGUMENT`。
- **`.share` 流名与发布准入**：Share Source 的流名是共享者的 `userId` 加 `.share`。`userId` 的合法字符集不含点，所以这个后缀冒充不了任何 Member。`PublishGate` 只放行两种流名：已声明 Member 自己的 `userId`，以及当前占槽者的 `<userId>.share`；其他 `.share` 一律拒绝。流注册或注销以 `.share` 结尾时只翻共享就绪标志，不改该 Member 的 Seat Resolution；只有当前共享者的 `<userId>.share` 能翻。
- **共享事务窄回滚**：`share_start` 携带共享连接 offer；`share_answer` 复用 `answer` 的形状与 `transaction_id` 回显；`share_stop` 由共享者自己停止。共享 offer 必须恰好一条视频 `sendonly`、零或一条音频 `sendonly`、最多一条 `application`，非 application 的 mid 从 0 连续；形状错误 `BAD_LAYOUT`，方向错误 `BAD_DIRECTION`，媒体面失败 `ZLM_ERROR`。协商失败、answer 条数不符或绑定失败只删这次新建的共享传输、放回槽并重绑受影响的整表，会议传输不动；槽的代数保证并发期间别人建立的共享不会被旧请求的回滚清掉。
- **浏览器端产物独立**：Share 画面节点与隐藏的共享声音 `<audio>` 节点独立于座位窗格集合，不会被下一次 `seat_update` 当成消失的 Seat 删掉；本地预览使用本地捕获流、静音、不镜像、按比例留白，远端共享画面同样按比例留白。用户取消选择器静默返回；浏览器不能提供共享声音时降级为纯视频；捕获轨结束或共享连接 ICE 失败/断开都只结束这一路并留在会议里。
- **录制槽可指向 Share Source**：Room 唯一的录制槽记住目标种类，`record_start` 的可选 `share` 把它指向当前共享的 `<user_id>.share`。录 Share 要求 Share Source 已就绪，不检查共享者的麦、摄像头或 Seat 解析；槽上已有任何录制时第二次开始回 `RECORDING_BUSY`，不换目标。只有 Host 的快照带 `recording_share`，`recording_user_id` 仍指向共享者 `user_id`。Share 以任何方式结束（共享者自停、Host 停掉后目标停止、共享者离开或断线、Takeover，以及共享开始的窄回滚）且槽正指向它时，先停录再把预览交给仍在的 Host；Host 自身离开不交给下一位，Host 自身 Takeover 算 Host 仍在。离开拦截与转让主持拦截仍按录制槽是否被占用生效，与录的是 Uplink 还是 Share 无关。

## Considered Options

- **在会议那条连接上增加共享 m-line**：需要重新协商或预留大量未用 m-line，违背「一次协商固定到会议结束」；否决。
- **共享时用屏幕轨替换摄像头上行**：摄像头与共享无法并存，也影响分辨率档位与 Host 禁摄像；否决。
- **另开一条 WebSocket 或单独 RTP 端点承载共享**：多一套鉴权、房间状态与媒体面路由，而共享仍要从 Room 的单槽和权限里来；否决。
- **把 Share Slot 做成一个数字座位**：会占用 `max_peers` 名额并干扰本人座位推导，也会让共享被当成普通成员；否决，`seat_id` 留空。
- **允许多路共享或自动抢占**：SDP、带宽和客户端状态机都变重，观看端还要排序；一房一路、先占槽者得，后到 `SHARE_BUSY`。

## Consequences

- 每个共享中的 Room 多一条短命媒体传输；信令服务在共享结束时删除它，并在需要时收窄回滚。
- 媒体面无需新接口：现有绑定端点接受非数字字符串 `seat_id`、流名中的点和纯视频无 DataChannel 的发布。
- 前端要管第二条连接的采集、超时、ICE 状态、本地与远端媒体节点以及共享状态驱动的视图规则；Share Source 的 `resolved` 与座位 `resolved` 分开。
- 共享的视图状态仍归客户端本地：共享者变更时重设大窗，共享结束清掉 Pinned，不把视图状态写进信令。
