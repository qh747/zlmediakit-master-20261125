package sfu

import (
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/logger"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

// 媒体面的三个 hook 端点。媒体面的应答解析器（WebHook.cpp 的
// parse_http_response）只认 HTTP 200 加一个 code 为整数的 JSON 体；其余
// 一律记为 hook 失败并重试。code 为零且体合法就是成功。业务拒绝在每个端点
// 上都用非零整数 code（code != 0）——一条约定走到底。
//
// 意料之外的正文形状在所有端点上都回 code 零而不是报错，媒体面因此不会重
// 试。hook 处理器应答都快：谁也不阻塞在媒体面或 WebSocket 对端上。
// The three media-plane hook endpoints. The media plane's response parser
// (WebHook.cpp parse_http_response) demands HTTP 200 with a JSON body whose
// code is an integer; anything else is logged as a hook failure and retried.
// Code zero with a well-formed body is a success. A business rejection uses
// a non-zero integer code (code != 0) on every endpoint — one convention.
//
// An unexpected body shape is answered with code zero rather than an error on
// every endpoint, so the media plane does not retry. Hook handlers answer
// fast: none of them blocks on the media plane or on a WebSocket peer.

// hookEnvelope 是每个 hook 端点都用的应答体。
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

// hookSecretMatches 比较配置里的 hook secret 和查询参数解码后的值。长度不同
// 直接拒绝。长度相同才做常量时间比较，日志也不记录对方送来的值。
//
// hookSecretMatches compares the configured hook secret with the decoded query
// value. A different length is a rejection. Equal lengths are compared in
// constant time, and the presented value is never logged.
func hookSecretMatches(configured, presented string) bool {
	if len(configured) != len(presented) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(configured), []byte(presented)) == 1
}

// hookLocalOnly 给一个 hook 处理器套上来源闸门。回环（127.0.0.1、::1）直接
// 放行，不看密钥。其他来源只有在 secret 非空、且查询参数 hook_secret 与它
// 一致时放行。没配密钥，或没带、不对，一律 403，状态一点不动。日志只记路径
// 和来源，不记查询串。路由表里每条 hook 路由都套它，新加路由也不会漏。
//
// hookLocalOnly wraps a hook handler with the source gate. Loopback
// (127.0.0.1, ::1) is admitted without looking at the secret. Any other source
// is admitted only when secret is non-empty and the hook_secret query parameter
// matches it. An unset secret, or a missing or wrong one, is 403 and no state
// is touched. The log records the path and the source, not the query string.
// Every hook route in the routing table is wrapped, so a new one cannot be
// added without the gate.
func hookLocalOnly(secret string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isLoopbackRemote(r) {
			next(w, r)
			return
		}
		if secret == "" || !hookSecretMatches(secret, r.URL.Query().Get("hook_secret")) {
			if secret == "" {
				logger.Infof("hook %s refused: remote %s is not loopback", r.URL.Path, r.RemoteAddr)
			} else {
				logger.Infof("hook %s refused: remote %s hook secret rejected", r.URL.Path, r.RemoteAddr)
			}
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

// writeHookJSON 按媒体面期望的信封应答。
// writeHookJSON answers with the envelope as the media plane expects it.
func writeHookJSON(w http.ResponseWriter, env hookEnvelope) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(env)
}

// hookOK 应答一次普通成功：整数 code 为零。
// hookOK answers a plain success: an integer code of zero.
func hookOK(w http.ResponseWriter) {
	writeHookJSON(w, hookEnvelope{Code: 0})
}

// hookDeny 以 code != 0 应答一次业务拒绝。
// hookDeny answers a business rejection with code != 0.
func hookDeny(w http.ResponseWriter, reason string) {
	writeHookJSON(w, hookEnvelope{Code: -400, Msg: reason})
}

// decodeHookBody 把 hook 请求体解析进 dst。媒体面永远发合法 JSON，所以这里
// 失败意味着来了个意料之外的调用方：端点回 code 零，其余什么都不做。
// decodeHookBody parses a hook request body into dst. The media plane always
// sends well-formed JSON, so a failure here means an unexpected caller: the
// endpoint answers code zero and does nothing else.
func decodeHookBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, hookBodyLimit)
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(dst) == nil
}

// handleHookSfuJoin 是入会闸门：媒体面在建传输之前来问它，拒绝不需要回滚
// 任何东西。
// handleHookSfuJoin is the join gate: the media plane consults it before
// creating a transport, so a rejection costs nothing to undo.
func (s *server) handleHookSfuJoin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		App    string `json:"app"`
		Stream string `json:"stream"`
	}
	if !decodeHookBody(w, r, &body) || body.App == "" || body.Stream == "" {
		logger.Infof("hook on_sfu_join ignored: malformed body")
		// 意料之外的正文形状：回 code 零，不触发重试。
		// unexpected body shape: code zero, no retry.
		hookOK(w)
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

// handleHookStreamChanged 接收源的注册/注销事件，驱动 Member 的 Seat 解析状
// 态。状态确实翻转时，把更新后的表推给该 Room 的每个 Member：resolved 标志
// 是客户端渲染占位图的依据，不能靠轮询去等。匹配不到 Seat 的事件、未知的
// Room、或翻到 Seat 本来就有的状态，都不推任何东西。翻转与扇出快照在同一把
// 锁里取，推出去的表恰好是这次翻转产生的状态。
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

// handleHookServerStarted 得知媒体面重启：它知道的每个房间连同房间里的传输
// 都没了。正文是媒体面的整张配置表——任何 JSON 对象都是合法形状；不合法的
// 正文回 code 0，状态一点不动。清房之后，每条还入着会的连接收到一帧
// SERVER_RESTARTED 的 error 并被断开，不再留在一条对着空房间表、再 offer
// 再 join 都会被拒的死连接里。
//
// handleHookServerStarted learns the media plane restarted: every Room it
// knew about is gone with the transports in them. The body is the media
// plane's whole config table — any JSON object is the expected shape; a
// malformed body is answered code zero without touching state. After the
// rooms are cleared, every still-joined connection receives one
// SERVER_RESTARTED error frame and is disconnected, so nobody is left on a
// connection whose offers and joins are all refused against an empty room
// table.
func (s *server) handleHookServerStarted(w http.ResponseWriter, r *http.Request) {
	var body map[string]json.RawMessage
	if decodeHookBody(w, r, &body) {
		s.rooms.Clear()
		s.notifyServerRestart()
		logger.Infof("hook on_server_started: rooms cleared")
	} else {
		logger.Infof("hook on_server_started: ignored")
	}
	hookOK(w)
}

// serverRestartedReason 是 SERVER_RESTARTED 帧带给客户端的原因文案。客户端
// 会把它显示给参会者，写清楚下一步：回到入会屏重新入会。
//
// serverRestartedReason is the reason text the SERVER_RESTARTED frame carries
// to the client. The client shows it to the attendee, so it states the next
// step plainly: go back to the join screen and rejoin.
const serverRestartedReason = "媒体面已重启，请重新入会"

// notifyServerRestart 在清房之后告知每条还入着会的连接：媒体面已重启，它们
// 入会的房间和传输都没了。每条目标连接先收到一帧 SERVER_RESTARTED 的
// error，随后被服务端关闭——关闭是为了让它的读循环退出、走正常清理，把
// joined 清零、摘掉注册，而不是留在注册表里当僵尸。发帧与关闭放在各会话
// 自己的 goroutine 里：hook 的应答不等任何 WebSocket 对端，一个不再读的
// 客户端最多拖住它自己那一次写，拖不住其他会话。快照只在 sessionsMu 里
// 取指针、不碰会话锁：leave 和 takeover 都是先拿会话锁再进注册表，反着拿
// 会死锁。快照之后自己离开的会话由 joinedNow 过滤，不再收这帧。
//
// notifyServerRestart tells every still-joined connection, after the rooms
// were cleared, that the media plane restarted and the Rooms they joined are
// gone with their transports. Each target first receives one SERVER_RESTARTED
// error frame and is then closed by the server — the close is what makes its
// read loop exit and run the normal cleanup, which clears joined and drops
// the registration, instead of leaving a zombie behind in the registry. The
// frame and the close run on each session's own goroutine: the hook answer
// never waits on a WebSocket peer, and a client that stopped reading stalls
// only its own single write, never the other sessions. The snapshot copies
// pointers under sessionsMu and takes no session lock: leave and takeover
// take the session lock before entering the registry, so the reverse order
// would deadlock. A session that leaves on its own after the snapshot is
// filtered out by joinedNow and receives no frame.
func (s *server) notifyServerRestart() {
	s.sessionsMu.Lock()
	targets := make([]*session, 0, len(s.sessions))
	for _, sess := range s.sessions {
		targets = append(targets, sess)
	}
	s.sessionsMu.Unlock()
	for _, sess := range targets {
		if !sess.joinedNow() {
			continue
		}
		go func(sess *session) {
			sess.sendError("", protocol.ErrCodeServerRestarted, serverRestartedReason)
			sess.conn.Close()
		}(sess)
	}
}
