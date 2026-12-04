package sfu

import (
	"errors"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
)

// Uplink recording is one slot on the Room. The Host starts and stops it.
// The media-plane secret is added by media.Client and is never written onto
// a WebSocket frame.

func (s *session) sendRoomError(txn string, err error) {
	code, reason := protocol.ErrCodeInvalidArgument, err.Error()
	if je, ok := err.(*room.JoinError); ok {
		code, reason = je.Code, je.Reason
	}
	s.sendError(txn, code, reason)
}

// handlePublishState stores the caller's own mic and camera flags. Both fields
// are required: a missing bool would otherwise look unmuted. Success has no
// reply; the DataChannel broadcast is what other clients already render.
func (s *session) handlePublishState(msg protocol.ClientMessage) {
	if !s.joined {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	if msg.AudioMuted == nil || msg.VideoMuted == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "audio_muted and video_muted are required")
		return
	}
	if err := s.srv.rooms.ReportPublishState(s.roomID, s.userID, *msg.AudioMuted, *msg.VideoMuted); err != nil {
		s.sendRoomError(msg.TransactionID, err)
	}
}

func (s *session) handleRecordStart(msg protocol.ClientMessage) {
	if !s.joined {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	if _, err := s.srv.rooms.BeginRecording(s.roomID, s.userID, msg.UserID); err != nil {
		s.sendRoomError(msg.TransactionID, err)
		return
	}
	if err := s.srv.media.StartRecord(s.roomID, msg.UserID); err != nil {
		// The slot was reserved before the call. Drop it so a refusal does
		// not leave the Host unable to leave or start again.
		s.srv.rooms.EndRecording(s.roomID, msg.UserID)
		var me *media.Error
		if errors.As(err, &me) && me.RecordingDisabled {
			logger.Infof("record start %s/%s target %s: recording disabled", s.roomID, s.userID, msg.UserID)
			s.sendError(msg.TransactionID, protocol.ErrCodeRecordingDisabled, "media plane recording is disabled")
			return
		}
		logger.Errorf("record start %s/%s target %s: %v", s.roomID, s.userID, msg.UserID, err)
		s.sendError(msg.TransactionID, protocol.ErrCodeZLMError, err.Error())
		return
	}
	logger.Infof("record start %s/%s target %s", s.roomID, s.userID, msg.UserID)
	// Re-read after the media call. The snapshot from BeginRecording can miss
	// a join that landed while startRecord was in flight.
	s.broadcastRecording(protocol.MethodRecordStart)
}

func (s *session) handleRecordStop(msg protocol.ClientMessage) {
	if !s.joined {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	target, err := s.srv.rooms.RecordingTarget(s.roomID, s.userID)
	if err != nil {
		s.sendRoomError(msg.TransactionID, err)
		return
	}
	if msg.UserID != "" && msg.UserID != target {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "stop target does not match the active recording")
		return
	}
	if err := s.srv.media.StopRecord(s.roomID, target); err != nil {
		logger.Errorf("record stop %s/%s target %s: %v", s.roomID, s.userID, target, err)
		s.sendError(msg.TransactionID, protocol.ErrCodeZLMError, err.Error())
		return
	}
	s.srv.rooms.EndRecording(s.roomID, target)
	logger.Infof("record stop %s/%s target %s", s.roomID, s.userID, target)
	s.broadcastRecording(protocol.MethodRecordStop)
}

func (s *session) broadcastRecording(reason string) {
	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		return
	}
	s.srv.broadcastSeatUpdate(s.roomID, snap.MaxPeers, snap.Seats, snap.Members, snap.HostUserID, snap.RecordingUserID, reason)
}
