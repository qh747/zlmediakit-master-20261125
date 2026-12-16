# webroom 座位绑定走 hook 鉴权，人数上限留在信令服务

> **部分取代（2026-12-07）**：入会与 bind 的鉴权方式已被
> [ADR-0010](0010-webroom-join-auth-and-bind-secret.md) 取代（入会 `on_room_join`、bind
> `CHECK_SECRET()`）。**人数上限仍归信令服务**这一条仍然有效。下文保留为历史依据。

`POST /index/api/webRoomBinding` 触发 `kBroadcastRoomBindAuth`，由 `hook.on_room_bind`
判定是否放行。返回体 `err` 非空即拒绝；未配置 hook 地址或无人监听时默认放行，与
`kBroadcastMediaPublish` / `kBroadcastMediaPlayed` 的语义一致。

座位绑定本身不校验人数上限、不校验 m-line 数。人数上限是业务策略，只在 Go 信令服务
校验；在 C++ 侧重复实现一遍与「配置都在 Go」的冲突在于：绕过信令直连的调用者本来就能
自行伪造一份合法 offer，媒体面拦不住真正的攻击面。

## 为什么不是 CHECK_SECRET

初版本文档写过「`/index/api/webrtc` 系列接口不带 `CHECK_SECRET`，与既有接口一致」。
这条论据不成立，已核实三处事实：

| 接口 | 调用者 | 鉴权 |
| --- | --- | --- |
| `/index/api/webrtc` | 浏览器 / WHIP 客户端 | 无 secret |
| `/index/api/delete_webrtc` | 客户端 | **id + token**（`deleteRandStr()`） |
| `kBroadcastMediaPublish` / `Played` | 浏览器推拉流 | **hook，无监听则放行** |

同一系列里 `delete_webrtc` 就带鉴权，且入会本身已经过 `kBroadcastMediaPublish`。
所以「与既有接口一致，因此不需要鉴权」是把同一系列内部的分歧说成了统一。

真正的问题不在"secret 还是 token"，在于**绑定的效果是把某个 transport 的下行源改写成
任意流**。不设门禁时，任何能访问 HTTP 端口的人都能重绑他人座位、劫持其画面；而
transport id 并不保密——`getServerPrefix()` 是 `base64(服务器 IP + rtc udp 端口 + tcp
端口)`，后接从 1 开始的自增整数（`WebRtcTransport.cpp:136-157`、`:302`），知道地址与
端口即可枚举。

## 为什么不用 CHECK_SECRET

`CHECK_SECRET()` 不是「校验一个密码」那么窄，它做三件事（`server/WebApi.cpp:803-838`）：
先查 `allow_ip_range` 白名单（空名单放行），再试 cookie 登录态，最后才比对 `secret`。
它管的是「谁能调管理 API」，与「谁能改这场会议的座位表」不是同一个问题。

更实际的一条：`api_secret` 是全局的。一旦泄露，泄露范围是全部管理接口，而不是某一个
会议的座位表。hook 则把判定交给信令服务——它知道谁是谁、谁在哪场会议、是否有权改座位，
这些信息 `api_secret` 表达不出来。

考虑过的替代是复用 `delete_webrtc` 的 `id + token`：它证明调用者持有该 transport 的入会
凭证，比全局 secret 更贴近语义。否决理由只有一条：它无法表达「这个人不能改那张座位表」，
而 hook 可以。若日后 hook 不可用，`id + token` 是次优选项。

## 代价与已知限制

- 开启 hook 后，每次绑定多一次 HTTP 往返（超时受 `hook.timeoutSec` 控制，默认 10 秒）。
- 未配置 `on_room_bind` 就不鉴权。这是刻意的默认：与推拉流一致，避免升级后静默阻断。
  部署时必须显式配置，否则等于没有门禁。
- `webRoomInfo` 当时只读不鉴权。它回显座位表与发送统计；泄露的是"谁在看谁"，
  与"谁能改"不是同一风险等级，当时不追加 hook。**2026-12-10 作废**：见
  [ADR-0010](0010-webroom-join-auth-and-bind-secret.md) 修订，改为只认 per-transport token。
