# webrtc_sfu_go: 单 Transport SFU 会议的信令服务

Spec 的媒体面依据：[docs/webrtc_sfu/design.md](../../docs/webrtc_sfu/design.md)（PR 1–3 已交付）。
术语依据：[GLOSSARY.md](../../GLOSSARY.md)。ADR：[0001](../../docs/adr/0001-single-transport-sfu-meeting.md)、
[0002](../../docs/adr/0002-sfu-auth-boundary.md)、[0003](../../docs/adr/0003-sfu-seat-source-resolution.md)、
[0004](../../docs/adr/0004-room-state-owned-by-signaling-service.md)。
## Problem Statement

媒体面已经能按 `mid` 把任意 `MediaSource` 推到某条下行 m-line 上，但它不知道「谁该看谁」。
设计文档 §4 的三条 HTTP 接口和五个 hook 目前**没有任何进程调用**：`type=sfu` 可以被手工
curl 打通，`webrtc_sfu_bind` 可以被手工 POST，但没有任何一方持有 Room、分配 Seat、生成
Layout、在成员进出时改绑别人的座位表。所以今天一个人可以直接拿 `MediaServer` 的 HTTP 接口
凑出一场会议，前提是他手写 JSON、自己维护成员表、自己算 `mid`，且无法处理同名重连。

同时，媒体面按 tuple 解析 Seat 源之后（ADR-0003）有两个新的事实必须由调用方承担：拼错
`stream` 不再报错而只表现为 `resolved=false`；同名 Members 重连会撞上 `already publishing`。
这两件事都没有上下文的人无从得知。

需要一个进程，把「会议」这件事从人的脑子里搬到代码里。

## Solution

一个独立的 Go **Signaling Service**，持有 Room、Seat、Layout 三重状态，通过 WebSocket 对
浏览器提供 `join` / `offer` / `leave` / `ping`，通过 HTTP 驱动媒体面完成协商与整表绑定，通过
五个 hook 端点接收媒体面的状态变化。前端页面由同一个进程静态托管，所以页面与 WS 同源。

一场会议的生命周期全部在 Go 侧完成：加入分配最小空闲 Seat 并下发稀疏 Layout；`offer` 到达
后先做结构校验，再协商（这一步媒体面会同步经过 `on_publish` 闸门），再为**房间里每一个人**
（含新人自己）推一份整表绑定，最后把 answer 交回浏览器；任何人离开，立刻把不含该席的整表
推给其余所有人；同 `userId` 重连走 **Takeover**，删旧 transport、复用原 Seat、只广播一次。

媒体面不需要任何改动就能支撑以上能力，除了**一条日志**：`reconcileSeatLocked` 在解析源
换实例时目前静默，而 Takeover 必然触发一次换实例，导致「接管是否真的换了源」在日志里不可
观测，只能靠 `webrtc_sfu_info` 的 ssrc 或 packets 变化间接推断。
## User Stories

1. As a Member, I want to join a Room by only sending `room_id` and `user_id`, so that I don't have to know anything about m-lines or `mid` allocation.
2. As a Member, I want the Layout to arrive before I create my offer, so that I know exactly how many m-lines to write, which direction each carries, and which `mid` to use.
3. As a Member, I want my own Uplink to always occupy `mid` 0 and 1, so that the front end can hardcode the publish path without parsing the Layout for it.
4. As a Member, I want each Seat to occupy a fixed **Layout Slot** of `(2k, 2k+1)`, so that my own Slot appearing as a hole in my own offer is the only irregularity I need to handle.
5. As a Member, I want my own Seat to be absent from my own Layout's `m=` sections, so that I never receive my own video back over the network.
6. As a Member, I want `join_accept` to carry `ice_servers` built from the media plane's own config, so that I don't need a second config source for STUN/TURN.
7. As a Member, I want a structurally wrong offer to be rejected with `BAD_LAYOUT` or `BAD_DIRECTION` before any transport is created, so that I get a specific error instead of a half-built transport.
8. As a Member, I want `answer` to carry my `transport_id`, so that I can correlate my client-side stats with the media plane's echo.
9. As a Member, I want my first `seat_update` right after `answer`, so that I can render every Occupant's video element before packets arrive.
10. As a Member joining a Room with others, I want every existing Member's Seat table to be updated immediately, so that I appear on their screens without them doing anything.
11. As a Member, I want everyone else's `seat_update` to describe the whole Room, not a delta, so that a dropped or reordered message cannot leave my view permanently wrong.
12. As a Member, I want `seat_update` to include a `resolved` flag per Seat, so that I can distinguish "nobody is in this seat" from "someone is here but their MediaSource has not registered yet".
13. As a Member, I want the Signaling Service to guarantee `stream == user_id`, so that a typo can never turn into a silently unresolved Seat.
14. As a Member, I want to leave by sending `leave`, so that my Seat is freed and my transport is actually destroyed rather than left consuming a publisher slot.
15. As a Member leaving, I want the remaining Members to be told immediately, so that they stop rendering my tile without waiting for a timeout.
16. As a Member whose network dropped, I want to reconnect with the same `user_id` and land in the same Seat, so that I don't lose my position in the Room.
17. As a reconnecting Member, I want my previous transport deleted before the new negotiation, so that I don't get `already publishing` from the media plane.
18. As a reconnecting Member, I want a bounded retry while the old transport finishes dying, so that a reconnect within a few hundred milliseconds eventually succeeds instead of failing hard.
19. As a reconnecting Member, I want the other Members to receive exactly one `seat_update` for my return, so that their view doesn't flicker or re-create video elements.
20. As a Room owner, I want `max_peers` to be enforced by the Signaling Service, so that a Room can never exceed the m-line budget the SDP size allows.
21. As a Room owner, I want the Nth+1 join to be rejected with `ROOM_FULL` and the Room left untouched, so that a rejected join cannot disturb anyone already in it.
22. As an operator, I want `room_id` and `user_id` restricted to a safe character set, so that they remain valid URL path segments and, if recording is ever enabled, valid directory names.
23. As an operator, I want the service to refuse to start when the media plane URL host is not an IP or `localhost`, so that a hostname never silently makes every Seat unresolved.
24. As an operator, I want the five hook events to be served by this process, so that publishing, source registration, seat binding, and media-plane restarts all feed back into the Room state.
25. As an operator, I want every hook endpoint to answer `{"code":0}` on success, so that the media plane does not treat a success as an auth failure and flood the log with retries.
26. As an operator, I want `on_publish` to be a synchronous gate before transport creation, so that a rejected join costs zero rollback work.
27. As an operator, I want `on_sfu_bind` to only allow transports this process is currently binding, so that an enumerated transport id cannot be used to rewrite someone else's Seat.
28. As an operator, I want `on_stream_changed` to drive `resolved` transitions, so that late publishers and reconnects become visible to clients without polling.
29. As an operator, I want `on_server_started` to clear the Room table, so that after a media-plane restart the Signaling Service never reports transports that no longer exist.
30. As an operator, I want `on_server_keepalive` to detect a dead media plane, so that the service can stop advertising seats it cannot serve.
31. As an operator, I want the front end to be served by the same origin as the WebSocket, so that I don't have to configure CORS or a second static host.
32. As an operator, I want a failure partway through a join to roll back to the pre-join snapshot, so that a failed join leaves no Seat allocated and no existing Member rebound.
33. As an operator, I want rollback to trigger only on real failures, so that a late publisher's `resolved=false` does not abort an otherwise successful join.
34. As a developer, I want the Room, Seat, and SDP-lint logic testable without a media plane, so that most of the state machine is covered by fast in-process tests.
35. As a developer, I want one end-to-end test against a real `MediaServer` binary, so that the contract with the media plane is verified rather than assumed.
36. As a developer, I want the end-to-end test to run under both `directProxy=0` and `directProxy=1`, so that the source-resolution difference documented in ADR-0003 cannot regress unnoticed.
37. As a developer, I want the Takeover source switch to be logged distinctly, so that an assertion can prove it happened exactly once, instead of inferring it from packet counters.
38. As a developer, I want that log line to use a prefix that existing integration tests do not substring-match, so that adding it cannot silently inflate their counts.
39. As a CI user, I want the existing SFU workflow to also run the Go build, vet, unit tests, and end-to-end test, so that one workflow covers both sides of the contract.
40. As a CI user, I want the workflow to trigger on changes to the Go sources and the front-end assets, so that a change that only touches the Signaling Service is still gated.
41. As a maintainer, I want the design document's seat-count and binding-order statements corrected, so that the next reader does not re-derive the contradiction this spec resolved.
## Implementation Decisions

**State ownership.** A single Go process owns Room, Seat, and Layout. The media plane owns none of
it (ADR-0004). No external store, no cross-instance coordination, no room state in C++.

**Seat count and Layout shape.** A Room has `max_peers` Seats, numbered from 1. Each Member's
Layout contains their own Uplink plus the `max_peers - 1` Seats that are not their own. Seat *k*
always occupies Layout Slot `(2k, 2k+1)`, so a Member's own Slot is a hole: the `mid`s in a given
offer are `0, 1` plus every `2k, 2k+1` except their own pair. The total m-line count is
`2 * max_peers` — two Uplink plus `2 * (max_peers - 1)` downlink — but the `mid` values are
non-contiguous whenever the Member does not occupy the last Seat. Lowest-free allocation means the
hole only disappears for the Member holding Seat #max_peers; occupancy is irrelevant, since every
Seat keeps its Layout Slot whether or not anyone sits in it.

**Seat allocation.** Lowest free `seat_id`. Explicitly not round-robin, so that a small Room always
has a contiguous prefix of Slots and the sparse-mid case only appears at the seat a Member occupies.

**Layout is issued before the offer.** `join_accept` carries `room_id`, `user_id`, `layout`,
`ice_servers`. It does **not** carry `transport_id`, because no transport exists until the offer is
received. `transport_id` is delivered with `answer`, alongside the SDP.

**SDP lint is a pre-flight, not a post-flight.** Before calling the media plane, the offer's m-line
count, its `mid` set (as an exact set, not a sequence), and each m-line's direction are compared
against the Layout. Mismatch returns `BAD_LAYOUT` / `BAD_DIRECTION` and the media plane is never
called. This is deliberate: a structurally wrong offer would otherwise create a transport that must
be deleted, and the media plane's own `checkValid` would throw rather than answer.

**Binding is a whole-table declaration, pushed to every Member.** For a joining Member, the
Signaling Service issues one bind for the newcomer and one for each existing Member, each carrying
that Member's full Seat table. Whole-table rather than incremental because it is idempotent: a
retry needs no knowledge of how far a previous attempt got. The cost is `max_peers` calls per join.

**Binding happens before `answer` is delivered.** This is safe because binding is indexed by `mid`
and the media plane skips attaching readers until DTLS completes. A failure therefore leaves the
client with no answer at all, rather than a live connection pointing at a half-applied table.

**Rollback is narrow.** Only these trigger a rollback: the HTTP call itself failed, a non-200
status, a structural failure in the returned body (unknown `mid`, duplicate `mid`), or a hook
denial surfaced as an error. The negotiated answer is checked too: an m-line count that differs
from the offer's — how a codec mismatch manifests — is a structural failure and rolls back with
`ZLM_ERROR`. `resolved=false` is **not** a failure — it is the documented state of
a Seat whose publisher has not registered yet (ADR-0003). Rollback restores the pre-join snapshot
and returns `ZLM_ERROR`; it must be idempotent because the media plane may have partially applied
the table.

**`stream` is always `user_id`.** The service does not accept a client-supplied stream name. Since
ADR-0003, a wrong stream is invisible (it only yields `resolved=false`), so the service must not
have a way to produce one.

**Leave is eager.** On `leave`, the transport is deleted, the Seat is freed, and the whole updated
table is pushed to every remaining Member immediately. No grace period, no timeout-based cleanup.

**Takeover replaces `DUPLICATE_USER`.** A `join` whose `user_id` already exists in the Room is a
reconnect, not an error. Sequence: remove the old Member from the member table but keep its Seat
declaration and broadcast nothing; delete the old transport outside the Room lock; negotiate, with
a bounded retry every 100 ms up to 2 s while the media plane reports `already publishing`; bind the
full table as for any join; push exactly one `seat_update`. If the retry budget is exhausted,
restore the Room to its pre-takeover state and return `ZLM_ERROR`.

**The retry is necessary, not defensive.** Deleting a transport is asynchronous, so the old
transport can still own its `MediaSource` when the new negotiation arrives. Ownership is released
on transport destruction, so the retry converges; the bound exists to keep a wedged media plane
from hanging a client forever.

**Concurrency.** A single registry lock guards the Room map; each Room has its own lock. Seat
allocation and Layout generation happen under the Room lock; HTTP calls happen outside it; a failure
re-acquires the lock to roll back. This is the only place ordering matters: two concurrent joins
must never receive the same Seat.

**Outbound writes are queued and bounded.** Hook handlers must respond quickly and must never block
on a slow WebSocket peer, so `seat_update` fan-out goes through a per-Member bounded queue whose
overflow policy is documented rather than left to a goroutine leak.

**`ice_servers` come from the media plane's own config.** The service reads the media plane's
`getServerConfig`, assembles `ice_servers` from the `rtc.*` keys itself, and caches the result
briefly. When `rtc.icePort` is 0 (ICE disabled) it returns an empty array rather than a broken
entry. When `rtc.externIP` is empty, the media plane URL's host is used — not the Signaling
Service's local address.

**Configuration.** Flags with same-named environment variable overrides, so that the same binary
works for local runs and containers without a config file. Startup validation covers: `max_peers`
in `[2, 9]`, the media plane base URL parses, its host is an IP literal or `localhost` (a hostname
would never match the media plane's normalized vhost, making every Seat unresolved), and the API
secret is non-empty.

**Five hooks: success is always `{"code":0}`, but the rejection shape differs per event.** The
response shape is not cosmetic. The media plane's response parser retries on network errors, non-200
statuses, malformed JSON and a non-integer `code`; an integer `code != 0` is a definitive auth failure
and is **not** retried. Two rejection shapes exist, matching the two C++ handlers: `on_publish` never
reads the body's `err` field, so its synchronous gate rejects with an integer non-zero `code` (e.g.
`{"code":-400,"msg":"room not found"}`) — the only shape that stops transport creation — while
`on_sfu_bind` rejects with `{"code":0,"err":"..."}`, which its handler reads after `code:0`
(ADR-0002). Every other response, including malformed bodies, answers `{"code":0}` so the media
plane never retries. The five events are `on_publish` (synchronous gate, before transport
creation), `on_stream_changed` (source register/deregister, drives `resolved`), `on_sfu_bind`
(authorization for a bind, checked against the in-flight bind set), `on_server_started` (clear the
Room table), and `on_server_keepalive` (liveness; three consecutive misses mark the media plane
unavailable).

**Hook endpoints cannot be shared.** The media plane stores one URL per hook event, so this service
takes exclusive ownership of these five. That is a deployment constraint, recorded rather than
worked around: forwarding proxy is out of scope.

**Protocol.** Flat `method` plus optional `transaction_id` echo, snake_case fields, JSON text
frames. Client to server: `join`, `offer`, `leave`, `ping`. Server to client: `join_accept`,
`join_reject`, `answer`, `seat_update`, `error`, `pong`. Keepalive is client-driven ping every
30 s with a 75 s server-side read deadline; the server does not originate pings.

**Static hosting.** The service serves the front-end directory itself, so the page and the
WebSocket share an origin.

**One C++ log line.** `reconcileSeatLocked` gains the `seat_id` and emits a distinct
`source_switch (reconcile)` line when the resolved source instance changes. The prefix is
deliberately not the existing `source_switch` prefix, because existing integration tests count
occurrences of that substring and a shared prefix would inflate them. No behaviour changes.

## Testing Decisions

**What makes a good test here.** Only external behaviour: a WebSocket client sends messages and
receives messages; an HTTP client calls the media plane and the test asserts on what was sent. No
test reaches into the Room struct to assert on its internals. Room and Seat logic is asserted
through `join_accept` / `seat_update` payloads, because that is the only contract that matters.

**Two seams, no more.**

1. **In-process fake media plane** (`httptest`), driving unit and transaction tests. This covers
   Room/Seat/Layout, SDP lint, join transaction and rollback, Takeover retry, eager leave, the
   `resolved` transition driven by simulated hook calls, and the hook endpoints themselves.
   Prior art: the existing integration scripts in `tests/integration/` build SDPs by hand; the
   fake-media-plane tests reuse that SDP construction rather than inventing a second one.
2. **Real `MediaServer` binary**, gated on an environment variable, driving the end-to-end test.
   This asserts the parts the fake cannot know: that the media plane accepts the sparse `mid` set,
   that binding is accepted by a real transport, that a Takeover produces exactly one
   `source_switch (reconcile)` line, and that downlink packets keep flowing afterwards. Prior art:
   the existing SFU integration scripts, run under both `directProxy` settings.

The protocol layer is deliberately **not** a separate seam. Its behaviour is fully observable
through the WebSocket client used by the first seam.

**Modules tested.** Seat allocation (lowest free, release, reuse) and Room lifecycle (last Member
destroys the Room) are pure functions under the first seam. SDP lint is table-driven against
hand-written SDPs. Media-plane client encoding is asserted on the outgoing request, including the
`id` parameters that require query escaping. Takeover and rollback are asserted through observable
message sequences plus the recorded request log of the fake.

## Out of Scope

- The front-end implementation (design document PR 5) and the full-room load test (PR 6).
- Any media-plane behaviour beyond the one reconcile log line. In particular the m-line budget,
  `maxReqSize`, and the `type=sfu` response shape are already delivered.
- A forwarding proxy to let this service share a hook event with another service. This service
  takes exclusive ownership of the five events; a deployment that already has one of them occupied
  cannot use this service as-is.
- Multi-instance deployment, Room state persistence across a Signaling Service restart, and
  reconnection of a Room after the process dies (the Room is gone by design).
- Per-Member authorization beyond `on_sfu_bind`'s in-flight set, and any Room-level access control.
- `webrtc_sfu_info` polling as a client-facing feature; it stays a diagnostics endpoint.
- Room capacity above 9 (ADR-0001).
## Further Notes

**Three corrections to the design document** must land with this work, because the document
currently contradicts what is being built:

1. §6.1 says downlink Seats number `max_peers - 1`, and §13 item 7 repeats it. That is
   arithmetically consistent with the `2 * max_peers` m-line total only if every Member receives
   **every** Seat — which would hand each Member their own stream back. The coherent reading, and
   the one this spec builds, is a pool of `max_peers` Seats where each Member's Layout holds the
   `max_peers - 1` that are not their own. The m-line total stays `2 * max_peers`; the `mid` set
   becomes non-contiguous because the Member's own Layout Slot is a hole. §6.1's example needs the
   same fix: a Member in a 3-Seat Room holding Seat 2 gets `mid`s `0, 1, 2, 3, 6, 7`, not `0..5`.
2. §5.1 puts `transport_id` in `join_accept`, where it cannot exist.
3. §5.1 places binding after `answer`; the implementation binds before delivering the answer.

**The `already publishing` window is the subtlest part of this work.** It is not a race that can be
engineered away: the media plane releases source ownership on transport destruction, and
destruction is asynchronous, so any Takeover that negotiates sooner than destruction will see it.
The bounded retry is the correct shape. Any attempt to observe the release through a hook should be
rejected — the deregistration event does not fire for a Member who never sent media, so waiting on
it would hang exactly the reconnects that matter most.

**`resolved` is a first-class part of `seat_update`, not a diagnostic extra.** It is what makes a
late publisher workable: the Seat is declared, the client renders a placeholder, and the flag flips
when the source registers. A front end that only reads `user_id` will show a black tile for the
whole time a Member is publishing, which is the common case in the first seconds of a meeting.

**The vhost constraint is invisible until it bites.** `-zlm` must be an IP literal or `localhost`,
because the media plane normalizes those to the default vhost while a DNS name would not match.
Asserting this at startup is cheaper than diagnosing a Room where nothing ever resolves.

**Hook exclusivity deserves a line in the deployment notes**, not just in this spec. The failure
mode is silent: the media plane accepts a single URL per event, so a second service simply never
receives it, and the first service silently continues to receive it. No error, no warning.
