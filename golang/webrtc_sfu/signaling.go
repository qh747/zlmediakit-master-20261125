package main

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/gorilla/websocket"
)

// The WebSocket protocol: JSON text frames with a flat `method` plus an
// optional `transaction_id` echoed back in the response, snake_case fields.
//
// Client to server: join, leave, ping. Server to client: join_accept,
// join_reject, error, pong. The `answer` / `offer` pair (ticket 04) and
// `seat_update` (ticket 06) extend this envelope; their outbound structs and
// dispatch cases plug in beside the ones below.
const (
	methodJoin       = "join"
	methodLeave      = "leave"
	methodPing       = "ping"
	methodJoinAccept = "join_accept"
	methodJoinReject = "join_reject"
	methodError      = "error"
	methodPong       = "pong"
)

// clientMessage is the inbound envelope: method-specific fields are read from
// the flat message (join carries room_id and user_id).
type clientMessage struct {
	Method        string `json:"method"`
	TransactionID string `json:"transaction_id,omitempty"`
	RoomID        string `json:"room_id,omitempty"`
	UserID        string `json:"user_id,omitempty"`
}

// serverHeader is shared by every outbound message and carries the
// transaction_id echo.
type serverHeader struct {
	Method        string `json:"method"`
	TransactionID string `json:"transaction_id,omitempty"`
}

// ICEServer is one entry of join_accept's ice_servers array (the standard
// RTCIceServer shape). The array is present but empty until ticket 04 assembles
// it from the media plane's rtc.* configuration.
type ICEServer struct {
	URLs []string `json:"urls"`
}

type joinAccept struct {
	serverHeader
	RoomID     string      `json:"room_id"`
	UserID     string      `json:"user_id"`
	Layout     Layout      `json:"layout"`
	ICEServers []ICEServer `json:"ice_servers"`
}

type joinReject struct {
	serverHeader
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

type errorMessage struct {
	serverHeader
	Code   string `json:"code"`
	Reason string `json:"reason"`
}

type pongMessage struct {
	serverHeader
}

// session is one WebSocket connection. It holds at most one membership; the
// session's own read loop is the only writer in this ticket, and leaving frees
// the Seat eagerly (the departing Member's media-plane cleanup is ticket 07).
type session struct {
	conn *websocket.Conn
	srv  *server

	joined bool
	roomID string
	userID string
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

// cleanup runs when the connection dies for any reason, so a Seat is never
// held by a Member that can no longer be reached.
func (s *session) cleanup() {
	if s.joined {
		s.joined = false
		s.srv.rooms.Leave(s.roomID, s.userID)
	}
	s.conn.Close()
}

func (s *session) handle(payload []byte) {
	var msg clientMessage
	if err := json.Unmarshal(payload, &msg); err != nil {
		s.sendError("", ErrCodeInvalidArgument, "message is not valid JSON")
		return
	}
	switch msg.Method {
	case methodJoin:
		s.handleJoin(msg)
	case methodLeave:
		s.handleLeave()
	case methodPing:
		s.writeJSON(pongMessage{serverHeader{Method: methodPong, TransactionID: msg.TransactionID}})
	default:
		// Unknown method. `offer` lands here until ticket 04 implements it.
		s.sendError(msg.TransactionID, ErrCodeInvalidArgument, fmt.Sprintf("unknown method %q", msg.Method))
	}
}

func (s *session) handleJoin(msg clientMessage) {
	if s.joined {
		s.writeJSON(joinReject{serverHeader: serverHeader{Method: methodJoinReject, TransactionID: msg.TransactionID},
			Code:   ErrCodeInvalidArgument,
			Reason: "connection has already joined a room",
		})
		return
	}
	roomID, layout, err := s.srv.rooms.Join(msg.RoomID, msg.UserID)
	if err != nil {
		code, reason := ErrCodeInvalidArgument, err.Error()
		if je, ok := err.(*JoinError); ok {
			code, reason = je.Code, je.Reason
		}
		s.writeJSON(joinReject{serverHeader: serverHeader{Method: methodJoinReject, TransactionID: msg.TransactionID},
			Code:   code,
			Reason: reason,
		})
		return
	}
	s.joined = true
	s.roomID = roomID
	s.userID = msg.UserID
	s.writeJSON(joinAccept{serverHeader: serverHeader{Method: methodJoinAccept, TransactionID: msg.TransactionID},
		RoomID:     roomID,
		UserID:     msg.UserID,
		Layout:     layout,
		ICEServers: []ICEServer{},
	})
}

func (s *session) handleLeave() {
	// Eager leave: the Seat is freed immediately. Repeated leaves are
	// ignored rather than freeing a Seat twice. There is no leave response.
	if s.joined {
		s.joined = false
		s.srv.rooms.Leave(s.roomID, s.userID)
	}
}

func (s *session) sendError(txn, code, reason string) {
	s.writeJSON(errorMessage{serverHeader: serverHeader{Method: methodError, TransactionID: txn},
		Code:   code,
		Reason: reason,
	})
}

func (s *session) writeJSON(v any) error {
	s.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return s.conn.WriteJSON(v)
}
