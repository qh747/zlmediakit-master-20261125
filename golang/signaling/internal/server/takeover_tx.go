package server

import (
	"fmt"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// 接管路径：掉线后带着同一 user_id 回到同一 Room 的 Member，既不是第二个
// Member 也不是错误。他先前的会话被断开、先前的传输被销毁，他重新协商、坐回
// 同一个 Seat，其他 Member 只被告知一次——在接管自己的绑定过程收尾时。
//
// 别扭的地方在于一个无法根除的窗口：销毁传输才释放媒体面对该 Member 源的
// 持有，而销毁是异步的，先一步发起的重新协商会被当作「已在发布」拒绝。持有
// 随销毁落地而释放，重试必然收敛；设重试上限只是不让卡死的媒体面把客户端
// 永远挂住。
//
// 改成观察 hook 事件来确认释放是错的：什么都没发布过的 Member 根本不会触发
// 注销事件，等它恰恰会挂死最重要的那些重连——来自一个还没发布就死掉的客户
// 端。
// The takeover path: a Member who drops and comes back with the
// same user_id inside the same Room is not a second Member and not an error.
// Their previous session is disconnected, their previous transport is
// destroyed, they negotiate again, they keep the same Seat, and the other
// Members are told exactly once — at the end of the takeover's own binding
// pass.
//
// The awkward part is a window that cannot be engineered away: destroying a
// transport frees the media plane's ownership of that Member's source, but
// destruction is asynchronous, so a reconnect that negotiates sooner is
// rejected as already publishing. Ownership is released on destruction, so
// retrying converges; the retry bound exists only so a wedged media plane
// cannot hang a client forever.
//
// Observing the release through a hook event instead is wrong: the
// deregistration event never fires for a Member who published nothing, so
// waiting on it would hang exactly the reconnects that matter most — the ones
// from a client that died before publishing.

const (
	// takeoverRetryInterval 是两次被「已在发布」拒绝的协商之间等待的时长。
	// 媒体面在自己的线程上销毁传输，释放预计几帧之内就到。
	// takeoverRetryInterval is how long a takeover waits between negotiate
	// attempts that were rejected as already publishing. The media plane
	// destroys a transport on its own thread, so the release is expected
	// within a few frames.
	takeoverRetryInterval = 100 * time.Millisecond
	// takeoverRetryBudget 界住整个重试循环。超限后拒绝入会并还原 Room：
	// 卡死的媒体面不能把客户端永远挂住。
	// takeoverRetryBudget bounds the whole retry loop. Past it the join is
	// rejected and the Room is restored: a wedged media plane must not hang
	// a client forever.
	takeoverRetryBudget = 2 * time.Second
)

// adoptTakeover 跑重连 Member 的接管事务。顺序就是契约：座位声明保持不动，
// 旧传输的凭据被没收（Registry.Depose），旧连接在同一临界区里被标记 deposed
// 并断开，旧传输随后销毁，Member 才在自己的座位上重新协商——这个座位从未被放
// 开。旧连接自己的读循环与这里并发时（在飞的 leave 或 offer），它要么在临界区
// 之前整体完成（Depose 找不到 Member，接管退回全新入会），要么在落点见到
// deposed 提前终止；媒体面也因此不会看到同一流上一场销毁和新协商的交错。
//
// adoptTakeover runs the takeover transaction for a reconnecting Member. Order
// is the contract: the Seat declaration is kept, the previous transport's
// credentials are taken away (Registry.Depose), the displaced session is marked
// deposed and disconnected inside the same critical section, the transport is
// destroyed, and only then does the Member negotiate again — on the Seat the
// Room never released. When the old connection's own read loop runs
// concurrently (a leave or an offer in flight), it either completes before the
// critical section (Depose then finds no Member and the takeover falls back to
// a fresh join) or sees deposed at its next step and stops; the media plane
// likewise never sees a destroy race a fresh negotiate for the same stream.
func (s *session) adoptTakeover(msg protocol.ClientMessage) {
	prior := s.srv.sessionFor(msg.RoomID, msg.UserID)
	// 接管也要和共享迁移同序：Depose 清共享槽、按清空状态重绑剩余成员整表、
	// 广播空共享都在同一把按 Room 分片的共享迁移锁内完成，后来开始的共享不会
	// 被这里的旧空表盖掉，新共享也不会被旧回滚误删。
	// A takeover also shares the migration order: Depose clearing the share
	// slot, rebinding remaining Members' whole tables to the cleared state, and
	// broadcasting the empty share all happen under the per-Room
	// share-transition lock, so a later share start cannot be overwritten by
	// this empty table and a new share cannot be deleted by an old rollback.
	unlockShare := s.srv.lockShare(msg.RoomID)
	var res room.DeposeResult
	var ok bool
	if prior == nil {
		// 旧连接已经不在（它自己走完了清理）：要没收的只剩注册表里的传输凭据。
		// No prior connection is around (it finished its own cleanup): the
		// only thing left to take is the transport credentials in the registry.
		res, ok = s.srv.rooms.DeposeWithShare(msg.RoomID, msg.UserID)
	} else {
		// Depose 与旧连接的字段切换在旧连接锁的同一临界区里完成：旧连接的
		// leave / 在飞 offer 与这里互斥，插不进「凭据已没收、字段还没切换」
		// 的中间态。切换之前完成的 leave 会让 Depose 找不到 Member、接管退回
		// 全新入会；之后的 leave 与 offer 见到 deposed 各自提前终止。
		// Depose and the displaced connection's field switch share one
		// critical section on that connection's lock: its leave or in-flight
		// offer cannot slip into the middle state of credentials taken but
		// fields not yet switched. A leave completing before the switch makes
		// Depose find no Member, turning the takeover into a fresh join; a
		// leave or offer after it sees deposed and stops on its own.
		prior.mu.Lock()
		res, ok = s.srv.rooms.DeposeWithShare(msg.RoomID, msg.UserID)
		if ok {
			prior.joined = false
			prior.negotiated = false
			prior.deposed = true
			s.srv.unregisterSession(msg.RoomID, msg.UserID, prior)
		}
		prior.mu.Unlock()
		// 关闭放在临界区外：旧连接的清理会先拿锁看到 deposed，先后无关紧要。
		// The close sits outside the critical section: the prior's cleanup
		// takes the lock first and sees deposed, so the order does not matter.
		if ok {
			prior.conn.Close()
		}
	}
	if !ok {
		unlockShare()
		// Room 已经忘了这个 Member（重启 hook 清了房，或最后一个别的 Member
		// 离开了）：退回全新入会，而不是拿一份已经不存在的 Layout 应答。
		// The Room forgot the Member (a restart hook, or the last other
		// Member leaving): fall back to a fresh join rather than answering
		// with a Layout that is not there.
		roomID, l, err := s.srv.rooms.Join(msg.RoomID, msg.UserID, msg.Token)
		if err != nil {
			s.rejectJoin(msg, err)
			return
		}
		s.acceptJoin(msg, roomID, l)
		return
	}

	// 会议传输与（若前任正在共享）共享传输都在新连接协商之前删掉；旧页面的
	// 捕获轨随页面一起死掉，新页面不恢复旧共享。
	// Both the meeting transport and, when the previous connection was
	// sharing, the share transport are deleted before the new connection
	// negotiates. The old page's capture tracks die with it, and the new page
	// does not restore the previous share.
	// 结束共享录制时停录要在删共享传输之前落地，预览先列好，再删旧传输。
	// When a share recording ends here, stop it before deleting the share
	// transport and list the preview first, then delete the old transports.
	var note *recordFileNote
	if res.StoppedRecording != nil {
		note = s.srv.stopEndedRecording(msg.RoomID, res.StoppedRecording)
	}
	if res.TransportID != "" {
		if err := s.srv.media.DeleteTransport(res.TransportID, res.Token); err != nil {
			logger.Errorf("takeover %s/%s: delete_webrtc failed (continuing): %v",
				msg.RoomID, msg.UserID, err)
		}
	}
	if res.ShareTransportID != "" {
		if err := s.srv.media.DeleteTransport(res.ShareTransportID, res.ShareToken); err != nil {
			logger.Errorf("takeover %s/%s: share delete_webrtc failed (continuing): %v",
				msg.RoomID, msg.UserID, err)
		}
	}

	// 清掉活动共享时立即完成其余成员那一半：把他们的整表重绑为空 share 行，
	// 并把清空后的快照广播出去，不等新连接 offer。仍在线的 Host 若不是被
	// 接管的新连接，停录预览当场交给他；被接管者就是 Host 自己时新连接还没
	// offer，预览留在它的 pending 上，等新连接 offer 成功的初始表交给它。
	// Clearing an active share finishes the remaining Members' half right away:
	// their whole tables are rebound to empty share rows and the cleared
	// snapshot is broadcast without waiting for the new connection's offer.
	// When the Host still present is not the new connection being taken over,
	// the recording preview is handed to them on the spot; when the deposed
	// Member is the Host itself the new connection has not offered yet, so the
	// preview stays on its pending field for its post-offer initial table.
	announced := false
	var pendingNote *recordFileNote
	if res.ShareCleared && res.ShareTransition != nil {
		tr := res.ShareTransition
		deliverNote := note
		if tr.Snapshot != nil && tr.Snapshot.HostUserID == msg.UserID {
			pendingNote = note
			deliverNote = nil
		}
		s.srv.bindShareTransition(msg.RoomID, "takeover", tr)
		if tr.Snapshot != nil {
			logSeatUpdate(msg.RoomID, "takeover", tr.Snapshot)
			s.srv.broadcastSeatUpdateExceptNote(msg.RoomID, tr.Snapshot, "", deliverNote)
		}
		announced = true
	} else if note != nil {
		// 没有活动共享却产生了预览不在现有语义内；仍保留在 pending 上，
		// 不吞掉 Host 的文件。
		// A preview without an active share does not occur today; keep it on
		// pending anyway instead of dropping the Host's file.
		pendingNote = note
	}

	seat, seatOK := s.srv.rooms.SeatOf(msg.RoomID, msg.UserID)
	s.mu.Lock()
	s.takeover = true
	s.takeoverShareAnnounced = announced
	if pendingNote != nil {
		s.pendingRecordNote = pendingNote
	}
	s.mu.Unlock()
	unlockShare()
	if !seatOK {
		s.rejectJoin(msg, &room.JoinError{Code: protocol.ErrCodeInvalidArgument,
			Reason: fmt.Sprintf("room %q is gone during takeover", msg.RoomID)})
		return
	}
	s.acceptJoin(msg, msg.RoomID, layout.Build(s.srv.rooms.MaxPeers(), seat))
}

// negotiateRetrying 协商重连 Member 的 offer，在媒体面仍报旧传输在发布的期间
// 重试。预算耗尽后返回媒体面最后一次的错误，调用方据此以 ZLM_ERROR 拒绝
// 入会。
// negotiateRetrying negotiates the reconnecting Member's offer, retrying while
// the media plane still reports the previous transport as publishing. It
// returns the media plane's last error once the budget is spent, so the caller
// rejects the join with ZLM_ERROR.
func (s *session) negotiateRetrying(offerSDP string) (*media.NegotiateResult, error) {
	deadline := time.Now().Add(takeoverRetryBudget)
	for {
		neg, err := s.srv.media.Negotiate(s.roomID, s.userID, offerSDP)
		if err == nil {
			return neg, nil
		}
		ae, ok := err.(*media.Error)
		if !ok || !ae.AlreadyPublishing {
			// 真失败：等多久都没用。
			// a real failure: no amount of waiting helps.
			return nil, err
		}
		if time.Now().Add(takeoverRetryInterval).After(deadline) {
			return nil, err
		}
		time.Sleep(takeoverRetryInterval)
	}
}
