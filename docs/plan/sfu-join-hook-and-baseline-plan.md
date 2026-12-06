# WebRTC SFU：入会 hook 重构与基线收敛规划（v3）

日期：2026-12-06
状态：待执行（等另一个 agent 完成后，在 `feature/develop` 上落地）。hook 取舍已定：`on_sfu_bind` 删、`on_server_keepalive` 删，见 §5.4。

## 本版相对 v1 的改动

| 项 | v1 | v3 |
|---|---|---|
| 入会 plugin 落点 | 新文件 `webrtc/WebRtcSfuPlugin.cpp` | **旧文件** `webrtc/WebRtcTransport.cpp`，紧邻 `push_plugin` |
| 入会接口 | 新文件 `server/WebApiSfu.cpp/.h`，新路由 `/index/api/webrtc_sfu_join` | **不新增接口**，沿用 `/index/api/webrtc?type=sfu` |
| 插件注册名 | `sfu_join` | **`sfu`**（沿用旧名） |
| 旧接口的 token 分支 | 删 | **保留**（`delete_webrtc` 需要它，见 §2） |
| hook 回包约定 | `code:0` + 非空 `err` | **`code != 0`**，全仓只剩一套约定 |
| 入会接口鉴权 | 无 | **仍是旧接口，无 secret**；只有 bind 加 `CHECK_SECRET()` |
| 建源逻辑 | 复制 | **复制**（`push_plugin` 与 `sfu_plugin` 各一份） |
| ADR 编号 | 0009 | **0010**（0009 已被 `0009-sidebar-user-resizable.md` 占用） |
| Go 侧清单 | 缺 fakeplane 细节、浏览器测试配置 | 已补齐，见 §5 |
| `on_server_keepalive` | 保留 | **删除**（hook 5 → 3，`liveness` 一并删，见 §5.4） |

## Context

当前 SFU 的入会鉴权借用 `on_publish`（`push_plugin` 触发 `kBroadcastMediaPublish`），座位绑定鉴权用 `on_sfu_bind`（`kBroadcastSfuBindAuth`）。按新决定改为：

- 新增专用入会 hook `on_sfu_join`，只校验房间成员（沿用 `PublishGate` 语义）；
- **入会入口不变**：仍是 `POST /index/api/webrtc?type=sfu`，由它触发插件表里的 `sfu` 项；不新增 HTTP 路由；
- 插件表里的 `sfu` 项由 `push_plugin<WebRtcSfuTransport>` 换成专用 `sfu_plugin`，**注册名不变**；
- 旧接口的 `type=="sfu"` token 分支保留（它是 `delete_webrtc` 唯一的凭证来源，见 §2），该函数其余部分不动；
- SFU 不再触发 `on_publish`；`on_sfu_bind` 整套删除；`on_server_keepalive` 与 `liveness` 一并删除（§5.4）；
- `/webrtc_sfu_bind` 改用 `CHECK_SECRET()`；
- 保留此前两项决定：RTCP BYE 还原上游；`_ssrc_to_track_send` 拆到 protected、撤销 `getSendTrackByMid`。

## 基线账本（明确）

| 类别 | 文件 / 内容 |
|---|---|
| **回基线（零 diff）** | `/webrtc_sfu_bind` 里的 `NOTICE_EMIT` + `AuthInvoker` 鉴权块；Go 的 `/hook/on_sfu_bind` + `bindGate` + `begin/end`；`conf/config.ini` 的 `on_publish`（上游本来就是空）与 `on_sfu_bind`；bind hook 的测试 |
| **仍在基线、但换内容（不是回基线）** | `src/Common/config.h` / `.cpp`：bind 事件 → join 事件；`server/WebHook.cpp`：bind 监听 → join 监听；`server/pyinvoker.*`：`on_sfu_bind` → `on_sfu_join` |
| **保持现状、不回基线** | `server/WebApi.cpp` 的 `/index/api/webrtc` 函数里 `type=="sfu"` 的 token 分支（约 9 行）。删了它就没有能主动删除 transport 的凭证 |
| **新增文件** | 无 C++ 源文件。仅文档：`docs/adr/0010-sfu-join-auth-and-bind-secret.md` |
| **仍在基线、保留** | `webrtc/WebRtcTransport.cpp` 的 `#include "WebRtcSfuTransport.h"` 与注册行（注册内容从 `push_plugin<WebRtcSfuTransport>` 换成 `sfu_plugin`）；`_ssrc_to_track_send` 拆到 protected；BYE 还原后该分支与上游一致 |
| **仍是本次新增、保留** | `server/WebApi.cpp` 里的 `webrtc_sfu_bind` / `webrtc_sfu_info`（前者换鉴权方式）；`webrtc/WebRtcSfuTransport.*` |

## 1. 入会 plugin（旧文件内新增）

**`webrtc/WebRtcTransport.cpp`**，在 `push_plugin`（2087 行）之后、`play_plugin`（2148 行）之前新增：

```cpp
void sfu_plugin(SocketHelper& sender, const std::string &type, const WebRtcArgs &args, const onCreateWebRtc &cb);
```

实现：

1. `MediaInfo info(args["url"])`，room = `info.app`，user = `info.stream`；
2. 发 `Broadcast::kBroadcastSfuJoinAuth`（room、user、sender、`AuthInvoker`）；
3. 允许后**复制** `push_plugin` 的 invoker 体（2089-2145 行），只把 `Type` 固定成 `WebRtcSfuTransport`、`option` 用 `ProtocolOption()`：
   - `MediaSource::find(RTSP_SCHEMA, ...)`，复用 `RtspMediaSourceImp` + ownership；
   - 找不到则新建 `RtspMediaSourceImp`，`setProtocolOption(ProtocolOption())`；
   - 已存在但拿不到 ownership → `cb(WebRtcException(SockException(Err_other, "already publishing")))`；
   - `WebRtcSfuTransport::create(...)`，`push_src->setListener(rtc)`，`cb(*rtc)`；
4. 拒绝时 `cb(WebRtcException(SockException(Err_other, err)))`，不建源、不建 transport。

**不改 `setWebRtcArgs` 的接线**：注册名仍是 `sfu`，旧接口照旧走 `negotiateSdp`，`setWebRtcArgs`（2186 行，Host IP / `preferred_tcp` / `remb_bitrate` / `cand_udp` / `cand_tcp`）由 `negotiateSdp` 的 listener 自动施加，不需要手调。

**`webrtc/WebRtcTransport.cpp:2265`**：

```cpp
// 之前：WebRtcPluginManager::Instance().registerPlugin("sfu", push_plugin<WebRtcSfuTransport>);
WebRtcPluginManager::Instance().registerPlugin("sfu", sfu_plugin);
```

2264 行处的注释「SFU 会议：与 push 同工厂（含 kBroadcastMediaPublish 鉴权与断连续推认领）」同步改成「专用工厂：入会鉴权走 kBroadcastSfuJoinAuth，建源/认领逻辑与 push 同形」。

**`webrtc/WebRtcSfuTransport.h:39-40`** 的注释「与 `WebRtcPusher::create` 同签名，以便复用 push_plugin 工厂」失真，改为「与 `WebRtcPusher::create` 同签名，便于 sfu_plugin 沿用 push 的建 transport 写法」。

`#include "WebRtcSfuTransport.h"` **保留**（`sfu_plugin` 调 `WebRtcSfuTransport::create`）。

## 2. 入会入口：沿用旧接口

**不新增 HTTP 路由。** `POST /index/api/webrtc?type=sfu&app=..&stream=..` 就是入会入口；`type=sfu` 在插件表里查到 `sfu_plugin`，后者发 `on_sfu_join`。

**`server/WebApi.cpp`**

- `/index/api/webrtc`（2211 行）的 `type=="sfu"` token 分支**保留**：

  ```cpp
  if (type == "sfu") {
      // 会议成员离开时需要 DELETE /index/api/delete_webrtc 的 id+token。
      val["token"] = exchanger.deleteRandStr();
  }
  ```

  依据：`delete_webrtc`（2272 行）`CHECK_ARGS("id", "token")`，并把 `token` 与 `deleteRandStr()` 比对，不一致回 401。Go 的离开、takeover、join 回滚都走它；删掉这段，这三条路径全部 401，只能等 `rtc.timeoutSec` 超时，takeover 还会因 `already publishing` 直接失败。
- 该函数的 `type` 捕获因此保留；除这段外与上游一致，不再有其它 sfu 专属分支。
- 入会接口**不加** `CHECK_SECRET()`：沿用旧接口的公开语义，闸门只有 `on_sfu_join`。

**`/webrtc_sfu_bind`（2314 行）**

- 删整段 `Broadcast::AuthInvoker` + `NOTICE_EMIT(kBroadcastSfuBindAuth, ...)`；
- 函数开头加 `CHECK_SECRET();`；
- 注释里「入会（type=sfu）已由 kBroadcastMediaPublish 把关」改成「入会已由 `on_sfu_join` 把关，这里换成 secret」。

`webrtc_sfu_info` 不动（只读排障，仍不校验 secret）。

## 3. 新 hook 接线（同一批文件内替换）

**`src/Common/config.h:120-121` / `src/Common/config.cpp:70`**

- 删除 `kBroadcastSfuBindAuth` + `BroadcastSfuBindAuthArgs`；
- 同位置新增：

```cpp
extern const std::string kBroadcastSfuJoinAuth;
#define BroadcastSfuJoinAuthArgs const std::string &room_id, const std::string &user_id, toolkit::SockInfo &sender, const Broadcast::AuthInvoker &invoker
```

**`server/WebHook.cpp`**

- 57 行 `kOnSfuBind` → `kOnSfuJoin = HOOK_FIELD "on_sfu_join"`；84 行默认值同步；
- 858 行监听器整体替换：
  - Python 优先 → `PythonInvoker::Instance().on_sfu_join(room_id, user_id, sender, invoker)`；
  - 未启用 hook / 地址为空 → `invoker("")` 放行；
  - body `{app: room_id, stream: user_id, ip, port}`；
  - `do_http_hook` 回包：`err` 非空（网络/状态码/JSON/code!=0 由来）→ `invoker(err)`；`err` 为空 → `invoker("")`。
- 不再读 `obj["err"]`，`err` 字段约定随 `on_sfu_bind` 一起消失。

**`server/pyinvoker.h` / `.cpp`**

- 删除 `on_sfu_bind` 声明、`_on_sfu_bind` 成员、`GET_FUNC` 与实现；
- 新增 `on_sfu_join(room_id, user_id, sender, invoker)`，沿用同样的 GIL / 可选绑定模式。

## 4. 保持此前两项决定（不变）

**`webrtc/WebRtcTransport.cpp`**

- `RTCP_BYE` 恢复上游双向内层 block，删除 13 行说明注释；
- 删除 `getSendTrackByMid` 实现。

**`webrtc/WebRtcTransport.h`**

- 删除 `getSendTrackByMid` 声明；
- `_ssrc_to_track_send` 原地拆到 `protected:`，加注释（子类只读遍历、限 transport poller 线程）。

**`webrtc/WebRtcSfuTransport.h` / `.cpp`**

- 新增 `MediaTrack *findSendTrackByMid(const std::string&)`；
- 替换 4 处 `getSendTrackByMid` 调用。

**`.scratch/webrtc_sfu/issues/05-bye-preserves-send-mapping.md`**

- `Status: wontfix`，Comments 记录还原理由与影响面。

## 5. Go 信令服务（完整清单）

### 5.1 调用面

`media.Negotiate` **不改**：它已经 `POST /index/api/webrtc?type=sfu&app=&stream=&secret=`，入会入口没有变化，`join_tx.go` 与 `takeover_tx.go` 都不用动。

| 文件 | 行 | 改动 |
|---|---|---|
| `internal/media/media.go` | 93-120 | 仅注释：说明 `type=sfu` 现在由 `sfu_plugin` 承接、鉴权在 `on_sfu_join` |
| 同上 | 187-220 | `Bind` 的 query 加 `secret`（`url.Values` 里 `Set("secret", c.secret)`）；绑定不再有 hook，失败只剩 secret/结构/取源三类 |

`AlreadyPublishing` 判定（`media.go:71` 的 `isAlreadyPublishing`）与 takeover 重试逻辑全部保持不变。

### 5.2 hook 面

**`internal/sfu/server.go`**

- 76 行删 `/hook/on_publish`；
- 78 行 `/hook/on_sfu_bind` → `/hook/on_sfu_join`，绑 `handleHookSfuJoin`；
- 顶部「五个 media-plane hook endpoints」→ **三个**（join、stream_changed、server_started）。

**`internal/sfu/hooks.go`**

- 删 `handleHookPublish`（76）、`handleHookSfuBind`（125）、`hookDenyPublish`（56）、`hookDenyBind`（62）；
- 删 `handleHookServerKeepalive`（223-235）与 `liveness` 全套（160-222，含 `keepaliveMissLimit` / `keepaliveInterval`）；
- 新增 `handleHookSfuJoin`：解析 `{app, stream}` → `s.rooms.PublishGate(app, stream)`；拒绝回 `{code:-400, msg: reason}`，允许回 `{code:0}`；
- `hookEnvelope` 删 `Err` 字段（无人再读）；
- 文件头注释整段重写：三个 hook、一套回包约定（`code != 0` 拒绝）。

**`internal/sfu/bindgate.go`**：整文件删除。

**`internal/sfu/server.go`**：81 行删 `/hook/on_server_keepalive` 路由；删 `live *liveness` 字段（33 行）与 `newServer` 里的初始化（58 行）；删 `serve()` 里的 `stopLive` 与 `go s.live.run(stopLive)`（164-166 行）。

**`internal/sfu/server.go` + `join_tx.go` + `leave_tx.go` + `failJoin`**：`binds` 字段与全部 `begin/end` 调用删除（join_tx 有两处、failJoin 的回滚 rebind 一处、leave_tx 一处）。

**`internal/room/seat.go:97`**：`PublishGate` 注释改成「on_sfu_join 的判据」。

### 5.3 测试装置

**`internal/fakeplane/fakeplane.go`**

- 路由 `/index/api/webrtc` 不变（入会入口没换）；`handleNegotiate` 里的 publish hook 调用改成 join hook：POST `{app, stream, ip, port}` 到 `/hook/on_sfu_join`，按 `code != 0` 判拒绝；`firePublishHook` / `PublishHookCall` 更名 `fireJoinHook` / `JoinHookCall`；
- 删 `BindHookBaseURL`、`bindHookCall`、`BindHookCall`（104）、`fireBindHook`（408-420）与 481 行的绑定拒绝注入；
- `handleBind` 期望并校验 `secret` query。

**Go 单测/E2E**：`hooks_test.go`（join 拒绝入会；删 bind-gate 用例；31 行 hook 路径清单）、`media_test.go`（bind 的 secret 断言）、`join_test.go`、`leave_test.go`、`application_mlines_test.go`、`server_test.go`、`test/e2e/e2e_test.go`（178 行配置模板删 `on_server_keepalive`）。

### 5.4 hook 必要性评估（2026-12-06 逐条核对）

改动后 hook 从 5 个降到 3 个。逐条核对代码后的结论：**3 个必要、2 个删除**。

| hook | 代码里的实际作用 | 去掉会怎样 | 判定 |
|---|---|---|---|
| `on_publish` | 入会闸门：`hooks.go:76` → `rooms.PublishGate` | 任何人可直接建 transport/推流 | 由 `on_sfu_join` 取代 |
| `on_sfu_join`（新） | 同一判据 + 容量 + 成员声明校验 | 入会接口无 secret、无其它鉴权，等于完全不设防 | **必要** |
| `on_sfu_bind` | 只放行本进程正在发的 bind：`bindgate.go` | 加 secret 后该判据由 secret 更可靠地承担 | **删（已定）** |
| `on_stream_changed` | `rooms.SetResolution` → `resolved` | 录制门控永久失败、前端永远「接入中」 | **必要** |
| `on_server_started` | `rooms.Clear()`（`hooks.go:151`） | 媒体面重启后房间变僵尸，join 以 `ZLM_ERROR` 拒绝 | **必要** |
| `on_server_keepalive` | 只喂 `liveness`，`Available()` 无生产消费者 | 行为不变，只少一条 10s 一次的日志 | **删（已定）** |

**`on_sfu_bind` 可去的依据。** `bindgate.go` 的注释自己写明了存在理由：in-flight 集合只用来回答「这个 bind 是不是我自己发的」。`CHECK_SECRET()` 直接证明同一件事，且不受进程重启与并发窗口影响。这正是 ADR-0002 里「为什么不是 CHECK_SECRET」要被反转的结论。

**`on_sfu_join` 是入会唯一的闸门。** 入会沿用 `/index/api/webrtc?type=sfu`，该接口不校验 secret；删掉这个 hook，任何人只要能访问 HTTP 端口就能建会议 transport、占住任意 `(app, stream)` 的源。

**`on_stream_changed` 不能去。** 两个消费者：`room.go:337` 的录制门控（Seat 未 resolved 直接拒 `startRecord`，硬功能），以及 `www/webrtc_sfu/js/client.js` 用 `resolved` 决定「接入中/等待画面」文案并触发挂流重试。注意媒体面自己订阅了 `kBroadcastMediaChanged`（`webrtc/WebRtcSfuTransport.cpp:232`），晚注册的源由它自己重解析——所以这个 hook 不是画面通路，而是信令层 `resolved` 状态的唯一来源。替代方案只有轮询（bind 回显或 `getMediaList`），成本更高。它也是保留项里流量最大的一个：`stream_changed_schemas` 能压协议面，但压不到 app 面（SFU 源是 rtsp）。

**`on_server_started` 不能去，没有等价替代。** `getServerConfig` 不暴露启动时间或实例标识（`general.mediaServerId` 是固定默认值），探测不到重启。不清房的后果：成员表还在、transport id 全部失效，后续 join 在 bind 旧 id 时失败并以 `ZLM_ERROR` 拒绝，要等全员重连才自愈。替代只能是拿已知 transport id 去 `webrtc_sfu_info` 试探，比 hook 贵。

**`on_server_keepalive` 已定删除。** 依据：`liveness` 只在 `note/check/run` 内部打转，`Available()` 全模块只有 `hooks_test.go` 在读，spec story 30 的「发现媒体面死亡后停止宣告座位」从未接上——留着就是每 10 秒一次 POST、一段死代码、一份看起来在工作实际不工作的语义。删除范围：

| 位置 | 内容 |
|---|---|
| `internal/sfu/hooks.go` | `handleHookServerKeepalive`（223-235）、`liveness` 全套（160-222，含 `keepaliveMissLimit` / `keepaliveInterval`） |
| `internal/sfu/server.go` | 路由（81）、`live` 字段（33）、`newServer` 初始化（58）、`serve()` 的 `stopLive` 与 `go s.live.run(...)`（164-166） |
| `internal/sfu/hooks_test.go` | `TestKeepaliveThreeMissesMarkMediaPlaneUnavailableThenRestore`（288-325）与 31 行的 hook 路径清单 |
| `test/e2e/e2e_test.go` | 178 行配置模板里的 `on_server_keepalive` |
| `conf/config.ini` | `hook.on_server_keepalive` 整条（含注释） |

代价要写进 ADR 的 Consequences：**信令服务从此不感知媒体面存活**（spec story 30 放弃）。媒体面死掉时，入会会在 `media.Negotiate` 处失败并回 `ZLM_ERROR`，不再是主动的“停止宣告”；房间清理仍靠 `on_server_started`（媒体面重启会发），但“进程挂死但没重启”这一态没有服务级信号。

## 6. 配置、测试、文档

**`conf/config.ini`**

- `hook.on_publish` **置空**（上游本来就是空；SFU 不再触发它）；
- `hook.on_sfu_bind` → `hook.on_sfu_join`，注释从「入会已由 on_publish 把关」改为「入会是本事件唯一的把关点」；
- 其余 `on_stream_changed`、`on_server_started` 不变；`on_server_keepalive` 整条删除（含注释）。

**Python 集成测试**

- `tests/integration/test_webrtc_sfu.py` / `test_webrtc_sfu_dtls.py`：入会 URL **不变**（`/index/api/webrtc?type=sfu`）；bind 继续带 secret；
- `run_hook_server` 的应答从 `{code:0, err}` 改为 `{code:-400, msg}`；`check_sfu_bind_auth` 改成 `check_sfu_join_auth`：
  - hook 拒绝 → 入会失败、响应无 `id`/`sdp`，且 `getMediaList` 查不到 `room1/alice`（证明没建源）；
  - hook 放行 → 入会成功；
  - 删除 bind 被 hook 拒绝的用例（bind 已无 hook）。
- **`tests/integration/test_web_frontend.py:84-86`**：`MEDIA_CONFIG` 的 `[hook]` 段把 `on_publish` / `on_sfu_bind` 换成 `on_sfu_join`，否则媒体面会拿 404 当拒绝，浏览器套件整体挂（**v1 漏了**）。
- `tests/integration/test_config_body_limit.py`：`[hook]` 必备键清单从 5 项改成 **3 项**（`on_sfu_join`、`on_stream_changed`、`on_server_started`）；docstring 里「两个鉴权闸门」改成「一个入会闸门 + 观测点」。

**前端**：`www/webrtc_sfu/` 与 WS 协议零改动（全仓无 `/index/api` 直连）。

**文档**

- 新增 `docs/adr/0010-sfu-join-auth-and-bind-secret.md`：入会改用专用 hook、bind 改用 secret、keepalive 删除；
- `docs/adr/0002-sfu-auth-boundary.md` 顶部标注「入会与 bind 的鉴权方式已被 0010 取代，人数上限仍归信令服务」；
- `docs/plan/webrtc-sfu-docs-plan.md` 的接口清单与 hook 计数按本计划同步（`type=sfu` 保留，hook 3 个，删 `bindGate`）；
- `docs/patch/media-plane-vs-upstream.md`：按 §10 新建台账，逐条记录媒体服务相对基线的改动。

## 7. 行为变化（值得在提交信息里点明）

1. 入会不再触发 `on_publish`，改触发 `on_sfu_join`；hook 从 5 个降到 3 个，回包约定从 2 套降到 1 套（`code != 0` 拒绝）。
2. 入会不再接受 `on_publish` 回包里的转协议开关，改用 `ProtocolOption()`（配置默认值）。与 Go 今天回 `{code:0}` 的效果等价（`jsonToMini({})` 走的就是默认值）。
3. `/webrtc_sfu_bind` 从 hook 鉴权换成 `CHECK_SECRET()`；Go 的 `Bind` 必须带 secret，否则 401。
4. **信令服务不再感知媒体面存活**（`on_server_keepalive` 删除，见 §5.4）。媒体面挂死但未重启时没有主动信号，只能由下一次 `media.Negotiate` 失败暴露。
5. 入会入口、响应形状（含 `token`）、Go 的 `media.Negotiate` 全部不变。

## 8. 验证

1. **编译**

   ```sh
   cmake -S . -B build -DCMAKE_BUILD_TYPE=Release
   cmake --build build -j"$(nproc)" || exit 1
   ls release/linux/*/MediaServer
   ```

2. **符号清理**（应无输出，文档/ADR 除外）

   ```sh
   grep -rn "on_sfu_bind\|kBroadcastSfuBindAuth\|SfuBindAuthArgs\|getSendTrackByMid\|bindGate\|handleHookSfuBind\|hookDenyBind\|hook/on_publish" src server webrtc golang conf tests
   grep -rn "liveness\|keepaliveMissLimit\|on_server_keepalive\|handleHookServerKeepalive" golang/webrtc_sfu conf
   ```

3. **旧接口只保留该保留的 hunk**

   ```sh
   git diff upstream/master -- server/WebApi.cpp
   ```

   应只看到 `type=="sfu"` 的 token 分支与 `webrtc_sfu_bind` / `webrtc_sfu_info` 两段；`/index/api/webrtc` 的其它部分无 diff。

4. **Go**

   ```sh
   cd golang/webrtc_sfu && go test -race -timeout 300s ./...
   ZLM_SFU_BINARY=$PWD/../../release/linux/Release/MediaServer go test -v -timeout 900s -run 'TestE2E' ./...
   ```

5. **Python**

   ```sh
   python3 tests/integration/test_webrtc_sfu.py  --server "$PWD/release/linux/Release/MediaServer"
   python3 tests/integration/test_webrtc_sfu_dtls.py --server "$PWD/release/linux/Release/MediaServer"
   python3 tests/integration/test_config_body_limit.py
   ```

6. **手工断点**

   - `hook.on_sfu_join` 拒绝时：`type=sfu` 入会失败，响应无 `id`/`sdp`，`getMediaList` 查不到该流（没建源）；
   - `/webrtc_sfu_bind` 不带 secret → 鉴权失败；带 secret → 成功；
   - 配一个假的 `on_publish` 地址，SFU 入会不再命中它（只有非 SFU 推流会命中）；
   - 入会响应仍带 `token`，且该 `id`+`token` 能 `DELETE /index/api/delete_webrtc`；
   - takeover：断开后立即以同一 user 重入，能删掉旧 transport 并重新入会。

## 9. 已知残留（写进 ADR 的 Consequences）

- 建源/认领逻辑在 `push_plugin` 与 `sfu_plugin` 各一份，后续改动必须同步两处。
- 入会接口沿用 `/index/api/webrtc?type=sfu`，不校验 secret；`on_sfu_join` 是唯一闸门。若在 media plane 侧加 secret，可用现有约定即可，但本计划不做。
- `webrtc_sfu_info` 依旧不校验 secret（只读，ADR-0002 的理由未变）。
- 信令服务不再有媒体面存活探测（`on_server_keepalive` 与 `liveness` 删除，§5.4）：spec story 30 放弃；“进程挂死未重启”这一态只能由下一次入会失败暴露。需在 ADR-0010 的 Consequences 里写明。

## 10. 基线改动盘点与台账

**待办（执行阶段第一步，先于任何代码改动）：** 盘点媒体服务相对 `upstream/master` 的**全部**改动，逐条写清"改了哪些、为什么"，记录到新建的 `docs/patch/media-plane-vs-upstream.md`。

范围：`src/`、`server/`、`webrtc/`、`conf/config.ini`、媒体面测试与 CI。
**不含** `golang/webrtc_sfu/`（Go 信令服务）与 `www/webrtc_sfu/`、`tests/js/`（前端）。

口径：`git diff upstream/master --name-status`，去掉上述排除目录后逐文件过一遍；每条记「文件 / 改了什么 / 为什么 / 来源（ADR、`.scratch` 票、上游 issue）」。盘点时特别留意**不属于本次功能**的顺带修改，单独成节。

**后续规则（长期有效）：**

1. 每一次对 `upstream/master` 已存在文件的修改，或为媒体服务新增文件，**在落地的同一次提交里**把条目追加到 `docs/patch/media-plane-vs-upstream.md`。
2. 条目不写代码细节，只写结论、理由与来源。
3. 改动回退时删掉条目，并在台账「历史」留一行。
4. 硬决策仍写 ADR，台账链接过去。

**执行顺序：** 建台账（盘点）→ §1–§6 各批代码改动 → 每批同步追加条目。

## 落地

等另一个 agent 完成后，切 `feature/develop` 并 `git pull`，先确认旧 hunk 仍在。执行顺序：

1. 按 §10 完成盘点，建立 `docs/patch/media-plane-vs-upstream.md`；
2. 「C++ 插件与 hook 接线 → bind 换 secret → Go → 配置/测试/ADR」逐批落地，每批提交前把改动补进台账。

只改工作区并验证，不推送；是否提交由你确认。

### 进度

| 批次 | 状态 |
|---|---|
| 本计划文档 | 2026-12-06 按 v3 定稿 |
| §10 基线改动盘点与台账 `docs/patch/media-plane-vs-upstream.md` | 未开始（执行阶段第一步） |
| `docs/adr/0010`、`0002` 标注、`docs/plan/webrtc-sfu-docs-plan.md` 的接口/hook 计数 | 未开始，随代码批次一起提交 |
| `.scratch/webrtc_sfu/issues/05-bye-preserves-send-mapping.md` 标 `wontfix` | 未做，需与 BYE 还原的代码改动同批（否则票据与工作区状态互相矛盾） |
| 代码：C++ / Go / 配置 / 测试 | 实施中（含信令 stderr 彩色日志附加项） |
| 信令彩色日志（附加） | stderr 按级别 ANSI，文件无色；媒体面 ZLToolKit 已具备，不改 C++ |
