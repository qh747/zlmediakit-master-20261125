package server

import (
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// 急切离开事务：Member 的离开——显式 leave 或 WebSocket 断掉——删除他的传输、
// 释放 Seat、按「被释放 Seat 声明清空」重绑每个留下的 Member 的整表，并把更新
// 后的表经 WS 递给每个留下的人。没有宽限期：人走了 Seat 还占着，留下的人会盯
// 着一块永远不再出包的画面，下一个入会者也进不来。删传输是不许省的一步：漏
// 掉的话媒体面仍持有着离开者的源，该 Member 自己的重连会失败。
// The eager-leave transaction: a Member's departure — an explicit leave
// message or the WebSocket dying — deletes the Member's transport, frees the
// Seat, re-binds every remaining Member's whole table with the freed Seat's
// declaration cleared, and delivers the updated table to every remaining
// Member over WS. No grace period: a Seat held after departure keeps the
// remaining Members rendering a tile that will never produce another packet,
// and keeps the Seat unavailable to the next join. Deleting the transport is
// the part that must not be skipped: left undone, the media plane's ownership
// of the departed source stays alive and the Member's own reconnect fails.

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
	roomID, userID := s.roomID, s.userID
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

// leaveFanOut 完成离开在媒体面那一半：先删离开 Member 的传输，再把每个留下
// 的 Member 的整表推过去（被释放 Seat 的声明清空），媒体面就此不再读离开者
// 的源。两步都是尽力而为：媒体面失败只记日志，离开照常完成——Seat 保持释放，
// 留下的人照样收到更新。绑定是整表且幂等的，这次没推成的，下一次扇出会治好。
// leaveFanOut performs the media-plane half of a departure: delete the
// departed Member's transport, then push every remaining Member's whole Seat
// table with the freed Seat's declaration cleared, so the media plane stops
// reading the departed source. Both steps are best effort: a media-plane
// failure is logged and the departure still completes — the Seat stays freed
// and the remaining Members are still updated. The binds are whole-table and
// idempotent, so a later fan-out heals anything this one failed to push.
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
