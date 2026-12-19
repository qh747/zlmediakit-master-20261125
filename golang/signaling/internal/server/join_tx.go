package server

import (
	"fmt"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/sdp"
)

// 入会事务：Member 的 offer 先按他的 Layout 做结构检查，过了才协商成
// answer；每个 Member 的整张 Seat 表都绑定（含新来者），最后才递出 answer。
// 失败语义收得很窄：真正的媒体面失败把 Room 回滚到入会前快照；而未解析的
// Seat——声明了 Occupant 但他的源还没注册——不算失败。
// The join transaction: a Member's offer is structurally linted against
// their Layout before anything else happens, negotiated into an answer,
// every Member's whole Seat table is bound (the newcomer included), and only
// then is the answer delivered. Failure semantics are narrow: a real
// media-plane failure rolls the Room back to its pre-join snapshot, while an
// unresolved Seat — a declared Occupant whose source has not registered — is
// not a failure.

// handleOffer 为已入会的 Member 跑入会事务。结构不对的 offer 在任何媒体面
// 调用之前被拒；之后的媒体面失败触发窄回滚与 ZLM_ERROR。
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

	// 结构检查最先做：m-line 数或 mid 集合错（BAD_LAYOUT）、方向错
	// （BAD_DIRECTION）时媒体面一次都不会被调，不会有建了一半的传输。
	// 这里的绑定计划只用于取 Layout；真正整表绑定在协商后按锁内最新状态重算，
	// 协商前抓到的共享行可能已过期。
	// Structural lint first: a wrong m-line count or mid set (BAD_LAYOUT) or
	// a wrong direction (BAD_DIRECTION) means the media plane is never
	// called and no transport can be half-built. This plan only supplies the
	// Layout; the actual whole-table binds are recomputed after negotiation
	// from the latest state under the share lock, because share rows captured
	// before negotiation may already be stale.
	if lerr := sdp.Lint(msg.SDP, plan.Layout); lerr != nil {
		s.sendError(msg.TransactionID, lerr.Code, lerr.Reason)
		return
	}

	neg, err := s.negotiateForOffer(msg.SDP)
	if err != nil {
		s.failJoin(nil, nil, msg.TransactionID, err)
		return
	}

	// 协商后的结构复核：编解码不匹配会让媒体面悄悄丢掉一条 m-line，answer 的
	// m-line 比 offer 少就是失败，不能递给客户端。
	// Post-negotiation structural check: a codec mismatch makes the media
	// plane silently drop an m-line, so an answer with fewer m-lines than the
	// offer is a failure, not something to hand to the client.
	if answerMLines, offerMLines := len(sdp.Parse(neg.SDP)), len(sdp.Parse(msg.SDP)); answerMLines != offerMLines {
		s.failJoin(neg, nil, msg.TransactionID, &media.Error{Msg: fmt.Sprintf(
			"answer has %d m-lines, the offer has %d", answerMLines, offerMLines)})
		return
	}

	// 整表绑定、提交与失败回滚和共享状态迁移共用按 Room 分片的共享迁移锁：
	// 绑定前在锁内重算绑定计划，共享行来自此刻的 Room 状态，旧计划里的共享行
	// 不会被写回；绑定期间发生的开始/停止会排在这次提交之后或之前，最终媒体面
	// 与 Room 的共享状态一致。
	// Whole-table binds, commit, and failure rollback share the per-Room
	// share-transition lock with share state migrations. The bind plan is
	// recomputed under the lock right before binding, so share rows reflect the
	// Room at that moment and stale rows from before negotiation are never
	// written back. A start/stop racing this commit is ordered before or after
	// it, leaving the media plane consistent with the Room's share state.
	unlock := s.srv.lockShare(roomID)
	if s.deposedNow() {
		unlock()
		s.failDeposedOffer(neg, msg.TransactionID)
		return
	}
	fresh, err := s.srv.rooms.PlanJoin(roomID, userID)
	if err != nil {
		s.failJoinLocked(neg, nil, msg.TransactionID, err)
		unlock()
		return
	}

	// 整表绑定覆盖新来者与每个既有 Member，各带该 Member 的完整 Seat 表。
	// 每个被触碰的 Member 在调用之前就记下：媒体面可能只应用了半张表。
	// Whole-table binding for the newcomer and every existing Member, each
	// carrying that Member's full Seat table. A touched Member is recorded
	// before its call: the media plane may have partially applied a table.
	touched := make([]string, 0, len(fresh.Binds))
	for i, b := range fresh.Binds {
		transportID := neg.TransportID
		if i > 0 {
			transportID = b.TransportID
			touched = append(touched, b.UserID)
		}
		err := s.srv.media.Bind(transportID, b.Seats)
		if err != nil {
			s.failJoinLocked(neg, touched, msg.TransactionID, err)
			unlock()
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
		unlock()
		s.failDeposedOffer(neg, msg.TransactionID)
		return
	}
	s.srv.rooms.CommitTransport(roomID, userID, neg.TransportID, neg.Token)
	s.negotiated = true
	s.mu.Unlock()
	unlock()
	s.writeJSON(protocol.Answer{Header: protocol.Header{Method: protocol.MethodAnswer, TransactionID: msg.TransactionID},
		SDP:         neg.SDP,
		TransportID: neg.TransportID,
		Token:       neg.Token,
	})

	// 最后才是客户端用来渲染的表：除自己座位之外的整个 Room，一次发齐，客户
	// 端不必再讨要。每个 Seat 无论有没有人都包含，占位图也出自这同一条消息。
	// 其他 Member 收到的是各自去掉自己座位的那份，新来者立刻上他们的屏幕。
	// Then the table the client renders from: the whole Room except their own
	// Seat, sent once, so the client never has to ask for it. Every Seat is
	// included whether occupied or not, so placeholders come from one message.
	// The other Members get the same table for their own Seat hole, so the
	// newcomer shows up on their screens immediately.
	s.mu.Lock()
	note := s.pendingRecordNote
	s.pendingRecordNote = nil
	announced := s.takeoverShareAnnounced
	s.takeoverShareAnnounced = false
	s.mu.Unlock()
	if announced {
		// 这次接管清空共享时其余成员已经收到并绑定过空共享表，只给新连接
		// 自己的初始表，避免重复广播和重复预览。
		// When this takeover cleared a share, the other Members already
		// received and bound the empty-share table; send only the new
		// connection's own initial table, avoiding duplicate broadcast or
		// preview.
		s.srv.publishOwnSeatTable(roomID, userID, s.eventKind(), note)
	} else {
		s.srv.publishSeatTables(roomID, userID, s.eventKind(), note)
	}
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
		logger.Errorf("takeover rollback %s/%s: delete_webrtc failed: %s", s.roomID, s.userID, media.RedactQuerySecrets(err.Error()))
	}
	s.sendError(txn, protocol.ErrCodeZLMError, "connection was displaced by a reconnect")
}

// negotiateForOffer 协商 Member 的 offer。只有接管会重试：「已在发布」的
// 拒绝正是接管窗口的签名（媒体面还没销毁完上一条传输），全新入会没有自己的
// 旧传输可竞争。让每次入会都重试的话，一条卡死的流能把无关客户端拖满整个
// 重试预算。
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

// memberOf 在快照里找某个 Member 的扇出坐标；Member 已经不在时返回 nil
// （一次离开与入会撞了个正着）。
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

// eventKind 报告这次入会是接管还是全新入会，供日志与扇出区分。
// eventKind reports whether this entry is a takeover or a fresh join, for the
// log lines and fan-outs to name.
func (s *session) eventKind() string {
	if s.takeoverNow() {
		return "takeover"
	}
	return "join"
}

// failJoin 跑窄回滚并以 ZLM_ERROR 上报。触发它的只会是真正的失败——绝不是
// 未解析的 Seat。每一步都幂等、都容忍仍在失败的媒体面：新来者的传输被删
// （尽力而为，本来就没有也行），入会前快照在内存里还原（没有 Seat 被留
// 占），被触碰的 Member 重新收到入会前的整表声明，半张表直接被覆盖。
// failJoin runs the narrow rollback and reports ZLM_ERROR. The trigger is a
// real failure only — never an unresolved Seat. Every step is idempotent and
// tolerates a media plane that is still failing: the newcomer's transport is
// deleted (best effort, already-gone is fine), the pre-join snapshot is
// restored in memory (no Seat stays allocated), and the touched Members get
// their pre-join tables re-pushed as whole-table declarations, which simply
// overwrite anything partially applied.
func (s *session) failJoin(neg *media.NegotiateResult, touched []string, txn string, cause error) {
	unlock := s.srv.lockShare(s.roomID)
	defer unlock()
	s.failJoinLocked(neg, touched, txn, cause)
}

// failJoinLocked 是持有共享迁移锁时的入会回滚：删除新建传输、还原 Room 与
// 被触碰 Member 的整表声明并广播。调用方必须持有该 Room 的共享迁移锁。
// failJoinLocked is the join rollback under the share-transition lock: it
// deletes the fresh transport, restores the Room and touched Members' whole
// tables, and broadcasts. The caller must hold the Room's share-transition
// lock.
func (s *session) failJoinLocked(neg *media.NegotiateResult, touched []string, txn string, cause error) {
	if cause != nil {
		cause = &media.Error{Msg: media.RedactQuerySecrets(cause.Error())}
	}
	kind := s.eventKind()
	logger.Errorf("%s failed %s/%s: %v", kind, s.roomID, s.userID, cause)
	if neg != nil {
		if err := s.srv.media.DeleteTransport(neg.TransportID, neg.Token); err != nil {
			logger.Errorf("%s rollback %s/%s: delete_webrtc failed: %s", kind, s.roomID, s.userID, media.RedactQuerySecrets(err.Error()))
		}
	}
	s.mu.Lock()
	if s.takeover {
		// 座位从未被放开，普通回滚（会释放新来者的 Seat）会把前任 Member 的
		// 位子拆掉。Room 本来就停在接管前的状态——接管没改过任何成员——所以
		// 回滚是空操作，要收尾的只剩这条被顶掉的会话，交给它自己的 cleanup。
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
			logger.Errorf("%s rollback %s/%s: rebind for %s failed: %s", kind, roomID, userID, restore.UserID, media.RedactQuerySecrets(err.Error()))
		}
	}
	// 回到入会前状态：入会被拒，客户端可以在同一条连接上重新入会。新来者
	// 不再是投递目标；还在房间里的人都会听到还原后的表，包括因这次移除而
	// 移交出去的 Host。
	// Back to the pre-join state: the join is rejected and the client may
	// join again on this connection. The newcomer is no longer a delivery
	// target: everyone still in the Room hears the restored table, including
	// a Host that passed because this Member was removed.
	if snap := s.srv.rooms.RoomState(roomID); snap != nil {
		s.srv.broadcastSeatUpdate(roomID, snap, "rollback")
	}
	s.sendError(txn, protocol.ErrCodeZLMError, cause.Error())
}
