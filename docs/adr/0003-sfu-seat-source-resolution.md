# SFU 座位按 tuple 解析源，不用自建注册表

座位的源在每次需要时按 `(vhost, app, stream)` 查 `MediaSource` 全局表，不缓存源对象
身份、不自建注册表、不把 `RtspMediaSourceImp` 当成"对外那颗源"。

座位因此拆成两个正交状态（见 `GLOSSARY.md`）：**Seat Declaration**（要读什么，由
`rtp_id` + `stream` + 一对 mid 组成）与 **Seat Resolution**（声明解析到了哪颗
`RtspMediaSource`）。回显里 `bound` 报前者，`resolved` 报后者。
## 触发这次决定的事实

初版实现按 `(app, stream)` 维护了一张 `s_room_src` 弱引用表，登记 transport 自己的
`_uplink_src`。它在 `[rtsp] directProxy=0`（解复用/转协议）时指向一颗**永远不会有
ring 的空壳源**：

- `push_plugin` 建的 `_uplink_src` 是 `RtspMediaSourceImp`。
- `RtspMediaSourceImp::onWrite` 只在 `directProxy=1` 时调 `RtspMediaSource::onWrite`，
  而 ring 是那条路径上首个 RTP 包才创建的。`directProxy=0` 时 ring 永不创建，
  `setSdp` 里的 `if (_ring) regist()` 永不成立，该源永不进全局表。
- 真正承载媒体的是 `_muxer->_rtsp->_media_src`，一颗 tuple 相同、对象不同的
  `RtspMediaSource`。

所以自建表查到的对象既没有 ring（挂不上 reader），也不等于注册事件的发送者
（按对象地址比对的补挂永不命中）。按 tuple 查全局表恰好同时覆盖两种模式：
`directProxy=1` 查到 `_uplink_src` 自身，`directProxy=0` 查到 muxer 内那颗。

回归证据：`tests/integration/test_webrtc_sfu_dtls.py --rtsp-direct-proxy 0` 的
late-publisher 场景，在旧实现上稳定失败（`bound seat never produced downlink packets`），
在新实现上稳定通过。

## 三个决定及其代价

### 1. 删除自建表，改为按 tuple 查全局表

代价：拼错 `stream` 不再当场报错。源不存在与源尚未注册在全局表里无法区分，而绑定
必须允许早于首包（否则 late-publisher 能力被废）。补偿手段是回显 `resolved=false`
与 `stream`，让调用方事后发现。

替代方案是否定过的：保留自建表但只存 tuple（仍要自己维护第二份注册状态，而全局表
已经是那份状态）；或在 `directProxy=0` 时探测 `_uplink_src->getMuxer()->getMediaSource()`
（把 SFU 焊死在某个具体上游实现上，`directProxy` 分支一变又失效）。

### 2. 座位用弱引用持有已解析的源

代价：多处 `.lock()`，且判断"源是否变化"必须先 lock。

换来的是解复用模式下的重连续推不被卡死：若座位持强引用，成员断线后源引用计数不为 0，
析构与 `unregist()` 都不发生，全局表里那条弱引用仍有效；成员重连时 `push_plugin` 查到
的是**旧对象**，`dynamic_pointer_cast<RtspMediaSourceImp>` 在解复用模式下失败（查到的是
muxer 内那颗普通 `RtspMediaSource`），于是返回 `already publishing`，而只要座位不断，
这个状态永远不结束。弱引用让源正常析构并在重连时重建，座位按 tuple 自动接上。

### 3. `bound` 与 `resolved` 分开

代价：接口字段增加一个。

不分开的后果是 `bound` 会"自己变假"：成员断线后座位保留声明但清掉解析缓存，若
`bound` 仍表示"源非空"，回显从 `true` 变成 `false`，调用方只能理解为自己的绑定丢了，
进而重发整表（无效）甚至判定座位空出去分配新人，把重连回来的成员顶掉。

这也把实现拉回 `docs/webrtc_sfu/design.md` §7.4 原本的描述：`bound` 表示声明式绑定
已生效，不代表媒体在流动。

## Consequences

- 座位绑定不再因源不存在而失败。拼错 `stream` 不再当场报错，只能靠回显的
  `resolved: false` 与 `stream` 事后发现。
- `SeatBinding::source` 是弱引用，读它必须 `lock()`；判断"源是否变化"也以一次
  `lock()` 为准，不能比较缓存的裸指针。
- 座位与源的生命周期解耦：源注销后座位保留声明（`bound: true`）而清掉解析
  （`resolved: false`），重连续推后按 tuple 自动接上。这依赖 `kBroadcastMediaChanged`
  的两条事件，两条都必须按 tuple 匹配而不能按对象地址匹配。
- `vhost` 比较依赖 `enableVhost` 归一化。关闭 vhost 时跨 vhost 的同名流本就并进同一颗
  源，因此这个比较是放宽而不是收紧。
- 回显多一个 `resolved` 字段，调用方需要区分"声明丢了"与"声明在但源还没来"。

## 对账细节

- 绑定入口只校验声明（`rtp_id` 非空则 `stream` 必填），不校验源是否存在。
- `rtp_id` 为空即无声明，`stream` 一律忽略。否则会出现 `bound=false` 却
  `resolved=true` 的自相矛盾回显：空位被当成已声明座位解析并挂上 reader。
- 源注册/注销都通过 `kBroadcastMediaChanged` 按 tuple 对账，`app` 与 `vhost` 都要匹配。
  `vhost` 的比较必须先按 `enableVhost` 归一化：`enableVhost=0`（默认）时所有 vhost 都
  并进 `DEFAULT_VHOST`，事件里的原值与本 transport 记下的值直接比会误判。
- 注销事件断 reader 并清缓存但保留声明；注册事件重新解析。
- 监听回调只按值拷出 `MediaTuple` 与事件类型。注销事件在 `~MediaSource` 中发出，那一刻
  `shared_from_this()` 会抛 `bad_weak_ptr`，携带 `sender` 引用进异步任务是错的。
- 重解析到不同实例时按一次换源处理（`onSourceSwitch`），因为新实例的 seq/ts 重新编号，
  否则接收端 jitter buffer 会把编号回退判成丢包或乱序。
- 差量判定只看声明。把源纳入比较会让一次源注销看起来像整表都变了，逐座位重打
  `source_switch`。"声明未变但源可能已就绪"的补解析走与注册事件同一条对账函数，
  避免两处各写一遍解析 + 挂读而规则分叉。

## 修订注

**2026-12-09**：对账判据从 tuple 补上 schema 维。原设计只按 `(vhost, app, stream)`
匹配 `kBroadcastMediaChanged`，但兄弟源（见 `GLOSSARY.md` 的 **Sibling source**）与
座位读的那颗 RTSP 源共享 tuple、各自注册注销——`stopRecord(hls)` 只拆 muxer 内的
`_hls`，HLS 兄弟源注销而 RTSP 源仍注册，事件却与"座位那颗源之死"无法区分，仍然
有效的 reader 被误拆、远端画面定格。现在对账入口 `onRoomSourceChanged` 对非 RTSP
schema 的事件早退，注册与注销两分支同被入口守卫覆盖；绑定直连路径不经过该入口，
其解析（`resolveSeatSource`）本就只查 RTSP 表，不加判据。事件回调改为按值拷出
tuple、schema 与事件类型：schema 构造时赋值，注销事件发自 `~MediaSource` 内的
`unregist()`，成员仍存活，与 tuple 一样两种时机都可安全读；sender 引用照旧不能
带进异步任务。回归钉子：`tests/integration/test_webrtc_sfu_dtls.py` 的 sibling
record stop 场景（修复前 `resolved` 翻 false、packets 停涨；修复后保持 true 且
继续增长）。

**2026-12-10**：`directProxy=0` 时关掉 muxer 里已注册的那份源，若在
`MultiMediaSourceMuxer::close` 还没返回时放下 `RtspMediaSourceImp` 的最后一个强引用，
muxer 会在 `close` 返回前析构，SFU 传输留在管理器里。`WebRtcSfuTransport::close`
把 `onShutdown` 排到调用栈返回之后再放下这颗引用。基线的 `MultiMediaSourceMuxer::close` 不改。
