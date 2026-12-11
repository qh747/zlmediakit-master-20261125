package sfu

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

// Uplink recording (ticket 05). The Host starts and stops one MP4 recording of
// one Member's uplink, including their own. The media plane sees
// type=1, vhost=__defaultVhost__, app=room_id, stream=user_id. The API secret
// stays on that hop: a browser frame must not carry it.

const (
	methodRecordStart  = "record_start"
	methodRecordStop   = "record_stop"
	methodPublishState = "publish_state"

	codeRecordingBusy     = "RECORDING_BUSY"
	codeRecordingGate     = "RECORDING_GATE"
	codeRecordingDisabled = "RECORDING_DISABLED"
	codeLeaveBlocked      = "LEAVE_BLOCKED"

	recordPathStart = "/index/api/startRecord"
	recordPathStop  = "/index/api/stopRecord"
)

func readyToRecord(t *testing.T) (*fakeplane.Plane, *httptest.Server, *websocket.Conn, *websocket.Conn) {
	t.Helper()
	fake, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	drainPair(t, alice, bob, "joined")
	resolveUser(t, ts, "alice", alice, bob)
	resolveUser(t, ts, "bob", alice, bob)
	reportState(t, alice, "alice-state", false, false)
	reportState(t, bob, "bob-state", false, false)
	fake.ResetRequests()
	return fake, ts, alice, bob
}

func drainPair(t *testing.T, alice, bob *websocket.Conn, tag string) {
	t.Helper()
	collectUntilPong(t, alice, tag+"-alice")
	if bob != nil {
		collectUntilPong(t, bob, tag+"-bob")
	}
}

func resolveUser(t *testing.T, ts *httptest.Server, user string, conns ...*websocket.Conn) {
	t.Helper()
	postHook(t, ts, "/hook/on_stream_changed", fmt.Sprintf(`{"regist":true,"app":"room-a","stream":%q}`, user))
	for _, conn := range conns {
		assertSeatUpdateMethod(t, nextFrame(t, conn))
	}
}

func reportState(t *testing.T, conn *websocket.Conn, txn string, audioMuted, videoMuted bool) {
	t.Helper()
	writeMsg(t, conn, map[string]any{
		"method":         methodPublishState,
		"transaction_id": txn,
		"audio_muted":    audioMuted,
		"video_muted":    videoMuted,
	})
	if msgs := collectUntilPong(t, conn, txn+"-sync"); len(msgs) != 0 {
		t.Fatalf("publish_state reply = %s, want none", msgs)
	}
}

func writeRecord(t *testing.T, conn *websocket.Conn, method, txn, target string) {
	t.Helper()
	msg := map[string]any{"method": method, "user_id": target}
	if txn != "" {
		msg["transaction_id"] = txn
	}
	writeMsg(t, conn, msg)
}

func noBrowserSecret(t *testing.T, raw json.RawMessage) {
	t.Helper()
	if strings.Contains(string(raw), "test-secret") {
		t.Fatalf("secret reached the browser: %s", raw)
	}
}

func readError(t *testing.T, conn *websocket.Conn) protocol.ErrorMessage {
	t.Helper()
	var raw json.RawMessage
	readMsg(t, conn, &raw)
	noBrowserSecret(t, raw)
	var em protocol.ErrorMessage
	if err := json.Unmarshal(raw, &em); err != nil {
		t.Fatalf("error frame %s: %v", raw, err)
	}
	if em.Method != protocol.MethodError {
		t.Fatalf("frame %s, want error", raw)
	}
	return em
}

func expectRecordError(t *testing.T, conn *websocket.Conn, txn, method, target, code string) {
	t.Helper()
	writeRecord(t, conn, method, txn, target)
	em := readError(t, conn)
	if em.Code != code {
		t.Fatalf("%s %s got %+v, want %s", method, target, em, code)
	}
	if txn != "" && em.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", em.TransactionID, txn)
	}
	if strings.Contains(em.Reason, "test-secret") {
		t.Fatalf("secret leaked in reason: %s", em.Reason)
	}
}

func recordingID(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	noBrowserSecret(t, raw)
	var msg struct {
		Method          string `json:"method"`
		RecordingUserID string `json:"recording_user_id"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("frame %s: %v", raw, err)
	}
	if msg.Method != protocol.MethodSeatUpdate {
		t.Fatalf("frame %s, want seat_update", raw)
	}
	return msg.RecordingUserID
}

func expectRecording(t *testing.T, conn *websocket.Conn, host, want string) {
	t.Helper()
	raw := nextFrame(t, conn)
	requireHost(t, raw, host)
	if got := recordingID(t, raw); got != want {
		t.Fatalf("recording_user_id = %q, want %q (frame %s)", got, want, raw)
	}
}

func recordCalls(fake *fakeplane.Plane, path string) []fakeplane.Request {
	return fakeplane.Filter(fake.Requests(), "POST", path)
}

func assertMediaTuple(t *testing.T, req fakeplane.Request, path, stream string) {
	t.Helper()
	fakeplane.AssertRequest(t, req, "POST", path)
	q := req.Query
	if q.Get("type") != "1" || q.Get("vhost") != "__defaultVhost__" || q.Get("app") != "room-a" || q.Get("stream") != stream {
		t.Fatalf("%s tuple = %v, want type=1 vhost=__defaultVhost__ app=room-a stream=%s", path, q, stream)
	}
	if q.Get("secret") != "test-secret" {
		t.Fatalf("%s secret = %q, want the server secret on the media hop", path, q.Get("secret"))
	}
}

func TestRecordStartStopUsesTargetTuple(t *testing.T) {
	fake, _, alice, bob := readyToRecord(t)

	writeRecord(t, alice, methodRecordStart, "tx-start", "bob")
	expectRecording(t, alice, "alice", "bob")
	expectRecording(t, bob, "alice", "bob")
	starts := recordCalls(fake, recordPathStart)
	if len(starts) != 1 {
		t.Fatalf("startRecord calls = %d, want 1: %+v", len(starts), fake.Requests())
	}
	assertMediaTuple(t, starts[0], recordPathStart, "bob")

	fake.ResetRequests()
	writeRecord(t, alice, methodRecordStop, "tx-stop", "bob")
	expectRecording(t, alice, "alice", "")
	expectRecording(t, bob, "alice", "")
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("stopRecord calls = %d, want 1: %+v", len(stops), fake.Requests())
	}
	assertMediaTuple(t, stops[0], recordPathStop, "bob")
	if n := len(recordCalls(fake, recordPathStart)); n != 0 {
		t.Fatalf("stop also called startRecord %d times", n)
	}
}

func TestHostCanRecordOwnUplink(t *testing.T) {
	fake, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	collectUntilPong(t, alice, "joined")
	resolveUser(t, ts, "alice", alice)
	reportState(t, alice, "self-state", false, false)
	fake.ResetRequests()

	writeRecord(t, alice, methodRecordStart, "tx-self", "alice")
	expectRecording(t, alice, "alice", "alice")
	starts := recordCalls(fake, recordPathStart)
	if len(starts) != 1 {
		t.Fatalf("startRecord calls = %d, want 1", len(starts))
	}
	assertMediaTuple(t, starts[0], recordPathStart, "alice")

	fake.ResetRequests()
	writeRecord(t, alice, methodRecordStop, "tx-self-stop", "alice")
	expectRecording(t, alice, "alice", "")
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("stopRecord calls = %d, want 1", len(stops))
	}
	assertMediaTuple(t, stops[0], recordPathStop, "alice")
}

func TestRecordGatesReject(t *testing.T) {
	t.Run("non-host", func(t *testing.T) {
		fake, _, _, bob := readyToRecord(t)
		expectRecordError(t, bob, "tx-bob", methodRecordStart, "alice", protocol.ErrCodeNotHost)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("non-host start called startRecord %d times", n)
		}
	})

	t.Run("unresolved", func(t *testing.T) {
		fake, ts := newHostServer(t, 3)
		alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
		bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
		drainPair(t, alice, bob, "joined")
		reportState(t, bob, "bob-state", false, false)
		fake.ResetRequests()
		expectRecordError(t, alice, "tx-unresolved", methodRecordStart, "bob", codeRecordingGate)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("unresolved start called startRecord %d times", n)
		}
	})

	t.Run("no state", func(t *testing.T) {
		fake, ts := newHostServer(t, 3)
		alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
		bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
		drainPair(t, alice, bob, "joined")
		resolveUser(t, ts, "bob", alice, bob)
		fake.ResetRequests()
		expectRecordError(t, alice, "tx-nostate", methodRecordStart, "bob", codeRecordingGate)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("start without state called startRecord %d times", n)
		}
	})

	t.Run("partial state", func(t *testing.T) {
		fake, ts := newHostServer(t, 3)
		alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
		bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
		drainPair(t, alice, bob, "joined")
		resolveUser(t, ts, "bob", alice, bob)
		writeMsg(t, bob, map[string]any{
			"method":         methodPublishState,
			"transaction_id": "partial",
			"audio_muted":    false,
		})
		em := readError(t, bob)
		if em.Code != protocol.ErrCodeInvalidArgument || em.TransactionID != "partial" {
			t.Fatalf("partial state got %+v, want %s", em, protocol.ErrCodeInvalidArgument)
		}
		fake.ResetRequests()
		expectRecordError(t, alice, "tx-partial", methodRecordStart, "bob", codeRecordingGate)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("partial state called startRecord %d times", n)
		}
	})

	t.Run("mic muted", func(t *testing.T) {
		fake, _, alice, bob := readyToRecord(t)
		reportState(t, bob, "mic-off", true, false)
		fake.ResetRequests()
		expectRecordError(t, alice, "tx-mic", methodRecordStart, "bob", codeRecordingGate)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("muted mic called startRecord %d times", n)
		}
	})

	t.Run("camera muted", func(t *testing.T) {
		fake, _, alice, bob := readyToRecord(t)
		reportState(t, bob, "cam-off", false, true)
		fake.ResetRequests()
		expectRecordError(t, alice, "tx-cam", methodRecordStart, "bob", codeRecordingGate)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("muted camera called startRecord %d times", n)
		}
	})

	t.Run("absent target", func(t *testing.T) {
		fake, _, alice, _ := readyToRecord(t)
		expectRecordError(t, alice, "tx-miss", methodRecordStart, "mallory", protocol.ErrCodeInvalidArgument)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("absent target called startRecord %d times", n)
		}
	})

	t.Run("already recording", func(t *testing.T) {
		fake, _, alice, bob := readyToRecord(t)
		writeRecord(t, alice, methodRecordStart, "tx-first", "bob")
		expectRecording(t, alice, "alice", "bob")
		expectRecording(t, bob, "alice", "bob")
		fake.ResetRequests()
		expectRecordError(t, alice, "tx-second", methodRecordStart, "alice", codeRecordingBusy)
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("second start called startRecord %d times", n)
		}
	})

	t.Run("non-host stop", func(t *testing.T) {
		fake, _, alice, bob := readyToRecord(t)
		writeRecord(t, alice, methodRecordStart, "tx-start", "bob")
		expectRecording(t, alice, "alice", "bob")
		expectRecording(t, bob, "alice", "bob")
		fake.ResetRequests()
		expectRecordError(t, bob, "tx-bob-stop", methodRecordStop, "bob", protocol.ErrCodeNotHost)
		if n := len(recordCalls(fake, recordPathStop)); n != 0 {
			t.Fatalf("non-host stop called stopRecord %d times", n)
		}
		writeRecord(t, alice, methodRecordStop, "tx-host-stop", "bob")
		expectRecording(t, alice, "alice", "")
		expectRecording(t, bob, "alice", "")
		stops := recordCalls(fake, recordPathStop)
		if len(stops) != 1 {
			t.Fatalf("host stop calls = %d, want 1", len(stops))
		}
		assertMediaTuple(t, stops[0], recordPathStop, "bob")
	})

	t.Run("stop when idle", func(t *testing.T) {
		fake, _, alice, _ := readyToRecord(t)
		expectRecordError(t, alice, "tx-idle", methodRecordStop, "bob", protocol.ErrCodeInvalidArgument)
		if n := len(recordCalls(fake, recordPathStop)); n != 0 {
			t.Fatalf("idle stop called stopRecord %d times", n)
		}
	})
}

func TestRecordingDisabledSurfacesAnError(t *testing.T) {
	fake, _, alice, _ := readyToRecord(t)
	fake.RecordDisabled = true
	fake.ResetRequests()

	writeRecord(t, alice, methodRecordStart, "tx-off", "bob")
	em := readError(t, alice)
	if em.Code != codeRecordingDisabled {
		t.Fatalf("disabled start got %+v, want %s", em, codeRecordingDisabled)
	}
	if em.TransactionID != "tx-off" {
		t.Errorf("transaction_id = %q, want tx-off", em.TransactionID)
	}
	starts := recordCalls(fake, recordPathStart)
	if len(starts) != 1 {
		t.Fatalf("disabled startRecord calls = %d, want 1: %+v", len(starts), fake.Requests())
	}
	assertMediaTuple(t, starts[0], recordPathStart, "bob")
	if msgs := collectUntilPong(t, alice, "no-slot"); len(msgs) != 0 {
		t.Fatalf("disabled start still published %s", msgs)
	}
	// The slot must not stick: Host leave is only refused while a recording is active.
	leaveAndSync(t, alice)
}

func TestHostLeaveRefusedWhileRecording(t *testing.T) {
	fake, _, alice, bob := readyToRecord(t)
	writeRecord(t, alice, methodRecordStart, "tx-start", "bob")
	expectRecording(t, alice, "alice", "bob")
	expectRecording(t, bob, "alice", "bob")

	writeMsg(t, alice, map[string]any{"method": protocol.MethodLeave, "transaction_id": "tx-leave"})
	em := readError(t, alice)
	if em.Code != codeLeaveBlocked {
		t.Fatalf("host leave got %+v, want %s", em, codeLeaveBlocked)
	}
	if msgs := collectUntilPong(t, bob, "bob-during"); len(msgs) != 0 {
		t.Fatalf("refused leave changed the room: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-during"); len(msgs) != 0 {
		t.Fatalf("refused leave still produced %s", msgs)
	}

	fake.ResetRequests()
	writeRecord(t, alice, methodRecordStop, "tx-stop", "bob")
	expectRecording(t, alice, "alice", "")
	expectRecording(t, bob, "alice", "")
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("stopRecord calls = %d, want 1", len(stops))
	}
	assertMediaTuple(t, stops[0], recordPathStop, "bob")

	leaveAndSync(t, alice)
	raw := nextFrame(t, bob)
	requireHost(t, raw, "bob")
	if got := recordingID(t, raw); got != "" {
		t.Fatalf("recording_user_id = %q after host leave, want empty", got)
	}
	for _, entry := range seatTable(t, raw) {
		if derefStr(entry.UserID) == "alice" {
			t.Fatal("alice still seated after the recording stopped and she left")
		}
	}
}

func TestTargetLeaveStopsRecording(t *testing.T) {
	fake, _, alice, bob := readyToRecord(t)
	writeRecord(t, alice, methodRecordStart, "tx-start", "bob")
	expectRecording(t, alice, "alice", "bob")
	expectRecording(t, bob, "alice", "bob")

	fake.ResetRequests()
	leaveAndSync(t, bob)
	raw := nextFrame(t, alice)
	requireHost(t, raw, "alice")
	if got := recordingID(t, raw); got != "" {
		t.Fatalf("recording_user_id = %q after the target left, want empty", got)
	}
	user, previewURL, _ := hostPreview(t, raw)
	if user != "bob" {
		t.Fatalf("preview user = %q, want bob", user)
	}
	assertSafeBrowserURL(t, previewURL)
	assertFrameHidesMediaSecret(t, raw)
	for _, entry := range seatTable(t, raw) {
		if derefStr(entry.UserID) == "bob" {
			t.Fatal("bob still seated after leave")
		}
	}
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("target leave stopRecord calls = %d, want 1: %+v", len(stops), fake.Requests())
	}
	assertMediaTuple(t, stops[0], recordPathStop, "bob")
	// Host leave is refused only while the recording is active.
	leaveAndSync(t, alice)
}

// TestRecordStartRacingTargetLeave：Host 的 startRecord 还停在媒体面里时目标
// 离开了房间。离开会清掉录制槽，fan-out 的 stopRecord 先落地，随后被放行的
// startRecord 真的把录制开起来——此刻房间说没有录制、媒体面却在录。落地后
// 复核槽位发现已不归目标，就必须立即对媒体面停掉这场录制、给 Host 回
// ZLM_ERROR，而不是广播一场房间里查无此人的录制。
//
// TestRecordStartRacingTargetLeave: the Host's startRecord is still sitting
// inside the media plane when the target leaves the Room. The leave clears the
// recording slot, the leave fan-out's stopRecord lands first, and the released
// startRecord then genuinely begins the recording — the Room says there is no
// recording while the media plane is recording. The re-check once the call
// lands must find the slot no longer names the target, stop that recording on
// the media plane at once, and answer the Host with ZLM_ERROR instead of
// broadcasting a recording the Room no longer declares.
func TestRecordStartRacingTargetLeave(t *testing.T) {
	fake, _, alice, bob := readyToRecord(t)

	// 把 Host 的 startRecord 按在媒体面里：请求已记入日志，先不回答。
	// The Host's startRecord is held inside the media plane: the request is
	// already logged and not answered yet.
	hold := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	fake.SetHoldStartRecord(hold)

	writeRecord(t, alice, methodRecordStart, "tx-start", "bob")
	waitForRequest(t, fake, "the held startRecord for bob", func(r fakeplane.Request) bool {
		return r.Method == "POST" && r.Path == recordPathStart && r.Query.Get("stream") == "bob"
	})

	// 目标在起录飞行期间离开：槽位被清，fan-out 的 stopRecord 先落地。
	// The target leaves while the start is still in flight: the slot is
	// cleared and the fan-out's stop lands first.
	leaveAndSync(t, bob)
	raw := nextFrame(t, alice)
	requireHost(t, raw, "alice")
	if got := recordingID(t, raw); got != "" {
		t.Fatalf("recording_user_id = %q after the target left mid-start, want the slot cleared", got)
	}

	// 放行：startRecord 成功落地到一份已经失配的房间状态上。
	// Released: the startRecord lands successfully onto a Room state that no
	// longer matches it.
	release.Do(func() { close(hold) })
	fake.SetHoldStartRecord(nil)

	// 失配必须以 ZLM_ERROR 回到 Host，而不是一条 record_start 广播。
	// The mismatch must reach the Host as ZLM_ERROR, not a record_start
	// broadcast.
	em := readError(t, alice)
	if em.Code != protocol.ErrCodeZLMError {
		t.Fatalf("mid-start target leave got %+v, want %s", em, protocol.ErrCodeZLMError)
	}
	if em.TransactionID != "tx-start" {
		t.Errorf("transaction_id = %q, want tx-start", em.TransactionID)
	}
	if msgs := collectUntilPong(t, alice, "after-mismatch"); len(msgs) != 0 {
		t.Fatalf("mismatched start still broadcast %s", msgs)
	}

	// 刚开起来的录制被立即停掉：leave 那一次之外还有一次 stopRecord(bob)，
	// 且它是媒体面最后见到的一路录制调用。
	// The recording just started is stopped at once: one stopRecord(bob)
	// beyond the leave's own, and it is the last record call the media plane
	// sees.
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 2 {
		t.Fatalf("stopRecord calls = %d, want 2 (the leave's and the revert's): %+v", len(stops), fake.Requests())
	}
	for _, stop := range stops {
		assertMediaTuple(t, stop, recordPathStop, "bob")
	}
	if n := len(recordCalls(fake, recordPathStart)); n != 1 {
		t.Fatalf("startRecord calls = %d, want exactly the original one", n)
	}
	reqs := fake.Requests()
	last := reqs[len(reqs)-1]
	if last.Method != "POST" || last.Path != recordPathStop {
		t.Fatalf("last media call = %s %s, want the revert stopRecord", last.Method, last.Path)
	}
	// 房间里不再有幽灵录制：Host 现在能正常再起一路录制并停掉它。
	// No ghost recording is left in the Room: the Host can start another
	// recording normally and stop it.
	writeRecord(t, alice, methodRecordStart, "tx-again", "alice")
	expectRecording(t, alice, "alice", "alice")
	fake.ResetRequests()
	writeRecord(t, alice, methodRecordStop, "tx-again-stop", "alice")
	expectRecording(t, alice, "alice", "")
	stops = recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("second recording stopRecord calls = %d, want 1", len(stops))
	}
	assertMediaTuple(t, stops[0], recordPathStop, "alice")
}

// After the Host stops, their seat_update names the recorded Member and a
// same-origin preview URL. The media plane is listed and downloaded with the
// server secret. That secret, downloadRoot, and the filesystem path stay off
// the browser URL and off every other Member's frame.
func TestStopPreviewURLHasNoSecret(t *testing.T) {
	const secret = "test-secret"
	fake, ts, alice, bob := readyToRecord(t)
	writeRecord(t, alice, methodRecordStart, "tx-start", "bob")
	expectRecording(t, alice, "alice", "bob")
	expectRecording(t, bob, "alice", "bob")

	fake.ResetRequests()
	writeRecord(t, alice, methodRecordStop, "tx-stop", "bob")
	aliceRaw := nextFrame(t, alice)
	bobRaw := nextFrame(t, bob)
	if got := recordingID(t, aliceRaw); got != "" {
		t.Fatalf("recording_user_id = %q after stop, want empty", got)
	}
	if got := recordingID(t, bobRaw); got != "" {
		t.Fatalf("bob recording_user_id = %q after stop, want empty", got)
	}

	user, previewURL, name := hostPreview(t, aliceRaw)
	if user != "bob" {
		t.Fatalf("preview user = %q, want bob", user)
	}
	assertSafeBrowserURL(t, previewURL)
	if name != "" && (strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, secret)) {
		t.Fatalf("preview name = %q, want a bare file name", name)
	}
	assertFrameHidesMediaSecret(t, aliceRaw)
	if strings.Contains(string(bobRaw), "record_file") || strings.Contains(string(bobRaw), "/record/") || strings.Contains(string(bobRaw), secret) {
		t.Fatalf("non-host received the preview: %s", bobRaw)
	}

	lists := fakeplane.Filter(fake.Requests(), "GET", "/index/api/getMP4RecordFile")
	if len(lists) == 0 {
		t.Fatalf("stop did not list recordings: %+v", fake.Requests())
	}
	for _, req := range lists {
		if req.Query.Get("secret") != secret {
			t.Fatalf("list secret = %q, want the server secret", req.Query.Get("secret"))
		}
		if req.Query.Get("vhost") != "__defaultVhost__" || req.Query.Get("app") != "room-a" || req.Query.Get("stream") != "bob" {
			t.Fatalf("list tuple = %v", req.Query)
		}
	}

	resp, err := http.Get(ts.URL + previewURL)
	if err != nil {
		t.Fatalf("GET %s: %v", previewURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("Content-Length") != "8" {
		t.Fatalf("preview length = %q, want 8", resp.Header.Get("Content-Length"))
	}
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read preview: %v", err)
	}
	if len(payload) == 0 {
		t.Fatal("preview body is empty")
	}
	if strings.Contains(string(payload), secret) || strings.Contains(string(payload), "file_path") || strings.Contains(string(payload), "downloadRoot") {
		t.Fatalf("preview body leaked media-plane details: %q", payload)
	}
	for key, values := range resp.Header {
		joined := key + ": " + strings.Join(values, ",")
		if strings.Contains(joined, secret) || strings.Contains(joined, "downloadRoot") || strings.Contains(joined, "/data/mp4") {
			t.Fatalf("preview header leaked media-plane details: %s", joined)
		}
	}
	if resp.Request != nil && strings.Contains(resp.Request.URL.String(), secret) {
		t.Fatalf("browser request URL contains the secret: %s", resp.Request.URL)
	}

	downloads := fakeplane.Filter(fake.Requests(), "GET", "/index/api/downloadFile")
	if len(downloads) != 1 {
		t.Fatalf("downloadFile calls = %d, want 1: %+v", len(downloads), fake.Requests())
	}
	filePath := downloads[0].Query.Get("file_path")
	if downloads[0].Query.Get("secret") != secret {
		t.Fatalf("download secret = %q, want the server secret", downloads[0].Query.Get("secret"))
	}
	if filePath == "" || strings.Contains(previewURL, filePath) || strings.Contains(string(aliceRaw), filePath) {
		t.Fatalf("filesystem path %q reached the browser URL %s", filePath, previewURL)
	}
	if strings.Contains(previewURL, "secret") || strings.Contains(previewURL, "file_path") || strings.Contains(previewURL, "downloadRoot") {
		t.Fatalf("browser URL is not safe: %s", previewURL)
	}

	rangeReq, err := http.NewRequest(http.MethodGet, ts.URL+previewURL, nil)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	rangeReq.Header.Set("Range", "bytes=0-1")
	rangeResp, err := http.DefaultClient.Do(rangeReq)
	if err != nil {
		t.Fatalf("range GET: %v", err)
	}
	defer rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("range status = %d, want 206", rangeResp.StatusCode)
	}
	if got := rangeResp.Header.Get("Content-Range"); got != "bytes 0-1/999" {
		t.Fatalf("Content-Range = %q, want the media plane's range", got)
	}
	ranged, err := io.ReadAll(rangeResp.Body)
	if err != nil {
		t.Fatalf("read range: %v", err)
	}
	if string(ranged) != "fa" {
		t.Fatalf("range body = %q, want fa", ranged)
	}
	downloads = fakeplane.Filter(fake.Requests(), "GET", "/index/api/downloadFile")
	if len(downloads) != 2 {
		t.Fatalf("downloadFile calls = %d, want 2: %+v", len(downloads), fake.Requests())
	}
	if downloads[1].Header.Get("Range") != "bytes=0-1" {
		t.Fatalf("forwarded Range = %q, want bytes=0-1", downloads[1].Header.Get("Range"))
	}
}

// Closing the Host's socket while they are recording someone else frees the
// Seat and passes Host on. The recording keeps running, and the next Host can
// stop it. An explicit leave is still refused; that path is
// TestHostLeaveRefusedWhileRecording.
func TestHostSocketDropWhileRecordingLeavesNextHostAStop(t *testing.T) {
	fake, _, alice, bob := readyToRecord(t)
	writeRecord(t, alice, methodRecordStart, "tx-start", "bob")
	expectRecording(t, alice, "alice", "bob")
	expectRecording(t, bob, "alice", "bob")

	fake.ResetRequests()
	alice.Close()

	raw := nextFrame(t, bob)
	requireHost(t, raw, "bob")
	if got := recordingID(t, raw); got != "bob" {
		t.Fatalf("recording_user_id = %q after the Host socket dropped, want bob", got)
	}
	if n := len(recordCalls(fake, recordPathStop)); n != 0 {
		t.Fatalf("socket drop called stopRecord %d times", n)
	}

	fake.ResetRequests()
	writeRecord(t, bob, methodRecordStop, "tx-stop", "bob")
	stopped := nextFrame(t, bob)
	requireHost(t, stopped, "bob")
	if got := recordingID(t, stopped); got != "" {
		t.Fatalf("recording_user_id = %q after the next Host stopped, want empty", got)
	}
	user, previewURL, _ := hostPreview(t, stopped)
	if user != "bob" {
		t.Fatalf("preview user = %q, want bob", user)
	}
	assertSafeBrowserURL(t, previewURL)
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("next Host stopRecord calls = %d, want 1: %+v", len(stops), fake.Requests())
	}
	assertMediaTuple(t, stops[0], recordPathStop, "bob")
}

func hostPreview(t *testing.T, raw json.RawMessage) (user, previewURL, name string) {
	t.Helper()
	var msg struct {
		RecordFile *struct {
			UserID string `json:"user_id"`
			URL    string `json:"url"`
			Name   string `json:"name"`
		} `json:"record_file"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("frame %s: %v", raw, err)
	}
	if msg.RecordFile == nil || msg.RecordFile.URL == "" {
		t.Fatalf("host stop frame has no preview URL: %s", raw)
	}
	return msg.RecordFile.UserID, msg.RecordFile.URL, msg.RecordFile.Name
}

func assertSafeBrowserURL(t *testing.T, previewURL string) {
	t.Helper()
	if !strings.HasPrefix(previewURL, "/record/") {
		t.Fatalf("preview URL = %q, want a same-origin /record/ path", previewURL)
	}
	if strings.Contains(previewURL, "://") || strings.Contains(previewURL, "?") || strings.Contains(previewURL, "secret") {
		t.Fatalf("preview URL = %q, want a path with no secret and no query", previewURL)
	}
}

func assertFrameHidesMediaSecret(t *testing.T, raw json.RawMessage) {
	t.Helper()
	text := string(raw)
	for _, forbidden := range []string{"test-secret", "file_path", "downloadRoot", "rootPath", "/data/mp4"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("host frame contains %q: %s", forbidden, text)
		}
	}
}
