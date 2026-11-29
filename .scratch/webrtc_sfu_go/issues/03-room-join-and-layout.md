# 03: A Room can be joined and its Layout issued

**Status:** resolved

**What to build:** The smallest end-to-end conference path that needs no media plane: a browser
connects over WebSocket, joins a Room by `room_id` and `user_id`, and receives a Layout it can build
an offer from. Room membership, Seat allocation, and Layout generation all work; the media plane is
never called, so this ticket is verifiable with two WebSocket clients and nothing else.

This is the tracer bullet for the whole feature. Everything downstream (negotiation, binding, hooks)
only adds steps between `join` and `answer`; the Room/Seat/Layout model established here is what the
rest depends on.

Included because they cannot be separated from "a Room exists": the `max_peers` guard, the
character-set rules on `room_id` and `user_id`, the keepalive contract, and serving the front end
from the same origin as the WebSocket.

- [ ] Two clients joining the same Room receive different Seats, and each Layout's `m=` count is `2 * max_peers` — two Uplink plus one pair per remote Seat.
- [ ] Every Layout's Uplink occupies `mid` 0 and 1, and each remote Seat occupies its fixed Layout Slot pair, so `mid`s are non-contiguous when the Member's own Slot is interior.
- [ ] A Member's own Seat is absent from their own Layout.
- [ ] Seat allocation picks the lowest free Seat, and a Seat released by a departing Member is reused before a higher-numbered one.
- [ ] A `join` beyond `max_peers` receives the room-full rejection and the Room's membership is unchanged.
- [ ] A `room_id` or `user_id` outside the permitted character set is rejected.
- [ ] A `join` without `room_id` has one generated and returned.
- [ ] The last Member leaving destroys the Room, so a later join to the same `room_id` gets a fresh Layout with the same lowest Seat.
- [ ] `ice_servers` is present in the join acceptance message; at this stage it may be an empty array.
- [ ] The front-end directory is served by the same origin as the WebSocket, and the WebSocket endpoint and the hook endpoints do not shadow each other.
- [ ] A client that stops sending `ping` is dropped after the read deadline; a client that pings stays connected.
- [ ] A `max_peers` value outside `[2, 9]`, an unparseable media-plane URL, a non-literal host on that URL, or an empty API secret each prevent startup with a message naming the offending value.

**Blocked by:** None (can start immediately).

## Comments

- 2026-11-29 resolved：`c3f56b49`→`21c7c4ea` 五切片 + `0b46d334`（合回集成 tip）经 `4a485229`
  合入 `feature/webrtc_sfu_go`。12/12 验收通过（表驱动 + httptest WS 级，`go vet`/`go test`/`-race`/
  `-count=10` 全绿，启动校验经真实二进制冒烟）。
- 落地决策：`INVALID_ARGUMENT` 为 §6.3 之外新增的错误码（字符集拒绝场景）；`DUPLICATE_USER`
  保留为票 08 接管的接缝；环境变量**优先于**同名 flag；根 `.gitignore` 加注释 + `!go.mod`
  （`*.mod` 是 Fortran 规则会吞 go.mod），另加 `golang/webrtc_sfu/.gitignore` 忽略 `.tmp/`。
- 留给后续票的接缝：`session.handle()` default 分支是 `offer` 落点（04）；`/hook/` 子树占位（05）；
  `seat_update` 出站与有界发送队列待加，`handleLeave`/`cleanup` 共用 `registry.Leave`（06/07）；
  `room.joinLocked` 的 `DUPLICATE_USER` 分支即 takeover 接缝（08）。
- 测试坑（后续票作者注意）：`json.Unmarshal` 向复用结构体解码是**合并**语义；跨连接顺序不可假设，
  用同连接 `leave`+`ping`/`pong` 做同步点。
