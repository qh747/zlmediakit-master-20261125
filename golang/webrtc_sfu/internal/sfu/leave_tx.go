package sfu

import (
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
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
	roomID, userID := s.roomID, s.userID
	s.joined = false
	s.negotiated = false
	s.srv.unregisterSession(s.roomID, s.userID, s)
	logger.Infof("leave %s/%s", roomID, userID)
	ev := s.srv.rooms.Leave(roomID, userID)
	if ev == nil {
		return
	}
	s.srv.leaveFanOut(roomID, userID, ev)
}

// leaveFanOut performs the media-plane half of a departure: delete the
// departed Member's transport, then push every remaining Member's whole Seat
// table with the freed Seat's declaration cleared, so the media plane stops
// reading the departed source. Both steps are best effort: a media-plane
// failure is logged and the departure still completes — the Seat stays freed
// and the remaining Members are still updated. The binds are whole-table and
// idempotent, so a later fan-out heals anything this one failed to push.
func (s *server) leaveFanOut(roomID, userID string, ev *room.LeaveEvent) {
	// Stop before delete. stopRecord looks the MediaSource up; deleting the
	// transport first can make the media plane report the stream as gone
	// and leave the file open.
	var note *recordFileNote
	if ev.StopRecordUserID != "" {
		if err := s.media.StopRecord(roomID, ev.StopRecordUserID); err != nil {
			logger.Errorf("leave %s/%s: stopRecord failed (continuing): %v", roomID, userID, err)
		}
		note = s.previewNote(roomID, ev.StopRecordUserID)
	}
	if ev.TransportID != "" {
		if err := s.media.DeleteTransport(ev.TransportID, ev.Token); err != nil {
			logger.Errorf("leave %s/%s: delete_webrtc failed (continuing): %v", roomID, userID, err)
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
			logger.Errorf("leave %s/%s: rebind for %s failed (continuing): %v", roomID, userID, m.UserID, err)
		}
	}
	// Only after the media plane has been updated: the remaining Members
	// get the same updated table over WS, freed Seat vacant and unresolved.
	if note != nil && ev.HostUserID != "" {
		logSeatUpdate(roomID, "leave", ev.HostUserID, ev.RecordingUserID, ev.MaxPeers, ev.Seats)
		s.broadcastSeatUpdateExcept(roomID, ev.MaxPeers, ev.Seats, ev.Members, ev.HostUserID, ev.RecordingUserID, ev.HostUserID)
		for _, m := range ev.Members {
			if m.UserID != ev.HostUserID {
				continue
			}
			if sess := s.sessionFor(roomID, m.UserID); sess != nil {
				sess.sendSeatUpdateNoted(ev.HostUserID, ev.RecordingUserID, buildSeatUpdate(ev.MaxPeers, m.Seat, ev.Seats), note)
			}
		}
		return
	}
	s.broadcastSeatUpdate(roomID, ev.MaxPeers, ev.Seats, ev.Members, ev.HostUserID, ev.RecordingUserID, "leave")
}
