package sfu

import (
	"log"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
)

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
func (s *server) leaveFanOut(roomID, userID string, ev *room.LeaveEvent) {
	if ev.TransportID != "" {
		if err := s.media.DeleteTransport(ev.TransportID, ev.Token); err != nil {
			log.Printf("webrtc_sfu: leave %s/%s: delete_webrtc failed (continuing): %v", roomID, userID, err)
		}
	}
	for _, m := range ev.Members {
		if m.TransportID == "" {
			continue // joined but never negotiated: no transport to bind
		}
		seats := room.BuildSeatTable(layout.Build(ev.MaxPeers, m.Seat), room.OccupantsOf(ev.Seats))
		s.binds.begin(m.TransportID)
		err := s.media.Bind(m.TransportID, seats)
		s.binds.end(m.TransportID)
		if err != nil {
			log.Printf("webrtc_sfu: leave %s/%s: rebind for %s failed (continuing): %v", roomID, userID, m.UserID, err)
		}
	}
	// Only after the media plane has been updated: the remaining Members
	// get the same updated table over WS, freed Seat vacant and unresolved.
	s.broadcastSeatUpdate(roomID, ev.MaxPeers, ev.Seats, ev.Members)
}
