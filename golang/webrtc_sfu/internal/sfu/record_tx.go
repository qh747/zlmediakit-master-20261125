package sfu

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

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
	s.publishStoppedRecording(target)
}

// publishStoppedRecording tells the room the slot is free, and tells only the
// Host where to preview the file. The preview path is an opaque /record token.
// The media-plane path and secret stay on this process.
func (s *session) publishStoppedRecording(target string) {
	note := s.srv.previewNote(s.roomID, target)
	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		return
	}
	logSeatUpdate(s.roomID, protocol.MethodRecordStop, snap.HostUserID, snap.RecordingUserID, snap.MaxPeers, snap.Seats)
	s.srv.broadcastSeatUpdateExcept(s.roomID, snap.MaxPeers, snap.Seats, snap.Members, snap.HostUserID, snap.RecordingUserID, s.userID)
	me := memberOf(snap.Members, s.userID)
	if me == nil {
		return
	}
	if sess := s.srv.sessionFor(s.roomID, s.userID); sess != nil {
		sess.sendSeatUpdateNoted(snap.HostUserID, snap.RecordingUserID, buildSeatUpdate(snap.MaxPeers, me.Seat, snap.Seats), note)
	}
}

// previewNote lists the uplink that just stopped and keeps a same-origin
// token for the Host. A list failure still leaves the recording stopped.
func (s *server) previewNote(roomID, target string) *recordFileNote {
	files, err := s.media.ListMP4(roomID, target)
	if err != nil {
		logger.Errorf("record list %s target %s: %v", roomID, target, err)
		return nil
	}
	if len(files) == 0 {
		return nil
	}
	file := files[len(files)-1]
	token, err := newRecordToken()
	if err != nil {
		logger.Errorf("record token %s target %s: %v", roomID, target, err)
		return nil
	}
	s.keepRecord(token, file.Path)
	return &recordFileNote{UserID: target, URL: "/record/" + token, Name: file.Name}
}

func (s *server) keepRecord(token, path string) {
	s.recordsMu.Lock()
	s.records[token] = path
	s.recordsMu.Unlock()
}

func (s *server) recordPath(token string) (string, bool) {
	s.recordsMu.Lock()
	defer s.recordsMu.Unlock()
	path, ok := s.records[token]
	return path, ok
}

func newRecordToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// handleRecordFile serves one recording to the browser. The path is only an
// unguessable token. The media-plane secret and file path never appear here.
func (s *server) handleRecordFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, "/record/")
	if token == "" || strings.Contains(token, "/") {
		http.NotFound(w, r)
		return
	}
	path, ok := s.recordPath(token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	body, err := s.media.DownloadFile(path)
	if err != nil {
		logger.Errorf("record file %s: %v", token, err)
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		logger.Errorf("record file %s: %v", token, err)
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	start, end, partial := byteRange(r.Header.Get("Range"), len(data))
	if partial {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(data[start : end+1])
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

// byteRange parses a single bytes=start-end range. ok is false when the
// header is absent or not a single satisfiable range.
func byteRange(header string, size int) (start, end int, ok bool) {
	if size <= 0 || !strings.HasPrefix(header, "bytes=") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(header, "bytes=")
	if strings.Contains(spec, ",") {
		return 0, 0, false
	}
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return 0, 0, false
	}
	left, right := spec[:dash], spec[dash+1:]
	if left == "" {
		n, err := strconv.Atoi(right)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, true
	}
	start, err := strconv.Atoi(left)
	if err != nil || start < 0 || start >= size {
		return 0, 0, false
	}
	end = size - 1
	if right != "" {
		end, err = strconv.Atoi(right)
		if err != nil || end < start {
			return 0, 0, false
		}
		if end >= size {
			end = size - 1
		}
	}
	return start, end, true
}

func (s *session) broadcastRecording(reason string) {
	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		return
	}
	s.srv.broadcastSeatUpdate(s.roomID, snap.MaxPeers, snap.Seats, snap.Members, snap.HostUserID, snap.RecordingUserID, reason)
}
