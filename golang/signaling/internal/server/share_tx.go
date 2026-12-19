package server

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/sdp"
)

// 共享事务：一位已入会且已协商的 Member 在唯一的共享槽上开始一路 Share。
// 共享连接是媒体面上的第二条传输，流名是 <user_id>.share；会议连接不重新
// 协商。槽先占再协商，失败时窄回滚：删这次新建的共享传输、放回槽、按当前
// 状态重绑受影响的整表，不动会议传输。
// The share transaction: one joined and negotiated Member starts a Share on
// the Room's single share slot. The share connection is a second transport on
// the media plane whose stream name is <user_id>.share; the meeting connection
// never renegotiates. The slot is claimed before negotiation, and a failure
// rolls back narrowly: delete the freshly created share transport, release
// the slot, and rebind affected whole tables to the restored state without
// touching meeting transports.

// bindShareTransition 把一次共享迁移的整表绑定推到媒体面，失败只记日志：
// 绑定是整表且幂等的，后续扇出会治好。
// bindShareTransition pushes a share transition's whole-table binds to the
// media plane, logging failures only: binds are whole-table and idempotent,
// and a later fan-out heals them.
func (s *server) bindShareTransition(roomID, reason string, tr *room.ShareTransition) {
	if tr == nil {
		return
	}
	for _, b := range tr.Binds {
		if err := s.media.Bind(b.TransportID, b.Seats); err != nil {
			logger.Errorf("%s %s: rebind for %s failed (continuing): %s", reason, roomID, b.UserID, media.RedactQuerySecrets(err.Error()))
		}
	}
}

// failShareStart 收尾一次失败的开始，先拿 Room 的共享迁移锁，再交给锁内的
// 收尾函数。锁把回滚的重绑和后来开始的共享重绑排在同一顺序上。
// failShareStart finishes a failed start: it takes the Room's share-transition
// lock and delegates to the locked finisher, which orders rollback rebinds
// against any later start's active rebinds.
func (s *session) failShareStart(roomID, userID string, gen uint64, neg *media.NegotiateResult, txn string, cause error, restore bool) {
	unlock := s.srv.lockShare(roomID)
	defer unlock()
	s.failShareStartLocked(roomID, userID, gen, neg, txn, cause, restore)
}

// failShareStartLocked 是持有共享迁移锁时的失败收尾：删共享传输（若有），
// 在 Room 锁内放回仍归这次占槽的槽并清凭据，依据这次是否已经写过整表以及
// 回滚前是否已就绪决定要不要把整表重绑回空共享行；给请求者发 ZLM_ERROR，
// 并把回滚后的快照推给其他 Member。请求者仍是在会里的那条连接时排除它，
// 已被同 user_id 的接管顶掉时新连接也要收到回滚快照。已经属于别人新共享
// 的槽不回滚、不重绑、不广播。
// failShareStartLocked is the failure finisher under the share-transition lock:
// it deletes the share transport when one was negotiated, releases the slot and
// credentials under the Room lock when the slot still belongs to this claim,
// and decides from whether whole tables were already written and whether the
// share had become ready whether to rebind them back to empty share rows; it
// sends ZLM_ERROR to the requester and pushes the rolled-back snapshot to the
// others. It excludes the requester only while that connection is still the
// Room's registered session for the user_id; after a takeover of the same
// user_id the new connection receives the rollback too. A slot that already
// belongs to someone else's new share is not rolled back, rebound, or
// broadcast.
func (s *session) failShareStartLocked(roomID, userID string, gen uint64, neg *media.NegotiateResult, txn string, cause error, restore bool) {
	reason := media.RedactQuerySecrets(cause.Error())
	logger.Errorf("share start %s/%s failed: %s", roomID, userID, reason)
	tr, wasResolved := s.srv.rooms.RollbackShareStartState(roomID, userID, gen)
	var note *recordFileNote
	if tr != nil && tr.StoppedRecording != nil {
		note = s.srv.stopEndedRecording(roomID, tr.StoppedRecording)
	}
	if neg != nil {
		if err := s.srv.media.DeleteTransport(neg.TransportID, neg.Token); err != nil {
			logger.Errorf("share rollback %s/%s: delete_webrtc failed (continuing): %s", roomID, userID, media.RedactQuerySecrets(err.Error()))
		}
	}
	needRestore := tr != nil && (restore || wasResolved)
	if !needRestore && restore {
		// 离开或接管已经清空槽并递增代数：本轮回滚可能拿不到计划，但只要
		// 槽仍是空的，这次已经写过的旧共享行就必须重绑回空声明；槽已是
		// 别人的新共享时不碰，让新共享的整表生效。
		// Leave or takeover may have already cleared the slot and advanced
		// its generation, so this claim's rollback can get no plan; as long
		// as the slot is still empty, tables this start already wrote must
		// still be rebound to empty rows. When the slot belongs to another
		// share, do not touch it: the new share's tables win.
		if emptyTr, ok := s.srv.rooms.EmptyShareTransition(roomID); ok {
			tr, needRestore = emptyTr, true
		}
	}
	if needRestore {
		s.srv.bindShareTransition(roomID, "share rollback", tr)
	}
	s.sendError(txn, protocol.ErrCodeZLMError, reason)
	if tr == nil {
		return
	}
	if tr.StoppedRecording != nil {
		logSeatUpdate(roomID, "share_rollback", tr.Snapshot)
		s.srv.broadcastSeatUpdateExceptNote(roomID, tr.Snapshot, "", note)
		return
	}
	if needRestore {
		logSeatUpdate(roomID, "share_rollback", tr.Snapshot)
		exclude := ""
		if s.srv.sessionFor(roomID, userID) == s {
			exclude = userID
		}
		s.srv.broadcastSeatUpdateExcept(roomID, tr.Snapshot, exclude)
	}
}

// handleShareStart 为已入会且已协商的连接跑共享开始事务。槽忙与 offer 形状
// 检查都发生在任何媒体面调用之前；协商后的应答条数复核仍失败时只删这次
// 新建的共享传输并放槽。
// handleShareStart runs the share start transaction for a joined, negotiated
// connection. The busy-slot and offer-shape checks happen before any
// media-plane call; a post-negotiation answer-count mismatch also only deletes
// the freshly created share transport and releases the slot.
func (s *session) handleShareStart(msg protocol.ClientMessage) {
	// 占槽与会话状态检查在同一临界区里完成：接管把旧连接标成 deposed 后，
	// 迟到的旧 share_start 不能先占住新连接的空槽。
	// Claiming the slot and checking the session state share one critical
	// section: once a takeover marks the old connection deposed, a late
	// share_start from it cannot grab the new connection's free slot.
	s.mu.Lock()
	if !s.joined || !s.negotiated || s.deposed {
		s.mu.Unlock()
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "share_start requires a joined, negotiated connection")
		return
	}
	roomID, userID := s.roomID, s.userID
	// 先占槽再协商：后到的开始请求在槽上就被拒绝，媒体面钩子也只放行占槽
	// 者的 .share 流。
	// Claim the slot before negotiating: a later start is refused on the slot
	// and the media-plane hook lets only the claimer's .share stream publish.
	gen, err := s.srv.rooms.ClaimShare(roomID, userID)
	s.mu.Unlock()
	if err != nil {
		s.sendRoomError(msg.TransactionID, err)
		return
	}
	if lerr := sdp.LintShare(msg.SDP); lerr != nil {
		tr := s.srv.rooms.ReleaseShareClaim(roomID, userID, gen)
		s.sendError(msg.TransactionID, lerr.Code, lerr.Reason)
		if tr != nil && tr.StoppedRecording != nil {
			note := s.srv.stopEndedRecording(roomID, tr.StoppedRecording)
			logSeatUpdate(roomID, "share_lint_rollback", tr.Snapshot)
			s.srv.broadcastSeatUpdateExceptNote(roomID, tr.Snapshot, "", note)
		}
		return
	}

	neg, err := s.srv.media.Negotiate(roomID, room.ShareStream(userID), msg.SDP)
	if err != nil {
		s.failShareStart(roomID, userID, gen, nil, msg.TransactionID, err, false)
		return
	}

	// 与入会协商同样的复核：编解码不匹配会让媒体面悄悄少回一条 m-line，
	// answer 条数对不上 offer 就是失败。
	// The same post-negotiation check as a join: a codec mismatch silently
	// drops an m-line, so an answer whose count differs from the offer fails.
	if answerMLines, offerMLines := len(sdp.Parse(neg.SDP)), len(sdp.Parse(msg.SDP)); answerMLines != offerMLines {
		s.failShareStart(roomID, userID, gen, neg, msg.TransactionID,
			fmt.Errorf("share answer has %d m-lines, the offer has %d", answerMLines, offerMLines), false)
		return
	}

	// 记下共享传输凭据并生成全员整表绑定；槽在协商期间被停掉或易主、
	// 或这条连接已被接管/离开时不写任何东西，只删这次自己协商出的传输。
	// 提交与接管在同一临界区里复核，已死的连接不能把共享写回 Member。
	// 提交、绑定、回滚和后续开始共用 Room 的共享迁移锁：旧的重绑不会落在
	// 新共享的重绑之后。
	// Retain the share transport credentials and build every Member's
	// whole-table bind; when the slot was stopped or changed hands while
	// negotiating, or this connection was displaced or left, write nothing
	// and only delete this call's own transport. The commit re-checks against
	// takeover in the same critical section, so a dead connection cannot write
	// a share back onto the Member. Commit, binds, rollback, and later starts
	// share the Room's share-transition lock so no older bind wave lands after
	// a newer share's active bind wave.
	unlock := s.srv.lockShare(roomID)
	defer unlock()

	s.mu.Lock()
	if s.deposed || !s.joined {
		s.mu.Unlock()
		s.failShareStartLocked(roomID, userID, gen, neg, msg.TransactionID, fmt.Errorf("connection was displaced while starting share"), false)
		return
	}
	tr, ok := s.srv.rooms.CommitShare(roomID, userID, gen, neg.TransportID, neg.Token)
	s.mu.Unlock()
	if !ok {
		s.failShareStartLocked(roomID, userID, gen, neg, msg.TransactionID, fmt.Errorf("share was stopped while starting"), false)
		return
	}
	bindsAttempted := false
	for _, b := range tr.Binds {
		bindsAttempted = true
		if err := s.srv.media.Bind(b.TransportID, b.Seats); err != nil {
			s.failShareStartLocked(roomID, userID, gen, neg, msg.TransactionID, err, true)
			return
		}
	}
	s.mu.Lock()
	stillHere := !s.deposed && s.joined
	s.mu.Unlock()
	if !stillHere || !s.srv.rooms.ShareOwned(roomID, userID, gen) {
		// 整表已经写过，回滚必须把空共享行重绑回去，不能留下指向已删共享
		// 传输的共享行。
		// The whole tables were already written, so the rollback must rebind
		// empty share rows instead of leaving rows pointing at the deleted
		// share transport.
		s.failShareStartLocked(roomID, userID, gen, neg, msg.TransactionID, fmt.Errorf("share was stopped while starting"), bindsAttempted)
		return
	}

	logger.Infof("share start %s/%s transport %s", roomID, userID, neg.TransportID)
	s.writeJSON(protocol.Answer{
		Header: protocol.Header{
			Method:        protocol.MethodShareAnswer,
			TransactionID: msg.TransactionID,
		},
		SDP:         neg.SDP,
		TransportID: neg.TransportID,
		Token:       neg.Token,
	})
	if snap := s.srv.rooms.RoomState(roomID); snap != nil {
		s.srv.broadcastSeatUpdate(roomID, snap, "share_start")
	}
}

// handleShareStop 结束调用方自己的共享。成功后删除共享传输（尽力而为）、
// 把所有持有传输的 Member 重绑回空共享行并广播 seat_update；成功没有直接
// 应答帧。不是当前共享者返回 NOT_SHARING。
// handleShareStop ends the caller's own share. On success it deletes the
// share transport (best effort), rebinds every transport-holding Member back
// to an empty share row, and broadcasts seat_update; success has no direct
// reply frame. A non-sharer answers NOT_SHARING.
func (s *session) handleShareStop(msg protocol.ClientMessage) {
	// 停止与「这条连接是否已被接管」在同一临界区里判断：旧连接在 Depose
	// 之后迟到的 share_stop 不能停掉同一 user_id 新连接建立的共享。
	// Stopping and "has this connection been displaced" are decided in one
	// critical section: a late share_stop from the old connection after
	// Depose must not end the share the same user_id's new connection started.
	s.mu.Lock()
	if !s.joined || s.deposed {
		s.mu.Unlock()
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	roomID, userID := s.roomID, s.userID
	s.mu.Unlock()

	unlock := s.srv.lockShare(roomID)
	defer unlock()

	// 拿到共享迁移锁后再在同一临界区复核一次：接管若在第一次检查与拿锁
	// 之间标了 deposed 或改了槽，这里停掉，旧连接碰不到新共享。
	// Re-check under the share-transition lock and one critical section:
	// if a takeover marked this connection deposed or changed the slot
	// between the first check and taking the lock, stop here so the old
	// connection cannot touch the new share.
	s.mu.Lock()
	if !s.joined || s.deposed {
		s.mu.Unlock()
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}
	tr, transportID, token, err := s.srv.rooms.StopShare(roomID, userID)
	s.mu.Unlock()
	if err != nil {
		s.sendRoomError(msg.TransactionID, err)
		return
	}
	var note *recordFileNote
	if tr != nil && tr.StoppedRecording != nil {
		note = s.srv.stopEndedRecording(roomID, tr.StoppedRecording)
	}
	if transportID != "" {
		if err := s.srv.media.DeleteTransport(transportID, token); err != nil {
			logger.Errorf("share stop %s/%s: delete_webrtc failed (continuing): %s", roomID, userID, media.RedactQuerySecrets(err.Error()))
		}
	}
	s.srv.bindShareTransition(roomID, "share stop", tr)
	logger.Infof("share stop %s/%s", roomID, userID)
	if tr != nil {
		logSeatUpdate(roomID, "share_stop", tr.Snapshot)
		s.srv.broadcastSeatUpdateExceptNote(roomID, tr.Snapshot, "", note)
	}
}
