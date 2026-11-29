# 05: The media plane's events feed back into Room state

**Status:** resolved

**What to build:** The five hook endpoints the media plane calls, each answering in the shape its
response parser demands. Without these the Signaling Service is write-only: it pushes Seat tables
but never learns that a transport was created, a source appeared, a binding was attempted, or the
media plane restarted.

Two of these are gates rather than notifications, and their ordering matters. The publish gate runs
synchronously while the media plane is deciding whether to create a transport, so rejecting there
costs nothing to undo. The bind gate authorizes a binding against the set of bindings this process
currently has in flight, which is what stops an enumerated transport id from rewriting someone
else's Seat.

One hard constraint governs the response shape: the media plane's parser requires an integer code
of zero. Anything else is treated as an authentication failure and retried, so a malformed response
does not fail loudly — it floods the log and delays the actual work.

- [x] Every endpoint answers with a JSON body containing an integer code of zero on success.
- [x] The publish gate rejects a publish whose Room is unknown, whose user is not the Room's declared Member for that stream, or whose Room is at capacity.
- [x] The publish gate's rejection prevents the media plane from creating a transport, so no transport-deletion step is needed afterwards.
- [x] Adding a Member's binding to the in-flight set before issuing the binding, and removing it after, makes the bind gate allow exactly those bindings.
- [x] A bind request for a transport not in the in-flight set is denied.
- [x] A source registration for a Room Member marks that Member's Seat resolved; a source deregistration marks it unresolved.
- [x] Source events for streams that match no Seat in any Room are ignored without error.
- [x] A media-plane restart event clears every Room, so no Room survives claiming transports that no longer exist.
- [x] Three consecutive missed keepalives mark the media plane unavailable; a subsequent keepalive restores it.
- [x] A hook request with an unexpected body shape is answered with code zero rather than an error, so the media plane does not retry.
- [x] The endpoints are reachable on the path the media plane is configured with, and do not collide with the WebSocket endpoint or the static file handler.

**Blocked by:** 04 — the in-flight binding set is produced by the binding path.

## Comments

Implementation decisions and discovered-vs-planned differences (2026-11-29, ticket 05):

1. **on_publish 拒绝信封是 `{"code":-400,"msg":<reason>,"err":<reason>}`，不是
   `{"code":0,"err":...}`。** 这是 C++ 现实决定的偏差（discovered-vs-planned，交给
   orchestrator 决定是否单独立 issue）：`parse_http_response`（`server/WebHook.cpp:106-149`）
   只在 HTTP 200 + 整数 `code==0` 时给 invoker 传空 err；`on_publish` 的回调
   （`WebHook.cpp:402-411`）**不读 body 的 `err` 字段**，`code:0` 意味着无条件放行、
   transport 照建。整数非零 code 是唯一能阻断 transport 的形状，且 `should_retry=false`
   （整数 code 一旦解析即清重试位），**不会**触发重试洪水。HTTP 200 + 非空 `err` 字段
   仍满足「body 带 err」的要求。`on_sfu_bind` 的拒绝才走 `{"code":0,"err":...}`
   （`WebHook.cpp:876-884` 显式读 `obj["err"]`），按要求实现。
2. **「at capacity」判据的适用范围**：只对非声明成员的 publish 生效——满员 Room 的
   席位持有者（声明成员）publish 永远放行（他们已占席）。判据顺序：未知 Room →
   声明成员放行 → 满员报 at capacity，未满报 user-stream mismatch。这样三条拒绝
   理由在三个互斥场景各自可测。
3. **`resolved` 字段用 ticket 07 的 `Member.Resolved` 单一声明**（plain bool + 一行
   英文注释），本票不另立字段，只由 `on_stream_changed` 写入；席位表广播
   （`seat_update`）读取方是 06/07 的既有代码。
4. **keepalive 存活模型**：每次 checker tick（生产 10s，对齐媒体面
   `hook.alive_interval=10.0`）无报告记一次 miss；`misses >= 3` 标记不可用；
   任一 keepalive 清零并恢复。进程启动初始为 available（未观测到失败前视为存活）。
   checker 在 `main` 里以 goroutine 常驻；测试直接驱动 `check()`，每调一次即一个周期。
5. **on_server_started / on_server_keepalive 只对 JSON 对象体动状态**：畸形体仍答
   `{"code":0}`（不重试），但不清空 Room、不计入存活报告，避免误请求抹状态。
6. **「provably blocking / zero fake requests」的落地口径**：媒体面是在我们自己发出的
   negotiate 请求处理途中同步回调 `on_publish` 的（`WebRtcTransport.cpp:2081-2140`，
   push_plugin 在创建 transport 前发事件），因此 fake 必然先看到那次 negotiate。
   阻断的证明是：(a) 拒绝信封经媒体面决策表（`parse_http_response` 转录）判为
   「不建 transport」；(b) 流级测试断言被拒后 fake 收到 **0 次 bind、0 次 delete**
   （无 transport 可删，零回滚）；(c) hook 处理器本身零外呼（gate 全部由 Room 状态
   计算，fake 请求数为 0）。
7. **给 08 的 seam 提醒**：`on_stream_changed` 对任何匹配 (app, stream) 的事件都翻转
   `Resolved`（票面 AC 如此）。Takeover 时旧源的注销事件可能把新发布者标回未解析；
   08 需要按 source 实例区分陈旧事件（或扩展 handler），本票不猜该策略。
