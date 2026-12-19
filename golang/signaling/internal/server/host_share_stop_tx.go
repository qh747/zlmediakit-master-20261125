package server

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// handleHostShareStop 把一次 Host 停别人共享的请求转发给当前共享者的那条连接。
// Host 不能指向自己：自己正在共享时用 share_stop 结束自己的共享，服务端用
// INVALID_ARGUMENT 明确拒绝，不中继给自己；指向自己而自己没在共享仍是
// NOT_SHARING。
//
// 权限按 Room 快照判定，不信帧里对自己的任何声称。目标必须是当前共享者；不是
// Host 是 NOT_HOST，没人共享或目标没在共享是 NOT_SHARING，Host 指向自己
// 是 INVALID_ARGUMENT，目标连接找不到是 INVALID_ARGUMENT。成功只是在目标那条
// socket 上发出一帧，不保存、不广播、不调用媒体面，也不改 Room 槽位：目标端
// 收到后自己走停止流程并发 share_stop，槽位到那时才清掉并广播。目标不理睬时，
// 槽位留到对方离开或捕获轨道结束。
// handleHostShareStop relays one Host stop-another-Member's-share request to
// the connection of the current sharer. A Host cannot target themselves: while
// sharing they stop their own share with share_stop, and the server refuses
// with INVALID_ARGUMENT instead of relaying to themselves; targeting self
// without sharing stays NOT_SHARING.
//
// Authorization is read from the Room snapshot, not from anything the frame
// claims about itself. The target must be the current sharer; a non-Host gets
// NOT_HOST, no share or a target who is not sharing gets NOT_SHARING, the Host
// targeting themselves gets INVALID_ARGUMENT, and a target connection that
// cannot be found gets INVALID_ARGUMENT. Success is one frame on the target's
// socket: nothing is stored, broadcast, or sent to the media plane, and the
// Room slot is untouched. The target runs its own stop and sends share_stop,
// which is when the slot is cleared and the snapshot broadcast. A target that
// ignores the relay leaves the slot to its own departure or the end of its
// capture track.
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

	if msg.UserID == s.userID {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_share_stop cannot target yourself; use share_stop to stop your own share")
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
