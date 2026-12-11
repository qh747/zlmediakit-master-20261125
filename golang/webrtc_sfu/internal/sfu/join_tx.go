package sfu

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/room"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/sdp"
)

// The join transaction (spec 入场事务): a Member's offer is structurally
// linted against their Layout before anything else happens, negotiated into
// an answer, every Member's whole Seat table is bound (the newcomer included),
// and only then is the answer delivered. Failure semantics are narrow: a real
// media-plane failure rolls the Room back to its pre-join snapshot, while an
// unresolved Seat — a declared Occupant whose source has not registered — is
// not a failure.

// handleOffer runs the join transaction for a joined Member. A structurally
// wrong offer is rejected before any media-plane call; a media-plane failure
// after that triggers the narrow rollback and ZLM_ERROR.
func (s *session) handleOffer(msg protocol.ClientMessage) {
	s.mu.Lock()
	joined, negotiated := s.joined, s.negotiated
	roomID, userID := s.roomID, s.userID
	s.mu.Unlock()
	if !joined {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	if negotiated {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has already negotiated")
		return
	}
	plan, err := s.srv.rooms.PlanJoin(roomID, userID)
	if err != nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, err.Error())
		return
	}

	// Structural lint first: a wrong m-line count or mid set (BAD_LAYOUT) or
	// a wrong direction (BAD_DIRECTION) means the media plane is never
	// called and no transport can be half-built.
	if lerr := sdp.Lint(msg.SDP, plan.Layout); lerr != nil {
		s.sendError(msg.TransactionID, lerr.Code, lerr.Reason)
		return
	}

	neg, err := s.negotiateForOffer(msg.SDP)
	if err != nil {
		s.failJoin(nil, nil, msg.TransactionID, err)
		return
	}

	// Post-negotiation structural check: a codec mismatch makes the media
	// plane silently drop an m-line, so an answer with fewer m-lines than the
	// offer is a failure, not something to hand to the client.
	if answerMLines, offerMLines := len(sdp.Parse(neg.SDP)), len(sdp.Parse(msg.SDP)); answerMLines != offerMLines {
		s.failJoin(neg, nil, msg.TransactionID, &media.Error{Msg: fmt.Sprintf(
			"answer has %d m-lines, the offer has %d", answerMLines, offerMLines)})
		return
	}

	// 在飞 offer 的落点：negotiate 期间这条连接可能已被同 user_id 的重连顶掉，
	// 凭据也随之被没收。这里回滚自己刚建的传输，不再 bind、不写回。
	// The in-flight offer's checkpoint: a reconnect with the same user_id may
	// have displaced this connection while the negotiate was running, and its
	// credentials were taken then. Roll back the freshly negotiated transport
	// instead of binding anything or writing credentials back.
	if s.deposedNow() {
		s.failDeposedOffer(neg, msg.TransactionID)
		return
	}

	// Whole-table binding for the newcomer and every existing Member, each
	// carrying that Member's full Seat table. A touched Member is recorded
	// before its call: the media plane may have partially applied a table.
	touched := make([]string, 0, len(plan.Binds))
	for i, b := range plan.Binds {
		transportID := neg.TransportID
		if i > 0 {
			transportID = b.TransportID
			touched = append(touched, b.UserID)
		}
		err := s.srv.media.Bind(transportID, b.Seats)
		if err != nil {
			s.failJoin(neg, touched, msg.TransactionID, err)
			return
		}
	}

	// 提交点整段在锁内：deposed 检查、凭据写回与 negotiated 置位对 takeover 的
	// 临界区是原子的。提交先于临界区完成时，Depose 会带走刚写回的凭据并销毁；
	// 晚于它则这里直接回滚，Member 永远不会持有这条被顶掉的连接的传输。
	// The commit point is one critical section: the deposed check, the
	// credential write-back, and negotiated=true are atomic against a
	// takeover's critical section. A commit landing before it has its fresh
	// credentials taken and destroyed by Depose; one landing after it rolls
	// back here, so the Member never holds a displaced connection's transport.
	s.mu.Lock()
	if s.deposed {
		s.mu.Unlock()
		s.failDeposedOffer(neg, msg.TransactionID)
		return
	}
	s.srv.rooms.CommitTransport(roomID, userID, neg.TransportID, neg.Token)
	s.negotiated = true
	s.mu.Unlock()
	s.writeJSON(protocol.Answer{Header: protocol.Header{Method: protocol.MethodAnswer, TransactionID: msg.TransactionID},
		SDP:         neg.SDP,
		TransportID: neg.TransportID,
		Token:       neg.Token,
	})

	// Then the table the client renders from: the whole Room except their own
	// Seat, sent once, so the client never has to ask for it. Every Seat is
	// included whether occupied or not, so placeholders come from one message.
	// The other Members get the same table for their own Seat hole, so the
	// newcomer shows up on their screens immediately.
	s.srv.publishSeatTables(roomID, userID, s.eventKind())
}

// deposedNow 报告这条连接是否已被 takeover 顶掉，读取走锁。
// deposedNow reports whether a takeover has displaced this connection.
func (s *session) deposedNow() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deposed
}

// failDeposedOffer 回滚一条被顶掉的 offer：它刚在媒体面上建出来的传输已无人认
// 领，删掉；凭据不写回 Member；错误帧尽力而为——这条连接多半已被接管方关闭。
// failDeposedOffer rolls back an offer displaced by a takeover: the transport
// it just created on the media plane has no owner now, so it is deleted; the
// credentials are not written back; the error frame is best effort — the
// taker most likely closed this connection already.
func (s *session) failDeposedOffer(neg *media.NegotiateResult, txn string) {
	logger.Errorf("takeover %s/%s: in-flight offer displaced, rolling back transport %s",
		s.roomID, s.userID, neg.TransportID)
	if err := s.srv.media.DeleteTransport(neg.TransportID, neg.Token); err != nil {
		logger.Errorf("takeover rollback %s/%s: delete_webrtc failed: %v", s.roomID, s.userID, err)
	}
	s.sendError(txn, protocol.ErrCodeZLMError, "connection was displaced by a reconnect")
}

// negotiateForOffer negotiates the Member's offer. Only a takeover retries: the
// already-publishing rejection is the takeover window's signature (a previous
// transport the media plane has not finished destroying), and a fresh entry
// has no previous transport of its own to race. Retrying every join would let
// one wedged stream stall unrelated clients for the whole budget.
func (s *session) negotiateForOffer(offerSDP string) (*media.NegotiateResult, error) {
	if s.takeoverNow() {
		return s.negotiateRetrying(offerSDP)
	}
	return s.srv.media.Negotiate(s.roomID, s.userID, offerSDP)
}

// memberOf finds one Member's fan-out coordinates in a snapshot, or nil when
// the Member is gone (a departure raced the join).
func memberOf(members []room.MemberState, userID string) *room.MemberState {
	for i := range members {
		if members[i].UserID == userID {
			return &members[i]
		}
	}
	return nil
}

// failJoin runs the narrow rollback and reports ZLM_ERROR. The trigger is a
// real failure only — never an unresolved Seat. Every step is idempotent and
// tolerates a media plane that is still failing: the newcomer's transport is
// deleted (best effort, already-gone is fine), the pre-join snapshot is
// restored in memory (no Seat stays allocated), and the touched Members get
// their pre-join tables re-pushed as whole-table declarations, which simply
// overwrite anything partially applied.
func (s *session) eventKind() string {
	if s.takeoverNow() {
		return "takeover"
	}
	return "join"
}

func (s *session) failJoin(neg *media.NegotiateResult, touched []string, txn string, cause error) {
	kind := s.eventKind()
	logger.Errorf("%s failed %s/%s: %v", kind, s.roomID, s.userID, cause)
	if neg != nil {
		if err := s.srv.media.DeleteTransport(neg.TransportID, neg.Token); err != nil {
			logger.Errorf("%s rollback %s/%s: delete_webrtc failed: %v", kind, s.roomID, s.userID, err)
		}
	}
	s.mu.Lock()
	if s.takeover {
		// The Seat was never released, so the ordinary rollback (which frees
		// the newcomer's Seat) would destroy the previous Member's place. The
		// Room is already at its pre-takeover state — the takeover changed no
		// membership — so the rollback is a no-op and the only thing to undo
		// is the displaced session, which is left for its own cleanup.
		s.joined = false
		s.negotiated = false
		s.takeover = false
		roomID, userID := s.roomID, s.userID
		s.mu.Unlock()
		s.srv.unregisterSession(roomID, userID, s)
		s.sendError(txn, protocol.ErrCodeZLMError, cause.Error())
		return
	}
	if s.deposed {
		// 顶掉这条连接的 takeover 已经持有座位与 Member：普通回滚会把它的座位
		// 放掉。这里只收尾这条已死的连接，房间交给接管者。
		// The takeover that displaced this connection owns the Seat and the
		// Member now; the ordinary rollback would free the taker's Seat. Only
		// this dead connection's own cleanup happens here — the Room belongs
		// to the taker.
		roomID, userID := s.roomID, s.userID
		s.mu.Unlock()
		s.srv.unregisterSession(roomID, userID, s)
		s.sendError(txn, protocol.ErrCodeZLMError, cause.Error())
		return
	}
	s.joined = false
	s.negotiated = false
	roomID, userID := s.roomID, s.userID
	// 和 leave 同一条不变量：Member 的移除在锁内完成、注册活到移除之后，接管方
	// 才找得到这条连接并在这里互斥——要么先标了 deposed（上面已回退），要么等
	// 回滚移除完 Member 后走全新入会。
	// The same invariant as leave: the Member's removal happens under the lock
	// and the registration outlives it, so a takeover can find this connection
	// and serialize — either it marked deposed first (handled above) or it
	// waits out the removal and falls back to a fresh join.
	restores := s.srv.rooms.RollbackJoin(roomID, userID, touched)
	s.srv.unregisterSession(roomID, userID, s)
	s.mu.Unlock()
	for _, restore := range restores {
		if err := s.srv.media.Bind(restore.TransportID, restore.Seats); err != nil {
			logger.Errorf("%s rollback %s/%s: rebind for %s failed: %v", kind, roomID, userID, restore.UserID, err)
		}
	}
	// Back to the pre-join state: the join is rejected and the client may
	// join again on this connection.
	// The newcomer is no longer a delivery target. Everyone still in the Room
	// hears the restored table, including a Host that passed because this
	// Member was removed.
	if snap := s.srv.rooms.RoomState(roomID); snap != nil {
		s.srv.broadcastSeatUpdate(roomID, snap, "rollback")
	}
	s.sendError(txn, protocol.ErrCodeZLMError, cause.Error())
}
