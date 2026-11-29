package main

import "strconv"

// The seat_update broadcast primitive (design doc section 6.2): each Member
// receives the whole Room — Seats 1..max_peers except their own Slot, in Seat
// order — never a delta, so a dropped or reordered message cannot leave a
// client's view permanently wrong. Delivery is one direct send path per
// Member, no queue yet: ticket 06 grows this primitive with the post-answer
// initial send, the resolved re-pushes, and the bounded per-Member queue with
// its overflow policy.

// seatUpdateEntry is one Seat of a seat_update snapshot: the Occupant's
// user_id and stream (always equal — the service never produces another
// stream name) plus the Seat's resolved flag. A vacant Seat reports user_id
// and stream null and resolved false.
type seatUpdateEntry struct {
	SeatID   string  `json:"seat_id"`
	UserID   *string `json:"user_id"`
	Stream   *string `json:"stream"`
	Resolved bool    `json:"resolved"`
}

// seatUpdateMessage is the seat_update frame: the whole Room except the
// recipient's own Slot.
type seatUpdateMessage struct {
	serverHeader
	Seats []seatUpdateEntry `json:"seats"`
}

// buildSeatUpdate builds one recipient's snapshot: every Seat of 1..maxPeers
// except the recipient's own Slot, in Seat order. A Member's own Slot never
// appears in their table.
func buildSeatUpdate(maxPeers, ownSeat int, seats map[int]seatState) []seatUpdateEntry {
	out := make([]seatUpdateEntry, 0, maxPeers-1)
	for k := 1; k <= maxPeers; k++ {
		if k == ownSeat {
			continue
		}
		entry := seatUpdateEntry{SeatID: strconv.Itoa(k)}
		if st := seats[k]; st.userID != "" {
			user := st.userID
			entry.UserID = &user
			entry.Stream = &user
			entry.Resolved = st.resolved
		}
		out = append(out, entry)
	}
	return out
}

// sendSeatUpdate delivers one seat_update frame to the Member's connection.
// Every seat_update goes through this single send path; ticket 06 grows it
// into the bounded per-Member queue.
func (s *session) sendSeatUpdate(seats []seatUpdateEntry) {
	s.writeJSON(seatUpdateMessage{serverHeader: serverHeader{Method: methodSeatUpdate}, Seats: seats})
}

// broadcastSeatUpdate delivers each remaining Member their whole-Room
// snapshot. Every remaining Member is updated, negotiated or not: the table
// is what the client renders from.
func (srv *server) broadcastSeatUpdate(roomID string, maxPeers int, seats map[int]seatState, recipients []memberState) {
	for _, m := range recipients {
		if sess := srv.sessionFor(roomID, m.userID); sess != nil {
			sess.sendSeatUpdate(buildSeatUpdate(maxPeers, m.seat, seats))
		}
	}
}

// sessionKey addresses one Member's registered session.
func sessionKey(roomID, userID string) string { return roomID + "\x00" + userID }

// registerSession installs the session as the WS delivery target for its
// Member's seat_update frames. It is called the moment a join succeeds.
func (srv *server) registerSession(roomID, userID string, sess *session) {
	srv.sessionsMu.Lock()
	defer srv.sessionsMu.Unlock()
	srv.sessions[sessionKey(roomID, userID)] = sess
}

// unregisterSession removes the session's registration if it is still the
// registered one, so a connection ending can never detach a later Member of
// the same user_id.
func (srv *server) unregisterSession(roomID, userID string, sess *session) {
	srv.sessionsMu.Lock()
	defer srv.sessionsMu.Unlock()
	key := sessionKey(roomID, userID)
	if srv.sessions[key] == sess {
		delete(srv.sessions, key)
	}
}

// sessionFor returns the registered session for a Member, or nil when there
// is none (nothing can be delivered then).
func (srv *server) sessionFor(roomID, userID string) *session {
	srv.sessionsMu.Lock()
	defer srv.sessionsMu.Unlock()
	return srv.sessions[sessionKey(roomID, userID)]
}
