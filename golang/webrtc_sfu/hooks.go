package main

import (
	"encoding/json"
	"net/http"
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
// err and msg: err is the business-rejection convention shared with
// on_sfu_bind, msg is what the media plane's "[auth failed]" log line shows.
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
	// Gate verdicts land with their tests in the next slice.
	hookOK(w)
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
	hookOK(w)
}

// handleHookSfuBind authorizes a whole-table bind against the set of binds
// this process currently has in flight.
func (s *server) handleHookSfuBind(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !decodeHookBody(r, &body) || body.ID == "" {
		hookOK(w)
		return
	}
	hookOK(w)
}

// handleHookServerStarted learns that the media plane restarted: every Room
// it knew about is gone with its transports.
func (s *server) handleHookServerStarted(w http.ResponseWriter, r *http.Request) {
	hookOK(w)
}

// handleHookServerKeepalive reports media-plane liveness.
func (s *server) handleHookServerKeepalive(w http.ResponseWriter, r *http.Request) {
	hookOK(w)
}
