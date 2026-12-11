package sfu

import (
	"encoding/json"
	"net"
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

// hookBodyLimit 是一条 hook 正文的最大字节数。媒体面自己的 HTTP 服务器把
// maxReqSize（131072）当作请求体的硬上限，真实的 hook 正文远小于这个数；
// 套上同样的上限后，一条超大正文在进解码器之前就被截断，网络里谁也不能
// 再用它把内存打满。
//
// hookBodyLimit is the largest hook body accepted, in bytes. The media plane's
// own HTTP server treats its maxReqSize (131072) as a hard body cap, so a real
// hook body is far smaller; the same cap here cuts an oversized body before it
// reaches the decoder, so nobody on the network can exhaust memory with a
// huge post.
const hookBodyLimit = 131072

// isLoopbackRemote 判断这次请求是不是从本机发起。来源地址不是
// 127.0.0.1 或 ::1 就不是本机。
//
// isLoopbackRemote reports whether the request came from this machine: the
// source address must be 127.0.0.1 or ::1.
func isLoopbackRemote(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// hookLocalOnly 给一个 hook 处理器套上本机来源检查。媒体面的 hook 调用
// 不带任何鉴权凭据，而三个端点都能改房间状态，所以只认同机的媒体面；
// 其他来源一律 403，状态一点不动。路由表里每条 hook 路由都套它，新加
// 路由也不会漏。
//
// hookLocalOnly wraps a hook handler with the loopback-source check. A hook
// call carries no credentials, and every hook endpoint mutates Room state, so
// only the co-located media plane may call them; any other source gets 403 and
// no state is touched. Every hook route in the routing table is wrapped, so a
// new one cannot be added without the gate.
func hookLocalOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackRemote(r) {
			logger.Infof("hook %s refused: remote %s is not loopback", r.URL.Path, r.RemoteAddr)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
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
func decodeHookBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, hookBodyLimit)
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
	if !decodeHookBody(w, r, &body) || body.App == "" || body.Stream == "" {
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
	if !decodeHookBody(w, r, &body) || body.Regist == nil || body.App == "" || body.Stream == "" {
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
	if decodeHookBody(w, r, &body) {
		s.rooms.Clear()
		logger.Infof("hook on_server_started: rooms cleared")
	} else {
		logger.Infof("hook on_server_started: ignored")
	}
	hookOK(w)
}
