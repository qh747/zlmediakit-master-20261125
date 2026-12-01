# 整体收尾评审：PR 1–6 跨票接缝

**范围：** `master...feature/develop`，139 个文件 / 25076 行。评审只查跨组件契约，不逐行读实现、不提风格。

**方法：** 定位每个契约的两端定义并列比对；对可疑项做行为实测（Chromium 探针），不靠读代码推断。

---

## 一、确认一致（查过，不是"看起来像"）

| 接缝 | 两侧 | 结论 |
| --- | --- | --- |
| Layout mid 顺序 | Go `layout.Build` 生成 0..2n−1 连续；前端按 `layout.mids` 顺序 `addTransceiver` | 一致。实测 max_peers=3 时 m-line 为 `audio,video, video,audio, video,audio, application`，6 条 media 与 Layout 逐一对应 |
| application m-line 位置 | 前端 `createDataChannel` 写在 transceiver 循环**之前**，但实测 Chromium 仍把 `application` 排到末尾 | Lint 已按"位置不可预测"实现（`sdp.go:77-81`：拆出后只查 mid 不碰撞、不查方向），所以不依赖这个顺序 |
| seat_update 形状 | Go `seatUpdateEntry{seat_id,user_id?,stream?,resolved}`；前端读 `seat.seat_id`/`seat.user_id`/`seat.resolved` | 逐一对应。空座位 `user_id`/`stream` 为 null，前端 `if (!seat.user_id) return` 正确跳过 |
| DataChannel 信封 | 前端 `chat.js` 发 `{kind,text}`/`{kind,audio_muted,video_muted}`；C++ 读同名字段、写 `from`；前端 `parseIncoming`/`parseState` 读同名字段 | 三处一致。`from` 只由 C++ 用 `_media_info.stream` 覆写，客户端自带的完全不读 |
| seat 绑定字段 | Go 发 `{seat_id,video_mid,audio_mid,rtp_id,stream}`；C++ 读这五个 | 一致（`media.go:131` ↔ `WebRtcSfuTransport.cpp:700-704`） |
| seat 绑定回显 | C++ 回 `{seat_id,rtp_id,bound,resolved,stream}`；Go `bindEcho` 解析这五个 | 一致 |
| `error` 消息 | Go `ErrorMessage{code,reason}`；前端 `case 'error'` 走 `rejectText(msg.code, msg.reason)` | 一致 |
| CLI 配置项 | Go flag `-max_peers`/`-room_password`/`-addr`/`-zlm`/`-secret`/`-www`；design.md §6 同名 | 一致 |
| 满员重连 | `signaling.go:118` 的 `IsMember` 检查在 `rooms.Join` **之前** | 满员时同一 user_id 重连走接管而非 `ROOM_FULL`。注释明确记录了这个顺序的理由 |

## 二、死码（已在本次清理）

### 1. `ROOM_NOT_FOUND` 只有前端与文档，后端从不发送

- `protocol.go` 无此常量。
- 全仓库仅两处：`design.md` 的错误码表、`client.js` 的 `case`。
- 后果：`'房间已不存在'` 这条文案永不显示。房间销毁的语义是连接被关闭，不是回一个错误码。

### 2. `DUPLICATE_USER` 被前置检查挡住，不可达

- `room.go` 有完整分支，但 `rooms.Join` 的两个调用点都不可能在"用户已是成员"时到达：
  - `signaling.go` 先 `IsMember` 就走接管；
  - `takeover_tx.go` 是 `Depose` 失败后的回落，失败正意味着他不是成员。
- 常量与分支保留作为防御（顺序若变仍要有码可答），注释已标注不可达。

**处置：** 前端删掉两个死分支（会让人以为漏了实现），`design.md` §6.3 的错误码表移出这两个码并写明为何不可达，`protocol.go` 的常量注释补一句"实际不发送"。Go 侧分支不动 —— 防御性代码保留是对的，只是不再对外声称存在这个码。

## 三、发布的配置里五个 hook 全空（已修，最严重）

`conf/config.ini` 的 `[hook]` 段里 `on_publish`、`on_stream_changed`、`on_sfu_bind`、
`on_server_started`、`on_server_keepalive` 五项在改动前**全部为空**，而会议功能五项全依赖。
设计文档从未把这写成部署前提。

**实测的后果**（两组对照，各两个浏览器入会同房间）：

| 配置 | 第一个浏览器看到的远端窗格 | 日志 |
| --- | --- | --- |
| 五项全空 | **0 个**（`.tile[data-seat-id]` 返回空数组），入会本身"成功" | 无任何指向 hook 的记录 |
| 保留 hook | 1 个 `resolved: "false"`（占位「接入中」） | 正常 |

链路：`resolved` 只在 `on_stream_changed` 里翻转 → 空则永远 false → 前端只在 resolved 为真时
渲染画面（§9.2）→ 窗格根本不创建。这不是画面慢，是画面不存在：**默认配置部署的会议功能
完全不可用，而且没有任何线索指向原因**。

`on_publish` 与 `on_sfu_bind` 空着则是两道鉴权门失效；`on_server_started` 与
`on_server_keepalive` 空着让重启后房间陈旧、媒体面已死仍接纳入会。

**处置：** 五个 URL 写进 `conf/config.ini`（指向信令服务默认端口 8080 的对应路由），
每条加注释说明置空的具体后果。`test_config_body_limit.py` 加三条断言守它们（存在、端口
8080、路径与键名对应），反向验证：清空 `on_stream_changed` 会打回。`design.md` 新增 §6.5
记录这张表与实测证据。

**为什么测试没抓到：** 集成测试自己写 `config.ini` 并配齐 hook，所以它们全绿；守发布配置的
断言此前只有 `maxReqSize` 那一条。

**附带发现（测试侧镜像问题）：** 改完配置后 `test_webrtc_sfu.py` 立刻失败 —— `type=sfu` 入会
返回 `-400 [network err]:3(connection refused)`。原因是该测试从发布的 `conf/config.ini` 复制
配置骨架，只覆盖自己要测的 `on_sfu_bind`，其余四项仍是发布值，而它不启动信令服务，于是
`on_publish` 把入会请求发到无人监听的 8080。

这反过来证明新建的配置在起作用，但也说明「从发布配置复制」是有毒的默认：发布配置一旦
填上任何指向外部的 URL，所有复制它的测试都会失败。已在 `test_webrtc_sfu.py`（两处）与
`test_webrtc_sfu_dtls.py` 里显式清空 `[hook]` 段，只留被测的那一项。

## 四、只听模式发不出聊天（已修）
- C++ `WebRtcSfuTransport.cpp` 要求 `_uplink_src->getRing()` 非空才广播。
- ring 在 `RtspMediaSourceImp.cpp` 的 `onWrite`（首个 RTP 包）里创建。
- **「只听模式」的用户永久发不出聊天。** 前端 `captureLocalMedia` 的降级链是
  audio+video → audio → video → 全失败。只有全失败时 `media.stream` 为 null，两条上行
  transceiver（`sendonly`，无 track）永不产生 RTP 包，ring 永不创建，此后每条聊天都在服务端
  被丢弃。他看得到别人的消息，自己的发不出去，且没有任何提示。
- 另有一个毫秒级窗口：任何客户端在首包到达前发聊天都会被丢。实践上不可感知，但真实存在。

**处置（已落地）：** 入会时把「有没有任何上行 track」闩到 `session.chatBlocked`；为真时禁用
输入框与发送按钮，composer 上方写明原因，`sendChat` 自己再判一次。不选「自建房间成员表」，
那与 §7.6.1 的取舍冲突且代价远大于收益。

闩定而非每次重算是关键：入会拿到过 track 就已建好 ring，之后关摄像头（`videoTrack` 置 null）
或静音都不销毁它。按"此刻有没有 track"重算会把「关了摄像头」误判成「发不了聊天」。

两条接缝断言守着它（含反向验证：把 `chatBlocked` 强制置 false 会打回）：
- 无媒体入会 → 输入禁用、按钮禁用、提示含「无法发送」与「接收」，绕过 UI 发送也不产生气泡；
- 有媒体入会 → 输入与按钮保持可用、无提示（防止守卫把正常路径一起禁掉）。

第 1 条的毫秒级窗口未处理：修它同样需要成员表，而常态下入会即推流，窗口不可感知。

## 五、未验证（环境限制，非代码问题）

- 媒体包是否真正流转：沙箱禁止绑定 UDP，`iceGatheringState` 停在 `gathering`、候选数为 0，ICE/DTLS 停在 `new`。票 04 已如实标注，本轮复核确认该限制仍在。
- 因此"互看互听"这一条仍未通过人工验收，需在允许 UDP 的环境里做。
- 本轮满员测试的 offer 33128 字节也因此偏小（0 条候选），已在票 10 与 design.md §2.4 记录构成。
