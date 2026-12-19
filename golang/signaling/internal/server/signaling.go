package server

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// session 是一条 WebSocket 连接，最多持有一个 Membership。离开会立刻放掉 Seat。
// session is one WebSocket connection holding at most one membership. Leaving
// frees the Seat eagerly.
type session struct {
	conn *websocket.Conn
	srv  *server

	// mu 只保护 takeover 真的会从另一条连接 goroutine 改的那几个字段：
	// joined、negotiated、takeover、deposed。锁序是先拿这把锁、再进
	// sessions 注册表或房间注册表；没有反向拿锁的路径。媒体面的 HTTP 调用
	// 永远不在这把锁里。
	//
	// roomID 与 userID 不相干：它们的唯一写者是这条连接自己的读循环。
	// acceptJoin 在入会成功时写入。joined 被清掉之后——入会回滚，或这条连接
	// 离开——同一次连接可以再入会，acceptJoin 会再写一次，房间和用户都可以
	// 换成另一对。读循环里锁外的读点（日志、协商入参）仍然安全，因为没有
	// 别的写者；cleanup 读它们时照样拿锁，那只是不依赖这条推理的保险。
	//
	// mu guards only the fields a takeover actually changes from another
	// connection's goroutine: joined, negotiated, takeover, deposed. Lock
	// order is this lock first, then the sessions registry or the room
	// registry; no path takes them in the reverse order. Media-plane HTTP
	// calls never happen under it.
	//
	// roomID and userID are not part of that set: their only writer is this
	// connection's own read loop. acceptJoin writes them on a successful join.
	// After joined is cleared — a rolled-back join, or this connection leaving —
	// the same connection may join again, and acceptJoin writes them once more,
	// possibly for a different room and user. The read loop's unlocked reads
	// (logging, negotiate arguments) stay safe because there is no other writer;
	// cleanup still takes the lock to read them, which is just insurance that
	// does not lean on this reasoning.
	mu sync.Mutex

	// writeMu 把对连接的写串行化：离开扇出在离开者的 goroutine 里发
	// seat_update 帧，而每条会话自己的读循环还要应答 ping 与错误。websocket
	// 包只允许一个并发写者。
	// writeMu serializes writes to the connection: the leave fan-out sends
	// seat_update frames from the departing Member's goroutine while each
	// session's own read loop answers pings and errors. The websocket
	// package allows only one concurrent writer.
	writeMu sync.Mutex

	// outbox 是 seat_update 扇出走的有界每 Member 队列。handleWS 在读循环
	// 启动前创建它，cleanup 在每条退出路径上关掉它。
	// outbox is the bounded per-Member queue seat_update fan-out goes
	// through. It is created by handleWS before the read loop starts and shut
	// by cleanup on every exit path.
	outbox *outbox

	joined bool
	// answer 已递出：再来一条 offer 会漏出一条传输。
	// an answer has been delivered: a second offer would leak a transport.
	negotiated bool
	// takeover 标记收回了既有 Seat 的会话：协商失败不能把前任 Member 还坐着
	// 的 Seat 释放掉。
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
	// pendingRecordNote 是 Takeover 结束这路 Share 时生成的预览，等新连接走完
	// offer 绑定、推自己的 setup 表时交给仍在的 Host（被接管者就是 Host 时
	// 就是这条新连接）。
	// pendingRecordNote is the preview generated when a Takeover ends a Share
	// recording; it is handed to the Host still present when the new connection
	// finishes its offer bind and publishes its setup table (the new connection
	// itself when the deposed Member was the Host).
	pendingRecordNote *recordFileNote
	// takeoverShareAnnounced 表示这次接管清掉活动共享时已经把剩余成员的空共享
	// 重绑与广播立即做完了；新连接 offer 成功后只给自己发初始表，不再重复广播
	// 或重复预览。
	// takeoverShareAnnounced marks a takeover that cleared an active share and
	// already rebound and broadcast the remaining Members' empty share state
	// immediately; once the new connection's offer succeeds only its own
	// initial table is sent, with no duplicate broadcast or preview.
	takeoverShareAnnounced bool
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
		// 保活由客户端驱动：服务端只丢弃不再发消息的客户端，从不主动发
		// ping。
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

// cleanup 在连接因任何原因断掉时运行。这次离开走的就是显式 leave 同一条
// 路径——WebSocket 断掉但没发 leave 的 Member 不会被人遗忘地挂到读超时——
// 然后连接本身才被拆掉。
// cleanup runs when the connection dies for any reason. The departure goes
// through the very same leave path as an explicit leave message — a Member
// whose WebSocket dies without a leave is not held until a read deadline
// expires unnoticed — and then the connection itself is torn down.
func (s *session) cleanup() {
	// untrack 放在 leave 之后最后执行：等着连接集合清空的进程退出不会在
	// delete_webrtc 还在飞着时就返回。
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
	case protocol.MethodShareStart:
		s.handleShareStart(msg)
	case protocol.MethodShareStop:
		s.handleShareStop(msg)
	case protocol.MethodHostShareStop:
		s.handleHostShareStop(msg)
	case protocol.MethodPing:
		s.writeJSON(protocol.Pong{Header: protocol.Header{Method: protocol.MethodPong, TransactionID: msg.TransactionID}})
	default:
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

	// 同一 room_id + user_id 的入会事务在这里串起来，接管与全新入会都要排队。
	// 没有这道闸门时，接管方可能在同 user 的前一条连接「已入会、还没登记」
	// 之间进来：它在登记表里查不到前一条连接，却照样把 Member 的凭据清空，
	// 结果两条连接双双自居已入会。闸门只覆盖入会事务本身，媒体面的 HTTP 调用
	// 仍在会话锁外。
	// Admission transactions for the same room_id + user_id queue here, and
	// both takeover and fresh entry go through it. Without this gate a taker
	// can arrive while the previous connection of that user is joined but not
	// yet registered: it finds nothing in the registry yet still clears the
	// Member's credentials, and both connections consider themselves joined.
	// The gate covers the admission transaction only; media-plane HTTP calls
	// still happen outside the session lock.
	release := s.srv.acquireJoinGate(msg.RoomID, msg.UserID)
	defer release()

	// Join 的鉴权发生在 registry 锁内，同一 room_id 的并发建房不可能两个都写
	// 进口令。既有 user_id 带上相符 token 会返回 DUPLICATE_USER：那就是接管，
	// 也是活 Seat 被收回的唯一途径。口令不符在这条分支之前就是 AUTH_FAILED，
	// user_id 已被占用时同样如此。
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

// rejectJoin 应答被拒的入会，把 JoinError 映到它的线上错误码。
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

// acceptJoin 在会话上记下成功入会并应答 join_accept。全新入会与接管两条路径
// 都收尾在这里，客户端被告知的内容不会在两边漂移。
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
	// 录制进行中时拒绝 Host 的显式离开，客户端可以提示后留在会里。断掉的
	// socket 不走这里：cleanup 会调 leave，Seat 照常释放，Host 移交给下一
	// 位，他仍能停掉别人身上的录制。接管顶掉这条连接也不走这里，由
	// leave() 自己察觉。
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
	// 急切离开：传输被删、Seat 立即释放、剩下的 Member 收到更新。重复的
	// leave 被忽略而不是把 Seat 释放两次。leave 没有应答帧。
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
