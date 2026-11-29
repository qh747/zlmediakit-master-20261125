# 09: The contract with a real media plane is verified in CI

**Status:** resolved

**What to build:** The end-to-end proof that the Signaling Service and a real media plane agree, plus
the CI wiring that makes it run on every relevant change.

Everything before this ticket is verified against a fake that this repository wrote, so it proves
internal consistency and nothing more. The things that can still be wrong are precisely the ones the
fake cannot know: whether the media plane accepts a `mid` set with a hole in it, whether a real
transport accepts the pushed table, whether a Takeover actually replaced the source, and whether
downlink packets keep flowing after a Seat is rebound.

The `directProxy` distinction is not optional coverage. The two modes resolve the same tuple to
different objects, and one of them never registers the transport's own source at all — that
difference is the entire subject of the seat-resolution decision, and it cannot regress silently.

**Blocked by:** 08 — the end-to-end assertions include the takeover behaviour, and 01 for the log line it asserts on.

## Comments

- 2026-11-29 票 01 已合入，日志字符串定稿：`[seat=<N>] reconcile source_switch rtp_id=<rtp_id>`
  （grep 用 `[seat=N] reconcile source_switch`）。计数注意：首次解析（late-publisher）也会打一条，
  接管断言要用差分或独立座位计数，见票 01 Comments 的语义边界。
- 2026-11-30 resolved：`d03e69dd`。Go 侧 8 个 e2e 用例跑在真实 `MediaServer` 上，
  workflow 加了三步 Go 门禁与两条触发路径。

### 验收项落到哪里（裸 WebSocket 能证明什么，不能证明什么）

裸 WebSocket 客户端**不建 DTLS**。`WebRtcTransportImp::_ssrc_to_track_send` 只在
`onStartWebRTC()` 之后填充，所以 `webrtc_sfu_info` 里 `video/audio.packets` 恒为 0，
`resolved` 也恒为 false（解析要求源有 ring，ring 要真实 RTP 首包）。

这条边界决定了下面两组的归属，`e2e_test.go` 里的注释也写明了同一件事：

| 断言 | 守在哪 |
| --- | --- |
| 下行包增长（入会者看到既有成员、接管后继续流动） | `tests/integration/test_webrtc_sfu_dtls.py`（aiortc 真 peer） |
| 接管恰好一条 reconcile 换源日志 | `test_webrtc_sfu_dtls.py::run_reconcile_source_switch` |
| 同一实例重用不发日志 | 同上（同场景的 (b) 分支） |
| 全链路 join → negotiate → bind → leave | `TestE2EDirectProxyModes`（真媒体面，两个 directProxy 模式） |
| 整表绑定落到媒体面 | `TestE2EJoinerSeatPushesDownlink`（`webrtc_sfu_info` 的 bound/stream/rtp_id） |
| late publisher 翻 resolved | `TestE2ELatePublisherFlipsResolved`（第二个成员观察） |
| 接管后座位身份不变 | `TestE2ETakeoverKeepsTheSeat` |
| 超容量拒绝且成员表不动 | `TestE2ECapacityRejectsAndLeavesRoomIntact` |
| 发布门禁拒绝且不留 MediaSource | `TestE2EPublishGateRejectsUndeclaredStream` |
| 闸门变量设了但二进制缺失 | `TestE2EMissingBinaryFailsLoudly`（子进程验证，不 skip） |

不假装覆盖是刻意的：把 packets 断言写进裸 WebSocket 用例只会得到一个恒真的假门禁。

### 修掉的两处静默失效

1. **`[rtc] directProxy` 不是本仓读的键。** 正确的是 `[rtsp] directProxy` 与
   `[rtmp] directProxy`（`src/Common/config.cpp:253,275`）。原来两个子用例跑的是同一份
   配置，媒体面日志里一直有 `unknow config: rtc.directProxy` 却没人看。现在键名进对段，
   并断言日志里不出现 `unknow config: rtsp.directProxy ` —— 键名写错会让两个模式重新
   变成同一个，而两个都还会"通过"。
2. **late-publisher 用例观察错了对象。** `seat_update` 按设计排除接收者自己的座位
   （票 04），原来的用例在发布者自己的表里找自己的座位，20 秒后必然超时。改为第二个
   成员观察，0.35 秒通过。原实现是对的，注释也一直这么说（`buildSeatUpdate` 的
   `if k == ownSeat { continue }`），是测试没读自己产品的契约。

### CI

`linux_webrtc_sfu.yml` 在同一个 job 里加了 `setup-go` + `go build`/`go vet` +
`go test -race` + `go test -run TestE2E`（`ZLM_SFU_BINARY` 指向本 job 刚编出的
二进制，不用缓存副本）。触发路径补上 `golang/webrtc_sfu/**` 与 `www/webrtc/**`：
缺这两条，改 Go 代码不会触发本 workflow，端到端断言守不住任何东西。PR 仍无 paths 过滤。
