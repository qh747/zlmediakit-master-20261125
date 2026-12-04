package sfu

import (
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
)

// handleTransferHost moves Host to another Member who is in the Room.
// The caller is authorized from Room state, not from anything the frame claims
// about itself. Success is the room snapshot every Member then receives;
// failure is an error on this connection and nobody else's view changes.
func (s *session) handleTransferHost(msg protocol.ClientMessage) {
	if !s.joined {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	snap, err := s.srv.rooms.TransferHost(s.roomID, s.userID, msg.UserID)
	if err != nil {
		code, reason := protocol.ErrCodeInvalidArgument, err.Error()
		if je, ok := err.(*room.JoinError); ok {
			code, reason = je.Code, je.Reason
		}
		s.sendError(msg.TransactionID, code, reason)
		return
	}
	s.srv.broadcastSeatUpdate(s.roomID, snap.MaxPeers, snap.Seats, snap.Members, snap.HostUserID, snap.RecordingUserID, protocol.MethodTransferHost)
}
