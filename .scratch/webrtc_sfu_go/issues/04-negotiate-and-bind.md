# 04: A joining Member negotiates and everyone's Seat table is bound

**Status:** ready-for-agent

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
