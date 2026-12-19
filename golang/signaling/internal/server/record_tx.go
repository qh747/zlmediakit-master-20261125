package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/room"
)

// 上行流（Uplink）的录制是 Room 上的一个槽位，由 Host 开始与停止。媒体面
// 密钥由 media.Client 负责附加，永远不会写到 WebSocket 帧上。
// Uplink recording is one slot on the Room. The Host starts and stops it.
// The media-plane secret is added by media.Client and is never written onto
// a WebSocket frame.

func (s *session) sendRoomError(txn string, err error) {
	code, reason := protocol.ErrCodeInvalidArgument, err.Error()
	if je, ok := err.(*room.JoinError); ok {
		code, reason = je.Code, je.Reason
	}
	s.sendError(txn, code, reason)
}

// handlePublishState 存调用方自己的麦克风与摄像头标志。两个字段都必须带：
// 缺一个 bool 会被当成没静音。成功没有应答；DataChannel 的广播就是其他
// 客户端渲染的依据。
// handlePublishState stores the caller's own mic and camera flags. Both fields
// are required: a missing bool would otherwise look unmuted. Success has no
// reply; the DataChannel broadcast is what other clients already render.
func (s *session) handlePublishState(msg protocol.ClientMessage) {
	if !s.joinedNow() {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}

	if msg.AudioMuted == nil || msg.VideoMuted == nil {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "audio_muted and video_muted are required")
		return
	}

	if err := s.srv.rooms.ReportPublishState(s.roomID, s.userID, *msg.AudioMuted, *msg.VideoMuted); err != nil {
		s.sendRoomError(msg.TransactionID, err)
	}
}

func (s *session) handleRecordStart(msg protocol.ClientMessage) {
	if !s.joinedNow() {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}

	snap, err := s.srv.rooms.BeginRecording(s.roomID, s.userID, msg.UserID, msg.Share)
	if err != nil {
		s.sendRoomError(msg.TransactionID, err)
		return
	}
	target, share := snap.RecordingUserID, snap.RecordingShare
	stream := recordingStream(target, share)

	if err := s.srv.media.StartRecord(s.roomID, stream); err != nil {
		// 槽位在调用之前已预留。这里把它放掉，一次拒绝不能让 Host 既不能
		// 离开也不能重新起录。
		// The slot was reserved before the call. Drop it so a refusal does
		// not leave the Host unable to leave or start again.
		s.srv.rooms.EndRecording(s.roomID, target, share)
		var me *media.Error
		if errors.As(err, &me) && me.RecordingDisabled {
			logger.Infof("record start %s/%s target %s: recording disabled", s.roomID, s.userID, stream)
			s.sendError(msg.TransactionID, protocol.ErrCodeRecordingDisabled, "media plane recording is disabled")
			return
		}
		reason := media.RedactQuerySecrets(err.Error())
		logger.Errorf("record start %s/%s target %s: %s", s.roomID, s.userID, stream, reason)
		s.sendError(msg.TransactionID, protocol.ErrCodeZLMError, reason)
		return
	}
	// 起录调用在两把房间锁之外飞行，期间目标可能已经离开：离开会清掉槽
	// 位、甚至带走整个 Room，而媒体面那边录制却真的开了起来。落地后锁内
	// 复核槽位与目标种类，失配就把刚开的录立即停掉、回错误，不广播一场房
	// 间里查无此人的录制；停录失败也照回错误——房间与媒体面不能再各说各话。
	// The start call flew outside both room locks, and the target may have
	// left while it was in flight: the leave clears the slot or even takes the
	// whole Room while the media plane has genuinely begun recording. Re-check
	// the slot and target kind under the locks once the call lands; on a
	// mismatch, stop the recording just started and answer an error instead of
	// broadcasting a recording the Room no longer declares. A failed stop still
	// answers the error — the Room and the media plane must not be left
	// disagreeing.
	if !s.srv.rooms.RecordingStillTarget(s.roomID, target, share) {
		if err := s.srv.media.StopRecord(s.roomID, stream); err != nil {
			logger.Errorf("record start %s/%s target %s: revert stop failed: %s", s.roomID, s.userID, stream, media.RedactQuerySecrets(err.Error()))
		}
		reason := "the recording target left while the recording was starting"
		if share {
			reason = "the share ended while the recording was starting"
		}
		logger.Infof("record start %s/%s target %s: target changed during start, recording stopped", s.roomID, s.userID, stream)
		s.sendError(msg.TransactionID, protocol.ErrCodeZLMError, reason)
		return
	}
	logger.Infof("record start %s/%s target %s", s.roomID, s.userID, stream)
	// 媒体面调用之后再读一次状态。BeginRecording 给的快照可能漏掉
	// startRecord 飞行期间恰好入会的人。
	// Re-read after the media call. The snapshot from BeginRecording can miss
	// a join that landed while startRecord was in flight.
	s.broadcastRecording(protocol.MethodRecordStart)
}

func (s *session) handleRecordStop(msg protocol.ClientMessage) {
	if !s.joinedNow() {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "connection has not joined a room")
		return
	}

	target, share, err := s.srv.rooms.RecordingTarget(s.roomID, s.userID)
	if err != nil {
		s.sendRoomError(msg.TransactionID, err)
		return
	}

	if msg.UserID != "" && msg.UserID != target {
		s.sendError(msg.TransactionID, protocol.ErrCodeInvalidArgument, "stop target does not match the active recording")
		return
	}

	stream := recordingStream(target, share)
	if err := s.srv.media.StopRecord(s.roomID, stream); err != nil {
		reason := media.RedactQuerySecrets(err.Error())
		logger.Errorf("record stop %s/%s target %s: %s", s.roomID, s.userID, stream, reason)
		s.sendError(msg.TransactionID, protocol.ErrCodeZLMError, reason)
		return
	}

	s.srv.rooms.EndRecording(s.roomID, target, share)
	logger.Infof("record stop %s/%s target %s", s.roomID, s.userID, stream)
	s.publishStoppedRecording(target, share)
}

// recordingStream 把录制目标与种类换成媒体面流名：Share Source 是
// <target>.share，Member 的 Uplink 就是 target。
// recordingStream turns a recording target and kind into the media-plane
// stream name: a Share Source is <target>.share and a Member's Uplink is the
// target itself.
func recordingStream(target string, share bool) string {
	if share {
		return room.ShareStream(target)
	}
	return target
}

// publishStoppedRecording 告诉房间槽位空出来了，并只告诉 Host 到哪里预览文
// 件。预览路径是一个不透明的 /record token；媒体面路径与密钥都留在本进程。
// publishStoppedRecording tells the room the slot is free, and tells only the
// Host where to preview the file. The preview path is an opaque /record token.
// The media-plane path and secret stay on this process.
func (s *session) publishStoppedRecording(target string, share bool) {
	note := s.srv.previewNote(s.roomID, target, share)
	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		return
	}
	logSeatUpdate(s.roomID, protocol.MethodRecordStop, snap)
	s.srv.broadcastSeatUpdateExcept(s.roomID, snap, s.userID)

	me := memberOf(snap.Members, s.userID)
	if me == nil {
		return
	}
	if sess := s.srv.sessionFor(s.roomID, s.userID); sess != nil {
		sess.sendSeatUpdate(snap, me.Seat, note)
	}
}

// stopEndedRecording 停掉随一次共享结束清掉的录制槽，并在该预览交给仍在的
// Host 时返回文件条目。停录要在删除共享传输之前调用，媒体面才能按源找到这
// 条流；列表与签名失败只记日志，录制停止本身不变。
// stopEndedRecording stops the recording slot cleared alongside a Share ending
// and returns the file note when the Host still present gets the preview. The
// stop must run before deleting the share transport so the media plane can
// still find the source; a list or token failure only logs, the recording
// still stops.
func (s *server) stopEndedRecording(roomID string, stopped *room.StoppedRecording) *recordFileNote {
	if stopped == nil || stopped.UserID == "" {
		return nil
	}
	stream := recordingStream(stopped.UserID, stopped.Share)
	if err := s.media.StopRecord(roomID, stream); err != nil {
		logger.Errorf("share end stop record %s target %s: %s", roomID, stream, media.RedactQuerySecrets(err.Error()))
	}
	if !stopped.DeliverPreview {
		return nil
	}
	return s.previewNote(roomID, stopped.UserID, stopped.Share)
}

// previewNote 列出刚停录的那条目标流（Uplink 用 user_id，Share 用
// <user_id>.share），并给 Host 留一个同源的 token。列表失败不影响录制已停止
// 的事实。
// previewNote lists the stream that just stopped (the Uplink user_id or the
// Share Source <user_id>.share) and keeps a same-origin token for the Host. A
// list failure still leaves the recording stopped.
func (s *server) previewNote(roomID, target string, share bool) *recordFileNote {
	stream := recordingStream(target, share)
	files, err := s.media.ListMP4(roomID, stream)
	if err != nil {
		logger.Errorf("record list %s target %s: %s", roomID, stream, media.RedactQuerySecrets(err.Error()))
		return nil
	}
	if len(files) == 0 {
		return nil
	}

	file := files[len(files)-1]
	token, err := newRecordToken()
	if err != nil {
		logger.Errorf("record token %s target %s: %s", roomID, stream, media.RedactQuerySecrets(err.Error()))
		return nil
	}
	s.keepRecord(token, roomID, file.Path)
	return &recordFileNote{UserID: target, URL: "/record/" + token, Name: file.Name}
}

// recordTokenTTL 是一条录制下载 token 从发出起的存活期：24 小时，每次
// 发出预览都按当下重新起算。泄漏到浏览器历史或截图里的下载 URL 就此
// 不再在进程的整个生命周期里一直有效。
// recordTokenTTL is how long one recording download token lives from the
// moment it is issued: 24 hours, restarted at every preview. A download
// URL that leaked into a browser history or a screenshot no longer stays
// valid for the whole life of the process.
const recordTokenTTL = 24 * time.Hour

// recordDownload 是一条预览 token 背后的条目：媒体面文件路径、发出预览
// 的房间、惰性过期的截止时刻。路径之外的两个字段不进浏览器，只供读取
// 路径判断这条 token 是否还该活着。
// recordDownload is the entry behind one preview token: the media-plane
// file path, the Room the preview was issued in, and the lazy-expiry
// deadline. The two fields besides the path never reach the browser; the
// read path uses them to decide whether the token should still live.
type recordDownload struct {
	path      string
	roomID    string
	expiresAt time.Time
}

// keepRecord 把一条 token 记进表，每次调用都按当下给满一个存活期。
// keepRecord enters one token into the table, always granting a full
// lifetime counted from now.
func (s *server) keepRecord(token, roomID, path string) {
	s.recordsMu.Lock()
	s.records[token] = recordDownload{
		path:      path,
		roomID:    roomID,
		expiresAt: time.Now().Add(recordTokenTTL),
	}
	s.recordsMu.Unlock()
}

// recordPath 按 token 找回下载路径，顺带惰性回收已作废的条目：过了截止
// 时刻的，和房间已经不在的——最后一人离开会销毁房间，媒体面重启清房
// 会把整张房间表换掉。作废的 token 像不存在一样回答，条目就地删除，
// 不靠任何清扫周期。拿着 recordsMu 去问房间表不会反向死锁：房间包从不
// 碰这张表。
// recordPath resolves a token to its download path, lazily reclaiming
// dead entries along the way: ones past their deadline, and ones whose
// Room is gone — the last Member leaving destroys the Room, and a
// media-plane restart swaps the whole room table out. A dead token
// answers as if it never existed and its entry is deleted in place, with
// no sweep cycle to rely on. Asking the room table while holding
// recordsMu cannot deadlock in reverse: the room package never touches
// this table.
func (s *server) recordPath(token string) (string, bool) {
	s.recordsMu.Lock()
	defer s.recordsMu.Unlock()
	rec, ok := s.records[token]
	if !ok {
		return "", false
	}
	if time.Now().After(rec.expiresAt) || !s.rooms.RoomExists(rec.roomID) {
		delete(s.records, token)
		return "", false
	}
	return rec.path, true
}

func newRecordToken() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

// handleRecordFile 把一条录制递给浏览器。路径只是一个猜不出来的 token，媒体
// 面密钥与文件路径从不在这里出现。
// handleRecordFile serves one recording to the browser. The path is only an
// unguessable token. The media-plane secret and file path never appear here.
func (s *server) handleRecordFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	token := strings.TrimPrefix(r.URL.Path, "/record/")
	if token == "" || strings.Contains(token, "/") {
		http.NotFound(w, r)
		return
	}

	path, ok := s.recordPath(token)
	if !ok {
		http.NotFound(w, r)
		return
	}

	upstream, err := s.media.Download(path, r.Header.Get("Range"))
	if err != nil {
		logger.Errorf("record file %s: %s", token, media.RedactQuerySecrets(err.Error()))
		http.Error(w, "unavailable", http.StatusBadGateway)
		return
	}
	defer upstream.Body.Close()

	copyDownloadHeaders(w, upstream)
	status := http.StatusOK
	if upstream.StatusCode == http.StatusPartialContent {
		status = http.StatusPartialContent
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}

	w.WriteHeader(status)
	if _, err := io.Copy(w, upstream.Body); err != nil {
		logger.Errorf("record file %s: %s", token, media.RedactQuerySecrets(err.Error()))
	}
}

// copyDownloadHeaders 只把媒体面的长度与区间头搬到浏览器应答上。其余头一概
// 留下：disposition 或路径不能到客户端手里。
// copyDownloadHeaders copies the media-plane length and range onto the
// browser response. Other headers stay behind: a disposition or a path must
// not reach the client.
func copyDownloadHeaders(w http.ResponseWriter, upstream *http.Response) {
	if ct := upstream.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "video/mp4")
	}

	if upstream.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(upstream.ContentLength, 10))
	}

	if cr := upstream.Header.Get("Content-Range"); cr != "" {
		w.Header().Set("Content-Range", cr)
	}

	if ar := upstream.Header.Get("Accept-Ranges"); ar != "" {
		w.Header().Set("Accept-Ranges", ar)
	} else {
		w.Header().Set("Accept-Ranges", "bytes")
	}
}

func (s *session) broadcastRecording(reason string) {
	snap := s.srv.rooms.RoomState(s.roomID)
	if snap == nil {
		return
	}
	s.srv.broadcastSeatUpdate(s.roomID, snap, reason)
}
