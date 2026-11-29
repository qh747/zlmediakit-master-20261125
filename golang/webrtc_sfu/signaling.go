package main

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// The WebSocket protocol: JSON text frames with a flat `method` plus an
// optional `transaction_id` echoed back in the response, snake_case fields.
//
// Client to server: join, offer, leave, ping. Server to client: join_accept,
// join_reject, answer, seat_update, error, pong. The seat_update payload
// (seat_update.go) is the broadcast primitive; ticket 06 grows its send path.
const (
	methodJoin       = "join"
	methodOffer      = "offer"
	methodLeave      = "leave"
	methodPing       = "ping"
	methodJoinAccept = "join_accept"
	methodJoinReject = "join_reject"
	methodAnswer     = "answer"
	methodSeatUpdate = "seat_update"
	methodError      = "error"
	methodPong       = "pong"
)

// clientMessage is the inbound envelope: method-specific fields are read from
// the flat message (join carries room_id and user_id, offer carries the SDP).
type clientMessage struct {
	Method        string `json:"method"`
	TransactionID string `json:"transaction_id,omitempty"`
	RoomID        string `json:"room_id,omitempty"`
	UserID        string `json:"user_id,omitempty"`
	SDP           string `json:"sdp,omitempty"`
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

// answerMessage delivers the negotiated SDP and the transport id. It is sent
// only after every Seat table has been bound, so a rolled-back join leaves the
// client with no answer at all.
type answerMessage struct {
	serverHeader
	SDP         string `json:"sdp"`
	TransportID string `json:"transport_id"`
}

type pongMessage struct {
	serverHeader
}

// session is one WebSocket connection. It holds at most one membership; the
// session's own read loop is the only writer, and leaving frees the Seat
// eagerly (the departing Member's media-plane cleanup is ticket 07).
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
	s.leave()
	s.srv.unregisterSession(s.roomID, s.userID, s)
	s.outbox.close()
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
	case methodOffer:
		s.handleOffer(msg)
	case methodLeave:
		s.handleLeave()
	case methodPing:
		s.writeJSON(pongMessage{serverHeader{Method: methodPong, TransactionID: msg.TransactionID}})
	default:
		// Unknown method.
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
	// Takeover first: a reconnecting member with a user_id the Room already
	// declares keeps their Seat rather than being rejected or given a new
	// one. The membership count does not change, so a Room at capacity still
	// accepts them.
	if s.srv.rooms.IsMember(msg.RoomID, msg.UserID) {
		s.adoptTakeover(msg)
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
	s.acceptJoin(msg, roomID, layout)
}

// rejectJoin answers a rejected join, mapping a JoinError to its wire code.
func (s *session) rejectJoin(msg clientMessage, err error) {
	code, reason := ErrCodeInvalidArgument, err.Error()
	if je, ok := err.(*JoinError); ok {
		code, reason = je.Code, je.Reason
	}
	s.writeJSON(joinReject{serverHeader: serverHeader{Method: methodJoinReject, TransactionID: msg.TransactionID},
		Code:   code,
		Reason: reason,
	})
}

// acceptJoin records a successful admission on the session and answers
// join_accept. Both the fresh-join and takeover paths end here, so the two
// cannot drift in what the client is told.
func (s *session) acceptJoin(msg clientMessage, roomID string, layout Layout) {
	s.joined = true
	s.roomID = roomID
	s.userID = msg.UserID
	s.srv.registerSession(roomID, msg.UserID, s)
	s.writeJSON(joinAccept{serverHeader: serverHeader{Method: methodJoinAccept, TransactionID: msg.TransactionID},
		RoomID:     roomID,
		UserID:     msg.UserID,
		Layout:     layout,
		ICEServers: s.srv.media.iceServers(),
	})
}

func (s *session) handleLeave() {
	// Eager leave: the transport is deleted, the Seat is freed immediately,
	// and the remaining Members are updated. Repeated leaves are ignored
	// rather than freeing a Seat twice. There is no leave response.
	s.leave()
}

func (s *session) sendError(txn, code, reason string) {
	s.writeJSON(errorMessage{serverHeader: serverHeader{Method: methodError, TransactionID: txn},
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
