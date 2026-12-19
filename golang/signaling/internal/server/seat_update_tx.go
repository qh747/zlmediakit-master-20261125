package server

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// seat_update 广播：每个 Member 收到的是整个 Room——除自己座位外的
// 1..max_peers 号 Seat、按 Seat 顺序——从来不是增量，丢一条或乱序一条都不
// 会让客户端的画面永久出错。发送时机：某 Member 的入会完成（紧跟他的
// answer）、任何 Seat 的解析状态变化、任何 Seat 被释放或被接管。
//
// 扇出走每个 Member 的有界队列（outbox）：客户端不再读取的 Member 被断开，
// 而不是任由队列无限增长；断开走急切离开路径，他的 Seat 释放、留下的人也
// 收到通知。
// The seat_update broadcast: each Member receives the whole Room — Seats
// 1..max_peers except their own Slot, in Seat order — never a delta, so a
// dropped or reordered message cannot leave a client's view permanently
// wrong. It is sent when a Member's join completes (right after their
// answer), whenever a Seat's Resolution changes, and whenever a Seat is
// freed or taken over.
//
// Fan-out goes through a per-Member bounded queue (outbox): a Member whose
// client stops reading is disconnected instead of being allowed to grow the
// queue without bound, and that disconnect runs the eager-leave path so their
// Seat is freed and the remaining Members are told.

// seatUpdateEntry 是 seat_update 快照里的一个 Seat：Occupant 的 user_id 与
// stream（永远相等——本服务不产生别的流名）加 Seat 的解析标志。空座位报
// user_id、stream 为 null 且 resolved 为 false。
// seatUpdateEntry is one Seat of a seat_update snapshot: the Occupant's
// user_id and stream (always equal — the service never produces another
// stream name) plus the Seat's resolved flag. A vacant Seat reports user_id
// and stream null and resolved false.
type seatUpdateEntry struct {
	SeatID   string  `json:"seat_id"`
	UserID   *string `json:"user_id"`
	Stream   *string `json:"stream"`
	Resolved bool    `json:"resolved"`
}

// seatUpdateMessage 是 seat_update 帧：除接收者自己座位外的整个 Room，加
// Room 的 Host 与录制槽。host_user_id 与 recording_user_id 放在 seats 旁边，
// 因为接收者自己的 Seat 不进他的表，录着自己的 Host 若只靠座位表就会从他
// 唯一能拿到的那份快照里消失。
// seatUpdateMessage is the seat_update frame: the whole Room except the
// recipient's own Slot, plus the Room's Host and the recording slot.
// host_user_id and recording_user_id sit beside seats because the recipient's
// own Seat is omitted from their table, and a Host recording themselves would
// otherwise disappear from the only snapshot they get.
type seatUpdateMessage struct {
	protocol.Header
	HostUserID      string            `json:"host_user_id"`
	RecordingUserID string            `json:"recording_user_id,omitempty"`
	RecordingShare  bool              `json:"recording_share,omitempty"`
	ShareUserID     string            `json:"share_user_id,omitempty"`
	ShareResolved   bool              `json:"share_resolved"`
	Seats           []seatUpdateEntry `json:"seats"`
	RecordFile      *recordFileNote   `json:"record_file,omitempty"`
}

// recordFileNote 是发给 Host 的独家预览：一条上行流（Uplink）停录了。URL 是
// 同源路径、不带查询串；Name 是文件自己的名字。
// recordFileNote is the Host-only preview of one stopped uplink.
// URL is a same-origin path with no query. Name is the file's own name.
type recordFileNote struct {
	UserID string `json:"user_id,omitempty"`
	URL    string `json:"url,omitempty"`
	Name   string `json:"name,omitempty"`
}

// buildSeatUpdate 构建某个接收者的快照：1..maxPeers 里除他自己座位外的每个
// Seat，按 Seat 顺序。Member 自己的座位永远不进他的表。
// buildSeatUpdate builds one recipient's snapshot: every Seat of 1..maxPeers
// except the recipient's own Slot, in Seat order. A Member's own Slot never
// appears in their table.
func buildSeatUpdate(maxPeers, ownSeat int, seats map[int]room.SeatState) []seatUpdateEntry {
	out := make([]seatUpdateEntry, 0, maxPeers-1)
	for k := 1; k <= maxPeers; k++ {
		if k == ownSeat {
			continue
		}

		entry := seatUpdateEntry{SeatID: strconv.Itoa(k)}
		if st := seats[k]; st.UserID != "" {
			user := st.UserID
			entry.UserID = &user
			entry.Stream = &user
			entry.Resolved = st.Resolved
		}
		out = append(out, entry)
	}
	return out
}

// sendSeatUpdate 把一条 seat_update 帧排进 Member 的有界 outbox。帧由会话的
// drain goroutine 写，绝不由调用方写，扇出因此不会被慢节点拖住。队列满了就
// 是这个 Member 跟不上：断开会话，走急切离开路径。recording_user_id 和 file
// 都只给现任 Host，其他接收者这两项为空。
// sendSeatUpdate queues one seat_update frame on the Member's bounded outbox.
// The frame is written by the session's drain goroutine, never by the caller,
// so fan-out cannot block on a slow peer. A full queue means the Member is not
// keeping up: the session is disconnected, which runs the eager-leave path.
// recording_user_id and file go only to the current Host; every other
// recipient gets both empty.
func (s *session) sendSeatUpdate(snap *room.Snapshot, ownSeat int, file *recordFileNote) {
	if snap == nil {
		return
	}

	// 录制只告诉现任 Host。其他人的座位表照常到，但不带 recording_user_id
	// 与 recording_share，也拿不到 record_file；被录的人和其他成员都看不到
	// 正在录谁或哪一路共享。
	// Only the current Host is told about a recording. Everyone else still
	// gets the seat table, without recording_user_id, recording_share, or
	// record_file, so neither the recorded Member nor anyone else can see who
	// or which Share is being recorded.
	recordingUserID := snap.RecordingUserID
	recordingShare := snap.RecordingShare
	if s.userID != snap.HostUserID {
		recordingUserID = ""
		recordingShare = false
		file = nil
	}
	msg := seatUpdateMessage{
		Header:          protocol.Header{Method: protocol.MethodSeatUpdate},
		HostUserID:      snap.HostUserID,
		RecordingUserID: recordingUserID,
		RecordingShare:  recordingShare,
		ShareUserID:     snap.ShareUserID,
		ShareResolved:   snap.ShareResolved,
		Seats:           buildSeatUpdate(snap.MaxPeers, ownSeat, snap.Seats),
		RecordFile:      file,
	}
	if s.outbox.push(msg) {
		return
	}
	s.conn.Close()
}

// drainOutbox 是会话唯一的 seat_update 写出路径：按顺序弹出排队帧并写出去。
// outbox 被关掉时退出，cleanup 在每次离开时都会关。
// drainOutbox is the session's single seat_update write path: it pops queued
// frames in order and writes them. It exits when the outbox is shut, which
// cleanup does on every departure.
func (s *session) drainOutbox() {
	for {
		v, ok := s.outbox.pop()
		if !ok {
			return
		}
		if err := s.writeJSON(v); err != nil {
			// 写失败即对端已死：关掉连接，让读循环返回、正常 cleanup 跑起来。
			// A write failure is a dead peer: close the connection so the
			// read loop returns and the normal cleanup runs.
			s.conn.Close()
			return
		}
	}
}

// broadcastSeatUpdate 给每个留下的 Member 递上他的全 Room 快照。留下的每个
// Member 都被更新，无论协商过没有：这张表就是客户端渲染的依据。
// broadcastSeatUpdate delivers each remaining Member their whole-Room
// snapshot. Every remaining Member is updated, negotiated or not: the table
// is what the client renders from.
func (s *server) broadcastSeatUpdate(roomID string, snap *room.Snapshot, reason string) {
	if snap == nil {
		return
	}
	logSeatUpdate(roomID, reason, snap)
	s.broadcastSeatUpdateExcept(roomID, snap, "")
}

// broadcastSeatUpdateExcept 把表推给快照里除 exclude 之外的每个 Member，
// exclude 手里已经有一份。排除他，入会后的扇出才不会让刚进来的人把同一张
// 表收两次。
// broadcastSeatUpdateExcept pushes the table to every Member in the snapshot
// but exclude, who already has it. The exclusion is what keeps a post-entry
// fan-out from sending the entering Member the same table twice.
func (s *server) broadcastSeatUpdateExcept(roomID string, snap *room.Snapshot, exclude string) {
	s.broadcastSeatUpdateExceptNote(roomID, snap, exclude, nil)
}

// broadcastSeatUpdateExceptNote 与 broadcastSeatUpdateExcept 相同，并把一条
// 停录预览带给接收者中的现任 Host；sendSeatUpdate 只把 record_file 写进
// Host 的帧，其他人的帧照常不带。
// broadcastSeatUpdateExceptNote is broadcastSeatUpdateExcept plus a
// stopped-recording preview for whichever recipient is the current Host;
// sendSeatUpdate writes record_file only into the Host's frame, and everyone
// else still gets a frame without it.
func (s *server) broadcastSeatUpdateExceptNote(roomID string, snap *room.Snapshot, exclude string, note *recordFileNote) {
	if snap == nil {
		return
	}
	for _, m := range snap.Members {
		if m.UserID == exclude {
			continue
		}
		if sess := s.sessionFor(roomID, m.UserID); sess != nil {
			sess.sendSeatUpdate(snap, m.Seat, note)
		}
	}
}

// publishSeatTables 递出入会后的表：先在 Member 自己 answer 之后给他本人的
// 快照，再给其他每个 Member 更新后的表，新来者不必等任何人动作就上了别人的
// 屏幕。新来者先拿到自己的表、随后被排除在广播之外，谁都不会把同一张表收
// 两次——接管回归也因此每个 Member 恰好只收到一次更新。
// publishSeatTables delivers the post-entry table: the Member's own snapshot
// right after their answer, then every other Member's updated table, so an
// entering Member appears on the others' screens without them doing anything.
// The entering Member gets their own table first and is then excluded from the
// broadcast, so nobody receives the same table twice — which is also what
// makes a takeover's return exactly one update per Member.
func (s *server) publishSeatTables(roomID, userID, reason string, note *recordFileNote) {
	snap := s.rooms.RoomState(roomID)
	if snap == nil {
		return
	}
	logSeatUpdate(roomID, reason, snap)
	if !sendSeatTableToSelf(snap, s.sessionFor, roomID, userID, note) {
		return
	}
	s.broadcastSeatUpdateExceptNote(roomID, snap, userID, note)
}

// publishOwnSeatTable 只把入会后的快照发给新连接自己，不广播给其他 Member。
// 接管清空共享时其他 Member 已经收到即时更新，新连接 offer 成功后只需要自己
// 的那份初始表。
// publishOwnSeatTable sends the post-entry snapshot only to the new connection
// itself without broadcasting to other Members. When a takeover clears a share
// the others already received the immediate update, so after the new
// connection's offer succeeds only its own initial table is needed.
func (s *server) publishOwnSeatTable(roomID, userID, reason string, note *recordFileNote) {
	snap := s.rooms.RoomState(roomID)
	if snap == nil {
		return
	}
	logSeatUpdate(roomID, reason, snap)
	sendSeatTableToSelf(snap, s.sessionFor, roomID, userID, note)
}

func sendSeatTableToSelf(snap *room.Snapshot, sessionFor func(string, string) *session, roomID, userID string, note *recordFileNote) bool {
	me := memberOf(snap.Members, userID)
	if me == nil {
		return false
	}
	if sess := sessionFor(roomID, userID); sess != nil {
		sess.sendSeatUpdate(snap, me.Seat, note)
	}
	return true
}

// logSeatUpdate 把一次 seat_update 的原因与整张表写进日志：每个座位按
// 「号:用户/是否已解析」排开，一眼能看出谁在谁不在。
// logSeatUpdate writes one seat_update's reason and whole table to the log:
// every seat as "num:user/resolved", so who holds what is readable at a
// glance.
func logSeatUpdate(roomID, reason string, snap *room.Snapshot) {
	if snap == nil {
		return
	}

	var b strings.Builder
	for k := 1; k <= snap.MaxPeers; k++ {
		user := "-"
		resolved := false
		if st := snap.Seats[k]; st.UserID != "" {
			user = st.UserID
			resolved = st.Resolved
		}
		fmt.Fprintf(&b, " %d:%s/%t", k, user, resolved)
	}

	recording := snap.RecordingUserID
	if recording == "" {
		recording = "-"
	}
	share := snap.ShareUserID
	if share == "" {
		share = "-"
	}
	logger.Infof("seat_update %s reason %s host %s recording %s share %s/%t%s", roomID, reason, snap.HostUserID, recording, share, snap.ShareResolved, b.String())
}

// sessionKey 是一个 Member 已注册会话在表里的键。
// sessionKey addresses one Member's registered session.
func sessionKey(roomID, userID string) string { return roomID + "\x00" + userID }

// registerSession 把会话登记为该 Member seat_update 帧的 WS 投递目标，入会
// 成功的那一刻就调用。
// registerSession installs the session as the WS delivery target for its
// Member's seat_update frames. It is called the moment a join succeeds.
func (s *server) registerSession(roomID, userID string, sess *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	s.sessions[sessionKey(roomID, userID)] = sess
}

// unregisterSession 只在登记的还是这条会话时才摘掉登记，连接收尾因此不会
// 把同 user_id 的后来 Member 从表上拽下来。
// unregisterSession removes the session's registration if it is still the
// registered one, so a connection ending can never detach a later Member of
// the same user_id.
func (s *server) unregisterSession(roomID, userID string, sess *session) {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	key := sessionKey(roomID, userID)
	if s.sessions[key] == sess {
		delete(s.sessions, key)
	}
}

// sessionFor 返回该 Member 已登记的会话；没有就返回 nil（那时无处投递）。
// sessionFor returns the registered session for a Member, or nil when there
// is none (nothing can be delivered then).
func (s *server) sessionFor(roomID, userID string) *session {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return s.sessions[sessionKey(roomID, userID)]
}
