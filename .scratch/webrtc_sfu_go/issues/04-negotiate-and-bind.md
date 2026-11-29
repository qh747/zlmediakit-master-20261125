# 04: A joining Member negotiates and everyone's Seat table is bound

**Status:** resolved

**What to build:** The join path completed against the media plane. A Member's offer is structurally
validated against their Layout before anything else happens; a valid offer is negotiated into an
answer, every Member in the Room including the newcomer gets their whole Seat table pushed, and only
then does the newcomer receive the answer with their transport id.

The failure semantics are the substance of this ticket. A structurally wrong offer must be rejected
without the media plane ever being called, so a bad client cannot create a transport that then needs
deleting. A real failure during binding must roll the Room back to its pre-join snapshot. But an
unresolved Seat — a remote Member who is declared but has not started publishing — is **not** a
failure and must not abort the join; that distinction is the whole reason Seat Declaration and Seat
Resolution are different concepts.

- [ ] An offer whose m-line count differs from the Layout is rejected as a layout error, and the media plane receives no request.
- [ ] An offer whose `mid` set differs from the Layout's is rejected as a layout error, and the media plane receives no request.
- [ ] An offer whose per-m-line direction differs from the Layout is rejected as a direction error, and the media plane receives no request.
- [ ] A valid offer yields an answer carrying the media plane's SDP unchanged plus the transport id, and the Member's transport id and delete token are retained for later use.
- [ ] Binding is issued for every Member in the Room, the newcomer included, each carrying that Member's full Seat table and excluding nothing but that Member's own Seat.
- [ ] The answer is delivered only after every binding has succeeded, so a rollback leaves the client with no answer.
- [ ] A binding that fails at the transport level, or returns a non-200 status, or returns a body naming an unknown or duplicated Seat, rolls the Room back to its pre-join snapshot and rejects the join.
- [ ] A binding whose Seats are all declared but unresolved succeeds; the join completes.
- [ ] Rollback is idempotent: a second failure after a partial rollback leaves the Room consistent.
- [ ] A Seat with no Occupant is bound with an empty declaration, not skipped.
- [ ] Every bind request carries the Seat count and `mid` pairs that the corresponding Member's Layout dictates.
- [ ] Transport ids and tokens that contain URL-reserved characters survive being placed in a query string.
- [ ] `ice_servers` is populated from the media plane's own ICE configuration when ICE is enabled, and is an empty array when it is disabled.
- [ ] When the ICE configuration names no external address, the media-plane URL's host is used rather than the Signaling Service's own address.
- [ ] An answer whose m-line count differs from the offer's — how a codec mismatch manifests, since the media plane silently drops the unsupported m-line — triggers rollback and `ZLM_ERROR` instead of being handed to the client.

**Blocked by:** 03 — a Member must be able to join and receive a Layout before anything can be negotiated.

## Comments

- 2026-11-29 验收补充第 15 条（编排者追加）：源自代码地图发现——媒体面遇 codec 不匹配会**静默丢
  m-line**（answer 比 offer 少一条），Go 侧必须在协商后做结构校验（m-line 数对齐）并按缩窄回滚
  处理，否则客户端拿到残缺 answer。spec 的 Rollback 段已同步补一句。
- 2026-11-29 resolved：`137f7266`→`9c93da28` 八切片经 `759f675e` 合入 `feature/webrtc_sfu_go`
  （11 文件 +1904/−17）。15/15 验收通过（含追加条），`go vet`/`go test`/`-race` 全绿；变异验证三处
  （lint 置空 / 摘 DELETE / 恢复推空表）确认测试咬合。
- 实现决策（后续票注意）：
  1. 「预加入快照」= WS-join 之前语义：回滚整体移除新成员、释放座位、会话退回未加入态，
     重试需重新 `join`（与「座位释放可复用」一致）。
  2. 绑定回显的 unknown/duplicate mid 以媒体面 `{"code":-400,"msg":...}` 拒绝信封映射
     （`WebApi.cpp:2314-2319` 契约），另对成功体做未知/重复 seat 结构校验，双保险。
  3. 窄回滚的 touched 集在发起绑定前记录：新人自身绑定即败时零恢复推送；中段失败整表重推。
- 留缝：`bindGate.InFlight(transportID)` 供 05 的 `on_sfu_bind` 鉴权；`Member.TransportID/Token`
  供 07 删除 transport；`already publishing` 以 `ZLM_ERROR` 透传（08 负责重试）；`fakeMediaPlane`
  测试缝可复用（09）。
