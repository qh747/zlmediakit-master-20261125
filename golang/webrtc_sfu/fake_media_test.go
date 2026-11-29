package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// fakeMediaPlane is the in-process fake media plane of the Testing Decisions
// seam 1 (httptest). It records every request it receives and answers per
// knobs. The request log is what the join-transaction tests assert on: what
// was sent, in which order, and (for rollback) what was restored.
type fakeMediaPlane struct {
	t  *testing.T
	ts *httptest.Server

	mu       sync.Mutex
	requests []fakeRequest

	// Negotiate knobs. An empty negotiateID/negotiateToken auto-numbers per
	// call ("transport-N"/"token-N"), so a test can negotiate more than once.
	answerSDP       string // returned verbatim as the answer; empty mirrors the offer body
	negotiateID     string
	negotiateToken  string
	negotiateSeq    int
	negotiateCode   int // non-zero answers {"code":N,"msg":...} instead of a success
	negotiateMsg    string
	negotiateStatus int  // non-zero answers with this bare HTTP status
	dropNegotiate   bool // close the connection without answering (transport failure)

	// Bind knobs: one failure mode consumed per bind call, in order.
	// "" (or exhausted) answers a successful whole-table echo.
	bindFailures []string

	// alreadyPublishingTimes makes the next N negotiates answer the takeover
	// window's rejection — the previous transport of that (app, stream) is
	// still publishing — after which negotiation succeeds.
	alreadyPublishingTimes int
	alreadyPublishingMsg   string

	// dropAnsMLine strips one m-line from the negotiated answer, the codec
	// mismatch shape: the media plane silently drops an m-line and the
	// answer no longer matches the offer's count.
	dropAnsMLine bool

	// Delete knobs: the bare status shape of delete_webrtc.
	deleteStatus int // default 0 → 200 with an empty body
	deleteBody   string

	// getServerConfig knobs, all string values like the media plane's.
	icePort    string // default "0" (ICE disabled)
	externIP   string
	enableTurn string // default "1"

	// Hook-firing knobs (ticket 05). When hookBaseURL is set, handleNegotiate
	// consults the Signaling Service's on_publish gate mid-request the way the
	// real media plane does inside push_plugin, before the transport exists,
	// and refuses to create the transport when the gate denies.
	// hookStreamOverride asks about a different stream than the negotiated
	// one, modelling a publish no Room declares.
	hookBaseURL        string
	hookStreamOverride string
	hookCall           publishHookCall

	// When bindHookBaseURL is set, handleBind consults the Signaling
	// Service's on_sfu_bind gate mid-request the way the real media plane
	// does (WebApi.cpp dispatches the bind with that authorization) and
	// refuses the bind when the gate denies.
	bindHookBaseURL string
	bindHookCall    bindHookCall
}

// publishHookCall records the last on_publish consultation.
type publishHookCall struct {
	app       string
	stream    string
	consulted bool
	allowed   bool
}

// bindHookCall records the last on_sfu_bind consultation.
type bindHookCall struct {
	id        string
	consulted bool
	allowed   bool
}

// fakeRequest is one recorded media-plane call. Query is the parsed query
// string, which is what proves URL-escaped ids and tokens round-trip.
type fakeRequest struct {
	Method string
	Path   string
	Query  url.Values
	Body   string
}

func newFakeMediaPlane(t *testing.T) *fakeMediaPlane {
	t.Helper()
	f := &fakeMediaPlane{
		t:           t,
		icePort:     "0",
		enableTurn:  "1",
		negotiateID: "", // auto-numbered per call
	}
	f.ts = httptest.NewServer(f.handler())
	t.Cleanup(f.ts.Close)
	return f
}

// URL is the media-plane base URL to point the Signaling Service at.
func (f *fakeMediaPlane) URL() string { return f.ts.URL }

// Requests returns a copy of the recorded request log.
func (f *fakeMediaPlane) Requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.requests...)
}

// ResetRequests clears the request log, e.g. after a join so a test can assert
// that a rejected offer produced zero media-plane requests.
func (f *fakeMediaPlane) ResetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

func (f *fakeMediaPlane) record(r *http.Request) fakeRequest {
	body, _ := io.ReadAll(r.Body)
	req := fakeRequest{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: string(body)}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	return req
}

// drop kills the connection without answering, which surfaces at the caller
// as a transport-level failure.
func (f *fakeMediaPlane) drop(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		f.t.Errorf("hijack: %v", err)
		return
	}
	conn.Close()
}

func writeJSON(f *fakeMediaPlane, w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		f.t.Errorf("encode response: %v", err)
	}
}

func (f *fakeMediaPlane) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/index/api/webrtc", f.handleNegotiate)
	mux.HandleFunc("/index/api/webrtc_sfu_bind", f.handleBind)
	mux.HandleFunc("/index/api/delete_webrtc", f.handleDelete)
	mux.HandleFunc("/index/api/getServerConfig", f.handleServerConfig)
	return mux
}

// hookState returns a copy of the recorded publish-hook consultation.
func (f *fakeMediaPlane) hookState() publishHookCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hookCall
}

// firePublishHook consults the Signaling Service's on_publish gate the way the
// real media plane does during negotiation (WebHook.cpp fires the hook inside
// push_plugin before the transport is created). The response is parsed per
// parse_http_response: only HTTP 200 with a JSON body whose code is the
// integer 0 allows the transport; anything else is a rejection.
func (f *fakeMediaPlane) firePublishHook(app, stream string) (allow bool, reason string) {
	body := fmt.Sprintf(`{"app":%q,"stream":%q,"id":"transport-pending","ip":"192.0.2.1","port":40000}`, app, stream)
	resp, err := http.Post(f.hookBaseURL+"/hook/on_publish", "application/json", strings.NewReader(body))
	if err != nil {
		f.t.Errorf("publish hook POST: %v", err)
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
	f.hookCall = publishHookCall{app: app, stream: stream, consulted: true, allowed: allow}
	f.mu.Unlock()
	return allow, reason
}

func (f *fakeMediaPlane) handleNegotiate(w http.ResponseWriter, r *http.Request) {
	req := f.record(r)
	if f.hookBaseURL != "" {
		app, stream := req.Query.Get("app"), req.Query.Get("stream")
		if f.hookStreamOverride != "" {
			stream = f.hookStreamOverride
		}
		if allow, reason := f.firePublishHook(app, stream); !allow {
			// The real media plane turns a hook rejection into the invoker's
			// err and answers the API with {"code":-400,"msg":<err>} — no
			// transport was created.
			writeJSON(f, w, map[string]any{"code": -400, "msg": "[auth failed]: code:-400 msg:" + reason})
			return
		}
	}
	if f.dropNegotiate {
		f.drop(w)
		return
	}
	f.mu.Lock()
	alreadyPublishing := f.alreadyPublishingTimes > 0
	if alreadyPublishing {
		f.alreadyPublishingTimes--
	}
	msg := f.alreadyPublishingMsg
	f.mu.Unlock()
	if alreadyPublishing {
		if msg == "" {
			msg = "the stream is already publishing"
		}
		writeJSON(f, w, map[string]any{"code": -400, "msg": msg})
		return
	}
	if f.negotiateStatus != 0 {
		w.WriteHeader(f.negotiateStatus)
		return
	}
	if f.negotiateCode != 0 {
		writeJSON(f, w, map[string]any{"code": f.negotiateCode, "msg": f.negotiateMsg})
		return
	}
	answer := f.answerSDP
	if answer == "" {
		answer = req.Body // mirror the offer: same m-line count
	}
	if f.dropAnsMLine {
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
	id, token := f.negotiateID, f.negotiateToken
	if id == "" {
		id = fmt.Sprintf("transport-%d", f.negotiateSeq)
	}
	if token == "" {
		token = fmt.Sprintf("token-%d", f.negotiateSeq)
	}
	f.mu.Unlock()
	writeJSON(f, w, map[string]any{
		"code":  0,
		"sdp":   answer,
		"id":    id,
		"type":  "answer",
		"token": token,
	})
}

// bindEcho rows are built from the production bindEcho type (media.go): the
// fake answers the same envelope shape as the real media plane.

// bindHookState returns a copy of the recorded bind-hook consultation.
func (f *fakeMediaPlane) bindHookState() bindHookCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bindHookCall
}

// fireBindHook consults the Signaling Service's on_sfu_bind gate the way the
// real media plane does while applying a bind (WebHook.cpp:858-885). The gate
// answers code zero with the verdict in the err field: a non-empty err denies.
func (f *fakeMediaPlane) fireBindHook(id string) (allow bool, reason string) {
	body := fmt.Sprintf(`{"id":%q,"ip":"192.0.2.1","port":40000}`, id)
	resp, err := http.Post(f.bindHookBaseURL+"/hook/on_sfu_bind", "application/json", strings.NewReader(body))
	if err != nil {
		f.t.Errorf("bind hook POST: %v", err)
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
	f.bindHookCall = bindHookCall{id: id, consulted: true, allowed: allow}
	f.mu.Unlock()
	return allow, reason
}

func (f *fakeMediaPlane) handleBind(w http.ResponseWriter, r *http.Request) {
	req := f.record(r)
	if f.bindHookBaseURL != "" {
		var head struct {
			ID string `json:"id"`
		}
		json.Unmarshal([]byte(req.Body), &head)
		if allow, reason := f.fireBindHook(head.ID); !allow {
			// The real media plane answers a hook denial as
			// {"code":-400,"msg":<err>} (WebApi.cpp:2314-2319).
			writeJSON(f, w, map[string]any{"code": -400, "msg": reason})
			return
		}
	}
	f.mu.Lock()
	mode := ""
	if len(f.bindFailures) > 0 {
		mode = f.bindFailures[0]
		f.bindFailures = f.bindFailures[1:]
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
		writeJSON(f, w, map[string]any{"code": -400, "msg": "unknown video_mid: 99"})
		return
	case "duplicate_mid":
		writeJSON(f, w, map[string]any{"code": -400, "msg": "video_mid used by more than one seat: 2"})
		return
	case "hook_denied":
		writeJSON(f, w, map[string]any{"code": -400, "msg": "denied by on_sfu_bind hook"})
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
		f.t.Errorf("bind body is not valid JSON: %v", err)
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
	writeJSON(f, w, map[string]any{"code": 0, "seats": seats})
}

func (f *fakeMediaPlane) handleDelete(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	// The real endpoint answers bare status codes with plain-text bodies:
	// 200 with an empty body on success.
	if f.deleteStatus != 0 {
		w.WriteHeader(f.deleteStatus)
	}
	io.WriteString(w, f.deleteBody)
}

func (f *fakeMediaPlane) handleServerConfig(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	writeJSON(f, w, map[string]any{
		"code": 0,
		"data": []map[string]string{{
			"rtc.icePort":    f.icePort,
			"rtc.externIP":   f.externIP,
			"rtc.enableTurn": f.enableTurn,
		}},
	})
}

// assertRequest checks the recorded request at index i against the expected
// method and path.
func assertRequest(t *testing.T, req fakeRequest, method, path string) {
	t.Helper()
	if req.Method != method || req.Path != path {
		t.Fatalf("request = %s %s, want %s %s", req.Method, req.Path, method, path)
	}
}

// bodyIsJSON fails unless the request body is JSON equal to want.
func bodyIsJSON(t *testing.T, req fakeRequest, want string) {
	t.Helper()
	jsonEqual(t, []byte(req.Body), want)
}

// trimForCompare removes whitespace differences for raw-body comparisons.
func trimForCompare(s string) string { return strings.TrimSpace(s) }
