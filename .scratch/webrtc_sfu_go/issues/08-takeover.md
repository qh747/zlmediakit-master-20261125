# 08: A reconnecting Member takes their old Seat back

**Status:** ready-for-agent

**What to build:** The reconnect path. A Member who drops and comes back with the same `user_id`
inside the same Room is not a second Member and not an error: their previous transport is destroyed,
they negotiate again, they land in the same Seat, and the other Members are told exactly once.

The awkward part is a window that cannot be engineered away. Destroying a transport frees the media
plane's ownership of that Member's source, but destruction is asynchronous, so a reconnect that
negotiates sooner than destruction gets rejected as already publishing. Ownership is released on
destruction, so retrying until then always converges; the retry bound exists only to stop a wedged
media plane from hanging a client forever.

Do not attempt to observe the release through a hook event instead. The deregistration event does
not fire for a Member who never sent any media, so waiting on it would hang exactly the reconnects
that matter most — the ones from someone whose client died before publishing.

- [ ] A join whose `user_id` already exists in the same Room takes over rather than being rejected.
- [ ] The previous transport is deleted before the new negotiation begins.
- [ ] A negotiation rejected as already publishing is retried on a short interval, and succeeds within the retry budget once the previous transport is gone.
- [ ] Exhausting the retry budget rejects the join and restores the Room to its pre-takeover state, including the previous Member's Seat declaration.
- [ ] The reconnecting Member occupies their original Seat, not a newly allocated one.
- [ ] Every other Member receives exactly one updated table for the whole takeover, not one for the removal and another for the return.
- [ ] The reconnect completes through the same binding path as a fresh join, so every Member's table is pushed with the newcomer's stream in the original Seat.
- [ ] A takeover of a Member who never published succeeds without waiting on any source event.
- [ ] The Room's membership count is unchanged by a takeover, so a Room at capacity can still accept a reconnecting Member.
- [ ] Two takeovers racing for the same `user_id` leave exactly one Member in that Seat.

**Blocked by:** 05, 07 — the takeover is authorized by the bind gate and reuses the departure path's transport deletion and Seat retention.
