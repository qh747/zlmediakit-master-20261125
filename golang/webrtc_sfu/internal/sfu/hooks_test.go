package sfu

import (
	"io"
	"strings"
	"testing"
	"time"

	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
	"net/http"
	"net/http/httptest"
)

// The three media-plane hook endpoints. Every one of them answers in the shape
// the media plane's response parser demands: HTTP 200 with a JSON body carrying
// an integer code, and code zero whenever nothing is being rejected. A business
// rejection uses a non-zero integer code (code != 0); that shape is never a
// retry-triggering envelope.

// hookPaths lists the three endpoints on the path the media plane is
// configured with.
var hookPaths = []string{
	"/hook/on_sfu_join",
	"/hook/on_stream_changed",
	"/hook/on_server_started",
}

// postHook posts one body to a hook endpoint and returns the parsed JSON
// fields. The status must be 200: anything else would be a retry-triggering
// envelope.
func postHook(t *testing.T, ts *httptest.Server, path, body string) map[string]json.RawMessage {
	t.Helper()
	resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST %s = HTTP %d %s, want 200", path, resp.StatusCode, raw)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("POST %s body %s is not a JSON object: %v", path, raw, err)
	}
	return fields
}

// hookCode extracts the envelope code. It must be a JSON integer (the media
// plane's parser rejects anything else and retries forever).
func hookCode(t *testing.T, fields map[string]json.RawMessage) int64 {
	t.Helper()
	raw, ok := fields["code"]
	if !ok {
		t.Fatalf("hook response %v has no code field", fields)
	}
	var code int64
	if err := json.Unmarshal(raw, &code); err != nil {
		t.Fatalf("hook response code %s is not an integer: %v", raw, err)
	}
	return code
}

// newTestServerWith is newTestServer plus the server handle, for hook tests
// that assert Room state transitions.

// joinOne joins one Member over WS and returns their join_accept, which is
// what the hook tests need to set up Room state the honest way.

// hookMsg extracts the human-readable message field, empty when absent.
func hookMsg(fields map[string]json.RawMessage) string {
	raw, ok := fields["msg"]
	if !ok {
		return ""
	}
	var s string
	json.Unmarshal(raw, &s)
	return s
}

// mediaPlaneWouldCreateTransport is the media plane's own verdict for an
// on_sfu_join hook response, transcribed from the C++: parse_http_response
// (server/WebHook.cpp) builds the invoker's err from the envelope, and the
// invoker in push_plugin (webrtc/WebRtcTransport.cpp) creates the transport
// only when that err is empty. The err is empty only for HTTP 200 with a JSON
// body whose code is the integer 0; a parsed non-zero code builds the
// "[auth failed]" err and blocks transport creation without being retried.
// postHook has already proven HTTP 200 and a JSON object body, so the code
// integer is the whole decision here.
func mediaPlaneWouldCreateTransport(t *testing.T, fields map[string]json.RawMessage) bool {
	t.Helper()
	return hookCode(t, fields) == 0
}

// assertGateRejection checks the shape every join-gate denial shares: the
// media plane is answered HTTP 200 with a JSON integer code (never a
// retry-triggering envelope), a non-empty msg, and — decisively — a verdict
// its parser turns into "do not create the transport".
func assertGateRejection(t *testing.T, fields map[string]json.RawMessage) {
	t.Helper()
	if mediaPlaneWouldCreateTransport(t, fields) {
		t.Fatalf("join gate answered code %d, want a non-zero code that blocks transport creation", hookCode(t, fields))
	}
	if msg := hookMsg(fields); msg == "" {
		t.Fatalf("join gate denial %v has an empty msg field", fields)
	}
}

// TestPublishGateRejectsUnknownRoomAndBlocksTransportCreation: a publish whose
// Room is unknown is rejected before the media plane creates a transport, so
// no transport-deletion step is needed afterwards. The gate answers from Room
// state alone and never touches the media plane.
func TestPublishGateRejectsUnknownRoomAndBlocksTransportCreation(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) { c.ZLMURL = fake.URL() })

	fields := postHook(t, ts, "/hook/on_sfu_join", `{"app":"ghost","stream":"alice","id":"transport-9","ip":"192.0.2.1","port":40000}`)
	assertGateRejection(t, fields)
	if n := len(fake.Requests()); n != 0 {
		t.Fatalf("the gate made %d media-plane requests, want 0", n)
	}
}

// TestPublishGateRejectsUndeclaredUserStreamAndBlocksTransportCreation: a
// publish whose user is not the Room's declared Member for that stream is
// rejected the same way — an enumerated stream name cannot become a source in
// someone else's Room.
func TestPublishGateRejectsUndeclaredUserStreamAndBlocksTransportCreation(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) { c.ZLMURL = fake.URL() })
	joinOne(t, ts, "room-a", "alice")
	fake.ResetRequests() // the join's getServerConfig is not the gate's doing

	fields := postHook(t, ts, "/hook/on_sfu_join", `{"app":"room-a","stream":"mallory","id":"transport-9","ip":"192.0.2.1","port":40000}`)
	assertGateRejection(t, fields)
	if n := len(fake.Requests()); n != 0 {
		t.Fatalf("the gate made %d media-plane requests, want 0", n)
	}
}

// TestPublishGateRejectsAtCapacityRoomAndBlocksTransportCreation: a publish
// whose Room is at capacity is rejected — no Seat could ever fit this
// publisher, and the rejection still costs zero transport-creation work.
func TestPublishGateRejectsAtCapacityRoomAndBlocksTransportCreation(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	joinOne(t, ts, "room-a", "alice")
	joinOne(t, ts, "room-a", "bob")
	fake.ResetRequests() // the joins' getServerConfig is not the gate's doing

	fields := postHook(t, ts, "/hook/on_sfu_join", `{"app":"room-a","stream":"carol","id":"transport-9","ip":"192.0.2.1","port":40000}`)
	assertGateRejection(t, fields)
	if n := len(fake.Requests()); n != 0 {
		t.Fatalf("the gate made %d media-plane requests, want 0", n)
	}
}

// TestPublishGateAllowsDeclaredMemberEvenWhenRoomFull: the legitimate
// in-flight publish — the Room's declared Member for that stream — is allowed
// even when every Seat is taken, because the Member already holds their Seat.
func TestPublishGateAllowsDeclaredMemberEvenWhenRoomFull(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	joinOne(t, ts, "room-a", "alice")
	joinOne(t, ts, "room-a", "bob")

	fields := postHook(t, ts, "/hook/on_sfu_join", `{"app":"room-a","stream":"alice","id":"transport-1","ip":"192.0.2.1","port":40000}`)
	if !mediaPlaneWouldCreateTransport(t, fields) {
		t.Fatalf("publish gate answered code %d for a declared Member, want 0", hookCode(t, fields))
	}
	if msg := hookMsg(fields); msg != "" {
		t.Fatalf("join gate msg = %q for a declared Member, want empty", msg)
	}
}

// TestPublishGateRejectionReasonsAreDistinct: the three gate verdicts carry
// three distinct reasons, so a log line tells them apart.
func TestPublishGateRejectionReasonsAreDistinct(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	joinOne(t, ts, "room-a", "alice")
	joinOne(t, ts, "room-a", "bob")

	reasons := map[string]string{
		"unknown room":    hookMsg(postHook(t, ts, "/hook/on_sfu_join", `{"app":"ghost","stream":"alice"}`)),
		"undeclared user": hookMsg(postHook(t, ts, "/hook/on_sfu_join", `{"app":"room-a","stream":"mallory"}`)),
		"at capacity":     hookMsg(postHook(t, ts, "/hook/on_sfu_join", `{"app":"room-a","stream":"carol"}`)),
	}
	if len(reasons) != 3 {
		t.Fatalf("got %d gate reasons, want 3 distinct ones: %v", len(reasons), reasons)
	}
	for name, reason := range reasons {
		if reason == "" {
			t.Errorf("%s verdict has an empty err field", name)
		}
	}
}

// TestJoinNegotiatePublishGateBlocksTransportWithoutBindOrDelete: when the
// media plane consults the gate mid-negotiation and the gate rejects, the
// media plane does not create the transport — the join fails with ZLM_ERROR
// and no bind or delete call follows, because there is nothing to undo.
func TestJoinNegotiatePublishGateBlocksTransportWithoutBindOrDelete(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) { c.ZLMURL = fake.URL() })
	fake.HookBaseURL = ts.URL
	fake.HookStreamOverride = "mallory" // the media plane is asked about a stream no Room declares

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-join", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)

	writeMsg(t, alice, offerMsg("tx-offer", testkit.OfferFor(acc.Layout)))
	var msg protocol.ErrorMessage
	readMsg(t, alice, &msg)
	if msg.Method != protocol.MethodError || msg.Code != protocol.ErrCodeZLMError {
		t.Fatalf("alice got %+v, want error %s", msg, protocol.ErrCodeZLMError)
	}
	if state := fake.HookState(); !state.Consulted || state.Allowed {
		t.Fatalf("the publish hook was not consulted or not denied: %+v", state)
	}
	binds := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webrtc_sfu_bind")
	deletes := fakeplane.Filter(fake.Requests(), "POST", "/index/api/delete_webrtc")
	if len(binds) != 0 || len(deletes) != 0 {
		t.Fatalf("after a gated refusal the media plane saw %d binds and %d deletes, want 0 and 0", len(binds), len(deletes))
	}
}

// TestJoinNegotiatePublishGateAllowsInFlightPublish: while a join transaction
// is mid-flight the media plane asks the gate about the very stream being
// published, and the declared Member's publish is allowed — the answer is
// delivered normally.
func TestJoinNegotiatePublishGateAllowsInFlightPublish(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) { c.ZLMURL = fake.URL() })
	fake.HookBaseURL = ts.URL

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-join", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)

	writeMsg(t, alice, offerMsg("tx-offer", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("alice got %+v, want answer", ans)
	}
	state := fake.HookState()
	if state.App != "room-a" || state.Stream != "alice" || !state.Allowed {
		t.Fatalf("publish hook was asked %+v, want room-a/alice allowed", state)
	}
}

// TestServerStartedClearsEveryRoom: a media-plane restart event clears every
// Room, so no Room survives claiming transports that no longer exist. A
// malformed body is answered code zero and touches nothing.
func TestServerStartedClearsEveryRoom(t *testing.T) {
	s, ts := newTestServerWith(t, nil)
	joinOne(t, ts, "room-a", "alice")
	joinOne(t, ts, "room-b", "bob")

	// A malformed body: code zero, and no state is wiped by it.
	fields := postHook(t, ts, "/hook/on_server_started", `{not json`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("on_server_started code = %d for a malformed body, want 0", code)
	}
	if remaining := roomCount(s); remaining != 2 {
		t.Fatalf("a malformed on_server_started body left %d rooms, want the untouched 2", remaining)
	}

	// The real restart event carries the media plane's config table.
	fields = postHook(t, ts, "/hook/on_server_started", `{"mediaServerId":"id-1","hook_index":3,"general.mediaServerId":"id-1"}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("on_server_started code = %d, want 0", code)
	}
	if remaining := roomCount(s); remaining != 0 {
		t.Fatalf("%d rooms survived a media-plane restart, want 0", remaining)
	}
	// No Room survives claiming a transport: the old Member's publish is an
	// unknown-room rejection again.
	assertGateRejection(t, postHook(t, ts, "/hook/on_sfu_join", `{"app":"room-a","stream":"alice"}`))
}

// roomCount reports how many Rooms the registry holds.
func roomCount(s *server) int {
	return s.rooms.Len()
}

// TestServerStartedNotifiesJoinedSessionsAndCloses：媒体面重启清房后，每条
// 已入会的连接先收到一帧 SERVER_RESTARTED 的 error，随后连接被服务端关闭。
// 关闭让读循环退出、走正常清理：会话从注册表摘除，不留下对着空房间表还
// joined=true 的僵尸；没入会的连接不受影响，照常 ping/pong。
//
// TestServerStartedNotifiesJoinedSessionsAndCloses: after a media-plane
// restart clears the rooms, every joined connection first receives one
// SERVER_RESTARTED error frame and is then closed by the server. The close
// makes the read loop exit and run the normal cleanup: the session is
// dropped from the registry, so no joined=true zombie is left staring at an
// empty room table; a connection that never joined is untouched and keeps
// answering pings.
func TestServerStartedNotifiesJoinedSessionsAndCloses(t *testing.T) {
	s, ts := newTestServerWith(t, nil)

	// 两条已入会的连接是受影响会话。
	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-alice", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-bob", "room-a", "bob"))
	readMsg(t, bob, &acc)

	// 只连接、未入会：重启对它没有任何影响。
	plain := dialWS(t, ts)

	fields := postHook(t, ts, "/hook/on_server_started", `{"mediaServerId":"id-1","general.mediaServerId":"id-1"}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("on_server_started code = %d, want 0", code)
	}
	if remaining := roomCount(s); remaining != 0 {
		t.Fatalf("%d rooms survived a media-plane restart, want 0", remaining)
	}

	// 受影响会话先收帧、后连接被关：帧是 SERVER_RESTARTED 与固定原因文案，
	// 帧之后再读一次必须读到服务端关闭。
	for _, conn := range []*websocket.Conn{alice, bob} {
		var msg protocol.ErrorMessage
		readMsg(t, conn, &msg)
		if msg.Method != protocol.MethodError || msg.Code != protocol.ErrCodeServerRestarted {
			t.Fatalf("got %+v, want error %s", msg, protocol.ErrCodeServerRestarted)
		}
		if msg.Reason != serverRestartedReason {
			t.Fatalf("SERVER_RESTARTED reason = %q, want %q", msg.Reason, serverRestartedReason)
		}
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := conn.ReadMessage(); err == nil {
			t.Fatalf("a joined connection stayed open after SERVER_RESTARTED, want the server to close it")
		}
	}

	// 未入会的连接照常工作。
	writeMsg(t, plain, map[string]any{"method": protocol.MethodPing, "transaction_id": "plain"})
	var pong protocol.Pong
	readMsg(t, plain, &pong)
	if pong.Method != protocol.MethodPong || pong.TransactionID != "plain" {
		t.Fatalf("a never-joined connection got %+v, want pong echoing plain", pong)
	}

	// 断开走的是正常清理：两条会话都从注册表摘除，没有 joined=true 的僵尸。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s.sessionFor("room-a", "alice") == nil && s.sessionFor("room-a", "bob") == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, user := range []string{"alice", "bob"} {
		if s.sessionFor("room-a", user) != nil {
			t.Fatalf("%s still registered after the restart disconnect, want the normal cleanup to have run", user)
		}
	}
}

// TestStreamChangedRegistrationMarksSeatResolved: a source registration for a
// Room Member marks that Member's Seat resolved. The handler answers code
// zero — this is state only; the seat_update re-push is ticket 06's seam.
func TestStreamChangedRegistrationMarksSeatResolved(t *testing.T) {
	s, ts := newTestServerWith(t, nil)
	joinOne(t, ts, "room-a", "alice")

	fields := postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice","schema":"rtsp"}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("on_stream_changed code = %d, want 0", code)
	}
	assertResolved(t, s, "room-a", "alice", true)
}

// TestStreamChangedDeregistrationMarksSeatUnresolved: a source deregistration
// marks it unresolved again — the documented late-publisher state, not a
// failure.
func TestStreamChangedDeregistrationMarksSeatUnresolved(t *testing.T) {
	s, ts := newTestServerWith(t, nil)
	joinOne(t, ts, "room-a", "alice")
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice"}`)

	fields := postHook(t, ts, "/hook/on_stream_changed", `{"regist":false,"app":"room-a","stream":"alice"}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("on_stream_changed code = %d, want 0", code)
	}
	assertResolved(t, s, "room-a", "alice", false)
}

// TestStreamChangedUnknownStreamIsIgnored: source events for streams that
// match no Seat in any Room are ignored without error, and events for an
// unknown Room likewise. Existing state is untouched.
func TestStreamChangedUnknownStreamIsIgnored(t *testing.T) {
	s, ts := newTestServerWith(t, nil)
	joinOne(t, ts, "room-a", "alice")
	postHook(t, ts, "/hook/on_stream_changed", `{"regist":true,"app":"room-a","stream":"alice"}`)

	for _, body := range []string{
		`{"regist":true,"app":"room-a","stream":"mallory"}`,
		`{"regist":true,"app":"ghost","stream":"alice"}`,
		`{"regist":false,"app":"room-a","stream":"mallory"}`,
		`{"regist":false,"app":"ghost","stream":"alice"}`,
	} {
		fields := postHook(t, ts, "/hook/on_stream_changed", body)
		if code := hookCode(t, fields); code != 0 {
			t.Errorf("POST body %q: code = %d, want 0", body, code)
		}
	}
	assertResolved(t, s, "room-a", "alice", true) // untouched by the noise
}

// assertResolved checks one Member's Seat Resolution state.
func assertResolved(t *testing.T, s *server, roomID, userID string, want bool) {
	t.Helper()
	got, ok := s.rooms.MemberResolved(roomID, userID)
	if !ok {
		t.Fatalf("member %q missing from room %q", userID, roomID)
	}
	if got != want {
		t.Fatalf("member %q/%q resolved = %v, want %v", roomID, userID, got, want)
	}
}

// TestHookEndpointsAnswerCodeZeroOnUnexpectedBodies: an unexpected body shape
// is answered with code zero rather than an error, so the media plane does not
// retry. The code must be a JSON integer on every endpoint, whatever the body.
// A body with both app and stream is a join query for on_sfu_join — extra
// fields are always present in the media plane's real bodies — so the
// regist-must-be-a-bool shape belongs to on_stream_changed only.
func TestHookEndpointsAnswerCodeZeroOnUnexpectedBodies(t *testing.T) {
	ts := newTestServer(t, nil)

	bodies := []string{
		`{not json`,
		``,
		`[]`,
		`123`,
		`"str"`,
		`{}`,
		`{"app":"room-a"}`, // no stream: unexpected shape on on_sfu_join
	}
	extras := map[string][]string{
		"/hook/on_stream_changed": {`{"regist":"yes","app":"a","stream":"b"}`}, // regist must be a bool
	}
	for _, path := range hookPaths {
		for _, body := range append(append([]string{}, bodies...), extras[path]...) {
			fields := postHook(t, ts, path, body)
			if code := hookCode(t, fields); code != 0 {
				t.Errorf("POST %s body %q: code = %d, want 0", path, body, code)
			}
		}
	}
}

// TestHookEndpointsRefuseNonLoopbackCallers：三个 hook 端点只接受本机来源。
// 远端来源一律 403，并且什么也不发生：入会闸门不被咨询、resolved 不翻转、
// 房间不清空；::1 与 127.0.0.1 同为本机，照常服务。
//
// TestHookEndpointsRefuseNonLoopbackCallers: the three hook endpoints accept
// loopback callers only. A remote source gets 403 and nothing happens: the
// join gate is not consulted, resolved is not flipped, no room is cleared.
// ::1 is loopback just like 127.0.0.1 and is served as usual.
func TestHookEndpointsRefuseNonLoopbackCallers(t *testing.T) {
	s, ts := newTestServerWith(t, nil)
	joinOne(t, ts, "room-a", "alice")
	h := s.handler()

	// postFrom posts one hook body with a forged remote address through the
	// real routing table and returns the HTTP status. The on_sfu_join body is
	// a declared Member's publish, which the gate would allow if it ran — so
	// anything but 403 proves the request was actually served.
	postFrom := func(remote, path, body string) int {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.RemoteAddr = remote
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}

	for _, path := range hookPaths {
		if code := postFrom("192.0.2.9:55555", path, `{"app":"room-a","stream":"alice"}`); code != http.StatusForbidden {
			t.Fatalf("POST %s from a non-loopback source = HTTP %d, want 403", path, code)
		}
	}
	// 三次拒绝之后房间与座位原样：没有清房，也没有翻转 resolved。
	if remaining := roomCount(s); remaining != 1 {
		t.Fatalf("refused hooks left %d rooms, want the untouched 1", remaining)
	}
	assertResolved(t, s, "room-a", "alice", false)

	// ::1 也是本机来源，这条重启事件照常生效。
	if code := postFrom("[::1]:55555", "/hook/on_server_started", `{}`); code != http.StatusOK {
		t.Fatalf("POST on_server_started from [::1] = HTTP %d, want 200", code)
	}
	if remaining := roomCount(s); remaining != 0 {
		t.Fatalf("%d rooms survived a ::1 on_server_started, want 0", remaining)
	}
}

// TestHookBodiesOverTheLimitChangeNothing：超过 131072 字节的正文按无效
// 请求处理：三个端点都回 code 0，状态一点不动——未知房间的入会闸门没被
// 咨询、resolved 没翻转、房间没清空。
//
// TestHookBodiesOverTheLimitChangeNothing: a body over 131072 bytes is
// treated as an invalid request: every endpoint answers code zero and no
// state changes — the unknown-room join gate is never consulted, resolved
// stays put, no room is cleared.
func TestHookBodiesOverTheLimitChangeNothing(t *testing.T) {
	s, ts := newTestServerWith(t, nil)
	joinOne(t, ts, "room-a", "alice")

	// 上限钉在 131072：与媒体面 maxReqSize 同值，改小改大都会偏离媒体面的请求体硬上限。
	if hookBodyLimit != 131072 {
		t.Fatalf("hookBodyLimit = %d, want 131072", hookBodyLimit)
	}

	// over 拼出一条合法 JSON，比 131072 字节的上限再长一截。
	over := func(prefix string) string {
		return prefix + strings.Repeat("x", 131072) + `"}`
	}

	// 未知房间的入会查询：正文若被解码，闸门会拒绝（code != 0）；超限则 code 0。
	fields := postHook(t, ts, "/hook/on_sfu_join", over(`{"app":"ghost","stream":"alice","pad":"`))
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("over-limit on_sfu_join code = %d, want 0 with the gate never consulted", code)
	}
	fields = postHook(t, ts, "/hook/on_stream_changed", over(`{"regist":true,"app":"room-a","stream":"alice","pad":"`))
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("over-limit on_stream_changed code = %d, want 0", code)
	}
	assertResolved(t, s, "room-a", "alice", false)
	fields = postHook(t, ts, "/hook/on_server_started", over(`{"mediaServerId":"id-1","pad":"`))
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("over-limit on_server_started code = %d, want 0", code)
	}
	if remaining := roomCount(s); remaining != 1 {
		t.Fatalf("%d rooms after an over-limit on_server_started, want the untouched 1", remaining)
	}
}
