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

// session 是一条 WebSocket 连接，最多持有一个 Membership。读循环是身份字段的
// 常驻写者，但不是唯一写者：takeover 会从另一条连接的 goroutine 切换旧连接的
// 这些字段，所以每次读写都在 mu 之下进行。离开会立刻放掉 Seat。
// session is one WebSocket connection holding at most one membership. The read
// loop is the identity fields' resident writer, but not the only one: a
// takeover switches the displaced connection's fields from another
// connection's goroutine, so every access goes through mu. Leaving frees the
// Seat eagerly.
type session struct {
	conn *websocket.Conn
	srv  *server

	// mu 保护身份字段（joined、negotiated、takeover、deposed、roomID、
	// userID）。锁序是先拿这把锁、再进 sessions 注册表或房间注册表；没有
	// 反向拿锁的路径。媒体面的 HTTP 调用永远不在这把锁里。
	// mu guards the identity fields. Lock order is this lock first, then the
	// sessions registry or the room registry; no path takes them in the
	// reverse order. Media-plane HTTP calls never happen under it.
	mu sync.Mutex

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
	// deposed 标记这条连接已被同一 user_id 的新连接顶掉：它随后的 leave 不再
	// 放座位，在飞的 offer 回滚自己刚建的传输，而不是把凭据写回 Member。
	// deposed marks a session displaced by a newer connection with the same
	// user_id: a later leave must not free the Seat, and an in-flight offer
	// rolls back its freshly negotiated transport instead of committing the
	// credentials.
	deposed bool
}

// joinedNow 报告这条连接当前是否持有 Membership，读取走锁。
// joinedNow reports whether this connection currently holds a membership.
func (s *session) joinedNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.joined
}

// takeoverNow 报告这条连接是否带着接管标记，读取走锁。
// takeoverNow reports whether this connection carries the takeover mark.
func (s *session) takeoverNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.takeover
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
	s.mu.Lock()
	roomID, userID := s.roomID, s.userID
	s.mu.Unlock()
	s.leave()
	s.srv.unregisterSession(roomID, userID, s)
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
	case protocol.MethodPublishState:
		s.handlePublishState(msg)
	case protocol.MethodRecordStart:
		s.handleRecordStart(msg)
	case protocol.MethodRecordStop:
		s.handleRecordStop(msg)
	case protocol.MethodHostMute:
		s.handleHostMute(msg)
	case protocol.MethodHostUnmute:
		s.handleHostUnmute(msg)
	case protocol.MethodPing:
		s.writeJSON(protocol.Pong{Header: protocol.Header{Method: protocol.MethodPong, TransactionID: msg.TransactionID}})
	default:
		// Unknown method.
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, fmt.Sprintf("unknown method %q", msg.Method))
	}
}

func (s *session) handleJoin(msg protocol.ClientMessage) {
	if s.joinedNow() {
		logger.Infof("join rejected %s/%s: connection has already joined a room", s.roomID, s.userID)
		s.writeJSON(protocol.JoinReject{Header: protocol.Header{Method: protocol.MethodJoinReject, TransactionID: msg.TransactionID},
			Code:   protocol.ErrCodeInvalidArgument,
			Reason: "connection has already joined a room",
		})
		return
	}
	// Join authenticates under the registry lock, so a concurrent create of
	// the same room_id cannot both write a password. A matching token for an
	// existing user_id comes back as DUPLICATE_USER; that is takeover, and it
	// is the only way a live Seat is reclaimed. A wrong token is AUTH_FAILED
	// before that branch, including when the user_id is already taken.
	roomID, l, err := s.srv.rooms.Join(msg.RoomID, msg.UserID, msg.Token)
	if je, ok := err.(*room.JoinError); ok && je.Code == protocol.ErrCodeDuplicateUser {
		s.adoptTakeover(msg)
		return
	}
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
	s.mu.Lock()
	s.joined = true
	s.roomID = roomID
	s.userID = msg.UserID
	s.mu.Unlock()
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
	// An explicit leave from the Host is refused while a recording is active,
	// so the client can show a tip and stay. A dropped socket does not come
	// through here: cleanup calls leave, the Seat is freed, and Host passes
	// to the next Member, who can still stop a recording of someone else.
	// A takeover displaces this connection without going through here, and
	// leave() is what notices it.
	if s.joinedNow() && s.srv.rooms.RecordingBlocksLeave(s.roomID, s.userID) {
		s.sendError("", protocol.ErrCodeLeaveBlocked, "stop recording before leaving")
		return
	}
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
