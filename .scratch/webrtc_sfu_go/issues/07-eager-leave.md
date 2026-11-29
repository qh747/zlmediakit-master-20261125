# 07: Leaving frees the Seat and unbinds everyone else

**Status:** resolved

**What to build:** A Member's departure, handled the same way whether they sent a leave message or
their connection died. The departing Member's transport is deleted from the media plane, their Seat
returns to the pool, and every remaining Member is immediately given a table that no longer binds
that Seat.

Eager rather than timeout-driven, because a grace period means the remaining Members keep rendering
a tile that will never produce another packet, and the Seat stays unavailable to anyone who wants to
join. The cost of eager unbinding is one bind per remaining Member on every departure, which is the
same cost the join path already pays.

The transport deletion is the part that must not be skipped: leaving it undone does not merely leak a
connection, it keeps the media plane's ownership of that Member's source alive, which makes the
Member's own reconnect fail.

- [ ] A leave message deletes the Member's transport from the media plane using the id and token retained at join, then frees the Seat.
- [ ] Every remaining Member receives an updated table in which the freed Seat has no Occupant and the Seat is reported unresolved.
- [ ] Every remaining Member's table is pushed to the media plane with that Seat's declaration cleared, so the media plane stops reading the departed source.
- [ ] A Member whose WebSocket dies without a leave message goes through the same path, so the Seat is not held until the read deadline expires unnoticed.
- [ ] The last Member leaving destroys the Room and deletes their transport.
- [ ] A failed transport deletion does not prevent the Seat from being freed, and does not prevent the remaining Members from being updated.
- [ ] Repeated leaves for an already-removed Member are ignored rather than freeing a Seat twice.
- [ ] A freed Seat is reused by the next join before any higher-numbered free Seat.

**Blocked by:** 04 — deleting a transport needs the transport id and token the negotiation path retains.

## Comments

- 2026-11-29 resolved：`f6460477`→`b06a6318` 五个红绿切片，经快进合并对齐 `feature/webrtc_sfu_go`
  （票 05 尚未落地，最终合并无冲突）。8/8 验收通过，`go vet` 与 `go test ./... -race` 全绿
  （leave 相关测试另跑 10 轮无抖动）。红绿：切片 1（删除+清空声明重绑）、2（seat_update 广播）、
  4（WS 掉线同路径）先红后绿；切片 3/5 的失败容忍、最后一人删除、座位复用由既存实现承载，
  以变异验证确认测试咬合（删除失败即中断扇出 → 红；最后一人跳过删除 → 红；分配反转高位优先 →
  红；重复 leave 为双层守护，需复合变异才在 no-op 断言处变红）。
- 实现决策（spec 留白处，后续票注意）：
  1. 离场顺序：先在注册表内腾出座位，再删 transport，再按 Seat 序整表重绑，最后 seat_update
     广播。票面措辞是「删 transport 再腾座位」，取舍理由：删除可能慢或失败，腾座与成员更新不能
     等媒体面；可观测契约（恰好一次 DELETE、清空声明的整表、每人恰好一条 seat_update）不变，
     且删除仍先于一切重绑，媒体面停读离席源的时机不受影响。
  2. 离场扇出中重绑失败：记日志继续，与删除失败同语义。整表声明幂等，下一次扇出（或 06 的
     resolved 再推）自愈；窄回滚语义只属于入场事务。
  3. seat_update 形状：条目覆盖 Seat 1..max_peers 但省略收件人自己的 Slot——与 06 的验收
     「A Member's own Seat never appears in the table sent to them」及 Layout 同构；design.md
     §6.2 的「覆盖编号 1 到 max_peers 的全部 Seat」按「整房快照、非增量」读，不作「含自己」解。
     字段 seat_id/user_id/stream/resolved；空置座位 user_id、stream 为 null 且 resolved false。
  4. 尚未协商（无 transport）的成员不参与媒体面重绑，但照常收到 seat_update。
  5. resolved 状态：`Member.Resolved` 一个 bool 字段（一行注释），本票只读、默认 false，
     由票 05 的源事件写入；与 05 的声明合并时只保留一份（以 05 的形态为准）。
- 留缝：`seat_update.go` 的广播原语（`buildSeatUpdate`/`sendSeatUpdate`/`broadcastSeatUpdate`
  与会话注册表）供 06 长出 answer 后首推、resolved 再推与有界队列 + 溢出策略；
  `session.leave()` 是显式 leave、WS 掉线与 06 溢出断开的唯一离场路径，08 的 Takeover 删除旧
  transport 后亦可复用；`registry.Leave` 返回 `*leaveEvent`（离场扇出计划：删除凭据 + 离场后
  逐席状态 + 剩余成员坐标）。
- 2026-11-29 发现与计划不符：`.scratch/webrtc_sfu_go/notes/`（tdd.md、zlmediakit-code-map.md、
  pitfalls.md）在仓库中不存在（主工作树与各 worktree 均查无此目录），已开票 10 记录；其中
  delete_webrtc 契约（DELETE-only、id+token 可含 base64 保留字符、裸状态码响应）与整表绑定
  语义改以 design.md §5.2/§6.4 为准实施。
