package sfu

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
)

// session is one WebSocket connection. It holds at most one membership; the
// session's own read loop is the only writer, and leaving frees the Seat
// eagerly.
type session struct {
	conn *websocket.Conn
	srv  *server

	// writeMu serializes writes to the connection: the leave fan-out sends
	// seat_update frames from the departing Member's goroutine while each
	// session's own read loop answers pings and errors. The websocket
	// package allows only one concurrent writer.
	writeMu sync.Mutex

	// outbox is the bounded per-Member queue seat_update fan-out goes
	// through. It is created by handleWS before the read loop starts and shut
	// by cleanup on every exit path.
	outbox *outbox

	joined     bool
	negotiated bool // an answer has been delivered: a second offer would leak a transport
	// takeover marks a session that reclaimed an existing Seat: a failed
	// negotiation must not free the Seat the previous Member still holds.
	takeover bool
	roomID   string
	userID   string
}

func (s *session) run() {
	defer s.cleanup()
	for {
		// Keepalive is client-driven: the server drops a client that stops
		// sending, and never originates pings.
		s.conn.SetReadDeadline(time.Now().Add(s.srv.cfg.ReadTimeout))
		_, payload, err := s.conn.ReadMessage()
		if err != nil {
			return
		}
		s.handle(payload)
	}
}

// cleanup runs when the connection dies for any reason. The departure goes
// through the very same leave path as an explicit leave message — a Member
// whose WebSocket dies without a leave is not held until a read deadline
// expires unnoticed — and then the connection itself is torn down.
func (s *session) cleanup() {
	// untrack runs last, after leave, so a process drain waiting on the
	// connection set does not return while delete_webrtc is still in flight.
	defer s.srv.untrack(s)
	remote := s.conn.RemoteAddr().String()
	roomID, userID := s.roomID, s.userID
	s.leave()
	s.srv.unregisterSession(s.roomID, s.userID, s)
	s.outbox.close()
	s.conn.Close()
	logger.Infof("ws closed %s room %s user %s", remote, roomID, userID)
}

func (s *session) handle(payload []byte) {
	var msg protocol.ClientMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		s.sendError("", protocol.ErrCodeInvalidArgument, "message is not valid JSON")
		return
	}
	switch msg.Method {
	case protocol.MethodJoin:
		s.handleJoin(msg)
	case protocol.MethodOffer:
		s.handleOffer(msg)
	case protocol.MethodLeave:
		s.handleLeave()
	case protocol.MethodTransferHost:
		s.handleTransferHost(msg)
	case protocol.MethodPing:
		s.writeJSON(protocol.Pong{Header: protocol.Header{Method: protocol.MethodPong, TransactionID: msg.TransactionID}})
	default:
		// Unknown method.
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, fmt.Sprintf("unknown method %q", msg.Method))
	}
}

// authFailureReason is the single reason both a wrong and a missing token get.
// Naming which one failed would let an unauthenticated client tell "this room
// has a password" from "this room has a different password".
const authFailureReason = "room password is missing or incorrect"

func (s *session) handleJoin(msg protocol.ClientMessage) {
	if s.joined {
		logger.Infof("join rejected %s/%s: connection has already joined a room", s.roomID, s.userID)
		s.writeJSON(protocol.JoinReject{Header: protocol.Header{Method: protocol.MethodJoinReject, TransactionID: msg.TransactionID},
			Code:   protocol.ErrCodeInvalidArgument,
			Reason: "connection has already joined a room",
		})
		return
	}
	// Authenticate before anything that touches Room state. Takeover included:
	// it re-claims an existing Seat by user_id alone, so checking the password
	// after it would let anyone holding a user_id (not a password) hijack a
	// live Member's Seat.
	if !s.srv.roomPasswordOK(msg.Token) {
		logger.Infof("join rejected %s/%s: %s", msg.RoomID, msg.UserID, authFailureReason)
		s.writeJSON(protocol.JoinReject{Header: protocol.Header{Method: protocol.MethodJoinReject, TransactionID: msg.TransactionID},
			Code:   protocol.ErrCodeAuthFailed,
			Reason: authFailureReason,
		})
		return
	}
	// Takeover first: a reconnecting member with a user_id the Room already
	// declares keeps their Seat rather than being rejected or given a new
	// one. The membership count does not change, so a Room at capacity still
	// accepts them.
	if s.srv.rooms.IsMember(msg.RoomID, msg.UserID) {
		s.adoptTakeover(msg)
		return
	}

	roomID, l, err := s.srv.rooms.Join(msg.RoomID, msg.UserID)
	if err != nil {
		s.rejectJoin(msg, err)
		return
	}
	s.acceptJoin(msg, roomID, l)
}

// rejectJoin answers a rejected join, mapping a JoinError to its wire code.
func (s *session) rejectJoin(msg protocol.ClientMessage, err error) {
	code, reason := protocol.ErrCodeInvalidArgument, err.Error()
	if je, ok := err.(*room.JoinError); ok {
		code, reason = je.Code, je.Reason
	}
	logger.Infof("join rejected %s/%s: %s", msg.RoomID, msg.UserID, reason)
	s.writeJSON(protocol.JoinReject{Header: protocol.Header{Method: protocol.MethodJoinReject, TransactionID: msg.TransactionID},
		Code:   code,
		Reason: reason,
	})
}

// acceptJoin records a successful admission on the session and answers
// join_accept. Both the fresh-join and takeover paths end here, so the two
// cannot drift in what the client is told.
func (s *session) acceptJoin(msg protocol.ClientMessage, roomID string, l layout.Layout) {
	s.joined = true
	s.roomID = roomID
	s.userID = msg.UserID
	s.srv.registerSession(roomID, msg.UserID, s)
	logger.Infof("%s accepted %s/%s", s.eventKind(), roomID, msg.UserID)
	s.writeJSON(protocol.JoinAccept{Header: protocol.Header{Method: protocol.MethodJoinAccept, TransactionID: msg.TransactionID},
		RoomID:     roomID,
		UserID:     msg.UserID,
		Layout:     l,
		ICEServers: s.srv.media.ICEServers(),
	})
}

func (s *session) handleLeave() {
	// Eager leave: the transport is deleted, the Seat is freed immediately,
	// and the remaining Members are updated. Repeated leaves are ignored
	// rather than freeing a Seat twice. There is no leave response.
	s.leave()
}

func (s *session) sendError(txn, code, reason string) {
	s.writeJSON(protocol.ErrorMessage{Header: protocol.Header{Method: protocol.MethodError, TransactionID: txn},
		Code:   code,
		Reason: reason,
	})
}

func (s *session) writeJSON(v any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return s.conn.WriteJSON(v)
}
