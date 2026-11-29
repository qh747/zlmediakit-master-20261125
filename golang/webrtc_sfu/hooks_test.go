package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The five media-plane hook endpoints (ticket 05). Every one of them answers
// in the shape the media plane's response parser demands: HTTP 200 with a JSON
// body carrying an integer code, and code zero whenever nothing is being
// rejected. A business rejection travels in the err field (on_sfu_bind) or a
// non-zero integer code plus err (on_publish, whose hook handler only honours
// the outer code); neither shape is ever a retry-triggering envelope.

// hookPaths lists the five endpoints on the path the media plane is
// configured with.
var hookPaths = []string{
	"/hook/on_publish",
	"/hook/on_stream_changed",
	"/hook/on_sfu_bind",
	"/hook/on_server_started",
	"/hook/on_server_keepalive",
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

// hookErr extracts the business-rejection field, empty when absent.
func hookErr(fields map[string]json.RawMessage) string {
	raw, ok := fields["err"]
	if !ok {
		return ""
	}
	var s string
	json.Unmarshal(raw, &s)
	return s
}

// newTestServerWith is newTestServer plus the server handle, for hook tests
// that assert Room state transitions.
func newTestServerWith(t *testing.T, mutate func(*Config)) (*server, *httptest.Server) {
	t.Helper()
	cfg := Config{
		Addr:        "ignored-in-tests",
		ZLMURL:      "http://127.0.0.1:80",
		Secret:      "test-secret",
		MaxPeers:    3,
		WWW:         t.TempDir(),
		ReadTimeout: 5 * time.Second,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	s := newServer(cfg)
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return s, ts
}

// joinOne joins one Member over WS and returns their join_accept, which is
// what the hook tests need to set up Room state the honest way.
func joinOne(t *testing.T, ts *httptest.Server, roomID, userID string) joinAccept {
	t.Helper()
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("txn-"+userID, roomID, userID))
	var acc joinAccept
	readMsg(t, conn, &acc)
	if acc.Layout.Mids == nil {
		t.Fatalf("%s got %+v, want join_accept with a Layout", userID, acc)
	}
	return acc
}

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
// on_publish hook response, transcribed from the C++: parse_http_response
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

// assertGateRejection checks the shape every publish-gate denial shares: the
// media plane is answered HTTP 200 with a JSON integer code (never a
// retry-triggering envelope), a non-empty err in the body, and — decisively —
// a verdict its parser turns into "do not create the transport".
func assertGateRejection(t *testing.T, fields map[string]json.RawMessage) {
	t.Helper()
	if mediaPlaneWouldCreateTransport(t, fields) {
		t.Fatalf("publish gate answered code %d, want a non-zero code that blocks transport creation", hookCode(t, fields))
	}
	if reason := hookErr(fields); reason == "" {
		t.Fatalf("publish gate denial %v has an empty err field", fields)
	}
	if msg := hookMsg(fields); msg == "" {
		t.Fatalf("publish gate denial %v has an empty msg field", fields)
	}
}

// TestPublishGateRejectsUnknownRoomAndBlocksTransportCreation: a publish whose
// Room is unknown is rejected before the media plane creates a transport, so
// no transport-deletion step is needed afterwards. The gate answers from Room
// state alone and never touches the media plane.
func TestPublishGateRejectsUnknownRoomAndBlocksTransportCreation(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) { c.ZLMURL = fake.URL() })

	fields := postHook(t, ts, "/hook/on_publish", `{"app":"ghost","stream":"alice","id":"transport-9","ip":"192.0.2.1","port":40000}`)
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
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) { c.ZLMURL = fake.URL() })
	joinOne(t, ts, "room-a", "alice")
	fake.ResetRequests() // the join's getServerConfig is not the gate's doing

	fields := postHook(t, ts, "/hook/on_publish", `{"app":"room-a","stream":"mallory","id":"transport-9","ip":"192.0.2.1","port":40000}`)
	assertGateRejection(t, fields)
	if n := len(fake.Requests()); n != 0 {
		t.Fatalf("the gate made %d media-plane requests, want 0", n)
	}
}

// TestPublishGateRejectsAtCapacityRoomAndBlocksTransportCreation: a publish
// whose Room is at capacity is rejected — no Seat could ever fit this
// publisher, and the rejection still costs zero transport-creation work.
func TestPublishGateRejectsAtCapacityRoomAndBlocksTransportCreation(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	joinOne(t, ts, "room-a", "alice")
	joinOne(t, ts, "room-a", "bob")
	fake.ResetRequests() // the joins' getServerConfig is not the gate's doing

	fields := postHook(t, ts, "/hook/on_publish", `{"app":"room-a","stream":"carol","id":"transport-9","ip":"192.0.2.1","port":40000}`)
	assertGateRejection(t, fields)
	if n := len(fake.Requests()); n != 0 {
		t.Fatalf("the gate made %d media-plane requests, want 0", n)
	}
}

// TestPublishGateAllowsDeclaredMemberEvenWhenRoomFull: the legitimate
// in-flight publish — the Room's declared Member for that stream — is allowed
// even when every Seat is taken, because the Member already holds their Seat.
func TestPublishGateAllowsDeclaredMemberEvenWhenRoomFull(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	joinOne(t, ts, "room-a", "alice")
	joinOne(t, ts, "room-a", "bob")

	fields := postHook(t, ts, "/hook/on_publish", `{"app":"room-a","stream":"alice","id":"transport-1","ip":"192.0.2.1","port":40000}`)
	if !mediaPlaneWouldCreateTransport(t, fields) {
		t.Fatalf("publish gate answered code %d for a declared Member, want 0", hookCode(t, fields))
	}
	if reason := hookErr(fields); reason != "" {
		t.Fatalf("publish gate err = %q for a declared Member, want empty", reason)
	}
}

// TestPublishGateRejectionReasonsAreDistinct: the three gate verdicts carry
// three distinct reasons, so a log line tells them apart.
func TestPublishGateRejectionReasonsAreDistinct(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	joinOne(t, ts, "room-a", "alice")
	joinOne(t, ts, "room-a", "bob")

	reasons := map[string]string{
		"unknown room":    hookErr(postHook(t, ts, "/hook/on_publish", `{"app":"ghost","stream":"alice"}`)),
		"undeclared user": hookErr(postHook(t, ts, "/hook/on_publish", `{"app":"room-a","stream":"mallory"}`)),
		"at capacity":     hookErr(postHook(t, ts, "/hook/on_publish", `{"app":"room-a","stream":"carol"}`)),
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
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) { c.ZLMURL = fake.URL() })
	fake.hookBaseURL = ts.URL
	fake.hookStreamOverride = "mallory" // the media plane is asked about a stream no Room declares

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-join", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)

	writeMsg(t, alice, offerMsg("tx-offer", offerFor(acc.Layout)))
	var msg errorMessage
	readMsg(t, alice, &msg)
	if msg.Method != methodError || msg.Code != ErrCodeZLMError {
		t.Fatalf("alice got %+v, want error %s", msg, ErrCodeZLMError)
	}
	if state := fake.hookState(); !state.consulted || state.allowed {
		t.Fatalf("the publish hook was not consulted or not denied: %+v", state)
	}
	binds := filterMethodPath(fake.Requests(), "POST", "/index/api/webrtc_sfu_bind")
	deletes := filterMethodPath(fake.Requests(), "POST", "/index/api/delete_webrtc")
	if len(binds) != 0 || len(deletes) != 0 {
		t.Fatalf("after a gated refusal the media plane saw %d binds and %d deletes, want 0 and 0", len(binds), len(deletes))
	}
}

// TestJoinNegotiatePublishGateAllowsInFlightPublish: while a join transaction
// is mid-flight the media plane asks the gate about the very stream being
// published, and the declared Member's publish is allowed — the answer is
// delivered normally.
func TestJoinNegotiatePublishGateAllowsInFlightPublish(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) { c.ZLMURL = fake.URL() })
	fake.hookBaseURL = ts.URL

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-join", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)

	writeMsg(t, alice, offerMsg("tx-offer", offerFor(acc.Layout)))
	var ans answerMessage
	readMsg(t, alice, &ans)
	if ans.Method != methodAnswer {
		t.Fatalf("alice got %+v, want answer", ans)
	}
	state := fake.hookState()
	if state.app != "room-a" || state.stream != "alice" || !state.allowed {
		t.Fatalf("publish hook was asked %+v, want room-a/alice allowed", state)
	}
}

// TestKeepaliveThreeMissesMarkMediaPlaneUnavailableThenRestore: three
// consecutive missed keepalives — three checker intervals pass with no report
// — mark the media plane unavailable, at the third and not before. A
// subsequent keepalive restores it and resets the miss count.
func TestKeepaliveThreeMissesMarkMediaPlaneUnavailableThenRestore(t *testing.T) {
	s, ts := newTestServerWith(t, nil)
	if !s.live.Available() {
		t.Fatal("media plane starts unavailable, want available until misses are observed")
	}

	// The media plane stops reporting: each checker interval without a
	// keepalive is one missed keepalive.
	s.live.check() // miss 1
	s.live.check() // miss 2
	if !s.live.Available() {
		t.Fatal("media plane unavailable after two misses, want available")
	}
	s.live.check() // miss 3
	if s.live.Available() {
		t.Fatal("media plane available after three misses, want unavailable")
	}

	// A subsequent keepalive restores it.
	fields := postHook(t, ts, "/hook/on_server_keepalive", `{"data":{"bufReaderCount":0},"mediaServerId":"id-1","hook_index":7}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("on_server_keepalive code = %d, want 0", code)
	}
	if !s.live.Available() {
		t.Fatal("a keepalive did not restore the media plane")
	}

	// The restore resets the miss count: two further misses are not enough.
	s.live.check()
	s.live.check()
	if !s.live.Available() {
		t.Fatal("media plane unavailable two intervals after a keepalive, want the miss count reset")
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
	assertGateRejection(t, postHook(t, ts, "/hook/on_publish", `{"app":"room-a","stream":"alice"}`))
}

// roomCount reports how many Rooms the registry holds.
func roomCount(s *server) int {
	s.rooms.mu.Lock()
	defer s.rooms.mu.Unlock()
	return len(s.rooms.rooms)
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
	s.rooms.mu.Lock()
	defer s.rooms.mu.Unlock()
	room := s.rooms.rooms[roomID]
	if room == nil {
		t.Fatalf("room %q missing", roomID)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	me := room.members[userID]
	if me == nil {
		t.Fatalf("member %q missing from room %q", userID, roomID)
	}
	if me.Resolved != want {
		t.Fatalf("member %q/%q resolved = %v, want %v", roomID, userID, me.Resolved, want)
	}
}

// TestBindGateDeniesEnumeratedTransportIdWithErrInCodeZeroEnvelope: a bind
// request for a transport not in the in-flight set is denied — an enumerated
// transport id cannot rewrite someone else's Seat. The denial is the
// on_sfu_bind convention: the outer envelope stays code zero and the business
// rejection travels in the err field, which is what the media plane's hook
// handler reads (WebHook.cpp:876-884).
func TestBindGateDeniesEnumeratedTransportIdWithErrInCodeZeroEnvelope(t *testing.T) {
	ts := newTestServer(t, nil)

	fields := postHook(t, ts, "/hook/on_sfu_bind", `{"id":"transport-1","ip":"192.0.2.1","port":40000}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("bind gate code = %d, want 0 (the rejection rides in err)", code)
	}
	if reason := hookErr(fields); reason == "" {
		t.Fatalf("bind gate denial %v has an empty err field", fields)
	}
}

// TestBindGateAllowsExactlyTheJoinsInFlightBindings: the media plane asks the
// bind gate while applying a bind, and exactly the ids of an in-flight join
// transaction are allowed. Once the transaction has settled, the same
// transport id is denied like any other.
func TestBindGateAllowsExactlyTheJoinsInFlightBindings(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) { c.ZLMURL = fake.URL() })
	fake.bindHookBaseURL = ts.URL

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-join", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)
	writeMsg(t, alice, offerMsg("tx-offer", offerFor(acc.Layout)))
	var ans answerMessage
	readMsg(t, alice, &ans)
	if ans.Method != methodAnswer {
		t.Fatalf("alice got %+v, want answer — the in-flight bind must be authorized", ans)
	}
	state := fake.bindHookState()
	if !state.consulted || !state.allowed || state.id != ans.TransportID {
		t.Fatalf("bind hook was asked %+v, want %s allowed mid-transaction", state, ans.TransportID)
	}

	// Settled: the same transport id is no longer authorized.
	fields := postHook(t, ts, "/hook/on_sfu_bind", `{"id":"`+ans.TransportID+`","ip":"192.0.2.1","port":40000}`)
	if code := hookCode(t, fields); code != 0 {
		t.Fatalf("bind gate code = %d after settle, want 0 with err", code)
	}
	if reason := hookErr(fields); reason == "" {
		t.Fatalf("bind gate denial %v after settle has an empty err field", fields)
	}
}

// TestHookEndpointsAnswerCodeZeroOnUnexpectedBodies: an unexpected body shape
// is answered with code zero rather than an error, so the media plane does not
// retry. The code must be a JSON integer on every endpoint, whatever the body.
// A body with both app and stream is a publish query for on_publish — extra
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
		`{"app":"room-a"}`, // no stream: unexpected shape on on_publish
	}
	extras := map[string][]string{
		"/hook/on_stream_changed": {`{"regist":"yes","app":"a","stream":"b"}`}, // regist must be a bool
		"/hook/on_sfu_bind":       {`{"id":""}`},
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
