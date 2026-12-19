# 媒体面传输

`WebRtcRoomPeer` 在 `webrtc/WebRtcRoomPeer.h`。它继承 `WebRtcTransportImp`，自己持有一条上行 `RtspMediaSource`，以及按 `seat_id` 索引的下行座位表。房间语义不在这里。见 [ADR 0004](../../adr/0004-room-state-owned-by-signaling-service.md)。

插件名是 `room`，工厂在 `webrtc/WebRtcTransport.cpp` 的 `room_plugin`。它用参数里的 `app` 和 `stream` 找 RTSP 源。源已存在且所有权已经被拿走时，回调得到 `already publishing`。否则新建 `RtspMediaSourceImp` 并拿走所有权。入会鉴权在造传输之前，走 `kBroadcastRoomJoinAuth`。没有监听者就放行。

传输登记在 `WebRtcTransportManager` 里，键是 `getIdentifier()`。`onStartWebRTC` 在 DTLS 之后建好 `MediaTrack`。answer 带 simulcast（任一条 m-line 的 `rtp_rids` 或 `rtp_ssrc_sim` 非空）时，随即 `onShutdown`（清上行源、置 `_ex`、从管理器摘掉），再 `CHECK` 关掉当前套接字；不写上行 SDP，也不挂读环。否则写上行 SDP，再给每个已经声明的座位挂上读环。`close` 只把关流交给 `onShutdown`，调用方线程不写上行源指针。指针在 `onShutdown` 确认当前是本传输 poller 之后才置空，因此关流不会和收包、DataChannel 广播并发读写同一颗 `shared_ptr`。这两处使用前都允许指针为空。DTLS close notify 仍在 poller 上先置空，再进入同一条 `onShutdown`。

## 座位绑定

入口是 `bindSeatsAsync`。HTTP 层在 [媒体面接口](../reference/media-plane-api.md)。实现只在这条传输的 poller 上改 `_seats`。头文件写明回调也在这条线程上，因为 `ring->attach` 有线程亲和。`webrtc/WebRtcRoomPeer.h:31`

一次调用是整表声明，按差量应用。

- 差量键是 `rtp_id`、两条 mid 和 `stream`。活着的源对象不参与比较。
- 没变的行做一次 reconcile。
- 变了的行先拆掉旧座位，再写入新的 `SeatBinding`，然后按 `(vhost, app, stream)` 查找 RTSP 源。查找失败不失败这次调用。`bound` 仍可以是 true，`resolved` 是 false。见 [ADR 0003](../../adr/0003-webroom-seat-source-resolution.md)。
- 表里有、这次数组里没有的 `seat_id` 被拆掉。
- `rtp_id` 为空表示空座，`stream` 一并清空。
- `seat_id` 是任意非空字符串，不要求数字。信令服务整表里的保留行 `seat_id:"share"` 与其它行一样按字符串键处理；没有共享或接收者是共享者本人时 `rtp_id` 为空，按空座同样处理，两条 mid 对应 Layout 尾部的 recvonly 一对。有共享时非共享者的这一行 `rtp_id` 与 `stream` 都是 `<共享者 user_id>.share`，媒体面按普通 `(vhost, app, stream)` 查找 Share Source；流名里的点和非数字 `seat_id` 都无需特殊处理。源没登记时这一行 `bound=true`、`resolved=false`，源注册/注销后由同一个 `kBroadcastMediaChanged` 监听与 `reconcile` 挂上或摘掉 reader。共享者自己那一行保持空声明，所以他的观看连接不会订阅自己的 Share Source。共享连接的 offer 只有一条视频（可选一条音频）、没有 application 或 DataChannel 时，同样走 `room_plugin` 与 `getSeatInfos`，媒体面无额外分支。

参数不合法时在改表之前失败，整次不生效。这包括空的 `seat_id`、两条 mid 相同或对不上 answer、方向不能发送、同一次请求里 mid 重复、有 `rtp_id` 却没有 `stream`。

源缺失不失败这次调用，与头文件和 [ADR 0003](../../adr/0003-webroom-seat-source-resolution.md) 一致。参数不合法仍在改表之前失败，整次不生效。

每个传输只挂一个 `kBroadcastMediaChanged` 监听。匹配的是 schema、app、vhost 和 `binding.stream`。只认 RTSP schema 的事件：兄弟源（见 `GLOSSARY.md` 的 **Sibling source**）与座位读的那颗源共享 tuple、各自注册注销，差量启停一种录制（`startRecord`/`stopRecord`）就会让一个兄弟先死，只按 tuple 匹配会把它的注销当成座位那颗源之死，拆掉仍然有效的 reader。回调按值拷出 tuple、schema 与事件类型再派发回 transport 线程；schema 与 tuple 一样在注销时机（`~MediaSource` 内的 `unregist()`）可安全读，sender 引用不能带进异步任务。绑定直连的补解析不走这条入口，其查找本就只查 RTSP 表。RTSP 源注销时丢掉读环和源的弱引用，但保留 `rtp_id`、`stream` 和 mid，所以 Occupant 还在，只是 `resolved` 变回 false。再次登记到另一颗实例时打日志 `[seat=<id>] reconcile source_switch`，并重新挂读环。主持人重声明座位表导致的换源另打 `[seat=<id>] source_switch`，座位空出去不打换源日志。

如果两条绑定行指向同一个 `stream`，`MediaSource::find` 返回同一颗源；一个 `share` 行的 `stream` 是 `<共享者>.share`，不会与成员自己的上行流 `userId` 撞名（`userId` 不含点）。源注销时同样保留 `rtp_id` 与 `stream` 只把 `resolved` 翻假；源再次登记时 `reconcile` 重新挂上 reader。信令服务的 `on_stream_changed` 对 `.share` 流只翻 `share_resolved`，不改 Seat Resolution，这一区分只在 Go 侧；媒体面对 `share` 行与普通座位行使用同一套绑定、查找与换源逻辑。

vhost 的归一化必须与 `MediaSource` 构造同口径：只有**关闭虚拟主机**（`enableVhost=0`）或 vhost 为空时才折叠成默认 vhost。写反的后果是开关两侧都被折叠，过滤整体失效——另一个 vhost 下同名 app+stream 的注销会被当成这颗源之死。归一化与座位源查找（`MediaSource::find`）也必须同源，否则事件能匹配上、查找却落到另一个 vhost。

`[rtsp] directProxy=0` 时，上行写路径不把包送进同一颗环。座位查找仍走全局 RTSP 表。`close_stream` 关的是 muxer 里已注册的那份源。`WebRtcRoomPeer::close` 不在这次调用里拆掉推流对象，而是把 `onShutdown` 排到调用栈返回之后。muxer 才能把各协议那份源的指针清掉，传输随后从管理器摘掉，晚一轮事件循环。

## 下行发送与 flush

每个座位挂一个 reader 到源环上。回调按包类型把视频和音频分到对应的发送轨，缺哪条轨就跳过哪类包。flush 对整批计数，与包类型无关。这一批能发出去的最后一包带 flush；最后一包的发送轨不在时，flush 落在这一批里前一个发出去的包上。语义与 Talk/Player 的批次末包 flush 同源。`webrtc/WebRtcRoomPeer.cpp` 的 `SeatBinding::attachReaders`。

flush 之所以必须随批：ICE 选中五元组后 socket 的自动 flush 被关掉（`setSendFlushFlag(false)`，`webrtc/WebRtcTransport.cpp` 的 `onIceTransportSelectedTuple`），写入只进发送缓冲，真正出网靠 `flushAll`。常态发送路径里随媒体包触发它的只有这条批末 flush；NACK 重传包也带 flush（`onSendRtp(rtp, true, true, …)`），但它以客户端已收到过包为前提，救不了滞留的混排批尾。批末 flush 失效时，兜底只剩 `onSendRtp` 里每 5 秒一次的周期 SR。

批次由源的 `PacketCache` 刷新策略决定：按类型记最后时间戳，时间戳一变就整批交出、触发包自己进下一批，所以常态批次是单类型连续段；另一类型的包插进同戳分片帧的中段时才出现混排批，且必然与纯批交替。批末 flush 落在这一批的最后一包上，不管它是视频还是音频。

## DataChannel 中继

`ENABLE_SCTP` 下，webroom 传输覆盖 SCTP 接收，不调用基类。所以 `[rtc] datachannel_echo` 对 `type=room` 无效。`conf/config.ini:625`

没有 usrsctp 的环境也能编过整个 webrtc 目标：宏关闭后接收覆写与中继都不参与编译，datachannel 降级为一条告警日志（`webrtc/WebRtcTransport.cpp:614`）。

转发前先看是不是一个 JSON 对象。解析必须先于类型判断：`Json::Value` 默认构造是 null，先判 `isObject()` 再解析的话判断恒为假、解析永不执行，每一帧都被当成「不是 JSON 对象」丢掉，中继整体不可达。正确顺序是解析先执行，解析返回值与 `isObject()` 各判一次，两者同时成立才继续。

- `kind` 必须是字符串。
- `chat` 要求 `text` 是非空字符串。送出的对象是 `kind`、`from`、`text`。
- `state` 要求 `audio_muted` 和 `video_muted` 都是布尔。送出的对象带上这两个字段和 `from`。
- `from` 一律写成这条上行的 `stream`。客户端自己带的 `from` 不采用。

不是 JSON 对象、缺 `kind`、聊天没有文本、状态帧缺布尔、以及其他 `kind`，都打一条 `WarnL` 然后丢掉，不中继。

上行环还不存在时，消息也丢掉。日志要求先发布媒体。此时房间里没有人能从 DataChannel 收到它。

订阅一侧把消息回调装在这个座位唯一的 reader 上，每条聊天只转发一次。发出时 PPID 用 51。`_sctp` 还没有时，发送是空操作。

SCTP 关联在 DTLS 之后建立。单消息上限是 262144 字节。PPID 50 在 SCTP 层就被丢掉，到不了上面的 JSON 判断。

RTP 往外送之前会丢掉和当前绑定 `rtp_id` 不一致的包。轨上的 `rtp_id` 还空着时，这一包会占上它。扩展区在加密前的私有缓冲上清成填充，不为此克隆环上的包，也不改扩展 id。`webrtc/WebRtcRoomPeer.cpp` 的 `onBeforeEncryptRtp`。

## RtpSwitchCorrector

类还在，没有改名。定义在 `webrtc/WebRtcTransport.h:294`，挂在 `MediaTrack::switch_corrector` 上。

`onSourceSwitch()` 只把 `_switch_pending` 设上。座位换源、拆座位，以及清掉发送轨上非空的 `rtp_id` 时都会叫它。

重算发生在切换信号之后的第一个包，因为这时才同时有「上次送出去的 seq / timestamp」和「新源第一包的原始值」。`webrtc/WebRtcTransport.h:291`

- 这条轨的第一包。偏移是 0，输出等于输入。
- 带切换标志的后续包。seq 接成上次输出加 1。timestamp 接成上次输出加 `kDefaultFrameTicks`。这个常量是 `90000/30`，也就是 3000。`webrtc/WebRtcTransport.h:298`
- 其余包沿用同一对偏移。

头文件把 90000 写成视频时钟，并提到音频常见 48000。步进计算不接收每条轨自己的时钟，所以音频换源也走这 3000 个 tick。RTX 不进这个矫正器。

真正改写出包的 payload type 和 SSRC 发生在加密前，按 answer 轨来，不在矫正器里。
