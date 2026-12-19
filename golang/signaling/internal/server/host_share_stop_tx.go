package server

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// handleHostShareStop 把一次 Host 停共享请求转发给当前共享者的那条连接。
//
// 权限按 Room 快照判定，不信帧里对自己的任何声称。目标必须是当前共享者；不是
// Host 是 NOT_HOST，没人共享或目标没在共享是 NOT_SHARING，目标连接找不到是
// INVALID_ARGUMENT。成功只是在目标那条 socket 上发出一帧，不保存、不广播、
// 不调用媒体面，也不改 Room 槽位：目标端收到后自己走停止流程并发 share_stop，
// 槽位到那时才清掉并广播。目标不理睬时，槽位留到对方离开或捕获轨道结束。
// handleHostShareStop relays one Host stop-share request to the connection of
// the current sharer.
//
// Authorization is read from the Room snapshot, not from anything the frame
// claims about itself. The target must be the current sharer; a non-Host gets
// NOT_HOST, no share or a target who is not sharing gets NOT_SHARING, and a
// target connection that cannot be found gets INVALID_ARGUMENT. Success is one
// frame on the target's socket: nothing is stored, broadcast, or sent to the
// media plane, and the Room slot is untouched. The target runs its own stop
// and sends share_stop, which is when the slot is cleared and the snapshot
// broadcast. A target that ignores the relay leaves the slot to its own
// departure or the end of its capture track.
func (s *session) handleHostShareStop(msg protocol.ClientMessage) {
	if !s.joinedNow() {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}

	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, fmt.Sprintf("room %q is gone", s.roomID))
		return
	}

	if snap.HostUserID != s.userID {
		s.sendError(msg.TransactionID, protocol.ErrCodeNotHost, "only the Host can stop another Member's share")
		return
	}

	if snap.ShareUserID == "" {
		s.sendError(msg.TransactionID, protocol.ErrCodeNotSharing, "no one is sharing in the room")
		return
	}

	if msg.UserID == "" || msg.UserID != snap.ShareUserID {
		s.sendError(msg.TransactionID, protocol.ErrCodeNotSharing, "host_share_stop target is not sharing")
		return
	}

	target := s.srv.sessionFor(s.roomID, msg.UserID)
	if target == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_share_stop target is not connected")
		return
	}

	if err := target.writeJSON(protocol.HostShareStop{
		Header: protocol.Header{
			Method:        protocol.MethodHostShareStop,
			TransactionID: msg.TransactionID,
		},
		UserID: msg.UserID,
	}); err != nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "could not deliver host_share_stop")
	}
}
