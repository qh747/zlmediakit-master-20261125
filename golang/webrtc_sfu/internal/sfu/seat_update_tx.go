package sfu

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
)

// The seat_update broadcast (design doc section 6.2): each Member receives the
// whole Room — Seats 1..max_peers except their own Slot, in Seat order — never
// a delta, so a dropped or reordered message cannot leave a client's view
// permanently wrong. It is sent when a Member's join completes (right after
// their answer), whenever a Seat's Resolution changes, and whenever a Seat is
// freed or taken over.
//
// Fan-out goes through a per-Member bounded queue (outbox): a Member whose
// client stops reading is disconnected instead of being allowed to grow the
// queue without bound, and that disconnect runs the eager-leave path so their
// Seat is freed and the remaining Members are told.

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
// recipient's own Slot, plus the Room's Host and the recording slot.
// host_user_id and recording_user_id sit beside seats because the recipient's
// own Seat is omitted from their table, and a Host recording themselves would
// otherwise disappear from the only snapshot they get.
type seatUpdateMessage struct {
	protocol.Header
	HostUserID      string            `json:"host_user_id"`
	RecordingUserID string            `json:"recording_user_id,omitempty"`
	Seats           []seatUpdateEntry `json:"seats"`
	RecordFile      *recordFileNote   `json:"record_file,omitempty"`
}

// recordFileNote is the Host-only preview of one stopped uplink.
// URL is a same-origin path with no query. Name is the file's own name.
type recordFileNote struct {
	UserID string `json:"user_id,omitempty"`
	URL    string `json:"url,omitempty"`
	Name   string `json:"name,omitempty"`
}

// buildSeatUpdate builds one recipient's snapshot: every Seat of 1..maxPeers
// except the recipient's own Slot, in Seat order. A Member's own Slot never
// appears in their table.
func buildSeatUpdate(maxPeers, ownSeat int, seats map[int]room.SeatState) []seatUpdateEntry {
	out := make([]seatUpdateEntry, 0, maxPeers-1)
	for k := 1; k <= maxPeers; k++ {
		if k == ownSeat {
			continue
		}
		entry := seatUpdateEntry{SeatID: strconv.Itoa(k)}
		if st := seats[k]; st.UserID != "" {
			user := st.UserID
			entry.UserID = &user
			entry.Stream = &user
			entry.Resolved = st.Resolved
		}
		out = append(out, entry)
	}
	return out
}

// sendSeatUpdate queues one seat_update frame on the Member's bounded outbox.
// The frame is written by the session's drain goroutine, never by the caller,
// so fan-out cannot block on a slow peer. A full queue means the Member is not
// keeping up: the session is disconnected, which runs the eager-leave path.
func (s *session) sendSeatUpdate(hostUserID, recordingUserID string, seats []seatUpdateEntry) {
	s.sendSeatUpdateNoted(hostUserID, recordingUserID, seats, nil)
}

// sendSeatUpdateNoted is sendSeatUpdate plus the Host-only preview note.
func (s *session) sendSeatUpdateNoted(hostUserID, recordingUserID string, seats []seatUpdateEntry, file *recordFileNote) {
	msg := seatUpdateMessage{
		Header:          protocol.Header{Method: protocol.MethodSeatUpdate},
		HostUserID:      hostUserID,
		RecordingUserID: recordingUserID,
		Seats:           seats,
		RecordFile:      file,
	}
	if s.outbox.push(msg) {
		return
	}
	s.conn.Close()
}

// drainOutbox is the session's single seat_update write path: it pops queued
// frames in order and writes them. It exits when the outbox is shut, which
// cleanup does on every departure.
func (s *session) drainOutbox() {
	for {
		v, ok := s.outbox.pop()
		if !ok {
			return
		}
		if err := s.writeJSON(v); err != nil {
			// A write failure is a dead peer: close the connection so the
			// read loop returns and the normal cleanup runs.
			s.conn.Close()
			return
		}
	}
}

// broadcastSeatUpdate delivers each remaining Member their whole-Room
// snapshot. Every remaining Member is updated, negotiated or not: the table
// is what the client renders from.
func (s *server) broadcastSeatUpdate(roomID string, maxPeers int, seats map[int]room.SeatState, recipients []room.MemberState, hostUserID, recordingUserID, reason string) {
	logSeatUpdate(roomID, reason, hostUserID, recordingUserID, maxPeers, seats)
	s.broadcastSeatUpdateExcept(roomID, maxPeers, seats, recipients, hostUserID, recordingUserID, "")
}

// broadcastSeatUpdateExcept pushes the table to every Member in recipients but
// exclude, who already has it. The exclusion is what keeps a post-entry fan-out
// from sending the entering Member the same table twice.
func (s *server) broadcastSeatUpdateExcept(roomID string, maxPeers int, seats map[int]room.SeatState, recipients []room.MemberState, hostUserID, recordingUserID, exclude string) {
	for _, m := range recipients {
		if m.UserID == exclude {
			continue
		}
		if sess := s.sessionFor(roomID, m.UserID); sess != nil {
			sess.sendSeatUpdate(hostUserID, recordingUserID, buildSeatUpdate(maxPeers, m.Seat, seats))
		}
	}
}

// publishSeatTables delivers the post-entry table: the Member's own snapshot
// right after their answer, then every other Member's updated table, so an
// entering Member appears on the others' screens without them doing anything
// (spec stories 9 and 10). The entering Member gets their own table first and
// is then excluded from the broadcast, so nobody receives the same table twice
// — which is also what makes a takeover's return exactly one update per Member
// (story 19).
func (s *server) publishSeatTables(roomID, userID, reason string) {
	snap := s.rooms.RoomState(roomID)
	if snap == nil {
		return
	}
	logSeatUpdate(roomID, reason, snap.HostUserID, snap.RecordingUserID, snap.MaxPeers, snap.Seats)
	me := memberOf(snap.Members, userID)
	if me == nil {
		return
	}
	if sess := s.sessionFor(roomID, userID); sess != nil {
		sess.sendSeatUpdate(snap.HostUserID, snap.RecordingUserID, buildSeatUpdate(snap.MaxPeers, me.Seat, snap.Seats))
	}
	s.broadcastSeatUpdateExcept(roomID, snap.MaxPeers, snap.Seats, snap.Members, snap.HostUserID, snap.RecordingUserID, userID)
}

// sessionKey addresses one Member's registered session.
func logSeatUpdate(roomID, reason, hostUserID, recordingUserID string, maxPeers int, seats map[int]room.SeatState) {
	var b strings.Builder
	for k := 1; k <= maxPeers; k++ {
		user := "-"
		resolved := false
		if st := seats[k]; st.UserID != "" {
			user = st.UserID
			resolved = st.Resolved
		}
		fmt.Fprintf(&b, " %d:%s/%t", k, user, resolved)
	}
	recording := recordingUserID
	if recording == "" {
		recording = "-"
	}
	logger.Infof("seat_update %s reason %s host %s recording %s%s", roomID, reason, hostUserID, recording, b.String())
}

func sessionKey(roomID, userID string) string { return roomID + "\x00" + userID }

// registerSession installs the session as the WS delivery target for its
// Member's seat_update frames. It is called the moment a join succeeds.
func (s *server) registerSession(roomID, userID string, sess *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	s.sessions[sessionKey(roomID, userID)] = sess
}

// unregisterSession removes the session's registration if it is still the
// registered one, so a connection ending can never detach a later Member of
// the same user_id.
func (s *server) unregisterSession(roomID, userID string, sess *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	key := sessionKey(roomID, userID)
	if s.sessions[key] == sess {
		delete(s.sessions, key)
	}
}

// sessionFor returns the registered session for a Member, or nil when there
// is none (nothing can be delivered then).
func (s *server) sessionFor(roomID, userID string) *session {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return s.sessions[sessionKey(roomID, userID)]
}
