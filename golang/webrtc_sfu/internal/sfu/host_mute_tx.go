package sfu

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

// handleHostMute relays a collaborative mute to another Member.
//
// The caller is authorized from the Room snapshot, not from anything the frame
// claims about itself. Success is one frame on the target's socket: that
// client replaces the named uplink and reports state itself. Other Members are
// not told here. Clearing the mute is the target's own dock, so a frame that
// names no track is a bad request, not an unmute.
func (s *session) handleHostMute(msg protocol.ClientMessage) {
	if !s.joinedNow() {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	if !msg.MuteAudio && !msg.MuteVideo {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_mute must select audio, video, or both")
		return
	}
	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, fmt.Sprintf("room %q is gone", s.roomID))
		return
	}
	if snap.HostUserID != s.userID {
		s.sendError(msg.TransactionID, protocol.ErrCodeNotHost, "only the Host can mute another Member")
		return
	}
	if msg.UserID == "" || msg.UserID == s.userID || memberOf(snap.Members, msg.UserID) == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_mute target must be another Member in the Room")
		return
	}
	target := s.srv.sessionFor(s.roomID, msg.UserID)
	if target == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_mute target is not connected")
		return
	}
	if err := target.writeJSON(protocol.HostMute{
		Header: protocol.Header{
			Method:        protocol.MethodHostMute,
			TransactionID: msg.TransactionID,
		},
		UserID: msg.UserID,
		Audio:  msg.MuteAudio,
		Video:  msg.MuteVideo,
	}); err != nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "could not deliver host_mute")
	}
}
