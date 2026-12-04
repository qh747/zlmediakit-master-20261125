// Package fakeplane is an in-process fake of the media plane's HTTP API, for
// tests in more than one package. It records every request and answers per
// knobs, so a test can assert what was sent, in which order, and for rollback
// what was restored.
//
// It is deliberately self-contained: it decodes and re-encodes the wire shapes
// rather than importing the client's types, so neither the client under test
// nor any other production package is a compile-time dependency.
package fakeplane

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Plane is the fake media plane: an httptest server plus its request log and
// per-endpoint knobs.
type Plane struct {
	T  *testing.T
	ts *httptest.Server

	mu       sync.Mutex
	requests []Request

	// Negotiate knobs. An empty NegotiateID/NegotiateToken auto-numbers per
	// call ("transport-N"/"token-N"), so a test can negotiate more than once.
	AnswerSDP       string // returned verbatim as the answer; empty mirrors the offer body
	NegotiateID     string
	NegotiateToken  string
	negotiateSeq    int
	NegotiateCode   int // non-zero answers {"code":N,"msg":...} instead of a success
	NegotiateMsg    string
	NegotiateStatus int  // non-zero answers with this bare HTTP status
	DropNegotiate   bool // close the connection without answering (transport failure)

	// Bind knobs: one failure mode consumed per bind call, in order.
	// "" (or exhausted) answers a successful whole-table echo.
	BindFailures []string

	// AlreadyPublishingTimes makes the next N negotiates answer the takeover
	// window's rejection — the previous transport of that (app, stream) is
	// still publishing — after which negotiation succeeds.
	AlreadyPublishingTimes int
	AlreadyPublishingMsg   string

	// DropAnsMLine strips one m-line from the negotiated answer, the codec
	// mismatch shape: the media plane silently drops an m-line and the
	// answer no longer matches the offer's count.
	DropAnsMLine bool

	// Delete knobs: the bare status shape of delete_webrtc.
	DeleteStatus int // default 0 → 200 with an empty body
	DeleteBody   string
	// HoldDelete, when non-nil, blocks the delete handler until the channel
	// is closed. Shutdown tests use it to prove a stuck delete is abandoned
	// at the deadline. Close it before the test returns so the handler exits.
	HoldDelete <-chan struct{}

	// getServerConfig knobs, all string values like the media plane's.
	IcePort    string // default "0" (ICE disabled)
	ExternIP   string
	EnableTurn string // default "1"

	// Record knobs for /index/api/startRecord and /index/api/stopRecord.
	// RecordDisabled answers with a disabled failure. A non-zero RecordCode
	// answers with that code and RecordMsg. Otherwise the call succeeds.
	RecordDisabled bool
	RecordCode     int
	RecordMsg      string

	// Hook-firing knobs. When HookBaseURL is set, negotiate consults the
	// Signaling Service's on_publish gate mid-request the way the real media
	// plane does inside push_plugin, before the transport exists, and refuses
	// to create the transport when the gate denies. HookStreamOverride asks
	// about a different stream than the negotiated one, modelling a publish
	// no Room declares.
	HookBaseURL        string
	HookStreamOverride string
	hookCall           PublishHookCall

	// When BindHookBaseURL is set, bind consults the Signaling Service's
	// on_sfu_bind gate mid-request the way the real media plane does and
	// refuses the bind when the gate denies.
	BindHookBaseURL string
	bindHookCall    BindHookCall
}

// PublishHookCall records the last on_publish consultation.
type PublishHookCall struct {
	App       string
	Stream    string
	Consulted bool
	Allowed   bool
}

// BindHookCall records the last on_sfu_bind consultation.
type BindHookCall struct {
	ID        string
	Consulted bool
	Allowed   bool
}

// Request is one recorded media-plane call. Query is the parsed query string,
// which is what proves URL-escaped ids and tokens round-trip.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Body   string
	Header http.Header
}

// New starts a fake media plane and shuts it down with the test.
func New(t *testing.T) *Plane {
	t.Helper()
	f := &Plane{
		T:          t,
		IcePort:    "0",
		EnableTurn: "1",
	}
	f.ts = httptest.NewServer(f.handler())
	t.Cleanup(f.ts.Close)
	return f
}

// URL is the media-plane base URL to point the Signaling Service at.
func (f *Plane) URL() string { return f.ts.URL }

// Requests returns a copy of the recorded request log.
func (f *Plane) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

// ResetRequests clears the request log, e.g. after a join so a test can assert
// that a rejected offer produced zero media-plane requests.
func (f *Plane) ResetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

// SetAlreadyPublishing sets the takeover-window knob under the fake's lock.
func (f *Plane) SetAlreadyPublishing(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.AlreadyPublishingTimes = n
}

// HookState returns a copy of the recorded publish-hook consultation.
func (f *Plane) HookState() PublishHookCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hookCall
}

// BindHookState returns a copy of the recorded bind-hook consultation.
func (f *Plane) BindHookState() BindHookCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bindHookCall
}

func (f *Plane) record(r *http.Request) Request {
	body, _ := io.ReadAll(r.Body)
	req := Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: string(body), Header: r.Header.Clone()}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	return req
}

// drop kills the connection without answering, which surfaces at the caller
// as a transport-level failure.
func (f *Plane) drop(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		f.T.Errorf("hijack: %v", err)
		return
	}
	conn.Close()
}

func (f *Plane) writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		f.T.Errorf("encode response: %v", err)
	}
}

func (f *Plane) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/index/api/webrtc", f.handleNegotiate)
	mux.HandleFunc("/index/api/webrtc_sfu_bind", f.handleBind)
	mux.HandleFunc("/index/api/delete_webrtc", f.handleDelete)
	mux.HandleFunc("/index/api/getServerConfig", f.handleServerConfig)
	mux.HandleFunc("/index/api/startRecord", f.handleRecord)
	mux.HandleFunc("/index/api/stopRecord", f.handleRecord)
	mux.HandleFunc("/index/api/getMP4RecordFile", f.handleListMP4)
	mux.HandleFunc("/index/api/downloadFile", f.handleDownloadFile)
	return mux
}

// handleRecord records the call and answers the startRecord/stopRecord
// envelope. The request is logged before the refusal, so a disabled recording
// is still visible to the test.
func (f *Plane) handleRecord(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	if f.RecordDisabled {
		f.writeJSON(w, map[string]any{
			"code":   -1,
			"result": false,
			"msg":    "mp4 record disabled",
		})
		return
	}
	if f.RecordCode != 0 {
		msg := f.RecordMsg
		if msg == "" {
			msg = "start record failed"
		}
		f.writeJSON(w, map[string]any{"code": f.RecordCode, "result": false, "msg": msg})
		return
	}
	f.writeJSON(w, map[string]any{"code": 0, "result": true, "msg": "success"})
}

// handleListMP4 records getMP4RecordFile. No period lists the day folder;
// a 10-character period lists the mp4 names in that day. The secret is
// recorded and is not written back into the JSON.
func (f *Plane) handleListMP4(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	q := r.URL.Query()
	period := q.Get("period")
	root := "/data/mp4/" + q.Get("app") + "/" + q.Get("stream") + "/"
	paths := []string{"2020-02-01"}
	if len(period) == 10 {
		root = root + period + "/"
		paths = []string{"12-00-00-0.mp4"}
	}
	f.writeJSON(w, map[string]any{
		"code": 0,
		"data": map[string]any{
			"rootPath": root,
			"paths":    paths,
		},
	})
}

// handleDownloadFile records downloadFile and returns bytes that are not the
// secret and not a filesystem path. A single byte range is answered as 206
// with a total larger than this payload, so a proxy that buffers the body
// and recomputes Content-Range cannot accidentally match.
func (f *Plane) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	const payload = "fake-mp4"
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	if start, end, ok := downloadRange(r.Header.Get("Range"), len(payload)); ok {
		const total = 999
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte(payload[start : end+1]))
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	_, _ = w.Write([]byte(payload))
}

// downloadRange accepts one bytes=start-end range inside payload.
func downloadRange(header string, size int) (start, end int, ok bool) {
	if size <= 0 || !strings.HasPrefix(header, "bytes=") || strings.Contains(header, ",") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(header, "bytes=")
	dash := strings.IndexByte(spec, '-')
	if dash <= 0 || dash == len(spec)-1 {
		return 0, 0, false
	}
	var err error
	start, err = strconv.Atoi(spec[:dash])
	if err != nil {
		return 0, 0, false
	}
	end, err = strconv.Atoi(spec[dash+1:])
	if err != nil || start < 0 || end < start || end >= size {
		return 0, 0, false
	}
	return start, end, true
}

// firePublishHook consults the Signaling Service's on_publish gate the way the
// real media plane does during negotiation (WebHook.cpp fires the hook inside
// push_plugin before the transport is created). The response is parsed per
// parse_http_response: only HTTP 200 with a JSON body whose code is the
// integer 0 allows the transport; anything else is a rejection.
func (f *Plane) firePublishHook(app, stream string) (allow bool, reason string) {
	body := fmt.Sprintf(`{"app":%q,"stream":%q,"id":"transport-pending","ip":"192.0.2.1","port":40000}`, app, stream)
	resp, err := http.Post(f.HookBaseURL+"/hook/on_publish", "application/json", strings.NewReader(body))
	if err != nil {
		f.T.Errorf("publish hook POST: %v", err)
		return false, "hook unreachable"
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Err  string `json:"err"`
	}
	allow = resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &env) == nil && env.Code == 0
	if !allow {
		reason = env.Err
		if reason == "" {
			reason = env.Msg
		}
	}
	f.mu.Lock()
	f.hookCall = PublishHookCall{App: app, Stream: stream, Consulted: true, Allowed: allow}
	f.mu.Unlock()
	return allow, reason
}

func (f *Plane) handleNegotiate(w http.ResponseWriter, r *http.Request) {
	req := f.record(r)
	if f.HookBaseURL != "" {
		app, stream := req.Query.Get("app"), req.Query.Get("stream")
		if f.HookStreamOverride != "" {
			stream = f.HookStreamOverride
		}
		if allow, reason := f.firePublishHook(app, stream); !allow {
			// The real media plane turns a hook rejection into the invoker's
			// err and answers the API with {"code":-400,"msg":<err>} — no
			// transport was created.
			f.writeJSON(w, map[string]any{"code": -400, "msg": "[auth failed]: code:-400 msg:" + reason})
			return
		}
	}
	if f.DropNegotiate {
		f.drop(w)
		return
	}
	f.mu.Lock()
	alreadyPublishing := f.AlreadyPublishingTimes > 0
	if alreadyPublishing {
		f.AlreadyPublishingTimes--
	}
	msg := f.AlreadyPublishingMsg
	f.mu.Unlock()
	if alreadyPublishing {
		if msg == "" {
			msg = "the stream is already publishing"
		}
		f.writeJSON(w, map[string]any{"code": -400, "msg": msg})
		return
	}
	if f.NegotiateStatus != 0 {
		w.WriteHeader(f.NegotiateStatus)
		return
	}
	if f.NegotiateCode != 0 {
		f.writeJSON(w, map[string]any{"code": f.NegotiateCode, "msg": f.NegotiateMsg})
		return
	}
	answer := f.AnswerSDP
	if answer == "" {
		answer = req.Body // mirror the offer: same m-line count
	}
	if f.DropAnsMLine {
		lines := strings.Split(answer, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if strings.HasPrefix(lines[i], "m=") {
				lines = append(lines[:i], lines[i+1:]...)
				break
			}
		}
		answer = strings.Join(lines, "\n")
	}
	f.mu.Lock()
	f.negotiateSeq++
	id, token := f.NegotiateID, f.NegotiateToken
	if id == "" {
		id = fmt.Sprintf("transport-%d", f.negotiateSeq)
	}
	if token == "" {
		token = fmt.Sprintf("token-%d", f.negotiateSeq)
	}
	f.mu.Unlock()
	f.writeJSON(w, map[string]any{
		"code":  0,
		"sdp":   answer,
		"id":    id,
		"type":  "answer",
		"token": token,
	})
}

// fireBindHook consults the Signaling Service's on_sfu_bind gate the way the
// real media plane does while applying a bind (WebHook.cpp:858-885). The gate
// answers code zero with the verdict in the err field: a non-empty err denies.
func (f *Plane) fireBindHook(id string) (allow bool, reason string) {
	body := fmt.Sprintf(`{"id":%q,"ip":"192.0.2.1","port":40000}`, id)
	resp, err := http.Post(f.BindHookBaseURL+"/hook/on_sfu_bind", "application/json", strings.NewReader(body))
	if err != nil {
		f.T.Errorf("bind hook POST: %v", err)
		return false, "hook unreachable"
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		Code int    `json:"code"`
		Err  string `json:"err"`
	}
	allow = resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &env) == nil && env.Code == 0 && env.Err == ""
	if !allow {
		reason = env.Err
	}
	f.mu.Lock()
	f.bindHookCall = BindHookCall{ID: id, Consulted: true, Allowed: allow}
	f.mu.Unlock()
	return allow, reason
}

// bindEcho is one echoed Seat of a successful bind. Declared locally, not
// imported, so the fake does not depend on the client's types.
type bindEcho struct {
	SeatID   string  `json:"seat_id"`
	RTPID    *string `json:"rtp_id"`
	Bound    bool    `json:"bound"`
	Resolved bool    `json:"resolved"`
	Stream   *string `json:"stream"`
}

func (f *Plane) handleBind(w http.ResponseWriter, r *http.Request) {
	req := f.record(r)
	if f.BindHookBaseURL != "" {
		var head struct {
			ID string `json:"id"`
		}
		json.Unmarshal([]byte(req.Body), &head)
		if allow, reason := f.fireBindHook(head.ID); !allow {
			// The real media plane answers a hook denial as
			// {"code":-400,"msg":<err>} (WebApi.cpp:2314-2319).
			f.writeJSON(w, map[string]any{"code": -400, "msg": reason})
			return
		}
	}
	f.mu.Lock()
	mode := ""
	if len(f.BindFailures) > 0 {
		mode = f.BindFailures[0]
		f.BindFailures = f.BindFailures[1:]
	}
	f.mu.Unlock()

	switch mode {
	case "":
	case "drop":
		f.drop(w)
		return
	case "status":
		w.WriteHeader(http.StatusInternalServerError)
		return
	case "unknown_mid":
		f.writeJSON(w, map[string]any{"code": -400, "msg": "unknown video_mid: 99"})
		return
	case "duplicate_mid":
		f.writeJSON(w, map[string]any{"code": -400, "msg": "video_mid used by more than one seat: 2"})
		return
	case "hook_denied":
		f.writeJSON(w, map[string]any{"code": -400, "msg": "denied by on_sfu_bind hook"})
		return
	}

	var in struct {
		ID    string `json:"id"`
		Seats []struct {
			SeatID   string  `json:"seat_id"`
			VideoMid string  `json:"video_mid"`
			AudioMid string  `json:"audio_mid"`
			RTPID    *string `json:"rtp_id"`
			Stream   *string `json:"stream"`
		} `json:"seats"`
	}
	if err := json.Unmarshal([]byte(req.Body), &in); err != nil {
		f.T.Errorf("bind body is not valid JSON: %v", err)
	}
	seats := make([]bindEcho, 0, len(in.Seats))
	for _, s := range in.Seats {
		seats = append(seats, bindEcho{
			SeatID:   s.SeatID,
			RTPID:    s.RTPID,
			Bound:    s.RTPID != nil,
			Resolved: false, // the documented late-publisher state
			Stream:   s.Stream,
		})
	}
	switch mode {
	case "echo_unknown_seat":
		seats = append(seats, bindEcho{SeatID: "99"})
	case "echo_duplicate_seat":
		if len(seats) > 0 {
			seats = append(seats, seats[0])
		}
	}
	f.writeJSON(w, map[string]any{"code": 0, "seats": seats})
}

func (f *Plane) handleDelete(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	f.mu.Lock()
	hold := f.HoldDelete
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	// The real endpoint answers bare status codes with plain-text bodies:
	// 200 with an empty body on success.
	if f.DeleteStatus != 0 {
		w.WriteHeader(f.DeleteStatus)
	}
	io.WriteString(w, f.DeleteBody)
}

func (f *Plane) handleServerConfig(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	f.writeJSON(w, map[string]any{
		"code": 0,
		"data": []map[string]string{{
			"rtc.icePort":    f.IcePort,
			"rtc.externIP":   f.ExternIP,
			"rtc.enableTurn": f.EnableTurn,
		}},
	})
}

// AssertRequest checks the recorded request at index i against the expected
// method and path.
func AssertRequest(t *testing.T, req Request, method, path string) {
	t.Helper()
	if req.Method != method || req.Path != path {
		t.Fatalf("request = %s %s, want %s %s", req.Method, req.Path, method, path)
	}
}

// BodyIsJSON fails unless the request body is JSON equal to want.
func BodyIsJSON(t *testing.T, req Request, want string) {
	t.Helper()
	JSONEqual(t, []byte(req.Body), want)
}

// JSONEqual fails unless got is JSON equal to want.
func JSONEqual(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("message %s is not JSON: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want %q is not JSON: %v", want, err)
	}
	gj, _ := json.Marshal(g)
	wj, _ := json.Marshal(w)
	if string(gj) != string(wj) {
		t.Fatalf("message = %s, want %s", gj, wj)
	}
}

// Filter filters a request log by method and path, preserving arrival order.
func Filter(reqs []Request, method, path string) []Request {
	var out []Request
	for _, r := range reqs {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// Count counts the logged requests with the given method and path.
func Count(reqs []Request, method, path string) int {
	return len(Filter(reqs, method, path))
}

// TrimForCompare removes whitespace differences for raw-body comparisons.
func TrimForCompare(s string) string { return strings.TrimSpace(s) }
