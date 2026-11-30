# 03: 媒体面的 datachannel 房间中继

**Status:** done (commit 06699c53，随后精简)

**What to build:** 媒体面把同一房间内一个 transport 收到的 datachannel 消息转发给该房间的其余
transport，发送人由服务端填写。

对使用者可见的效果：同房间的人在会议中能互相收发文字消息，且看到的发送人名字不可伪造。

**Blocked by:** None (can start immediately)

- [x] 覆写 SCTP 消息回调：不调用基类实现，因此既有的 datachannel 回显对本 transport 不再生效
- [x] 转发时用 transport 已知的 `stream`（即 `user_id`）覆盖客户端自带的发送人字段
- [x] 消息信封同时承载聊天文本与状态自报（静音、摄像头开关），因为两者都是「小、低频」
- [x] 信封结构非法、字段缺失、类型不符时丢弃并记一行日志，不前传
- [x] 房间内除发送者外的每个人各收到恰好一份；发送者自己不收到

取消的条目，理由见下方 2026-12-01 的两条记录：

- ~~房间 → transport 注册表~~：`RingBuffer` 广播已经承担
- ~~4KB 长度上限~~：SCTP 自身的 `maxSctpMessageSize` 已经承担
- ~~每 transport 令牌桶~~：不做限流
- ~~纯函数单测~~：不再有独立可测的纯函数，规则随覆写一起落在 transport 内

## Comments

### 2026-11-30 完成

commit `b176fbab`。`ctest` 8/8 通过，`test_datachannel_relay` 有 17 个用例。

**PPID 差点写错，这是本次最值得记的一条。** 我一开始凭印象写了 `51 /* PPID binary */`——
值和注释里的语义互相矛盾，而且值恰好是对的。查 `webrtc/SctpAssociation.cpp:558` 才确认
50 是 DCEP 控制帧（会被底层丢弃），而仓库 `WebRtcTalk.cpp:123` / `WebRtcPlayer.cpp:265`
的注释写明 **51 = 文本 string，53 = 二进制**。转发的是重新编码过的 JSON 文本，必须用 51：
浏览器按 PPID 决定 `onmessage` 收到字符串还是 `ArrayBuffer`，用 53 前端就得先 decode 才能
`JSON.parse`。已改为具名常量 `kDatachannelPpidString`，注释写清理由。

**实现上的两处结构选择：**

1. **纯逻辑与传输层分离。** 信封解析、令牌桶、房间注册表放 `webrtc/DatachannelRelay.{h,cpp}`，
   不含 SCTP、poller、transport。这是票面「纯函数单测」要求能落地的前提——否则这些规则只能
   靠起一个真 SCTP 连接来验证。
2. **弱引用而非显式注销。** 票面要求「两者择一并写清理由」。选弱引用是因为 transport 的析构
   路径有多条（正常关闭、异常析构、poller 延迟清理），显式注销漏一条就留下死成员。`onDestory`
   里仍显式 `reset()` 一次，但那是为了「别人转发时不会打到一个正在析构的连接上」的时机，
   不是注销机制本身。

**一处超出票面的加项：** `testRelayRunningOutsideLock` 让回调再进注册表查成员数。如果
`broadcast` 持锁调用回调，该用例会自锁挂死。这把「回调在锁外执行」从注释里的一句声明变成了
可验证的约束。

**未覆盖的部分：** 票面第 4 条「覆写 SCTP 回调、不调用基类实现」只有编译期保证，没有运行时
用例。要验证它需要真实 SCTP 连接与 DCEP 建链，那是浏览器接缝（票 10）的范围。这里如实标注，
不假装测过。

### 2026-12-01 返工：删掉自建注册表

commit `06699c53`。上面那套 `RoomRelayRegistry` 是错的——它重复实现了 `RingBuffer` 已有的
「向所有 reader 广播」。

房间的每一路流各有一颗 ring，其 reader 集合就是「谁在看这一路」，也就是会议里除自己外的人。
因此发送方对自己那颗 `_uplink_src` 调 `broadcastMessage`，接收方在座位 reader 上
`setMessageCB` 就够了。`_RingStorage` 用 `weak_ptr` 管理 reader 并自动清理死条目，
`sendMessage` 遍历每个 poller 上的每个 reader——我原先自己写的成员表、注销逻辑、锁、跨 poller
派发全是重造。`WebRtcTalk.cpp:116` 与 `WebRtcPlayer.cpp:258` 用的就是这套。

**这一轮的教训：动手前先看既有机制里有没有。** 我在访谈阶段就断言「没有任何『发到别人』的现成
通道」，只查了 `sendDatachannel` 和 webhook，没往 `MediaSource::broadcastMessage` 查一层。
第十个 `RingReader` 的 `setMessageCB` 就在那里。

**返工发现的一个真边界。** `broadcastMessage` 是 `assert(_ring)`，而 ZLM 的 `assert` 是抛
`AssertFailedException` 的宏，release 下也生效；`_ring` 只在首个 RTP 包到达时才创建。实测：
ring 为空时直接调用，进程以 exit 134 终止。所以改为先判 `getRing()`，为空则记日志丢弃。

单测从 17 个降到 10 个：删掉的都是注册表专属行为（成员自动注销、房间隔离、回调不在锁内），
这些现在由 `RingBuffer` 保证。

### 2026-12-01 二次返工：删掉 `DatachannelRelay.{h,cpp}`

上一轮保留了信封解析与令牌桶，理由是「RingBuffer 不懂消息语义」与「纯函数可测」。审阅意见指出
后两条不成立：

**序列化本来就在 transport 里做，抽出去反而多一层。** 结果是 `parse` 解出结构体、transport 再
`encode` 回字节——而 transports 完全可以读 `Json::Value` 直接判字段、填 `from`、再
`Json::writeString`。项目里 `WebRtcSignalingSession.cpp:53` 等处就是这么写的。中间那个结构体和
两个函数只剩转发作用。

**限流不要。** 每 transport 10 条/秒的令牌桶是为了防滥用，但会议里聊天是低频人工输入，而
SCTP 本身已在链路层承担了流控。多一个桶就多一份状态和一份边界测试。

**4KB 上限也是死的。** `SctpAssociation` 自带 `maxSctpMessageSize`，超长数据在
`OnUsrSctpReceiveSctpData` 之前就被拒。我在上层再判一次是重复。

所以三个文件（`.h` / `.cpp` / `test_datachannel_relay.cpp`）全部删除，规则并入
`WebRtcSfuTransport::OnSctpAssociationMessageReceived`：解析 → 判 `kind` 与对应字段 →
构造输出 `Json::Value`（`from` 用 `_media_info.stream`）→ `Json::writeString` → 广播。

**这一轮教训与上一轮同构：先问「这东西能不能不存在」，再问「怎么写得更好」。**
`DatachannelRelay` 第一版重复了 `RingBuffer` 的广播，第二版重复了 transport 的序列化和 SCTP 的
长度检查。两次都是先建抽象、再发现底下已经有。
