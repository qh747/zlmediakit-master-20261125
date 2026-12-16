package server

import (
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// handleTransferHost 把 Host 移交给 Room 里的另一位 Member。权限按 Room 状态
// 判定，不信帧里对自己的任何声称。成功就是每个 Member 随后收到的那份房间快
// 照；失败只在这条连接上报错，别人的画面不动。
// handleTransferHost moves Host to another Member who is in the Room.
// The caller is authorized from Room state, not from anything the frame claims
// about itself. Success is the room snapshot every Member then receives;
// failure is an error on this connection and nobody else's view changes.
func (s *session) handleTransferHost(msg protocol.ClientMessage) {
	if !s.joinedNow() {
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

	s.srv.broadcastSeatUpdate(s.roomID, snap, protocol.MethodTransferHost)
}
