package server

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// handleHostMute 把一次协作静音转发给另一位 Member。
//
// 权限按 Room 快照判定，不信帧里对自己的任何声称。成功只是在目标那条
// socket 上发出一帧：那个客户端自己替换被点名的上行流（Uplink）、自己上报状
// 态。其他 Member 不在这里被告知。解除禁麦走目标自己的 dock，所以一个轨道
// 都没点名的帧是坏请求，不是解除。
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
