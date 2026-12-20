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
- `seat_update` 行里带有 reason、host、recording 和当前 share 的 user_id/就绪标志。
- `share start <room>/<user> transport <id>`、`share stop <room>/<user>` 是共享成功开始与停止。`share start ... failed` 记录失败的共享开始（lint 拒绝在媒体面前返回，不写这一行；协商、answer 条数、bind 失败或被接管/离开打断会写）；回滚时删除共享传输或重绑失败还记 `share rollback ...`（继续跑），会议不受影响。回滚后的 `seat_update` reason 是 `share_rollback`。录制 Share 的日志同样记 `record start/stop <room>/<host> target <sharer>.share`；共享结束连带停录失败记 `share end stop record`。
- `recording disabled` 表示媒体面没开录制。
- `shutdown: deadline exceeded` 表示 5 秒内还有会话没删完，进程放弃剩余会话并退出等待。

媒体面的 webroom 传输用 `WarnL`，没有单独的 webroom 分类。DataChannel 被丢掉时会写 `dropped`，原因包括不是 JSON 对象、没有 `kind`、聊天没有 `text`、状态帧缺了布尔、未知 `kind`，以及还没有上行环。没有上行环时，房间里谁都收不到这条 DataChannel 消息。

换源有两句。bind 差量是 `[seat=<id>] source_switch`。后来登记上来的另一颗源是 `[seat=<id>] reconcile source_switch`。

## 常见故障

入会按钮一直停在连接。信令服务没听 `sigConf.ini` 的 `http.addr`，或页面不是从信令服务打开的。10 秒后前端写「连接信令服务超时，请确认服务已启动后重试」。连接已经建立、但 10 秒内没有 `join_accept`，也是这一句；这 10 秒从连接建立重新计。

`AUTH_FAILED`，页面写「房间口令不正确」。已有房间的 token 缺失、错误、字符不对，都是这一句。创建房间时格式不对是另一句，`INVALID_ARGUMENT`。

`ROOM_FULL`。这间房的 Member 数已经达到 `max_peers`。Takeover 不受这一条限制。

offer 发出去连接直接断了，没有 JSON 错误。多半是 `[http] maxReqSize` 仍是代码默认的 `40960`。样本配置是 `131072`。超限时媒体面直接关掉连接，文案在日志里是 `http post content is too huge`，不回 HTTP 错误。`conf/config.ini:422`

`BAD_LAYOUT`。offer 的非 application m-line 数量或 mid 集合和 `join_accept.layout` 不一致，或 application m-line 超过一条。浏览器必须按 Layout 数组顺序建 transceiver，DataChannel 只能有一条。

`resolved` 一直是 false，Tile 停在「接入中」。`on_stream_changed` 没指到信令服务，或 `[hook] enable` 仍是 0。座位声明可以是 `bound=true`。源登记是另一件事。

`on_room_join` 返回拒绝，协商 `code` 为 `-400`。`PublishGate` 不认识这个 `app` / `stream`。流名必须是已经入会的 `user_id`，或者当前共享者的 `<user_id>.share`。共享协商也会问 `on_room_join`；槽被占之前别人的 `.share` 一律被拒，所以共享开始失败不会在媒体面留下第二条流。`user_id` 不含点，`<user_id>.share` 冒充不了别人。

共享开始返回 `SHARE_BUSY`，提示「已经有人在共享」。房间已经有一路共享，或者共享者自己重复开始；槽忙先于 offer 形状检查，不触达媒体面、不广播 `seat_update`，会议连接、摄像头/麦克风、原有 publish 状态与原共享都不变。第二个人即使绕过按钮直接发 `share_start` 也只拿到这个拒绝；共享者自己重复发也不会拆掉正在进行的共享。非当前共享者发 `share_stop` 返回 `NOT_SHARING`，提示「对方没有在共享」。

共享开始返回 `INVALID_ARGUMENT`，提示「共享请求无效，请重试」。连接还没入会，或已入会但会议连接还没协商完成（offer 还没拿到 answer），就发 `share_start`。不占槽、不建传输、不调用媒体面；页面的共享事务错误只 toast，留在会议里，不按入会失败退回入会屏。

共享 offer 被回 `BAD_LAYOUT` / `BAD_DIRECTION`。共享连接必须恰好一条视频 `sendonly`、零或一条音频 `sendonly`、最多一条 application，媒体 mid 从 0 连续（视频 0、可选音频 1）。这类拒绝不调用媒体面，槽放回；页面的共享连接参数提示只结束本次尝试，会议继续。

共享开始 `ZLM_ERROR`：媒体面协商失败、answer m-line 数与 offer 不同、或复用整张座位表 bind 失败。信令只删这次新建的共享传输、放回槽并（绑定失败或整表已经写过时）把已经写过的整表重绑回空共享行，不能残留指向失败共享的 `share` 行；会议连接与其传输、既有座位行不动。共享槽用代数区分每次占槽：被 stop/leave/takeover 打断的旧开始回来时只删自己新建的传输，不会删新共享、不会重绑覆盖新共享；同一 Room 的共享停止/回滚、开始重绑与入会 offer 的整表绑定/提交/回滚串行生效，旧绑定不会盖过新共享，入会 offer 绑定前会按锁内最新状态重算共享行。被同 `user_id` 接管顶掉的旧开始回滚时，接管后的新连接也会收到空共享 `seat_update`。请求者看到共享失败提示并留在会议里。共享连接自己的 10 秒计时覆盖 offer/answer 之后直到 ICE/connection state 真正 `connected`/`completed` 才清除：answer 已回但 ICE/DTLS 一直停在非失败状态的超时提示「共享连接超时」，只结束这一路；建立后 ICE 报 `failed` / `disconnected` 时提示「共享中断」。

共享源 `resolved` 一直是 false（占位「正在接入共享…」）：`on_stream_changed` 没指到信令、`[hook] enable=0`、或流名不是当前共享者的 `<user_id>.share`。`.share` 流**只翻 `share_resolved`，不翻该 Member 的 Seat `resolved`**；不要把 Tile 的「接入中」与共享占位混为一谈。只有当前共享者的 `.share` 事件能翻转共享就绪。

`share_resolved` 已经是 true，观看端共享窗仍停在「正在接入共享…」：Share Slot 的接收轨不在 `session.remoteStreams` 里。入会时 `ontrack` 已经把这对轨交出来，同一条 transceiver 不会再发一次。若结束或换人时把这对 mid 从缓存里删掉，源就绪后也挂不回画面。

观看者悬浮层里「静音共享声音」按钮不出现：共享本身没带声音（纯画面），或音频接收器还没收到包。这个按钮的判定是前端每 2 秒读一次共享 audio mid 接收器的 `inbound-rtp.packetsReceived` 是否还在涨，不看信令字段、也不看轨的 `muted`（断流后翻回时机没有保证，上一路共享的状态会粘住）。上一路带声共享的最后一两只在途包可能让新共享头一拍误亮一下，包数冻住即熄灭，属预期。

共享者自己的观看连接看不到自己的 Share Source 是预期：整表里 `seat_id:"share"` 行对共享者是空声明。停止共享会删掉该共享传输并把每个人的这一行重绑回空声明；客户端停止后按钮恢复「共享屏幕」、视图回到网格或两人小窗。

Host 停别人共享被回 `NOT_HOST`（提示「只有 Host 可以停止别人的共享」）：发 `host_share_stop` 的连接不是当前 Host。被回 `NOT_SHARING`（提示「对方没有在共享」）：房间没有共享、目标不是当前共享者，或 Host 指向自己而自己没在共享。Host 指向自己且自己正在共享会回 `INVALID_ARGUMENT`（reason 说明使用自己的停止共享结束自己的共享，页面提示「共享请求无效，请重试」），不中继给自己；自己的共享走底栏、共享画面悬浮层或浏览器停止条。目标仍是共享者但连接不在信令的会话登记表里会回 `INVALID_ARGUMENT`（reason 含 `not connected`），不会假装成功。中继成功只在目标连接上写一帧 `host_share_stop`，不保存、不广播、不调用媒体面、不改 Room 槽位；目标端收到后自己结束并发 `share_stop`，服务端才清槽、删共享传输、重绑并广播。目标端只处理指名自己的帧（缺失、别人的或伪造的 `user_id` 忽略），不在共享时也安全忽略；目标不理睬这个中继时，槽位留到对方离开或捕获轨道结束，和 Host-muted 的限度相同。Host 的 `host_mute` / `host_unmute` 只换会议上行，不影响 Share；解除共享要从 `host_share_stop` 或被停者在自己的底栏/共享画面悬浮层/停止条结束。

bind 回 `-100`。`media.secret` 和媒体面 `[api] secret` 不一致。

bind 回 `-500`。`id` 不是 webroom 传输，或传输已经销毁。媒体面若刚重启，信令服务应已收到 `on_server_started` 并清空房间。没配这个 hook 时，旧 transport id 会一直失败。

媒体面进程假死——端口还在、请求收下、不回包。控制面调用 10 秒超时：offer 回一帧 `ZLM_ERROR`，帧里的 reason 形如 `negotiate: media plane did not answer within 10s`，页面只显示「视频服务出错，请稍后重试」，这句 reason 在信令日志和浏览器控制台里。查询参数 `secret`、`hook_secret` 的值在日志和控制台里都是 `redacted`。`record_start` / `record_stop` 同理，start 失败会清掉录制槽。入会本身不失败，`join_accept` 的 `ice_servers` 是空数组。录制文件下载 300 秒后对浏览器回 502。日志里同一句 reason 出现在 `join failed`、`record start`、`record file` 这些行里。

Host 点录制得到「录制功能未开启」。这是 `RECORDING_DISABLED`，不是静默成功。Uplink 录制的「对方尚未就绪」是 `RECORDING_GATE`；录当前 Share 时，房间没有共享或 Share Source 尚未就绪也是 `RECORDING_GATE`，页面提示「共享尚未就绪，请稍后再试」。录 Share 不检查共享者麦、摄像头或 Seat 解析。纯画面 Share 录出的 MP4 可能带一条静音音轨，是媒体面现有补静音音轨配置的结果。

「房间里已有一路录制」是 `RECORDING_BUSY`。一间房只有一路录制，槽上已有 Uplink 或 Share 录制时再开始（无论 `record_start` 是否带 `share`）都不自动换目标，必须先停止当前录制。录制进行中 Host 显式离开被拦为 `LEAVE_BLOCKED`，转让主持被拦为 `TRANSFER_BLOCKED`，录的是 Uplink 还是 Share 都一样；停录后恢复。

录 Share 的媒体调用流名是 `<共享者 user_id>.share`，开始、停止和列文件都用这个流名。Share 以任何方式结束——共享者 `share_stop`、Host `host_share_stop` 后目标返回 `share_stop`、共享者显式离开或断线、Takeover，以及共享开始窄回滚——只要录制槽正指向这路 Share，服务端都先 `stopRecord(<sharer>.share)` 再删共享传输，清槽并把停止后的预览交给仍在的 Host；Host 自己离开时不把文件交给下一位 Host，Host 自身被 Takeover 时由新连接在 offer 成功后收下。普通共享者被 Takeover 时不等新连接 offer：服务端立即重绑空共享行并向剩余成员广播，预览当场交给仍在线的 Host，新连接不发 offer 或 offer 失败也不会丢。排障时检查日志里的 `record start/stop ... target <sharer>.share`、共享结束那一路的 `record list`，以及离开/接管里 `stopRecord` 在删除共享传输之前。

Host 之前拿到的录制下载链接打不开了，回 404。链接发出起 24 小时过期；房间销毁——最后一人离开，或媒体面重启清房——后也随之回收。条目在下一次请求时删除，日志没有对应一行。

聊天发不出去，但能收。入会时音频轨和视频轨都没有。这是「从未上行」，不是会中把麦关掉。

## 容量与限制

| 项 | 值 | 出处 |
| --- | --- | --- |
| 每间房 Seat | `max_peers`，闭区间 2 到 9，默认 9 | `sigConf.ini` 与 `internal/config/config.go` 的 `defaultMaxPeers` |
| Layout 的 m-line | `2 * max_peers + 2`（含尾部 Share Slot 一对）。offer 可以再加 1 条 application | `internal/layout/layout.go` 的 `Build` |
| 同时共享 | 每间房 1 路；先占槽再协商，占用时后续开始回 `SHARE_BUSY` | `internal/room/share.go`、`internal/server/share_tx.go` |
| 共享连接 | 同一条信令上按需第二条短命传输：1 条视频 sendonly + 0/1 条音频 sendonly，无 DataChannel；开始/停止不重协商会议连接 | `www/webroom/js/client.js` |
| offer 正文 | `[http] maxReqSize=131072`。代码默认 `40960` | `conf/config.ini:422` |
| `seat_update` 队列 | 每个 Member 64 帧。再满就断开这个人并离开 | `internal/server/outbox.go` 的 `outboxLimit` |
| 口令 | 创建时 4 到 32 位字母或数字 | `internal/room/room.go` |
| 读空闲 | `read_timeout_sec`，默认 75，最小 1。服务器不发 ping | `sigConf.ini` |
| 写超时 | 5 秒，写死 | `internal/server/signaling.go` |
| 媒体面调用 | 控制面 10 秒，下载 300 秒 | `internal/media/media.go` |
| Takeover 重试 | 只针对 `already publishing`。间隔 100 毫秒，预算 2 秒 | `internal/server/takeover_tx.go` |
| 关闭等待 | 5 秒 | `internal/server/server.go` |
| 同时录制 | 每间房 1 路，目标是某位 Member 的 Uplink 或当前 Share Source | `internal/room` |
| 录制下载 token | 发出起 24 小时过期；房间销毁后回收，失效请求回 404 | `internal/server/record_tx.go` |
| DataChannel | SCTP 单消息上限 262144 字节。聊天文本的 2000 字上限在页面里 | `webrtc/WebRtcTransport.cpp` 创建 SCTP 处 |
| WebSocket 帧长 | 信令服务不设上限 | `internal/server/server.go` 的 Upgrader |
| 房间个数 | 不设上限 | `Registry.rooms` |

`[rtc]` 里的 `maxRtpCacheMS`、`nackMaxMS` 等是通用 WebRTC 队列，不是会议人数上限。

头文件 `webrtc/WebRtcRoomPeer.h` 与 [ADR 0003](../../adr/0003-webroom-seat-source-resolution.md) 一致：取源失败不失败这次 bind。参数不合法仍在改表之前失败，整次不生效。排障时见 [媒体面接口](../reference/media-plane-api.md)。

代码、配置和测试注释自己把理由写完，不引用文档路径或 ADR 编号。
