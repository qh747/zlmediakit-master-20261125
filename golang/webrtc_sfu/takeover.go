package main

import (
	"fmt"
	"log"
	"time"
)

// The takeover path (ticket 08): a Member who drops and comes back with the
// same user_id inside the same Room is not a second Member and not an error.
// Their previous session is disconnected, their previous transport is
// destroyed, they negotiate again, they keep the same Seat, and the other
// Members are told exactly once — at the end of the takeover's own binding
// pass.
//
// The awkward part is a window that cannot be engineered away: destroying a
// transport frees the media plane's ownership of that Member's source, but
// destruction is asynchronous, so a reconnect that negotiates sooner is
// rejected as already publishing. Ownership is released on destruction, so
// retrying converges; the retry bound exists only so a wedged media plane
// cannot hang a client forever.
//
// Observing the release through a hook event instead is wrong: the
// deregistration event never fires for a Member who published nothing, so
// waiting on it would hang exactly the reconnects that matter most — the ones
// from a client that died before publishing.

const (
	// takeoverRetryInterval is how long a takeover waits between negotiate
	// attempts that were rejected as already publishing. The media plane
	// destroys a transport on its own thread, so the release is expected
	// within a few frames.
	takeoverRetryInterval = 100 * time.Millisecond
	// takeoverRetryBudget bounds the whole retry loop. Past it the join is
	// rejected and the Room is restored: a wedged media plane must not hang
	// a client forever.
	takeoverRetryBudget = 2 * time.Second
)

// adoptTakeover runs the takeover transaction for a reconnecting Member.
// Order is the contract: the Seat declaration is kept while the previous
// transport's credentials are taken away (RoomRegistry.Depose), the displaced
// session is disconnected, the transport is destroyed, and only then does the
// Member negotiate again — on the Seat the Room never released. That ordering
// is what keeps the media plane from seeing a destroy race a fresh negotiate
// for the same stream.
func (s *session) adoptTakeover(msg clientMessage) {
	transportID, token, ok := s.srv.rooms.Depose(msg.RoomID, msg.UserID)
	if !ok {
		// The Room forgot the Member (a restart hook, or the last other
		// Member leaving): fall back to a fresh join rather than answering
		// with a Layout that is not there.
		roomID, layout, err := s.srv.rooms.Join(msg.RoomID, msg.UserID)
		if err != nil {
			s.rejectJoin(msg, err)
			return
		}
		s.acceptJoin(msg, roomID, layout)
		return
	}

	// The displaced session must stop being the delivery target and must not
	// run a second delete: its transport credentials are already cleared in
	// the registry, and its leave would free the Seat this takeover keeps.
	if prior := s.srv.sessionFor(msg.RoomID, msg.UserID); prior != nil {
		prior.joined = false
		prior.negotiated = false
		s.srv.unregisterSession(msg.RoomID, msg.UserID, prior)
		prior.conn.Close()
	}

	if transportID != "" {
		if err := s.srv.media.deleteTransport(transportID, token); err != nil {
			log.Printf("webrtc_sfu: takeover %s/%s: delete_webrtc failed (continuing): %v",
				msg.RoomID, msg.UserID, err)
		}
	}

	seat, ok := s.srv.rooms.SeatOf(msg.RoomID, msg.UserID)
	if !ok {
		s.rejectJoin(msg, &JoinError{Code: ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("room %q is gone during takeover", msg.RoomID)})
		return
	}
	s.takeover = true
	s.acceptJoin(msg, msg.RoomID, buildLayout(s.srv.rooms.maxPeers, seat))
}

// negotiateRetrying negotiates the reconnecting Member's offer, retrying while
// the media plane still reports the previous transport as publishing. It
// returns the media plane's last error once the budget is spent, so the caller
// rejects the join with ZLM_ERROR.
func (s *session) negotiateRetrying(offerSDP string) (*negotiateResult, error) {
	deadline := time.Now().Add(takeoverRetryBudget)
	for {
		neg, err := s.srv.media.negotiate(s.roomID, s.userID, offerSDP)
		if err == nil {
			return neg, nil
		}
		ae, ok := err.(*apiError)
		if !ok || !ae.alreadyPublishing {
			return nil, err // a real failure: no amount of waiting helps
		}
		if time.Now().Add(takeoverRetryInterval).After(deadline) {
			return nil, err
		}
		time.Sleep(takeoverRetryInterval)
	}
}
