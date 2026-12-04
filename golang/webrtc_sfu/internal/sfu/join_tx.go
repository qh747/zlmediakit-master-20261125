package sfu

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/sdp"
)

// The join transaction (spec 入场事务): a Member's offer is structurally
// linted against their Layout before anything else happens, negotiated into
// an answer, every Member's whole Seat table is bound (the newcomer included),
// and only then is the answer delivered. Failure semantics are narrow: a real
// media-plane failure rolls the Room back to its pre-join snapshot, while an
// unresolved Seat — a declared Occupant whose source has not registered — is
// not a failure.

// handleOffer runs the join transaction for a joined Member. A structurally
// wrong offer is rejected before any media-plane call; a media-plane failure
// after that triggers the narrow rollback and ZLM_ERROR.
func (s *session) handleOffer(msg protocol.ClientMessage) {
	if !s.joined {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	if s.negotiated {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has already negotiated")
		return
	}
	plan, err := s.srv.rooms.PlanJoin(s.roomID, s.userID)
	if err != nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, err.Error())
		return
	}

	// Structural lint first: a wrong m-line count or mid set (BAD_LAYOUT) or
	// a wrong direction (BAD_DIRECTION) means the media plane is never
	// called and no transport can be half-built.
	if lerr := sdp.Lint(msg.SDP, plan.Layout); lerr != nil {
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
	if answerMLines, offerMLines := len(sdp.Parse(neg.SDP)), len(sdp.Parse(msg.SDP)); answerMLines != offerMLines {
		s.failJoin(neg, nil, msg.TransactionID, &media.Error{Msg: fmt.Sprintf(
			"answer has %d m-lines, the offer has %d", answerMLines, offerMLines)})
		return
	}

	// Whole-table binding for the newcomer and every existing Member, each
	// carrying that Member's full Seat table. A touched Member is recorded
	// before its call: the media plane may have partially applied a table.
	touched := make([]string, 0, len(plan.Binds))
	for i, b := range plan.Binds {
		transportID := neg.TransportID
		if i > 0 {
			transportID = b.TransportID
			touched = append(touched, b.UserID)
		}
		s.srv.binds.begin(transportID)
		err := s.srv.media.Bind(transportID, b.Seats)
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
	s.writeJSON(protocol.Answer{Header: protocol.Header{Method: protocol.MethodAnswer, TransactionID: msg.TransactionID},
		SDP:         neg.SDP,
		TransportID: neg.TransportID,
	})

	// Then the table the client renders from: the whole Room except their own
	// Seat, sent once, so the client never has to ask for it. Every Seat is
	// included whether occupied or not, so placeholders come from one message.
	// The other Members get the same table for their own Seat hole, so the
	// newcomer shows up on their screens immediately.
	s.srv.publishSeatTables(s.roomID, s.userID, s.eventKind())
}

// negotiateForOffer negotiates the Member's offer. Only a takeover retries: the
// already-publishing rejection is the takeover window's signature (a previous
// transport the media plane has not finished destroying), and a fresh entry
// has no previous transport of its own to race. Retrying every join would let
// one wedged stream stall unrelated clients for the whole budget.
func (s *session) negotiateForOffer(offerSDP string) (*media.NegotiateResult, error) {
	if s.takeover {
		return s.negotiateRetrying(offerSDP)
	}
	return s.srv.media.Negotiate(s.roomID, s.userID, offerSDP)
}

// memberOf finds one Member's fan-out coordinates in a snapshot, or nil when
// the Member is gone (a departure raced the join).
func memberOf(members []room.MemberState, userID string) *room.MemberState {
	for i := range members {
		if members[i].UserID == userID {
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
func (s *session) eventKind() string {
	if s.takeover {
		return "takeover"
	}
	return "join"
}

func (s *session) failJoin(neg *media.NegotiateResult, touched []string, txn string, cause error) {
	kind := s.eventKind()
	logger.Errorf("%s failed %s/%s: %v", kind, s.roomID, s.userID, cause)
	if neg != nil {
		if err := s.srv.media.DeleteTransport(neg.TransportID, neg.Token); err != nil {
			logger.Errorf("%s rollback %s/%s: delete_webrtc failed: %v", kind, s.roomID, s.userID, err)
		}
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
		s.sendError(txn, protocol.ErrCodeZLMError, cause.Error())
		return
	}
	for _, restore := range s.srv.rooms.RollbackJoin(s.roomID, s.userID, touched) {
		s.srv.binds.begin(restore.TransportID)
		if err := s.srv.media.Bind(restore.TransportID, restore.Seats); err != nil {
			logger.Errorf("%s rollback %s/%s: rebind for %s failed: %v", kind, s.roomID, s.userID, restore.UserID, err)
		}
		s.srv.binds.end(restore.TransportID)
	}
	// Back to the pre-join state: the join is rejected and the client may
	// join again on this connection.
	s.joined = false
	s.negotiated = false
	s.srv.unregisterSession(s.roomID, s.userID, s)
	// The newcomer is no longer a delivery target. Everyone still in the Room
	// hears the restored table, including a Host that passed because this
	// Member was removed.
	if snap := s.srv.rooms.RoomState(s.roomID); snap != nil {
		s.srv.broadcastSeatUpdate(s.roomID, snap.MaxPeers, snap.Seats, snap.Members, snap.HostUserID, snap.RecordingUserID, "rollback")
	}
	s.sendError(txn, protocol.ErrCodeZLMError, cause.Error())
}
