package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// The five media-plane hook endpoints. The media plane's response parser
// (WebHook.cpp parse_http_response) demands HTTP 200 with a JSON body whose
// code is an integer; anything else is logged as a hook failure and retried.
// Code zero with a well-formed body is a success. A business rejection never
// becomes a retry-triggering envelope:
//
//   - on_sfu_bind denies with code zero and a non-empty err field — that is
//     the field its hook handler reads.
//   - on_publish denies with a non-zero integer code plus err and msg — its
//     hook handler only honours the outer code. A non-zero integer code is
//     NOT retried: the retry flag is cleared the moment the code parses as an
//     integer.
//
// An unexpected body shape is answered with code zero rather than an error on
// every endpoint, so the media plane does not retry. Hook handlers answer
// fast: none of them blocks on the media plane or on a WebSocket peer.

// hookEnvelope is the response body every hook endpoint answers with.
type hookEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg,omitempty"`
	Err  string `json:"err,omitempty"`
}

// writeHookJSON answers with the envelope as the media plane expects it.
func writeHookJSON(w http.ResponseWriter, env hookEnvelope) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(env)
}

// hookOK answers a plain success: an integer code of zero.
func hookOK(w http.ResponseWriter) {
	writeHookJSON(w, hookEnvelope{Code: 0})
}

// hookDenyPublish answers an on_publish rejection. The reason rides in both
// err and msg: msg is what the media plane's "[auth failed]" log line shows,
// err is the business-rejection field shared with on_sfu_bind. The code is a
// non-zero integer on purpose: the media plane's on_publish handler (unlike
// on_sfu_bind) only honours the outer code, so code zero would ALLOW the
// publish whatever err says. A non-zero integer code is not a
// retry-triggering envelope: the retry flag is cleared the moment the code
// parses as an integer (WebHook.cpp parse_http_response).
func hookDenyPublish(w http.ResponseWriter, reason string) {
	writeHookJSON(w, hookEnvelope{Code: -400, Msg: reason, Err: reason})
}

// hookDenyBind answers an on_sfu_bind rejection: the outer envelope stays
// code zero and the business rejection travels in err.
func hookDenyBind(w http.ResponseWriter, reason string) {
	writeHookJSON(w, hookEnvelope{Code: 0, Err: reason})
}

// decodeHookBody parses a hook request body into dst. The media plane always
// sends well-formed JSON, so a failure here means an unexpected caller: the
// endpoint answers code zero and does nothing else.
func decodeHookBody(r *http.Request, dst any) bool {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(dst) == nil
}

// publishGate is the on_publish verdict for one (app, stream) pair: an empty
// verdict allows the publish, a non-empty one is the rejection reason. The
// stream name is the user id — the service never produces another. A publish
// is allowed exactly when its stream is the user id of a declared Member of
// that Room; anything else is rejected: an unknown Room, a user the Room never
// declared, or — when the Room has no Seat that could ever fit the publisher —
// a Room at capacity. The verdict is computed from Room state alone, so the
// gate answers fast and never touches the media plane.
func (reg *RoomRegistry) publishGate(app, stream string) string {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[app]
	if room == nil {
		return fmt.Sprintf("unknown room %q", app)
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if room.members[stream] != nil {
		return "" // the Room's declared Member publishing their own stream
	}
	if len(room.members) >= room.maxPeers {
		return fmt.Sprintf("room %q is at capacity", app)
	}
	return fmt.Sprintf("user %q is not a declared member of room %q", stream, app)
}

// handleHookPublish is the publish gate: the media plane consults it before
// creating a transport, so a rejection costs nothing to undo.
func (s *server) handleHookPublish(w http.ResponseWriter, r *http.Request) {
	var body struct {
		App    string `json:"app"`
		Stream string `json:"stream"`
	}
	if !decodeHookBody(r, &body) || body.App == "" || body.Stream == "" {
		hookOK(w) // unexpected body shape: code zero, no retry
		return
	}
	if reason := s.rooms.publishGate(body.App, body.Stream); reason != "" {
		hookDenyPublish(w, reason)
		return
	}
	hookOK(w)
}

// setResolved flips one Member's Seat Resolution state (ADR-0003): true when
// the Occupant's MediaSource has registered, false when it deregisters. A
// stream that matches no Seat in any Room — or an unknown Room — is ignored:
// the event is about media this process never declared. The stream name is
// the user id; the app is the Room id.
func (reg *RoomRegistry) setResolved(app, stream string, resolved bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	room := reg.rooms[app]
	if room == nil {
		return
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	if me := room.members[stream]; me != nil {
		me.Resolved = resolved
	}
}

// handleHookStreamChanged receives source register/deregister events and
// drives the Member's Seat Resolution state.
func (s *server) handleHookStreamChanged(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Regist *bool  `json:"regist"`
		App    string `json:"app"`
		Stream string `json:"stream"`
	}
	if !decodeHookBody(r, &body) || body.Regist == nil || body.App == "" || body.Stream == "" {
		hookOK(w)
		return
	}
	s.rooms.setResolved(body.App, body.Stream, *body.Regist)
	hookOK(w)
}

// handleHookSfuBind authorizes a whole-table bind against the set of binds
// this process currently has in flight. The verdict rides in the err field
// with the outer envelope at code zero: that is the field the media plane's
// hook handler reads (WebHook.cpp:876-884).
func (s *server) handleHookSfuBind(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decodeHookBody(r, &body) || body.ID == "" {
		hookOK(w)
		return
	}
	if !s.binds.InFlight(body.ID) {
		hookDenyBind(w, fmt.Sprintf("bind for transport %q is not in flight", body.ID))
		return
	}
	hookOK(w)
}

// clear drops every Room: a media-plane restart destroyed every transport the
// Rooms were claiming.
func (reg *RoomRegistry) clear() {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	reg.rooms = make(map[string]*Room)
}

// handleHookServerStarted learns that the media plane restarted: every Room
// it knew about is gone with its transports. The body is the media plane's
// whole config table — any JSON object is the expected shape; a malformed
// body is answered code zero without touching state.
func (s *server) handleHookServerStarted(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if decodeHookBody(r, &body) {
		s.rooms.clear()
	}
	hookOK(w)
}

// keepaliveMissLimit is the number of consecutive missed keepalives after
// which the media plane is marked unavailable (spec story 30).
const keepaliveMissLimit = 3

// keepaliveInterval is how often the checker expects an on_server_keepalive:
// the shipped media-plane config reports every alive_interval (10.0 seconds).
const keepaliveInterval = 10 * time.Second

// liveness is the media-plane availability state driven by
// on_server_keepalive. Every checker interval without a report is one missed
// keepalive; three consecutive misses mark the media plane unavailable. A
// subsequent keepalive restores availability and resets the miss count. The
// checker runs once per interval in production (run); tests drive check
// directly, one call per interval.
type liveness struct {
	mu        sync.Mutex
	misses    int
	available bool
}

func newLiveness() *liveness { return &liveness{available: true} }

// note records an on_server_keepalive: the media plane is alive again.
func (l *liveness) note() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.misses = 0
	l.available = true
}

// check advances one checker interval. An interval with no keepalive is a
// missed keepalive; three consecutive misses mark the media plane
// unavailable.
func (l *liveness) check() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.misses++
	if l.misses >= keepaliveMissLimit {
		l.available = false
	}
}

// Available reports whether the media plane is currently considered alive.
func (l *liveness) Available() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.available
}

// run is the production checker loop: one check per keepaliveInterval, for
// the process lifetime. Tests never start it; they drive check directly.
func (l *liveness) run() {
	ticker := time.NewTicker(keepaliveInterval)
	defer ticker.Stop()
	for range ticker.C {
		l.check()
	}
}

// handleHookServerKeepalive reports media-plane liveness. The body is the
// media plane's statistics object; any JSON object is the expected shape. A
// malformed body is answered code zero without counting as a report.
func (s *server) handleHookServerKeepalive(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if decodeHookBody(r, &body) {
		s.live.note()
	}
	hookOK(w)
}
