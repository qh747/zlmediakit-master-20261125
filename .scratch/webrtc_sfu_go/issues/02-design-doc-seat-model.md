# 02: Design document matches the Seat model being built

**Status:** ready-for-agent

**What to build:** The design document currently describes a Seat model that cannot work, and a join
sequence in an order that cannot happen. Anyone reading it before the implementation lands will
re-derive the same contradiction this spec already resolved, or worse, implement the wrong one.

Three corrections, all in the conference-plane sections:

1. **Seat count and the Member's own Seat.** The document states both "downlink Seats = `max_peers - 1`"
   and "total m-lines = `2 * max_peers`". Those are consistent only if every Member receives every
   Seat including their own, which would send each Member their own stream back. The model to
   document is a pool of `max_peers` Seats, each Member's Layout holding the `max_peers - 1` that are
   not their own, with their own Layout Slot left as a hole in the `mid` sequence.
2. **`transport_id` placement.** It appears in the join acceptance message, where it cannot exist:
   no transport is created until the offer reaches the media plane, and the media plane returns the
   id with the answer. It belongs only on the answer.
3. **Binding order.** The sequence places binding after the answer is delivered. The implementation
   binds before delivering the answer, which is safe because binding is indexed by `mid` and readers
   are not attached until DTLS completes — a bind failure then leaves the client with no answer
   rather than a live connection over a half-applied table.

The worked example in the layout section needs the updated `mid` list for a Member in a 3-Seat Room.

- [ ] The layout section states a Seat pool of `max_peers` and a per-Member Layout of `max_peers - 1` downlink Seats, with the Member's own Slot absent from their own offer.
- [ ] The layout example shows non-contiguous `mid`s for a Member whose own Slot is in the middle of the range.
- [ ] The total m-line count and the SDP-size estimate are consistent with the corrected model.
- [ ] The join sequence no longer carries `transport_id` in the join acceptance message; the answer carries it.
- [ ] The join sequence places binding before the answer, with the reason stated.
- [ ] The review-decisions section no longer repeats the old seat-count statement.
- [ ] Every domain term used is one that exists in the glossary.

**Blocked by:** None (can start immediately).
