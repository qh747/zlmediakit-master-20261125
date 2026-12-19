# 媒体面 HTTP 接口

webroom 专用路由都在 `server/WebApi.cpp`，并且包在 `ENABLE_WEBRTC` 里。JSON 接口的 `code` 预设为 0。业务异常多数仍回 HTTP 200，用 JSON `code` 表示失败。

API 码在 `server/WebApi.h`。成功是 `0`。鉴权失败是 `-100`。参数错误是 `-300`。异常是 `-400`。找不到是 `-500`。

入会鉴权是 `on_room_join`。座位绑定鉴权是 `CHECK_SECRET`。`webRoomInfo` 只认该 transport 的 token，不认全局 api secret。见 [ADR 0010](../../adr/0010-webroom-join-auth-and-bind-secret.md)。代码里没有单独的 bind hook。

## POST /index/api/webrtc

`server/WebApi.cpp:2215`（`/index/api/webrtc` 路由）。请求体是原始 offer SDP，不是 JSON。

查询参数：

| 参数 | 要求 |
| --- | --- |
| `type` | 必填。webroom 会议用 `room` |
| `app` | 必填。信令服务传 Room id |
| `stream` | 必填。会议连接传 Member 的 `user_id`；共享连接传当前共享者的 `<user_id>.share` |

媒体面的 `room_plugin` 不校验 `stream` 的字符；带点的 `.share` 与普通流名走同一路径查找或创建 `RtspMediaSourceImp`。

`type=room` 不调用 `CHECK_SECRET`。信令客户端仍会在查询串里带上 `secret`，媒体面的这条路由不读它做鉴权。`golang/signaling/internal/media/media.go` 的 `Negotiate`

插件 `room_plugin` 在造传输之前广播 `kBroadcastRoomJoinAuth`，参数是 `app` 和 `stream`。没有监听者就放行。监听者按下一节的 hook 决定。

成功体：

| 字段 | 值 |
| --- | --- |
| `code` | `0` |
| `sdp` | answer |
| `id` | 传输标识 |
| `type` | `"answer"` |
| `token` | 仅 `type=room` 时有。32 字符随机串，留给 `delete_webrtc` 和 `webRoomInfo` |

失败仍是 HTTP 200，`code` 为 `-400`，`msg` 是异常文本。这包括 hook 拒绝、`already publishing`，以及不认识的 `type`。

`type=room` 的 simulcast offer 不在这一步失败。answer 会照基线把 `rtp_rids` / `rtp_ssrc_sim` 镜像回去，`POST /index/api/webrtc` 仍返回 `code` 0。DTLS 完成后，`WebRtcRoomPeer::onStartWebRTC` 在基类调用之后、把 answer 写成上行 SDP 之前处理 simulcast。任一条 m-line 的 `rtp_rids` 或 `rtp_ssrc_sim` 非空即算 simulcast。先 `onShutdown`：上行源指针清空、`_ex` 置上、传输从管理器摘掉，之后的 STUN 绑不回这颗传输，`onRecvRtp` 也不再写入。随后 `CHECK(!_answer_sdp->supportSimulcast())` 与 `WebRtcTalk`、`WebRtcPlayerClient` 相同，断言失败再关掉当前套接字。上行 SDP 不会写入。

`/index/api/whip` 和 `/index/api/whep` 走 `push` 和 `play`，不是 `room`。

## DELETE /index/api/delete_webrtc

`server/WebApi.cpp:2273`（`/index/api/delete_webrtc` 路由）。不专属于 webroom，但 webroom 的删除只用这条。

查询参数是 `id` 和 `token`。方法必须是 `DELETE`。不检查 secret。

| HTTP | 正文 |
| --- | --- |
| 404 | `id not found` |
| 401 | `token incorrect` |
| 200 | 空。匹配后 `safeShutdown` |

## POST /index/api/webRoomBinding

`server/WebApi.cpp:2310`（`/index/api/webRoomBinding` 路由）。`Content-Type` 必须包含 `application/json`，否则 `-300`，并关闭连接。

先 `CHECK_SECRET()`。查询串、正文或头里的 `secret` 必须等于 `[api] secret`。失败是 `-100`，并关闭连接。

| 字段 | 要求 |
| --- | --- |
| `id` | 必填。必须是一个 `WebRtcRoomPeer`。否则 `-500`，`webrtc transport not found or not a WebRtcRoomPeer` |
| `seats` | 必须是 JSON 数组。缺了或不是数组则 `-300`，`seats array is required`。显式 `[]` 是清空，合法 |

`seats` 的每一项含 `seat_id`、`video_mid`、`audio_mid`、`rtp_id`、`stream`。`seat_id` 不要求是数字，只需非空且同一次请求里不重复。`rtp_id` 为空表示该座位空置，此时 `stream` 也被清掉。这次数组里没有、但传输上还有的 `seat_id` 会被拆掉。

信令服务的整表另有一行保留的 `seat_id:"share"`，对应 Layout 尾部的 Share Slot。它不是 Seat，不计入人数，也不进座位名单。没有共享或接收者就是共享者本人时，这一行是空声明，`rtp_id` 与 `stream` 都是 `null`；有共享时，其他 Member 的这一行是 `rtp_id:<共享者>.share`、`stream:<共享者>.share`，指向 Layout 尾部那对 mid。媒体面把它当普通字符串键处理：接受非数字 `seat_id`，按 `(vhost, app, stream)` 查源，源没登记时 `resolved=false` 但 bind 仍成功，源后来注册或注销走普通的源变更对账。

成功是 HTTP 200，`{"code":0,"seats":[...]}`。每一项含 `seat_id`、`rtp_id`、`bound`、`resolved`、`stream`。

参数在改表之前就失败的，回调一个带 `code` 的对象，HTTP 仍是 200，正文就是这个对象。传输已经销毁时 `code` 为 `-500`，`msg` 是 `WebRtcRoomPeer destroyed`。

`bound` 表示声明已经生效（`rtp_id` 非空）。`resolved` 表示这个声明已经对上一个还活着的 RTSP 源。两者无关。源暂时不存在不会让这次调用失败。见 [ADR 0003](../../adr/0003-webroom-seat-source-resolution.md)。`webrtc/WebRtcRoomPeer.h` 的 `onCreate`，`server/WebApi.cpp:2302`

校验失败（座位号空、两条 mid 相同、mid 不在 answer 里、方向不是可发送、同一次请求里 mid 重复、有 `rtp_id` 却没有 `stream`）在改 `_seats` 之前抛出，整次不生效。

## POST /index/api/webRoomInfo

`server/WebApi.cpp:2350`（`/index/api/webRoomInfo` 路由）。同样要求 JSON。不调用 `CHECK_SECRET`。全局 api secret 不是这个接口的凭据，查询串或正文里带上它也不代替 token。

| 字段 | 要求 |
| --- | --- |
| `id` | 必填。必须是一个 `WebRtcRoomPeer` |
| `token` | 必填。该 transport 的 32 字符随机串，来自 `type=room` 入会响应，或信令 `answer` 里的同名字段 |

先按 `id` 查找。找不到，或找到的不是 webroom transport，错误形状与 bind 相同：HTTP 200，`code` 为 `-500`，`msg` 是 `webrtc transport not found or not a WebRtcRoomPeer`。传输在异步执行期间销毁时，同样是 HTTP 200，`code` 为 `-500`，`msg` 是 `WebRtcRoomPeer destroyed`。

`id` 或 `token` 缺失是 `-300`，`Required parameter missed: "id", "token"`。

transport 还在、token 与 `deleteRandStr()` 不一致时，HTTP 401，正文是 `token incorrect`。形状与 `delete_webrtc` 的 401 相同，不是 JSON `code`。

成功时 `seats` 里除了 bind 的五个字段，还有 `video` 和 `audio`。每一侧有 `mid`。DTLS 完成且找得到发送轨时，另有 `ssrc`、`rtp_id`、`bytes`、`packets`。DTLS 之前只有 `mid`。整表里 bind 过的保留行 `share` 也会原样回显。

## 录制用的既有接口

webroom 不另注册录制路由。信令服务对一路目标流调用既有的 MP4 接口，目标是 Member 的 Uplink（`stream=<user>`）或当前 Share Source（`stream=<user>.share`），两者共用同一组端点。`internal/media/media.go` 的 `StartRecord` / `StopRecord` / `ListMP4`

- `POST /index/api/startRecord?type=1&vhost=__defaultVhost__&app=<room>&stream=<user 或 user.share>&secret=<secret>`
- `POST /index/api/stopRecord`，查询参数相同
- `GET /index/api/getMP4RecordFile`，停止后用同一个流名列出文件；信令按 `app`、`stream` 列日期再取文件名

`type=1` 表示 MP4。secret 留在这一跳，不进浏览器。停止后的预览由信令服务自己的 `GET /record/<token>` 提供，见 [信令协议](signaling-protocol.md)。纯视频的 Share 录成文件时可能带一条静音音轨，这是媒体面现有 `add_mute_audio` 配置的结果，本服务不改这项配置。

## 三个 hook

信令服务接这三条，别的 `/hook/` 路径回 404。`golang/signaling/internal/server/server.go` 的 `handler` 路由表

| 配置键 | 信令路径 | 作用 |
| --- | --- | --- |
| `hook.on_room_join` | `POST /hook/on_room_join` | 入会与共享发布鉴权。正文里有 `app`、`stream`、`ip`、`port`，外加媒体面加上的 `mediaServerId` 和 `hook_index`。放行已声明 Member 自己的 `user_id` 和当前占着共享槽且仍在房间里的 Member 的 `<user_id>.share`；其他 `.share`、未登记流与满员时无座可容的未知用户都拒绝 |
| `hook.on_stream_changed` | `POST /hook/on_stream_changed` | 流注册或注销。流名以 `.share` 结尾且属于当前共享者时只翻转 `share_resolved`（不改 Seat `resolved`）并广播 `seat_update`；其余流翻转 Seat `resolved` 并广播 |
| `hook.on_server_started` | `POST /hook/on_server_started` | 媒体面起来了。信令服务清空全部房间 |

回环（`127.0.0.1`、`::1`）始终放行。`sigConf.ini` 的 `[hook] secret` 留空时，其他来源 403 且状态不动。配上之后，非回环来源要在 URL 上带查询参数 `hook_secret`，值与这把密钥相同；不对或没带仍是 403。来源闸门的取舍见 [ADR 0013](../../adr/0013-webroom-hook-secret.md)。正文上限 131072 字节，与 `[http] maxReqSize` 同值，超限按无效请求处理（code 0，媒体面不会重试），取舍见 [ADR 0012](../../adr/0012-webroom-hook-loopback-auth.md)。

`on_room_join` 的应答是 JSON，整数 `code`。`0` 放行。非 0 拒绝，`getAnswerSdp` 失败。网络错误、非 200、`code` 不是整数时，按 `hook.retry` 重试，然后拒绝入会。共享连接协商时同样的 `on_room_join` 会问一次 `stream=<user_id>.share`：信令服务在发起协商之前就占住共享槽，所以协商中途只有占槽者的 `.share` 拿到放行；另一个 `share_start` 请求在槽上直接得到 `SHARE_BUSY`，不会走到媒体面，也不能冒充共享者发布 `.share`。占槽者在 Room 里离开后槽不再放行它（离开清槽由离开/接管路径完成）。

`[hook] enable=0` 或 `on_room_join` 为空时，媒体面不发这条 HTTP，入会直接放行。`server/WebHook.cpp` 里 `hook.enable` 为假或 URL 为空就调用允许。座位表的进程内 `kBroadcastMediaChanged` 不受 `hook.enable` 影响。信令服务要收到 `on_stream_changed`，仍然需要 `[hook] enable=1` 且 URL 非空。`on_stream_changed` 对流名后缀 `.share` 的事件只驱动 Share 就绪标志，不碰 Member 的 Seat `resolved`。

样本 `conf/config.ini` 里这三条留空，并且 `[hook] enable=0`。非会议部署打开 hook 开关时不会向本机 8080 发请求。会议要自己打开 enable 并填上三条 URL，见 [部署](../guides/deployment.md)。

`on_publish` 不参与 webroom 入会。`on_server_keepalive` 信令服务不再消费。
