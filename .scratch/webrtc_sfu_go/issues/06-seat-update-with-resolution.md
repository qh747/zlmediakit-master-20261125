# 06: Clients learn which Seats have a source behind them

**Status:** ready-for-agent

**What to build:** The Seat table broadcast that clients render from, including the flag that
distinguishes "this Seat is empty" from "this Seat has someone in it whose stream has not arrived
yet".

That distinction is not a diagnostic nicety. In the first seconds of a meeting a Member is declared
in a Seat before their `MediaSource` registers, so a client that only reads the occupant field has
no way to tell a slow publisher from an empty Seat, and a client that treats resolved as required
will render a black tile with no explanation. The flag flips when the source registers, driven by
the media-plane event rather than by polling.

The broadcast is deliberately the whole table, never a delta, so that a dropped or reordered
message cannot leave a client's view permanently wrong.

- [ ] Every Member receives a Seat table immediately after their answer, describing every Seat in the Room other than their own.
- [ ] A Seat's occupant field is null for an empty Seat, and the Seat's stream name is null with it.
- [ ] A Seat whose Occupant is declared but whose source has not registered is reported as occupied and unresolved.
- [ ] A source registration for that Occupant flips the Seat to resolved and pushes an updated table to every Member.
- [ ] A source deregistration flips the Seat back to unresolved while keeping the Occupant, and pushes an updated table.
- [ ] A Member's own Seat never appears in the table sent to them.
- [ ] The table sent to a Member contains every other Seat whether occupied or not, so the client can render placeholders from one message.
- [ ] A slow or stalled client cannot block another Member's update: fan-out goes through a per-Member bounded queue, and a client that overflows it is disconnected rather than allowed to grow without bound.
- [ ] A Member disconnected for overflow is treated as having left, so their Seat is freed and the remaining Members are told.

**Blocked by:** 04, 05, 07 — the table shape comes from the binding path, the resolved transitions come from the source events, and the overflow-disconnect criterion needs 07's leave path.
