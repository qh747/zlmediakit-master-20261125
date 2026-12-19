package server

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

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// 录 Share：Host 可以把房间唯一的录制槽指向当前 Share Source（流名
// <共享者>.share），不需要目标的摄像头与麦克风开着。只有 Host 的快照带
// recording_share；非 Host 连 recording_user_id 都不带。
// Recording a Share: the Host points the Room's one recording slot at the
// current Share Source (stream <sharer>.share) without requiring the target's
// camera or mic to be open. Only the Host's snapshot carries recording_share;
// non-Hosts carry neither it nor recording_user_id.

type recordShareFrame struct {
	Method          string            `json:"method"`
	HostUserID      string            `json:"host_user_id"`
	RecordingUserID string            `json:"recording_user_id"`
	RecordingShare  *bool             `json:"recording_share"`
	ShareUserID     string            `json:"share_user_id"`
	ShareResolved   bool              `json:"share_resolved"`
	Seats           []seatUpdateEntry `json:"seats"`
	RecordFile      *struct {
		UserID string `json:"user_id"`
		URL    string `json:"url"`
		Name   string `json:"name"`
	} `json:"record_file"`
}

func readRecordShareFrame(t *testing.T, raw json.RawMessage) recordShareFrame {
	t.Helper()
	var msg recordShareFrame
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("seat_update %s: %v", raw, err)
	}
	if msg.Method != protocol.MethodSeatUpdate {
		t.Fatalf("frame %s is not a seat_update", raw)
	}
	return msg
}

func newRecordShareRoom(t *testing.T) (*fakeplane.Plane, *server, *httptest.Server, map[string]*websocket.Conn) {
	t.Helper()
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	conns := map[string]*websocket.Conn{}
	for _, id := range []string{"alice", "bob", "carol"} {
		conn, _ := joinAndNegotiate(t, ts, "room-a", id)
		conns[id] = conn
	}
	for name, conn := range conns {
		collectUntilPong(t, conn, "pre-"+name)
	}
	return fake, srv, ts, conns
}

func resolveShareFor(t *testing.T, ts *httptest.Server, sharer string, conns map[string]*websocket.Conn) {
	t.Helper()
	postHook(t, ts, "/hook/on_stream_changed", fmt.Sprintf(`{"regist":true,"app":"room-a","stream":%q}`, sharer+".share"))
	for name, conn := range conns {
		upd := readShareSeatUpdate(t, nextFrame(t, conn))
		if upd.ShareUserID != sharer || !upd.ShareResolved {
			t.Errorf("%s share resolve update = %+v, want %s/true", name, upd, sharer)
		}
	}
}

func writeRecordShare(t *testing.T, conn *websocket.Conn, method, txn, target string, share bool) {
	t.Helper()
	msg := map[string]any{"method": method}
	if txn != "" {
		msg["transaction_id"] = txn
	}
	if target != "" {
		msg["user_id"] = target
	}
	if share {
		msg["share"] = true
	}
	writeMsg(t, conn, msg)
}

func expectRecordingFrame(t *testing.T, raw json.RawMessage, target string, share bool) recordShareFrame {
	t.Helper()
	msg := readRecordShareFrame(t, raw)
	if msg.RecordingUserID != target {
		t.Errorf("recording_user_id = %q, want %q: %s", msg.RecordingUserID, target, raw)
	}
	if share {
		if msg.RecordingShare == nil || !*msg.RecordingShare {
			t.Errorf("recording_share = %v, want true: %s", msg.RecordingShare, raw)
		}
	} else if msg.RecordingShare != nil {
		t.Errorf("recording_share present = %v, want absent: %s", *msg.RecordingShare, raw)
	}
	return msg
}

func assertNoRecordingFields(t *testing.T, raw json.RawMessage) {
	t.Helper()
	if strings.Contains(string(raw), `"recording_user_id"`) {
		t.Errorf("non-host frame carries recording_user_id: %s", raw)
	}
	if strings.Contains(string(raw), `"recording_share"`) {
		t.Errorf("non-host frame carries recording_share: %s", raw)
	}
	if strings.Contains(string(raw), `"record_file"`) {
		t.Errorf("non-host frame carries record_file: %s", raw)
	}
}

func requireSharePreviewToList(t *testing.T, fake *fakeplane.Plane, stream string) {
	t.Helper()
	lists := fakeplane.Filter(fake.Requests(), "GET", "/index/api/getMP4RecordFile")
	if len(lists) == 0 {
		t.Fatalf("stop did not list recording files: %+v", fake.Requests())
	}
	for _, req := range lists {
		if req.Query.Get("secret") != "test-secret" || req.Query.Get("app") != "room-a" || req.Query.Get("stream") != stream {
			t.Fatalf("list query = %v, want stream %s and the server secret", req.Query, stream)
		}
	}
}

func TestHostRecordsShareSourceWithoutCameraOrMicGate(t *testing.T) {
	fake, srv, ts, conns := newRecordShareRoom(t)
	alice, bob := conns["alice"], conns["bob"]

	// 共享者自己的麦和摄像头都关着、 Seat 也未解析：录 Share 不看这些。
	// The sharer's mic and camera are both off and their Seat is unresolved:
	// recording the Share does not consult either.
	reportState(t, bob, "bob-muted", true, true)
	startShareFor(t, conns, "bob", "tx-share")
	if resolved, ok := srv.rooms.MemberResolved("room-a", "bob"); !ok || resolved {
		t.Fatalf("bob Seat resolved = %v/%v after share start, want false/true", resolved, ok)
	}
	resolveShareFor(t, ts, "bob", conns)
	fake.ResetRequests()

	// share:true 时不看 user_id 指的成员，直接录当前共享者。
	// With share:true the frame's user_id is not consulted; the current sharer
	// is recorded.
	writeRecordShare(t, alice, methodRecordStart, "tx-rec", "carol", true)
	for name, conn := range conns {
		raw := nextFrame(t, conn)
		if name == "alice" {
			msg := expectRecordingFrame(t, raw, "bob", true)
			if msg.RecordFile != nil {
				t.Errorf("recording start frame carries record_file: %s", raw)
			}
		} else {
			assertNoRecordingFields(t, raw)
		}
	}
	starts := recordCalls(fake, recordPathStart)
	if len(starts) != 1 {
		t.Fatalf("startRecord calls = %d, want 1: %+v", len(starts), fake.Requests())
	}
	assertMediaTuple(t, starts[0], recordPathStart, "bob.share")

	// 停录按槽里的目标种类选 <共享者>.share；Host 拿到可下载的预览。
	// Stopping picks <sharer>.share from the slot's target kind and the Host
	// gets a downloadable preview.
	fake.ResetRequests()
	writeRecord(t, alice, methodRecordStop, "tx-stop", "bob")
	for name, conn := range conns {
		raw := nextFrame(t, conn)
		msg := readRecordShareFrame(t, raw)
		if msg.RecordingUserID != "" || msg.RecordingShare != nil {
			t.Errorf("%s stop frame still carries recording fields: %s", name, raw)
		}
		if name == "alice" {
			if msg.RecordFile == nil || msg.RecordFile.UserID != "bob" || !strings.HasPrefix(msg.RecordFile.URL, "/record/") {
				t.Errorf("host stop frame preview = %+v, want bob and /record/", msg.RecordFile)
			}
			if strings.Contains(string(raw), "test-secret") {
				t.Errorf("host frame leaked media secret: %s", raw)
			}
		} else {
			assertNoRecordingFields(t, raw)
		}
	}
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("stopRecord calls = %d, want 1: %+v", len(stops), fake.Requests())
	}
	assertMediaTuple(t, stops[0], recordPathStop, "bob.share")
	requireSharePreviewToList(t, fake, "bob.share")
}

func TestHostRecordsOwnShare(t *testing.T) {
	fake, _, ts, conns := newRecordShareRoom(t)
	alice := conns["alice"]
	startShareFor(t, conns, "alice", "tx-share")
	resolveShareFor(t, ts, "alice", conns)
	fake.ResetRequests()

	writeRecordShare(t, alice, methodRecordStart, "tx-rec", "", true)
	for name, conn := range conns {
		raw := nextFrame(t, conn)
		if name == "alice" {
			expectRecordingFrame(t, raw, "alice", true)
		} else {
			assertNoRecordingFields(t, raw)
		}
	}
	starts := recordCalls(fake, recordPathStart)
	if len(starts) != 1 {
		t.Fatalf("startRecord calls = %d, want 1: %+v", len(starts), fake.Requests())
	}
	assertMediaTuple(t, starts[0], recordPathStart, "alice.share")

	fake.ResetRequests()
	writeRecord(t, alice, methodRecordStop, "tx-stop", "alice")
	for name, conn := range conns {
		raw := nextFrame(t, conn)
		if name == "alice" {
			msg := expectRecordingFrame(t, raw, "", false)
			if msg.RecordFile == nil {
				t.Errorf("host own-share stop frame has no record_file: %s", raw)
			}
		} else {
			assertNoRecordingFields(t, raw)
		}
	}
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("stopRecord calls = %d, want 1: %+v", len(stops), fake.Requests())
	}
	assertMediaTuple(t, stops[0], recordPathStop, "alice.share")
}

func TestRecordShareGates(t *testing.T) {
	t.Run("no share", func(t *testing.T) {
		fake, _, _, conns := newRecordShareRoom(t)
		fake.ResetRequests()
		writeRecordShare(t, conns["alice"], methodRecordStart, "tx-share-gate", "", true)
		em := readError(t, conns["alice"])
		if em.Code != codeRecordingGate || em.TransactionID != "tx-share-gate" {
			t.Fatalf("no-share record_start share got %+v, want %s", em, codeRecordingGate)
		}
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("no-share record_start called startRecord %d times", n)
		}
	})

	t.Run("share not resolved", func(t *testing.T) {
		fake, _, _, conns := newRecordShareRoom(t)
		startShareFor(t, conns, "bob", "tx-share")
		fake.ResetRequests()
		writeRecordShare(t, conns["alice"], methodRecordStart, "tx-gate", "", true)
		em := readError(t, conns["alice"])
		if em.Code != codeRecordingGate || em.TransactionID != "tx-gate" {
			t.Fatalf("unresolved share record_start got %+v, want RECORDING_GATE", em)
		}
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("unresolved share record_start called startRecord %d times", n)
		}
	})

	t.Run("non host", func(t *testing.T) {
		fake, _, ts, conns := newRecordShareRoom(t)
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		fake.ResetRequests()
		writeRecordShare(t, conns["bob"], methodRecordStart, "tx-bob", "", true)
		em := readError(t, conns["bob"])
		if em.Code != protocol.ErrCodeNotHost || em.TransactionID != "tx-bob" {
			t.Fatalf("non-host record_start share got %+v, want NOT_HOST", em)
		}
		writeRecordShare(t, conns["carol"], methodRecordStart, "tx-carol", "", true)
		em = readError(t, conns["carol"])
		if em.Code != protocol.ErrCodeNotHost {
			t.Fatalf("viewer record_start share got %+v, want NOT_HOST", em)
		}
		if n := len(recordCalls(fake, recordPathStart)); n != 0 {
			t.Fatalf("non-host record_start called startRecord %d times", n)
		}
	})

	t.Run("uplink busy blocks share and share busy blocks uplink", func(t *testing.T) {
		fake, srv, ts, conns := newRecordShareRoom(t)
		alice, bob := conns["alice"], conns["bob"]
		resolveUser(t, ts, "bob", alice, bob, conns["carol"])
		reportState(t, bob, "bob-state", false, false)
		// 先录 bob 的 Uplink。
		// First record bob's Uplink.
		writeRecord(t, alice, methodRecordStart, "tx-uplink", "bob")
		for name, conn := range conns {
			raw := nextFrame(t, conn)
			if name == "alice" {
				expectRecordingFrame(t, raw, "bob", false)
			} else {
				assertNoRecordingFields(t, raw)
			}
		}
		fake.ResetRequests()
		writeRecordShare(t, alice, methodRecordStart, "tx-share-busy", "", true)
		em := readError(t, alice)
		if em.Code != codeRecordingBusy || em.TransactionID != "tx-share-busy" {
			t.Fatalf("record share while uplink recording got %+v, want RECORDING_BUSY", em)
		}
		if reqs := fake.Requests(); len(reqs) != 0 {
			t.Fatalf("busy record share touched the media plane: %+v", reqs)
		}
		if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.RecordingUserID != "bob" || snap.RecordingShare {
			t.Fatalf("snapshot after busy refusal = %+v, want bob uplink recording kept", snap)
		}
		for name, conn := range conns {
			if msgs := collectUntilPong(t, conn, "busy-"+name); len(msgs) != 0 {
				t.Fatalf("%s got frames after busy refusal: %s", name, msgs)
			}
		}

		fake.ResetRequests()
		writeRecord(t, alice, methodRecordStop, "tx-uplink-stop", "bob")
		for _, conn := range conns {
			nextFrame(t, conn)
		}
		// 开始 bob 的共享并录它，再尝试切到 bob 的 Uplink：不能换目标。
		// Start and record bob's share, then try bob's Uplink: the target must
		// not switch.
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		fake.ResetRequests()
		writeRecordShare(t, alice, methodRecordStart, "tx-share-rec", "", true)
		for name, conn := range conns {
			raw := nextFrame(t, conn)
			if name == "alice" {
				expectRecordingFrame(t, raw, "bob", true)
			} else {
				assertNoRecordingFields(t, raw)
			}
		}
		fake.ResetRequests()
		writeRecord(t, alice, methodRecordStart, "tx-uplink-busy", "bob")
		em = readError(t, alice)
		if em.Code != codeRecordingBusy || em.TransactionID != "tx-uplink-busy" {
			t.Fatalf("record uplink while recording share got %+v, want RECORDING_BUSY", em)
		}
		if reqs := fake.Requests(); len(reqs) != 0 {
			t.Fatalf("busy uplink record touched the media plane: %+v", reqs)
		}
		if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.RecordingUserID != "bob" || !snap.RecordingShare {
			t.Fatalf("snapshot after busy refusal = %+v, want bob share recording kept", snap)
		}
		writeRecordShare(t, alice, methodRecordStart, "tx-share-repeat", "", true)
		em = readError(t, alice)
		if em.Code != codeRecordingBusy {
			t.Fatalf("repeat record share got %+v, want RECORDING_BUSY", em)
		}
		for name, conn := range conns {
			if msgs := collectUntilPong(t, conn, "busy2-"+name); len(msgs) != 0 {
				t.Fatalf("%s got frames after busy refusal: %s", name, msgs)
			}
		}
	})
}

func beginShareRecording(t *testing.T, conns map[string]*websocket.Conn, host, target string) {
	t.Helper()
	writeRecordShare(t, conns[host], methodRecordStart, "tx-record-share", "", true)
	for name, conn := range conns {
		raw := nextFrame(t, conn)
		if name == host {
			expectRecordingFrame(t, raw, target, true)
		} else {
			assertNoRecordingFields(t, raw)
		}
	}
}

func assertShareEndedFrame(t *testing.T, raw json.RawMessage, wantPreviewUser string) recordShareFrame {
	t.Helper()
	msg := readRecordShareFrame(t, raw)
	if msg.ShareUserID != "" || msg.ShareResolved {
		t.Errorf("share end frame share = %q/%v, want empty/false: %s", msg.ShareUserID, msg.ShareResolved, raw)
	}
	if strings.Contains(string(raw), `"share_user_id"`) {
		t.Errorf("share end frame still carries share_user_id: %s", raw)
	}
	if msg.RecordingUserID != "" || msg.RecordingShare != nil {
		t.Errorf("share end frame still carries recording fields: %s", raw)
	}
	if wantPreviewUser == "" {
		if strings.Contains(string(raw), `"record_file"`) {
			t.Errorf("unexpected record_file: %s", raw)
		}
	} else {
		if msg.RecordFile == nil {
			t.Errorf("host frame has no record_file: %s", raw)
		} else {
			if msg.RecordFile.UserID != wantPreviewUser {
				t.Errorf("record_file user_id = %q, want %q", msg.RecordFile.UserID, wantPreviewUser)
			}
			if !strings.HasPrefix(msg.RecordFile.URL, "/record/") || strings.Contains(msg.RecordFile.URL, "?") || strings.Contains(msg.RecordFile.URL, "secret") {
				t.Errorf("record_file url = %q, want a safe /record/ token", msg.RecordFile.URL)
			}
		}
		if strings.Contains(string(raw), "test-secret") {
			t.Errorf("host preview frame leaked media secret: %s", raw)
		}
	}
	return msg
}

func requestIndex(t *testing.T, reqs []fakeplane.Request, method, path string, match func(fakeplane.Request) bool) int {
	t.Helper()
	for i, req := range reqs {
		if req.Method == method && req.Path == path && (match == nil || match(req)) {
			return i
		}
	}
	t.Fatalf("no %s %s request in %+v", method, path, reqs)
	return -1
}

func fetchPreviewFile(t *testing.T, ts *httptest.Server, url string) {
	t.Helper()
	resp, err := http.Get(ts.URL + url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", url, resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read preview: %v", err)
	}
	if string(body) != "fake-mp4" {
		t.Fatalf("preview body = %q, want fake-mp4", body)
	}
}

func assertStopRecordBeforeDelete(t *testing.T, fake *fakeplane.Plane, stream, shareTransportID, shareToken string) {
	t.Helper()
	reqs := fake.Requests()
	stopIdx := requestIndex(t, reqs, "POST", recordPathStop, func(req fakeplane.Request) bool {
		return req.Query.Get("stream") == stream
	})
	delIdx := requestIndex(t, reqs, "DELETE", "/index/api/delete_webrtc", func(req fakeplane.Request) bool {
		return req.Query.Get("id") == shareTransportID && req.Query.Get("token") == shareToken
	})
	if stopIdx > delIdx {
		t.Fatalf("stopRecord %s at %d happened after deleting its share transport at %d: %+v", stream, stopIdx, delIdx, reqs)
	}
	stop := reqs[stopIdx]
	assertMediaTuple(t, stop, recordPathStop, stream)
}

func TestShareEndStopsShareRecordingAndHandsPreviewToHost(t *testing.T) {
	shareTransportID, shareToken := "transport-4", "token-4"

	t.Run("sharer self stop", func(t *testing.T) {
		fake, _, ts, conns := newRecordShareRoom(t)
		bob := conns["bob"]
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		beginShareRecording(t, conns, "alice", "bob")
		fake.ResetRequests()

		writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop})
		for name, conn := range conns {
			raw := nextFrame(t, conn)
			if name == "alice" {
				msg := assertShareEndedFrame(t, raw, "bob")
				assertSafeBrowserURL(t, msg.RecordFile.URL)
				fetchPreviewFile(t, ts, msg.RecordFile.URL)
			} else {
				assertShareEndedFrame(t, raw, "")
				assertNoRecordingFields(t, raw)
			}
		}
		assertStopRecordBeforeDelete(t, fake, "bob.share", shareTransportID, shareToken)
		requireSharePreviewToList(t, fake, "bob.share")
	})

	t.Run("host stop relay waits for target share_stop", func(t *testing.T) {
		fake, srv, ts, conns := newRecordShareRoom(t)
		alice, bob, carol := conns["alice"], conns["bob"], conns["carol"]
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		beginShareRecording(t, conns, "alice", "bob")
		fake.ResetRequests()

		writeHostShareStop(t, alice, "tx-host-stop", "bob")
		requireHostShareStopRelay(t, nextFrame(t, bob), "tx-host-stop", "bob")
		if msgs := collectUntilPong(t, alice, "relay-alice"); len(msgs) != 0 {
			t.Fatalf("host_share_stop relay reply = %s, want none", msgs)
		}
		if msgs := collectUntilPong(t, carol, "relay-carol"); len(msgs) != 0 {
			t.Fatalf("host_share_stop relay reached carol: %s", msgs)
		}
		if reqs := fake.Requests(); len(reqs) != 0 {
			t.Fatalf("host_share_stop relay touched media plane: %+v", reqs)
		}
		if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.ShareUserID != "bob" || !snap.RecordingShare || snap.RecordingUserID != "bob" {
			t.Fatalf("snapshot after relay = %+v, want bob share recording intact", snap)
		}

		writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop})
		for name, conn := range conns {
			raw := nextFrame(t, conn)
			if name == "alice" {
				msg := assertShareEndedFrame(t, raw, "bob")
				fetchPreviewFile(t, ts, msg.RecordFile.URL)
			} else {
				assertShareEndedFrame(t, raw, "")
			}
		}
		assertStopRecordBeforeDelete(t, fake, "bob.share", shareTransportID, shareToken)
	})

	t.Run("sharer explicit leave", func(t *testing.T) {
		fake, _, ts, conns := newRecordShareRoom(t)
		alice, bob, carol := conns["alice"], conns["bob"], conns["carol"]
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		beginShareRecording(t, conns, "alice", "bob")
		fake.ResetRequests()

		leaveAndSync(t, bob)
		aliceFrame := assertShareEndedFrame(t, nextFrame(t, alice), "bob")
		if aliceFrame.HostUserID != "alice" {
			t.Fatalf("host after sharer leave = %q, want alice", aliceFrame.HostUserID)
		}
		assertShareEndedFrame(t, nextFrame(t, carol), "")
		assertStopRecordBeforeDelete(t, fake, "bob.share", shareTransportID, shareToken)
		requireSharePreviewToList(t, fake, "bob.share")
		fetchPreviewFile(t, ts, aliceFrame.RecordFile.URL)
	})

	t.Run("sharer socket death", func(t *testing.T) {
		fake, _, ts, conns := newRecordShareRoom(t)
		alice, bob, carol := conns["alice"], conns["bob"], conns["carol"]
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		beginShareRecording(t, conns, "alice", "bob")
		fake.ResetRequests()

		bob.Close()
		aliceFrame := assertShareEndedFrame(t, nextFrame(t, alice), "bob")
		assertShareEndedFrame(t, nextFrame(t, carol), "")
		assertStopRecordBeforeDelete(t, fake, "bob.share", shareTransportID, shareToken)
		requireSharePreviewToList(t, fake, "bob.share")
		fetchPreviewFile(t, ts, aliceFrame.RecordFile.URL)
	})

	t.Run("share ending leaves an uplink recording alone", func(t *testing.T) {
		fake, srv, ts, conns := newRecordShareRoom(t)
		alice, bob := conns["alice"], conns["bob"]
		resolveUser(t, ts, "bob", alice, bob, conns["carol"])
		reportState(t, bob, "bob-state", false, false)
		writeRecord(t, alice, methodRecordStart, "tx-uplink", "bob")
		for _, conn := range conns {
			nextFrame(t, conn)
		}
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		fake.ResetRequests()

		writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop})
		for name, conn := range conns {
			raw := nextFrame(t, conn)
			msg := readRecordShareFrame(t, raw)
			if msg.ShareUserID != "" || msg.ShareResolved {
				t.Errorf("%s frame after share stop still has share: %s", name, raw)
			}
			if name == "alice" {
				if msg.RecordingUserID != "bob" || msg.RecordingShare != nil {
					t.Errorf("uplink recording changed after share stop: %s", raw)
				}
			} else if strings.Contains(string(raw), `"recording_user_id"`) || strings.Contains(string(raw), `"recording_share"`) {
				t.Errorf("%s non-host frame leaked recording fields: %s", name, raw)
			}
		}
		if n := len(recordCalls(fake, recordPathStop)); n != 0 {
			t.Fatalf("share stop stopped the uplink recording: %+v", fake.Requests())
		}
		if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.RecordingUserID != "bob" || snap.RecordingShare {
			t.Fatalf("snapshot after share stop = %+v, want bob uplink still recording", snap)
		}
	})
}

func TestShareRecordingBlocksLeaveAndTransfer(t *testing.T) {
	fake, srv, ts, conns := newRecordShareRoom(t)
	alice, bob := conns["alice"], conns["bob"]
	startShareFor(t, conns, "bob", "tx-share")
	resolveShareFor(t, ts, "bob", conns)
	beginShareRecording(t, conns, "alice", "bob")
	fake.ResetRequests()

	writeMsg(t, alice, map[string]any{"method": protocol.MethodLeave, "transaction_id": "tx-leave"})
	em := readError(t, alice)
	if em.Code != codeLeaveBlocked {
		t.Fatalf("host leave during share recording got %+v, want %s", em, codeLeaveBlocked)
	}
	em = readTransferError(t, alice, "tx-transfer", "carol")
	if em.Code != codeTransferBlocked {
		t.Fatalf("host transfer during share recording got %+v, want %s", em, codeTransferBlocked)
	}
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("blocked leave/transfer touched media plane: %+v", reqs)
	}
	if msgs := collectUntilPong(t, bob, "blocked-bob"); len(msgs) != 0 {
		t.Fatalf("blocked leave/transfer changed bob's view: %s", msgs)
	}
	if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.HostUserID != "alice" || !snap.RecordingShare {
		t.Fatalf("snapshot after blocked actions = %+v, want alice host and share recording", snap)
	}

	// 停录解锁转让，共享本身不受影响。
	// Stopping the recording unlocks transfer; the share itself stays.
	writeRecord(t, alice, methodRecordStop, "tx-rec-stop", "bob")
	for _, conn := range conns {
		nextFrame(t, conn)
	}
	writeMsg(t, alice, map[string]any{
		"method":         methodTransferHost,
		"transaction_id": "tx-transfer-ok",
		"user_id":        "carol",
	})
	for _, conn := range conns {
		raw := nextFrame(t, conn)
		if readRecordShareFrame(t, raw).HostUserID != "carol" {
			t.Fatalf("transfer did not move Host to carol: %s", raw)
		}
	}
}

func TestHostLeaveWhileShareRecordingStopsWithoutPreview(t *testing.T) {
	fake, srv, ts, conns := newRecordShareRoom(t)
	alice, bob, carol := conns["alice"], conns["bob"], conns["carol"]
	startShareFor(t, conns, "bob", "tx-share")
	resolveShareFor(t, ts, "bob", conns)
	beginShareRecording(t, conns, "alice", "bob")

	writeMsg(t, alice, map[string]any{"method": protocol.MethodLeave, "transaction_id": "tx-leave"})
	em := readError(t, alice)
	if em.Code != codeLeaveBlocked {
		t.Fatalf("host leave got %+v, want %s", em, codeLeaveBlocked)
	}
	em = readTransferError(t, alice, "tx-transfer", "carol")
	if em.Code != codeTransferBlocked {
		t.Fatalf("host transfer got %+v, want %s", em, codeTransferBlocked)
	}

	fake.ResetRequests()
	alice.Close()
	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		raw := nextFrame(t, conn)
		msg := readRecordShareFrame(t, raw)
		if msg.HostUserID != "bob" {
			t.Errorf("%s host after alice left = %q, want bob", name, msg.HostUserID)
		}
		if msg.ShareUserID != "bob" || !msg.ShareResolved {
			t.Errorf("%s share after host left = %q/%v, want bob/true kept", name, msg.ShareUserID, msg.ShareResolved)
		}
		if msg.RecordingUserID != "" || msg.RecordingShare != nil || strings.Contains(string(raw), `"record_file"`) {
			t.Errorf("%s host-left frame must clear recording and carry no preview: %s", name, raw)
		}
	}
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("host leave stopRecord calls = %d, want 1: %+v", len(stops), fake.Requests())
	}
	assertMediaTuple(t, stops[0], recordPathStop, "bob.share")
	if lists := fakeplane.Filter(fake.Requests(), "GET", "/index/api/getMP4RecordFile"); len(lists) != 0 {
		t.Fatalf("host leave listed a preview to hand to the next Host: %+v", lists)
	}
	if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.HostUserID != "bob" || snap.RecordingUserID != "" || snap.RecordingShare || snap.ShareUserID != "bob" {
		t.Fatalf("snapshot after host left = %+v", snap)
	}
}

func TestHostLeavingOwnShareRecordingDoesNotHandPreviewToNextHost(t *testing.T) {
	fake, _, ts, conns := newRecordShareRoom(t)
	alice, bob := conns["alice"], conns["bob"]
	startShareFor(t, conns, "alice", "tx-share")
	resolveShareFor(t, ts, "alice", conns)
	beginShareRecording(t, conns, "alice", "alice")
	fake.ResetRequests()

	alice.Close()
	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": conns["carol"]} {
		raw := nextFrame(t, conn)
		msg := readRecordShareFrame(t, raw)
		if msg.HostUserID != "bob" {
			t.Errorf("%s host after alice left = %q, want bob", name, msg.HostUserID)
		}
		if msg.ShareUserID != "" || msg.ShareResolved {
			t.Errorf("%s share after host-sharer left = %q/%v, want empty/false", name, msg.ShareUserID, msg.ShareResolved)
		}
		if msg.RecordingUserID != "" || msg.RecordingShare != nil || strings.Contains(string(raw), `"record_file"`) {
			t.Errorf("%s frame after host-sharer left must clear recording without preview: %s", name, raw)
		}
	}
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 1 {
		t.Fatalf("host-sharer leave stopRecord calls = %d, want 1: %+v", len(stops), fake.Requests())
	}
	assertMediaTuple(t, stops[0], recordPathStop, "alice.share")
	if lists := fakeplane.Filter(fake.Requests(), "GET", "/index/api/getMP4RecordFile"); len(lists) != 0 {
		t.Fatalf("host-sharer leave listed preview: %+v", lists)
	}
}

func TestTakeoverSharerStopsShareRecordingAndHandsPreviewToHost(t *testing.T) {
	t.Run("sharer takeover hands file to remaining Host", func(t *testing.T) {
		fake, srv, ts, conns := newRecordShareRoom(t)
		alice, carol := conns["alice"], conns["carol"]
		startShareFor(t, conns, "bob", "tx-share")
		resolveShareFor(t, ts, "bob", conns)
		beginShareRecording(t, conns, "alice", "bob")
		fake.ResetRequests()

		again, _, againTable := joinAndNegotiateWithTable(t, ts, "room-a", "bob")
		_ = again
		initial := readShareSeatUpdate(t, againTable)
		if initial.ShareUserID != "" || initial.ShareResolved {
			t.Errorf("new bob initial table share = %q/%v, want cleared", initial.ShareUserID, initial.ShareResolved)
		}
		assertNoRecordingFields(t, againTable)

		aliceFrame := assertShareEndedFrame(t, nextFrame(t, alice), "bob")
		fetchPreviewFile(t, ts, aliceFrame.RecordFile.URL)
		assertShareEndedFrame(t, nextFrame(t, carol), "")
		if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.RecordingUserID != "" || snap.RecordingShare || snap.ShareUserID != "" {
			t.Fatalf("snapshot after sharer takeover = %+v", snap)
		}
		assertStopRecordBeforeDelete(t, fake, "bob.share", "transport-4", "token-4")
		requireSharePreviewToList(t, fake, "bob.share")
	})

	t.Run("host sharer takeover hands file to new Host connection", func(t *testing.T) {
		fake, srv, ts, conns := newRecordShareRoom(t)
		bob, carol := conns["bob"], conns["carol"]
		startShareFor(t, conns, "alice", "tx-share")
		resolveShareFor(t, ts, "alice", conns)
		beginShareRecording(t, conns, "alice", "alice")
		fake.ResetRequests()

		_, _, againTable := joinAndNegotiateWithTable(t, ts, "room-a", "alice")
		newHostFrame := readRecordShareFrame(t, againTable)
		if newHostFrame.RecordingUserID != "" || newHostFrame.RecordingShare != nil {
			t.Errorf("new host initial table still carries recording: %s", againTable)
		}
		if newHostFrame.ShareUserID != "" || newHostFrame.ShareResolved {
			t.Errorf("new host initial table share = %q/%v, want cleared", newHostFrame.ShareUserID, newHostFrame.ShareResolved)
		}
		if newHostFrame.RecordFile == nil || newHostFrame.RecordFile.UserID != "alice" {
			t.Fatalf("new host initial table preview = %+v, want alice preview: %s", newHostFrame.RecordFile, againTable)
		}
		fetchPreviewFile(t, ts, newHostFrame.RecordFile.URL)

		assertShareEndedFrame(t, nextFrame(t, bob), "")
		assertShareEndedFrame(t, nextFrame(t, carol), "")
		if snap := srv.rooms.RoomState("room-a"); snap == nil || snap.HostUserID != "alice" || snap.RecordingUserID != "" || snap.ShareUserID != "" {
			t.Fatalf("snapshot after host takeover = %+v", snap)
		}
		assertStopRecordBeforeDelete(t, fake, "alice.share", "transport-4", "token-4")
		requireSharePreviewToList(t, fake, "alice.share")
	})
}

func TestRecordStartRacingShareEndStopsJustStartedShare(t *testing.T) {
	fake, _, ts, conns := newRecordShareRoom(t)
	alice, bob, carol := conns["alice"], conns["bob"], conns["carol"]
	startShareFor(t, conns, "bob", "tx-share")
	resolveShareFor(t, ts, "bob", conns)
	collectUntilPong(t, alice, "pre-race-alice")
	collectUntilPong(t, bob, "pre-race-bob")
	collectUntilPong(t, carol, "pre-race-carol")
	fake.ResetRequests()

	hold := make(chan struct{})
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(hold) }) })
	fake.SetHoldStartRecord(hold)
	writeRecordShare(t, alice, methodRecordStart, "tx-race", "", true)
	waitForRequest(t, fake, "the held share startRecord for bob", func(r fakeplane.Request) bool {
		return r.Method == "POST" && r.Path == recordPathStart && r.Query.Get("stream") == "bob.share"
	})

	writeMsg(t, bob, map[string]any{"method": protocol.MethodShareStop})
	assertShareEndedFrame(t, nextFrame(t, alice), "bob")
	assertShareEndedFrame(t, nextFrame(t, bob), "")
	assertShareEndedFrame(t, nextFrame(t, carol), "")

	release.Do(func() { close(hold) })
	fake.SetHoldStartRecord(nil)
	em := readError(t, alice)
	if em.Code != protocol.ErrCodeZLMError || em.TransactionID != "tx-race" {
		t.Fatalf("racing share end got %+v, want ZLM_ERROR echoing tx-race", em)
	}
	if msgs := collectUntilPong(t, alice, "after-race"); len(msgs) != 0 {
		t.Fatalf("mismatched share start still broadcast %s", msgs)
	}
	stops := recordCalls(fake, recordPathStop)
	if len(stops) != 2 {
		t.Fatalf("stopRecord calls = %d, want 2 (share stop's and the revert's): %+v", len(stops), fake.Requests())
	}
	for _, stop := range stops {
		assertMediaTuple(t, stop, recordPathStop, "bob.share")
	}
	if n := len(recordCalls(fake, recordPathStart)); n != 1 {
		t.Fatalf("startRecord calls = %d, want exactly the original one", n)
	}
	reqs := fake.Requests()
	last := reqs[len(reqs)-1]
	if last.Method != "POST" || last.Path != recordPathStop {
		t.Fatalf("last media call = %s %s, want revert stopRecord", last.Method, last.Path)
	}
}
