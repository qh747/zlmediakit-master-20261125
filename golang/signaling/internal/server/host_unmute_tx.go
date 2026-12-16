package server

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// handleHostUnmute 把一次协作恢复转发给另一位 Member。
//
// 它与 handleHostMute 逐条守卫一一对应：权限按 Room 快照判定、仅限 Host、
// 目标必须是另一条在线的 Member、不点名轨道的帧是坏请求。成功只是在目标那
// 条 socket 上发出一帧：那个客户端自己把被点名的轨道重新打开、自己上报状态。
// 其他 Member 不在这里被告知，媒体面也一次都不会被调——恢复走的正是禁麦换
// 上去的那条上行流（Uplink），目标自己的 dock 因此仍是解除禁麦的另一条路。
// handleHostUnmute relays a collaborative restore to another Member.
//
// It mirrors handleHostMute validation for validation: authorized from the
// Room snapshot, Host-only, target must be another connected Member, and a
// frame that names no track is a bad request. Success is one frame on the
// target's socket: that client turns the named tracks back on by itself and
// reports state. Other Members are not told here, and the media plane is never
// called — the restore rides the same uplink the mute replaced, so the
// target's own dock remains the other way to lift a mute.
func (s *session) handleHostUnmute(msg protocol.ClientMessage) {
	if !s.joinedNow() {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}

	if !msg.MuteAudio && !msg.MuteVideo {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_unmute must select audio, video, or both")
		return
	}

	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, fmt.Sprintf("room %q is gone", s.roomID))
		return
	}

	if snap.HostUserID != s.userID {
		s.sendError(msg.TransactionID, protocol.ErrCodeNotHost, "only the Host can unmute another Member")
		return
	}

	if msg.UserID == "" || msg.UserID == s.userID || memberOf(snap.Members, msg.UserID) == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_unmute target must be another Member in the Room")
		return
	}

	target := s.srv.sessionFor(s.roomID, msg.UserID)
	if target == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "host_unmute target is not connected")
		return
	}

	if err := target.writeJSON(protocol.HostUnmute{
		Header: protocol.Header{
			Method:        protocol.MethodHostUnmute,
			TransactionID: msg.TransactionID,
		},
		UserID: msg.UserID,
		Audio:  msg.MuteAudio,
		Video:  msg.MuteVideo,
	}); err != nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "could not deliver host_unmute")
	}
}
