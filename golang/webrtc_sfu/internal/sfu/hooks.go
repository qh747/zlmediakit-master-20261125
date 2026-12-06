package sfu

import (
	"encoding/json"
	"net/http"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
)

// The three media-plane hook endpoints. The media plane's response parser
// (WebHook.cpp parse_http_response) demands HTTP 200 with a JSON body whose
// code is an integer; anything else is logged as a hook failure and retried.
// Code zero with a well-formed body is a success. A business rejection uses
// a non-zero integer code (code != 0) on every endpoint — one convention.
//
// An unexpected body shape is answered with code zero rather than an error on
// every endpoint, so the media plane does not retry. Hook handlers answer
// fast: none of them blocks on the media plane or on a WebSocket peer.

// hookEnvelope is the response body every hook endpoint answers with.
type hookEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg,omitempty"`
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

// hookDeny answers a business rejection with code != 0.
func hookDeny(w http.ResponseWriter, reason string) {
	writeHookJSON(w, hookEnvelope{Code: -400, Msg: reason})
}

// decodeHookBody parses a hook request body into dst. The media plane always
// sends well-formed JSON, so a failure here means an unexpected caller: the
// endpoint answers code zero and does nothing else.
func decodeHookBody(r *http.Request, dst any) bool {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(dst) == nil
}

// handleHookSfuJoin is the join gate: the media plane consults it before
// creating a transport, so a rejection costs nothing to undo.
func (s *server) handleHookSfuJoin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		App    string `json:"app"`
		Stream string `json:"stream"`
	}
	if !decodeHookBody(r, &body) || body.App == "" || body.Stream == "" {
		logger.Infof("hook on_sfu_join ignored: malformed body")
		hookOK(w) // unexpected body shape: code zero, no retry
		return
	}
	if reason := s.rooms.PublishGate(body.App, body.Stream); reason != "" {
		logger.Infof("hook on_sfu_join app %s stream %s: deny %s", body.App, body.Stream, reason)
		hookDeny(w, reason)
		return
	}
	logger.Infof("hook on_sfu_join app %s stream %s: allow", body.App, body.Stream)
	hookOK(w)
}

// handleHookStreamChanged receives source register/deregister events and
// drives the Member's Seat Resolution state. A state that actually flipped
// pushes the updated table to every Member of that Room: the resolved flag is
// what a client renders a placeholder from, so it must not have to poll for
// it. An event that matches no Seat, an unknown Room, or a flip to the state
// the Seat already had pushes nothing. The flip and the fan-out snapshot are
// taken under one lock, so the pushed table is exactly the state the flip
// produced.
func (s *server) handleHookStreamChanged(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Regist *bool  `json:"regist"`
		App    string `json:"app"`
		Stream string `json:"stream"`
	}
	if !decodeHookBody(r, &body) || body.Regist == nil || body.App == "" || body.Stream == "" {
		logger.Infof("hook on_stream_changed ignored: malformed body")
		hookOK(w)
		return
	}
	logger.Infof("hook on_stream_changed app %s stream %s regist %t", body.App, body.Stream, *body.Regist)
	if snap := s.rooms.SetResolution(body.App, body.Stream, *body.Regist); snap != nil {
		s.broadcastSeatUpdate(body.App, snap, "resolution")
	}
	hookOK(w)
}

// handleHookServerStarted learns that the media plane restarted: every Room
// it knew about is gone with its transports. The body is the media plane's
// whole config table — any JSON object is the expected shape; a malformed
// body is answered code zero without touching state.
func (s *server) handleHookServerStarted(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if decodeHookBody(r, &body) {
		s.rooms.Clear()
		logger.Infof("hook on_server_started: rooms cleared")
	} else {
		logger.Infof("hook on_server_started: ignored")
	}
	hookOK(w)
}
