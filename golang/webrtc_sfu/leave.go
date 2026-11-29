package main

import "log"

// The eager-leave transaction (spec: "Leave is eager"): a Member's departure —
// an explicit leave message or the WebSocket dying — deletes the Member's
// transport, frees the Seat, re-binds every remaining Member's whole table
// with the freed Seat's declaration cleared, and delivers the updated table to
// every remaining Member over WS. No grace period: a Seat held after departure
// keeps the remaining Members rendering a tile that will never produce another
// packet, and keeps the Seat unavailable to the next join. Deleting the
// transport is the part that must not be skipped: left undone, the media
// plane's ownership of the departed source stays alive and the Member's own
// reconnect fails.

// seatState is one Seat's broadcast state: its Occupant's user id and the Seat
// Resolution flag. A vacant Seat reports empty and false.
type seatState struct {
	userID   string
	resolved bool
}

// leaveEvent is one departure's fan-out plan, produced by the registry under
// its locks: the deleted transport's credentials plus the post-leave Room
// state the fan-out is computed from.
type leaveEvent struct {
	// transportID and token are the credentials retained at join for
	// DELETE /index/api/delete_webrtc. Both are empty when the Member never
	// negotiated: there is no transport to delete.
	transportID string
	token       string

	roomGone bool // the departing Member was the Room's last
	maxPeers int
	// seats is the post-leave state of every occupied Seat, keyed by Seat
	// number. A freed Seat is simply absent, so the rebuilt table carries
	// its declaration cleared.
	seats map[int]seatState
	// members are the remaining Members in Seat order, the fan-out's
	// recipients.
	members []memberState
}

// memberState is one remaining Member's fan-out coordinates.
type memberState struct {
	userID      string
	seat        int
	transportID string // empty when the Member has not negotiated: nothing to bind
}

// leave runs the eager-leave transaction for this session's Member. Both the
// leave message and the disconnect path funnel through here, so a Member whose
// WebSocket dies without a leave message goes through the very same path. A
// Member who is already gone is a no-op: a repeated leave can never free a
// Seat twice or delete a transport twice.
func (s *session) leave() {
	if !s.joined {
		return
	}
	s.joined = false
	s.negotiated = false
	s.srv.unregisterSession(s.roomID, s.userID, s)
	ev := s.srv.rooms.Leave(s.roomID, s.userID)
	if ev == nil {
		return
	}
	s.srv.leaveFanOut(s.roomID, s.userID, ev)
}

// leaveFanOut performs the media-plane half of a departure: delete the
// departed Member's transport, then push every remaining Member's whole Seat
// table with the freed Seat's declaration cleared, so the media plane stops
// reading the departed source. Both steps are best effort: a media-plane
// failure is logged and the departure still completes — the Seat stays freed
// and the remaining Members are still updated. The binds are whole-table and
// idempotent, so a later fan-out heals anything this one failed to push.
func (srv *server) leaveFanOut(roomID, userID string, ev *leaveEvent) {
	if ev.transportID != "" {
		if err := srv.media.deleteTransport(ev.transportID, ev.token); err != nil {
			log.Printf("webrtc_sfu: leave %s/%s: delete_webrtc failed (continuing): %v", roomID, userID, err)
		}
	}
	for _, m := range ev.members {
		if m.transportID == "" {
			continue // joined but never negotiated: no transport to bind
		}
		seats := buildSeatTable(buildLayout(ev.maxPeers, m.seat), occupantsOf(ev.seats))
		srv.binds.begin(m.transportID)
		err := srv.media.bind(m.transportID, seats)
		srv.binds.end(m.transportID)
		if err != nil {
			log.Printf("webrtc_sfu: leave %s/%s: rebind for %s failed (continuing): %v", roomID, userID, m.userID, err)
		}
	}
	// Only after the media plane has been updated: the remaining Members
	// get the same updated table over WS, freed Seat vacant and unresolved.
	srv.broadcastSeatUpdate(roomID, ev.maxPeers, ev.seats, ev.members)
}

// occupantsOf flattens the post-leave Seat states into the occupancy map
// buildSeatTable consumes. A freed Seat is absent, which buildSeatTable
// carries as a cleared declaration rather than dropping the row.
func occupantsOf(seats map[int]seatState) map[int]string {
	out := make(map[int]string, len(seats))
	for k, st := range seats {
		out[k] = st.userID
	}
	return out
}
