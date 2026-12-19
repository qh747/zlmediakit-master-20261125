package server

import (
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// 急切离开事务：Member 的离开——显式 leave 或 WebSocket 断掉——删除他的会议
// 传输（若他正共享，还有共享传输）、释放 Seat、清空共享槽、按「被释放 Seat 与
// 共享槽声明清空」重绑每个留下的 Member 的整表，并把更新后的表经 WS 递给每个
// 留下的人。没有宽限期：人走了 Seat 还占着，留下的人会盯着一块永远不再出包的
// 画面，下一个入会者也进不来；共享槽不清则屏幕共享会挂在一个已离开的人名下。
// 删传输是不许省的一步：漏掉的话媒体面仍持有着离开者的源，该 Member 自己的重连
// 会失败。
// The eager-leave transaction: a Member's departure — an explicit leave
// message or the WebSocket dying — deletes the Member's meeting transport
// (and the share transport when they were sharing), frees the Seat, clears the
// share slot, re-binds every remaining Member's whole table with the freed
// Seat's and share row's declarations cleared, and delivers the updated table
// to every remaining Member over WS. No grace period: a Seat held after
// departure keeps the remaining Members rendering a tile that will never
// produce another packet, and keeps the Seat unavailable to the next join; an
// uncleared share slot leaves a screen share under someone who already left.
// Deleting the transports is the part that must not be skipped: left undone,
// the media plane's ownership of the departed sources stays alive and the
// Member's own reconnect fails.

// leave 跑这条连接自己的 eager-leave 事务。显式 leave 和断线清理都汇到这里，
// 所以没发 leave 就掉线的 Member 走的是同一条路。已经离开的 Member 是空操作：
// 重复 leave 不会把座位放两次，也不会把传输删两次。座位的去留整段在锁内决定，
// 与 takeover 的临界区互斥：要么这条连接先走完离开（接管方随后的 Depose 会找
// 不到 Member，退回全新入会），要么接管方先标了 deposed，这里见到标志就提前终
// 止，座位留给接管者——两者之间不存在「凭据已被没收、座位又被旧 leave 放掉」
// 的窗口。
//
// leave runs this connection's own eager-leave transaction. Both the leave
// message and the disconnect path funnel through here, so a Member whose
// WebSocket dies without a leave message goes through the very same path. A
// Member who is already gone is a no-op: a repeated leave can never free a
// Seat twice or delete a transport twice. Whether the Seat goes is decided as
// a whole under the lock, mutually exclusive with a takeover's critical
// section: either this connection leaves first (the takeover's Depose then
// finds no Member and falls back to a fresh join), or the takeover marks
// deposed first and this exits early, leaving the Seat to the taker — no
// window exists in between where the credentials are already taken and the
// old leave still frees the Seat.
func (s *session) leave() {
	s.mu.Lock()
	if !s.joined || s.deposed {
		s.mu.Unlock()
		return
	}
	roomID := s.roomID
	s.mu.Unlock()

	// 离开也是共享槽迁移：清槽、删共享传输与随后的空洞整表重绑要和共享
	// 开始/停止/回滚共用同一把按 Room 分片的共享迁移锁，旧的空共享绑定
	// 不能落在后来开始的共享新绑定之后。锁先于会话锁、注册表和房间锁。
	// A departure is a share-slot transition too: clearing the slot, deleting
	// the share transport, and the resulting empty-share rebinds share the
	// per-Room share-transition lock with start/stop/rollback, so an old
	// empty-share bind can never land after a later share's active bind. The
	// lock is ordered before the session lock, the registries, and Room locks.
	unlock := s.srv.lockShare(roomID)
	defer unlock()

	s.mu.Lock()
	if !s.joined || s.deposed || s.roomID != roomID {
		s.mu.Unlock()
		return
	}
	userID := s.userID
	s.joined = false
	s.negotiated = false
	// Member 先移除、注册后摘：注册条目活到移除之后，takeover 才总能通过注册表
	// 找到这条连接、用它的锁与这里互斥；先摘注册会留出「Member 还在、旧连接已
	// 查无此人」的窗口，接管方标不到 deposed，在飞的移除就管不住了。
	// The Member goes first and the registration second: the entry outlives
	// the membership, so a takeover can always find this connection through
	// the registry and serialize against this lock. Unregistering first would
	// leave a window where the Member is still declared but the connection is
	// unfindable — the takeover cannot mark deposed and the in-flight removal
	// runs past it.
	ev := s.srv.rooms.Leave(roomID, userID)
	s.srv.unregisterSession(roomID, userID, s)
	s.mu.Unlock()
	logger.Infof("leave %s/%s", roomID, userID)
	if ev == nil {
		return
	}
	s.srv.leaveFanOut(roomID, userID, ev)
}

// leaveFanOut 完成离开在媒体面那一半：先停录，再删离开 Member 的会议传输与
// （若有）共享传输，然后把每个留下的 Member 的整表推过去（被释放 Seat 与共享
// 槽的声明都清空），媒体面就此不再读离开者的源。几步都是尽力而为：媒体面失败
// 只记日志，离开照常完成——Seat 保持释放，共享槽保持空闲，留下的人照样收到
// 更新。绑定是整表且幂等的，这次没推成的，下一次扇出会治好。
// leaveFanOut performs the media-plane half of a departure: stop recording
// first, delete the departed Member's meeting transport and (when present) the
// share transport, then push every remaining Member's whole Seat table with
// both the freed Seat's and the share row's declarations cleared, so the media
// plane stops reading the departed sources. Each step is best effort: a
// media-plane failure is logged and the departure still completes — the Seat
// stays freed, the share slot stays free, and the remaining Members are still
// updated. The binds are whole-table and idempotent, so a later fan-out heals
// anything this one failed to push.
func (s *server) leaveFanOut(roomID, userID string, ev *room.LeaveEvent) {
	// 先停录再删除。stopRecord 要按 MediaSource 查找；先删传输会让媒体面报
	// 流已不在，录制的文件就悬在那里合不上。
	// Stop before delete. stopRecord looks the MediaSource up; deleting the
	// transport first can make the media plane report the stream as gone
	// and leave the file open.
	var note *recordFileNote
	if ev.StopRecordUserID != "" {
		if err := s.media.StopRecord(roomID, ev.StopRecordUserID); err != nil {
			logger.Errorf("leave %s/%s: stopRecord failed (continuing): %s", roomID, userID, media.RedactQuerySecrets(err.Error()))
		}
		// Host 自己离开时不给下一位预览。被录的人离开、Host 还在时才给。
		// No preview for the next Host when the Host themselves left. The
		// preview is sent only when the recorded Member left and the Host
		// is still here.
		if ev.DeliverRecordPreview {
			note = s.previewNote(roomID, ev.StopRecordUserID)
		}
	}
	if ev.TransportID != "" {
		if err := s.media.DeleteTransport(ev.TransportID, ev.Token); err != nil {
			logger.Errorf("leave %s/%s: delete_webrtc failed (continuing): %s", roomID, userID, media.RedactQuerySecrets(err.Error()))
		}
	}
	// 共享者离开时共享传输同样要删：凭据只在他身上，漏删会让媒体面继续持有
	// 一条已经没有页面在发的上传。它在重绑之前删，留下的人随即拿回空共享行。
	// When the leaver was the sharer the share transport is deleted too: the
	// credentials live only on them, and a missed delete leaves the media
	// plane holding an uplink no page sends. It goes before the rebind, so the
	// remaining Members immediately receive the empty share row.
	if ev.ShareTransportID != "" {
		if err := s.media.DeleteTransport(ev.ShareTransportID, ev.ShareToken); err != nil {
			logger.Errorf("leave %s/%s: share delete_webrtc failed (continuing): %s", roomID, userID, media.RedactQuerySecrets(err.Error()))
		}
	}
	for _, m := range ev.Members {
		if m.TransportID == "" {
			// 已入会但从未协商：没有可绑定的传输。
			// joined but never negotiated: no transport to bind.
			continue
		}
		seats := room.BuildSeatTable(layout.Build(ev.MaxPeers, m.Seat), room.OccupantsOf(ev.Seats), ev.ShareUserID, m.UserID)
		err := s.media.Bind(m.TransportID, seats)
		if err != nil {
			logger.Errorf("leave %s/%s: rebind for %s failed (continuing): %s", roomID, userID, m.UserID, media.RedactQuerySecrets(err.Error()))
		}
	}
	// 只有在媒体面更新完之后：留下的人经 WS 拿到同一张更新后的表，释放的
	// Seat 空置且未解析。
	// Only after the media plane has been updated: the remaining Members
	// get the same updated table over WS, freed Seat vacant and unresolved.
	snap := &ev.Snapshot
	if note != nil && ev.HostUserID != "" {
		logSeatUpdate(roomID, "leave", snap)
		s.broadcastSeatUpdateExcept(roomID, snap, ev.HostUserID)
		for _, m := range ev.Members {
			if m.UserID != ev.HostUserID {
				continue
			}
			if sess := s.sessionFor(roomID, m.UserID); sess != nil {
				sess.sendSeatUpdate(snap, m.Seat, note)
			}
		}
		return
	}
	s.broadcastSeatUpdate(roomID, snap, "leave")
}
