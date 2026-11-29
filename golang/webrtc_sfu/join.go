package main

import (
	"fmt"
	"strconv"
	"sync"
)

// The join transaction (spec 入场事务): a Member's offer is structurally
// linted against their Layout before anything else happens, negotiated into
// an answer, every Member's whole Seat table is bound (the newcomer included),
// and only then is the answer delivered. Failure semantics are narrow: a real
// media-plane failure rolls the Room back to its pre-join snapshot, while an
// unresolved Seat — a declared Occupant whose source has not registered — is
// not a failure.

// buildSeatTable turns a Member's Layout plus the Room's occupancy into the
// whole-table bind declaration: one row per downlink Seat of the Layout
// (every Seat but the Member's own), with the Occupant's user id as both
// rtp_id and stream, and an empty declaration for a vacant Seat. The service
// has no way to produce a wrong stream name: stream is always the user id.
func buildSeatTable(l Layout, occupants map[int]string) []bindSeat {
	rows := make(map[int]*bindSeat)
	order := make([]int, 0, len(l.Mids)/2)
	for _, m := range l.Mids {
		if m.SeatID == nil {
			continue
		}
		seat, err := strconv.Atoi(*m.SeatID)
		if err != nil {
			continue // layouts only carry decimal seat ids
		}
		row := rows[seat]
		if row == nil {
			row = &bindSeat{SeatID: *m.SeatID}
			if occupant := occupants[seat]; occupant != "" {
				row.RTPID = &occupant
				row.Stream = &occupant
			}
			rows[seat] = row
			order = append(order, seat)
		}
		switch m.Type {
		case typeVideo:
			row.VideoMid = m.Mid
		case typeAudio:
			row.AudioMid = m.Mid
		}
	}
	out := make([]bindSeat, 0, len(order))
	for _, seat := range order {
		out = append(out, *rows[seat])
	}
	return out
}

// bindGate tracks the transports whose whole-table bind is currently in
// flight. Ticket 05's on_sfu_bind hook authorizes a bind against exactly this
// set: an enumerated transport id cannot rewrite someone else's Seat.
type bindGate struct {
	mu       sync.Mutex
	inflight map[string]int
}

func newBindGate() *bindGate {
	return &bindGate{inflight: make(map[string]int)}
}

func (g *bindGate) begin(transportID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inflight[transportID]++
}

func (g *bindGate) end(transportID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inflight[transportID] <= 1 {
		delete(g.inflight, transportID)
		return
	}
	g.inflight[transportID]--
}

// InFlight reports whether this process is currently issuing a bind for the
// transport. Ticket 05's bind gate answers exactly this question.
func (g *bindGate) InFlight(transportID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inflight[transportID] > 0
}

// handleOffer runs the join transaction for a joined Member. A structurally
// wrong offer is rejected before any media-plane call; a media-plane failure
// after that triggers the narrow rollback and ZLM_ERROR.
func (s *session) handleOffer(msg clientMessage) {
	if !s.joined {
		s.sendError(msg.TransactionID, ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	if s.negotiated {
		s.sendError(msg.TransactionID, ErrCodeInvalidArgument, "connection has already negotiated")
		return
	}
	plan, err := s.srv.rooms.PlanJoin(s.roomID, s.userID)
	if err != nil {
		s.sendError(msg.TransactionID, ErrCodeInvalidArgument, err.Error())
		return
	}

	// Structural lint first: a wrong m-line count or mid set (BAD_LAYOUT) or
	// a wrong direction (BAD_DIRECTION) means the media plane is never
	// called and no transport can be half-built.
	if lerr := lintOffer(msg.SDP, plan.layout); lerr != nil {
		s.sendError(msg.TransactionID, lerr.Code, lerr.Reason)
		return
	}

	neg, err := s.negotiateForOffer(msg.SDP)
	if err != nil {
		s.failJoin(nil, nil, msg.TransactionID, err)
		return
	}

	// Post-negotiation structural check: a codec mismatch makes the media
	// plane silently drop an m-line, so an answer with fewer m-lines than the
	// offer is a failure, not something to hand to the client.
	if answerMLines, offerMLines := len(parseSDP(neg.SDP)), len(parseSDP(msg.SDP)); answerMLines != offerMLines {
		s.failJoin(neg, nil, msg.TransactionID, &apiError{msg: fmt.Sprintf(
			"answer has %d m-lines, the offer has %d", answerMLines, offerMLines)})
		return
	}

	// Whole-table binding for the newcomer and every existing Member, each
	// carrying that Member's full Seat table. A touched Member is recorded
	// before its call: the media plane may have partially applied a table.
	touched := make([]string, 0, len(plan.binds))
	for i, b := range plan.binds {
		transportID := neg.TransportID
		if i > 0 {
			transportID = b.transportID
			touched = append(touched, b.userID)
		}
		s.srv.binds.begin(transportID)
		err := s.srv.media.bind(transportID, b.seats)
		s.srv.binds.end(transportID)
		if err != nil {
			s.failJoin(neg, touched, msg.TransactionID, err)
			return
		}
	}

	// Only after every binding has succeeded: retain the delete credentials
	// and deliver the answer.
	s.srv.rooms.CommitTransport(s.roomID, s.userID, neg.TransportID, neg.Token)
	s.negotiated = true
	s.writeJSON(answerMessage{serverHeader: serverHeader{Method: methodAnswer, TransactionID: msg.TransactionID},
		SDP:         neg.SDP,
		TransportID: neg.TransportID,
	})

	// Then the table the client renders from: the whole Room except their own
	// Seat, sent once, so the client never has to ask for it. Every Seat is
	// included whether occupied or not, so placeholders come from one message.
	// The other Members get the same table for their own Seat hole, so the
	// newcomer shows up on their screens immediately.
	s.srv.publishSeatTables(s.roomID, s.userID)
}

// negotiateForOffer negotiates the Member's offer. Only a takeover retries: the
// already-publishing rejection is the takeover window's signature (a previous
// transport the media plane has not finished destroying), and a fresh entry
// has no previous transport of its own to race. Retrying every join would let
// one wedged stream stall unrelated clients for the whole budget.
func (s *session) negotiateForOffer(offerSDP string) (*negotiateResult, error) {
	if s.takeover {
		return s.negotiateRetrying(offerSDP)
	}
	return s.srv.media.negotiate(s.roomID, s.userID, offerSDP)
}

// memberOf finds one Member's fan-out coordinates in a snapshot, or nil when
// the Member is gone (a departure raced the join).
func memberOf(members []memberState, userID string) *memberState {
	for i := range members {
		if members[i].userID == userID {
			return &members[i]
		}
	}
	return nil
}

// failJoin runs the narrow rollback and reports ZLM_ERROR. The trigger is a
// real failure only — never an unresolved Seat. Every step is idempotent and
// tolerates a media plane that is still failing: the newcomer's transport is
// deleted (best effort, already-gone is fine), the pre-join snapshot is
// restored in memory (no Seat stays allocated), and the touched Members get
// their pre-join tables re-pushed as whole-table declarations, which simply
// overwrite anything partially applied.
func (s *session) failJoin(neg *negotiateResult, touched []string, txn string, cause error) {
	if neg != nil {
		s.srv.media.deleteTransport(neg.TransportID, neg.Token)
	}
	if s.takeover {
		// The Seat was never released, so the ordinary rollback (which frees
		// the newcomer's Seat) would destroy the previous Member's place. The
		// Room is already at its pre-takeover state — the takeover changed no
		// membership — so the rollback is a no-op and the only thing to undo
		// is the displaced session, which is left for its own cleanup.
		s.joined = false
		s.negotiated = false
		s.takeover = false
		s.srv.unregisterSession(s.roomID, s.userID, s)
		s.sendError(txn, ErrCodeZLMError, cause.Error())
		return
	}
	for _, restore := range s.srv.rooms.RollbackJoin(s.roomID, s.userID, touched) {
		s.srv.binds.begin(restore.transportID)
		s.srv.media.bind(restore.transportID, restore.seats)
		s.srv.binds.end(restore.transportID)
	}
	// Back to the pre-join state: the join is rejected and the client may
	// join again on this connection.
	s.joined = false
	s.negotiated = false
	s.srv.unregisterSession(s.roomID, s.userID, s)
	s.sendError(txn, ErrCodeZLMError, cause.Error())
}
