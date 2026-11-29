# 07: Leaving frees the Seat and unbinds everyone else

**Status:** ready-for-agent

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
