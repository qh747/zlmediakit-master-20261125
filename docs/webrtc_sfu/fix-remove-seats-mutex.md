# 修复方案：移除 `WebRtcSfuTransport` 座位表的互斥锁 `_seats_mtx`

状态：方案，未实施。本文只说明原因与修复方式，未改动任何代码，也未执行构建或测试。
撰写日期：2026-12-04。文中行号以撰写时的工作区为准。

标记约定：`[已核实]` 表示结论对应到了具体代码行；`[推断]` 表示由已核实的事实推出，没有做运行时验证；`[未知]` 表示本次没有核实。

## 1. 结论

`webrtc/WebRtcSfuTransport.cpp` 里保护座位表 `_seats` 的 `_seats_mtx` 可以移除，但要分两步：先把 `onShutdown` 收敛到 transport 自己的 poller 线程，再删锁。

- **为什么能移除**：`_seats` 有五个加锁点，其中四个只从 transport 的 poller 线程进入，彼此已经串行，锁对它们不起作用。第五个 `onShutdown` 有两条跨线程入口，而在这两条路径上，锁保护不了真正会竞争的状态（§3.3）。
- **为什么要先做第一步**：只删锁而不收敛线程，这两条跨线程入口就成了对 `_seats` 的无保护访问。
- **死锁**：按当前调用图不会发生（§3.4）。
- **CPU 占用**：这把锁不在 RTP 转发热路径上，移除它不会缩短任何耗时（§3.5）。

"改成异步回调"和"移除锁"是同一件事：控制面本来就把工作异步投递到 transport 的 poller，投递到同一个线程就是串行化手段（§3.6）。

## 2. 背景

### 2.1 锁保护的对象

`_seats_mtx` 与座位表 `_seats` 相邻声明（`webrtc/WebRtcSfuTransport.h:159-160`）。全仓库只有五处对它加锁，`_seats` 也只在这五处被读写 [已核实]。

| 加锁点（`webrtc/WebRtcSfuTransport.cpp`） | 所在函数 | 职责 |
|---|---|---|
| 317 | `onStartWebRTC` | DTLS 完成后给全部座位补挂 reader |
| 367 | `onShutdown` | 连接关闭时断开全部座位并清表 |
| 542 | `onRoomSourceChanged` | 源注册或注销时对账座位 |
| 778 | `bindSeatsOnTransportThread` | 按差量应用整表座位声明 |
| 868 | `getSeatInfoListOnTransportThread` | 回显座位表与发送统计 |

仓库文档中没有找到这把锁的引入缘由：检索 `docs/` 与 `.scratch/` 下的 Markdown，没有针对 `_seats_mtx` 的说明 [已核实]。

### 2.2 转发热路径不经过这把锁

座位的 RTP 转发回调（`webrtc/WebRtcSfuTransport.cpp:447-485`）不拿 `_seats_mtx` [已核实]。它只做三件事：按 `mid` 取 `MediaTrack`、读写 `track->rtp_id`、调用 `onSendRtp`。每个下行 RTP 包都走这条回调。

### 2.3 控制面已经是异步投递

绑定、回显、源变更对账三个入口都先用 `getPoller()->async(…, false)` 切到 transport 线程再执行（`webrtc/WebRtcSfuTransport.cpp:261-265`、`634-657`、`662-670`）[已核实]。这样做的原因是 `ring->attach` 只能在 poller 线程调用，否则抛异常（`3rdpart/ZLToolKit/src/Util/RingBuffer.h:316-318`）[已核实]。

## 3. 原因

### 3.1 五个加锁点各自在哪个线程

| 加锁点 | 进入路径 | 线程 |
|---|---|---|
| 542 `onRoomSourceChanged` | `getPoller()->async(…, false)`（`webrtc/WebRtcSfuTransport.cpp:261-265`） | transport poller [已核实] |
| 778 `bindSeatsOnTransportThread` | 同上（`webrtc/WebRtcSfuTransport.cpp:634-657`） | transport poller [已核实] |
| 868 `getSeatInfoListOnTransportThread` | 同上（`webrtc/WebRtcSfuTransport.cpp:662-670`） | transport poller [已核实] |
| 317 `onStartWebRTC` | DTLS 回调（`webrtc/WebRtcTransport.cpp:487`）← `inputSockData`（`790-798`）← `WebRtcSession::onRecv_l`（`webrtc/WebRtcSession.cpp:57-96`） | transport poller [已核实] |
| 367 `onShutdown` | 定时器、`safeShutdown`、`close()`，见下文 | 多数在 transport poller，有两条例外 |

补充说明：

- `may_sync=false` 表示即使当前线程就是 poller 线程也不内联执行，一律入队（`3rdpart/ZLToolKit/src/Poller/EventPoller.cpp:278-283`）[已核实]。
- `WebRtcSession::onRecv_l` 发现自己与 transport 不在同一个 poller 时，会先把会话迁移到 transport 的 poller（`webrtc/WebRtcSession.cpp:66-88`），然后才调用 `inputSockData`（`webrtc/WebRtcSession.cpp:95`）[已核实]。
- `onShutdown` 的常规入口都在 transport poller 上 [已核实]：
  - 两个超时定时器创建时都传了 `getPoller()`（`webrtc/WebRtcTransport.cpp:424-436`、`860-872`）。
  - `safeShutdown` 把调用投递到 `getPoller()`（`webrtc/WebRtcTransport.cpp:1966-1973`）。`DELETE /index/api/delete_webrtc` 走的就是它（`server/WebApi.cpp:2281`）。
  - `close()`：仓库内检索到的调用点都先投递到源的 `getOwnerPoller()`，而本类的 `getOwnerPoller` 返回 `getPoller()`（`webrtc/WebRtcSfuTransport.cpp:293-295`）。这些调用点是 `server/WebApi.cpp:1161`、`server/WebApi.cpp:1188`、`server/WebHook.cpp:692`、`server/WebHook.cpp:727`、`src/Common/MediaSource.cpp:710`、`src/Common/MediaSource.cpp:716`、`src/Shell/ShellCMD.h:39`。

### 3.2 两条跨线程例外

两条都落在 `onShutdown` 上 [已核实]：

1. **SDP 解析失败**。`getAnswerSdp` 解析失败时直接调用 `onShutdown`（`webrtc/WebRtcTransport.cpp:753`）。transport 由 `push_plugin` 创建在 `EventPollerPool::Instance().getPoller()` 返回的 poller 上（`webrtc/WebRtcTransport.cpp:2131`），而 `getAnswerSdp` 在 `negotiateSdp` 的回调里执行（`server/WebApi.cpp:2219-2222`），属于 HTTP 侧的线程。两者不保证是同一个线程。
2. **C API 直调**。`mk_media_source_close` 在调用方线程直接执行 `src->close(force)`（`api/source/mk_events_objects.cpp:299-303`）。本类的 `close()` 不切线程，直接调用 `onShutdown`（`webrtc/WebRtcSfuTransport.cpp:269-270`）。

### 3.3 例外路径上，锁保护不了的状态

`_seats_mtx` 只覆盖座位表。跨线程进入 `onShutdown` 时，下面这些状态的访问不在锁的保护范围内 [已核实]：

| 状态 | 锁内的访问 | 锁外的访问 |
|---|---|---|
| `MediaTrack::rtp_id`、`RtpSwitchCorrector` | `switchSeatTracksLocked` 写入（`webrtc/WebRtcSfuTransport.cpp:381-385`） | 转发回调读 `rtp_id`（`webrtc/WebRtcSfuTransport.cpp:458`、`463`），并经 `onSendRtp`（`483`）使用校正器 |
| `_uplink_src` | 无 | `close()` 置空（`webrtc/WebRtcSfuTransport.cpp:273`），`onShutdown` 置空（`373`），`onRecvRtp` 读取（`301-303`） |

[推断] 有锁时，这两条路径上 `_seats` 本身没有竞态，但上表的状态存在数据竞争。只有把入口收敛到 poller 线程才能同时解决两者，锁做不到。

[推断] 例外 1 发生时 `_seats` 是空表：绑定要用 answer 里的 `mid` 做校验（`webrtc/WebRtcSfuTransport.cpp:724-740`），transport 的 id 要等 `getAnswerSdp` 成功后才随响应返回（`server/WebApi.cpp:2222-2223`）。因此例外 1 目前只是跨线程访问一张空表，没有并发的对象。例外 2 没有这个保障。该推断的前提见 §6 第 3 条。

### 3.4 死锁：当前不会发生

[推断] 死锁需要重入、锁序反转、持锁等待其他线程三者之一，当前都不成立：

- **没有重入**。锁内调用的是 `ring->attach`、`reader.reset()`、`MediaSource::find` 和经回放触发的 `onSendRtp`，这条链上没有再次进入任何给 `_seats` 加锁的函数。reader 数量变化最终到达 `MediaSourceEvent::onReaderChanged`（`src/Common/MediaSource.cpp:258-270`、`659-720`），本类没有覆写它。
- **没有锁序反转**。只存在"`_seats_mtx` 在前"的方向：`RingBuffer::attach` 内部的 `_mtx_map`（`3rdpart/ZLToolKit/src/Util/RingBuffer.h:421`），`MediaSource::find` 内部的 `s_media_source_mtx`（`src/Common/MediaSource.cpp:360`）。反方向不存在：
  - `regist` 和 `unregist` 都在 `emitEvent` 之前释放 `s_media_source_mtx`（`src/Common/MediaSource.cpp:518-534`、`565-573`）[已核实]。
  - 源变更监听器用 `async(…, false)` 投递（`webrtc/WebRtcSfuTransport.cpp:261-265`），不会在 `emitEvent` 的调用栈里同步执行 [已核实]。
  - `RingBuffer::write` 持有 `_mtx_map` 时也只入队（`3rdpart/ZLToolKit/src/Util/RingBuffer.h:396-402`）[已核实]。
- **没有持锁等待**。锁内没有同步等待其他线程的调用，所有 `async` 都是非阻塞的。

### 3.5 CPU 占用：锁不是耗时来源

- [已核实] 锁只出现在 §2.1 的五个控制面入口，RTP 转发回调不拿锁（§2.2）。
- [推断] 锁不会增加锁内工作的耗时，只会让同时抢锁的另一个线程等待。除 §3.2 的两条例外外，仓库内没有第二个线程会同时进入这些加锁点。
- [已核实] 控制面真正的耗时点是挂读时同步回放 GOP 缓存：`setReadCB` 触发 `flushGop`（`3rdpart/ZLToolKit/src/Util/RingBuffer.h:76-83`、`105-118`），把缓存的包逐个送进 `onSendRtp`。回放的范围是一段 GOP：缓存只保留 1 个 GOP（`RingBuffer` 构造函数的默认值，`3rdpart/ZLToolKit/src/Util/RingBuffer.h:380`；创建处 `src/Rtsp/RtspMediaSourceImp.cpp:31` 未传该参数），缓存容量是 `RTP_GOP_SIZE`（512，`src/Rtsp/RtspMediaSource.h:22`、`58`），挂读时没有传更小的 `max_gop_size`（`webrtc/WebRtcSfuTransport.cpp:435`，默认值见 `3rdpart/ZLToolKit/src/Util/RingBuffer.h:418`）。
- [未知] 回放一段 GOP 的实际耗时没有测量。这部分工作无论有没有锁都在 transport poller 上执行，移除锁不会改变它。若要缩短，应调整挂读时的回放量，不属于本方案。

### 3.6 "改成异步回调"与移除锁等价

[已核实] 绑定、回显、源变更对账已经是异步投递到 transport poller（§2.3）。异步投递本身不提供互斥，它只是把工作集中到一个线程上，由这个线程提供串行。所以"用异步回调代替锁"的实际含义是"让所有入口都落在 transport poller 上，然后不再需要锁"。

## 4. 修复方式

以下均为方案，未实施。

### 4.1 第一步：`onShutdown` 收敛到 transport poller

在 `WebRtcSfuTransport::onShutdown` 开头加线程判断，不在 transport poller 上时改走 `safeShutdown`。示意代码（未应用）：

```cpp
void WebRtcSfuTransport::onShutdown(const SockException &ex) {
    // 座位表只在 transport 自己的 poller 线程上读写。基类在 SDP 解析失败时会从信令线程
    // 直接调用本函数，C API mk_media_source_close 也会从调用方线程经 close() 进来，
    // 所以不在本线程时先切回 poller。
    if (!getPoller()->isCurrentThread()) {
        safeShutdown(ex);
        return;
    }
    // 以下为原有逻辑
    NoticeCenter::Instance().delListener(this, Broadcast::kBroadcastMediaChanged);
    for (auto &pr : _seats) {
        detachSeatLocked(pr.second);
    }
    _seats.clear();
    _uplink_src = nullptr;
    WebRtcTransportImp::onShutdown(ex);
}
```

- **为什么放在这里**：一处改动同时覆盖 §3.2 的两条入口。SDP 解析失败是基类 `WebRtcTransport` 的代码，push、play、talk、sfu 四种类型共用（`webrtc/WebRtcTransport.cpp:2261-2265`），不宜为 SFU 单独修改。
- **不会递归**：`safeShutdown` 投递的任务在 transport poller 上执行（`webrtc/WebRtcTransport.cpp:1966-1973`），回到本函数时 `isCurrentThread()` 为真，直接执行原有逻辑。
- **`safeShutdown` 是公开接口**：声明于 `webrtc/WebRtcTransport.h:445`，`server/WebApi.cpp:2281` 已在外部使用。

### 4.2 第二步：移除锁

| 位置 | 改动 |
|---|---|
| `webrtc/WebRtcSfuTransport.h:159` | 删除 `std::mutex _seats_mtx;` |
| `webrtc/WebRtcSfuTransport.h:15` | 删除 `#include <mutex>`，头文件中只有该成员用到它 |
| `webrtc/WebRtcSfuTransport.cpp:317`、`367`、`542`、`778`、`868` | 删除五处 `std::lock_guard<std::mutex> lock(_seats_mtx);`，外层只为加锁而设的花括号作用域可一并整理 |

### 4.3 第三步：同步注释

[推断] 移除锁以后，"座位表只在 transport poller 线程上读写"成为一项必须遵守的约定，而编译器无法检查，所以需要写进注释。

| 位置 | 改动 |
|---|---|
| `webrtc/WebRtcSfuTransport.h:159-160` | 在 `_seats` 声明处写明约定：所有读写只在 transport poller 线程进行，不加锁。并说明原因：转发回调在锁外读 `MediaTrack::rtp_id`，依赖的是同一个线程 |
| `webrtc/WebRtcSfuTransport.h:163-187` | 四处"调用方须持有 `_seats_mtx`"改为"调用方须在 transport poller 线程调用" |

可选：

- 四个带 `Locked` 后缀的函数（`switchSeatTracksLocked` 等）可以去掉后缀，避免名字暗示仍有一把锁。这是命名整理，不影响行为。
- `webrtc/WebRtcSfuTransport.cpp:252-260` 的注释称 reader 析构跨线程会抛异常，与代码不符 [已核实]：会抛异常的只有 `attach`（`3rdpart/ZLToolKit/src/Util/RingBuffer.h:316-318`），reader 的回收只是把任务入队（`3rdpart/ZLToolKit/src/Util/RingBuffer.h:321-329`）。可以顺手修正表述。

### 4.4 行为变化

| 调用方 | 变化 |
|---|---|
| 已经在 transport poller 上的调用（定时器、DTLS 回调、`delete_webrtc`、HTTP `close_stream` 等） | 无变化。线程判断为真，走原有逻辑 |
| C API `mk_media_source_close` 在其他线程调用 | `close()` 立即返回，关闭在 transport poller 上稍后执行 [推断] |
| SDP 解析失败 | `getAnswerSdp` 仍然抛出异常，HTTP 响应不变；关闭延后到 transport poller 的一轮事件循环之后 [推断] |

[推断] `onShutdown` 被调用多次的情况现在就存在（例如定时器超时之后 DTLS 又关闭），新增的延后执行不会引入新的重复。对座位表而言该函数可以重复执行，第二次执行时表已清空。

### 4.5 不在本次范围内

- **挂读时的 GOP 回放量**（§3.5）。它决定 transport poller 被占用的时间，与锁无关。
- **`webrtc/WebRtcPusher::close`** 的相同写法（`webrtc/WebRtcPusher.cpp:50-56`）。`WebRtcPusher` 没有座位表，不受本问题影响。
- **`close()` 中的 `_uplink_src = nullptr`**（`webrtc/WebRtcSfuTransport.cpp:273`）。在 C API 路径上它仍是一次跨线程写。它能否改为只依赖 `onShutdown` 里的那次置空（`webrtc/WebRtcSfuTransport.cpp:373`），涉及断连续推时的所有权时序，[未知]，需要单独评估。

## 5. 验证方式

以下均未执行。

1. **编译门禁**。按 `AGENTS.md` 的验证判据：`cmake --build` 退出码为 0，且 `release/linux/Release/MediaServer` 存在。
2. **既有集成套件**。两个脚本都在 `tests/integration/` 下 [已核实]。
   - `test_webrtc_sfu.py`：调用绑定、回显、`delete_webrtc` 接口，覆盖的验收项记录在 `.scratch/webrtc_sfu/issues/02-seat-bind-api.md`。[推断] 它覆盖加锁点 778、868，以及经 `safeShutdown` 进入的 367。
   - `test_webrtc_sfu_dtls.py`：脚本输出 `REAL MEDIA PATH OK`（`tests/integration/test_webrtc_sfu_dtls.py:163`）和 `LATE PUBLISHER PATH OK`（`tests/integration/test_webrtc_sfu_dtls.py:272`）。[推断] 它覆盖加锁点 317 和 542。
3. **建议新增的用例**。两个既有脚本里检索不到 `close_stream` [已核实]，§3.2 的两条例外也没有覆盖：
   - 对已绑定座位的 SFU transport 调用 `/index/api/close_stream`，确认 transport 关闭、座位 reader 释放、进程不崩溃。
   - 向 `/index/api/webrtc?type=sfu` 提交无法解析的 offer，确认返回错误响应，且 transport 的 id 随后查询不到。
4. **可选：用 ThreadSanitizer 构建后**重跑上述用例，确认没有新的数据竞争报告。本仓库能否在 ThreadSanitizer 下完成构建，[未知]。

## 6. 未核实事项

1. `webrtc/WebRtcSfuTransport.cpp:182-186` 的注释称 ZLM 的 `assert` 在 Release 下也会抛异常。本次只核实到 `Assert_Throw` 会抛出 `AssertFailedException`（`3rdpart/ZLToolKit/src/Util/util.cpp:717-727`），没有找到 `assert` 宏的定义及其生效条件。因此本方案不建议用 `assert` 做线程检查。
2. §3.5 中 GOP 回放的实际耗时没有测量。
3. §3.3 中"例外 1 发生时 `_seats` 是空表"是推断，前提是 `getAnswerSdp` 失败发生在任何绑定之前。有两处可能不满足这个前提，本次没有核实：`WebRtcPluginManager` 允许设置自定义 listener，它在 `getAnswerSdp` 之前就能拿到 transport（`webrtc/WebRtcTransport.cpp:2062-2069`）；datachannel 信令路径也会调用 `getAnswerSdp`（`webrtc/WebRtcSignalingPeer.cpp:163`、`411`）。
4. §4.5 中 `close()` 的 `_uplink_src = nullptr` 能否删除，没有核实。
