// Package fakeplane 是媒体面 HTTP API 的进程内假实现，供多个包的测试共用。
// 它记录每个请求并按旋钮应答，测试因此能断言发了什么、按什么顺序发、回滚
// 时还原了什么。
//
// 它刻意自足：线上形状自己解码再编码，不 import 客户端的类型，被测客户端
// 与任何生产包都不成为它的编译期依赖。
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

// Plane 是假媒体面：一个 httptest 服务，加上请求日志和按端点分的旋钮。
// Plane is the fake media plane: an httptest server plus its request log and
// per-endpoint knobs.
type Plane struct {
	T  *testing.T
	ts *httptest.Server

	mu       sync.Mutex
	requests []Request

	// negotiate 旋钮。NegotiateID/NegotiateToken 为空时按调用自动编号
	// （"transport-N"/"token-N"），测试可以多次协商。
	// Negotiate knobs. An empty NegotiateID/NegotiateToken auto-numbers per
	// call ("transport-N"/"token-N"), so a test can negotiate more than once.
	// 原样作为 answer 返回；为空时镜像 offer 请求体。
	// returned verbatim as the answer; empty mirrors the offer body.
	AnswerSDP      string
	NegotiateID    string
	NegotiateToken string
	negotiateSeq   int
	// 非零时按 {"code":N,"msg":…} 应答，而不是成功。
	// non-zero answers {"code":N,"msg":...} instead of a success.
	NegotiateCode int
	NegotiateMsg  string
	// 非零时直接回这个裸 HTTP 状态码。
	// non-zero answers with this bare HTTP status.
	NegotiateStatus int
	// 不应答直接断连（传输层失败）。
	// close the connection without answering (transport failure).
	DropNegotiate bool

	// bind 旋钮：每次 bind 调用按顺序消耗一种失败形态。空串（或耗尽）时
	// 应答成功的整表回显。
	// Bind knobs: one failure mode consumed per bind call, in order.
	// "" (or exhausted) answers a successful whole-table echo.
	BindFailures []string

	// AlreadyPublishingTimes 让接下来 N 次 negotiate 应答接管窗口期的拒绝
	// ——该 (app, stream) 的旧传输仍在发布——之后协商恢复正常成功。
	// AlreadyPublishingTimes makes the next N negotiates answer the takeover
	// window's rejection — the previous transport of that (app, stream) is
	// still publishing — after which negotiation succeeds.
	AlreadyPublishingTimes int
	AlreadyPublishingMsg   string

	// DropAnsMLine 从协商 answer 里抽掉一条 m-line，模拟编解码不匹配的
	// 形态：媒体面悄悄少了一条 m-line，answer 的条数对不上 offer。
	// DropAnsMLine strips one m-line from the negotiated answer, the codec
	// mismatch shape: the media plane silently drops an m-line and the
	// answer no longer matches the offer's count.
	DropAnsMLine bool

	// delete 旋钮：delete_webrtc 的裸状态码形态。
	// Delete knobs: the bare status shape of delete_webrtc.
	// 默认 0，即 200 加空体。
	// default 0 → 200 with an empty body.
	DeleteStatus int
	DeleteBody   string
	// HoldDelete 不为 nil 时，delete 处理器记完请求就停在该通道上，直到通道
	// 关闭。退出测试用它证明卡死的 delete 会在截止时刻被放弃。测试返回前
	// 必须关闭通道，让处理器退出。
	// HoldDelete, when non-nil, blocks the delete handler until the channel
	// is closed. Shutdown tests use it to prove a stuck delete is abandoned
	// at the deadline. Close it before the test returns so the handler exits.
	HoldDelete <-chan struct{}

	// HoldNegotiate 不为 nil 时，negotiate 处理器记完请求就停在该通道上，直到
	// 通道关闭。takeover 交错测试用它把一条 offer 按在媒体面里，等另一条连接
	// 完成接管后再放行。测试返回前必须关闭通道，让处理器退出。
	// HoldNegotiate, when non-nil, blocks the negotiate handler after the
	// request is recorded, until the channel is closed. Takeover-interleave
	// tests use it to hold one session's offer inside the media plane while
	// another connection takes over. Close it before the test returns so the
	// handler exits.
	HoldNegotiate <-chan struct{}
	// holdNegotiateStream/holdNegotiateOnce 让闸门只拦某条流的第一次协商：
	// 共享交错测试按住旧共享的协商，同时让新共享的协商照常通过。
	// holdNegotiateStream/holdNegotiateOnce narrow the gate to the first
	// negotiate for one stream, so a share-interleave test can hold an old
	// share's negotiation while a new share passes.
	holdNegotiateStream string
	holdNegotiateOnce   bool
	// holdBind/holdBindID/holdBindOnce 同理，只把某一传输的第一次 bind 按在
	// 媒体面里，用来构造「旧共享已经写了一些整表，随后被接管」的窗口。
	// Likewise holdBind/holdBindID/holdBindOnce hold the first bind for one
	// transport, opening the window where an old share has written some tables
	// and is then displaced by a takeover.
	holdBind     <-chan struct{}
	holdBindID   string
	holdBindOnce bool

	// HoldAll 不为 nil 时，所有端点记完请求就停在该通道上，直到通道关闭：
	// 模拟「接受连接、收下请求、不回包」的卡死媒体面。超时测试用它断言
	// 调用在预算内失败，而不是把调用方挂死。测试返回前必须关闭通道，
	// 让处理器退出。
	// HoldAll, when non-nil, makes every handler stop on the channel after
	// the request is recorded, until the channel closes: a wedged media plane
	// that accepts connections and never answers. Timeout tests use it to
	// assert a call fails within its budget instead of hanging the caller.
	// Close it before the test returns so the handlers exit.
	HoldAll <-chan struct{}

	// getServerConfig 旋钮，全部是与媒体面一致的字符串值。
	// getServerConfig knobs, all string values like the media plane's.
	// 默认 "0"（ICE 关闭）。
	// default "0" (ICE disabled).
	IcePort  string
	ExternIP string
	// 默认 "1"。
	// default "1".
	EnableTurn string

	// /index/api/startRecord 与 /index/api/stopRecord 的旋钮。
	// RecordDisabled 按录制不可用应答；RecordCode 非零时按该 code 加
	// RecordMsg 应答；其余情况调用成功。
	// Record knobs for /index/api/startRecord and /index/api/stopRecord.
	// RecordDisabled answers with a disabled failure. A non-zero RecordCode
	// answers with that code and RecordMsg. Otherwise the call succeeds.
	RecordDisabled bool
	RecordCode     int
	RecordMsg      string

	// HoldStartRecord 不为 nil 时，startRecord 处理器记完请求就停在该通道上，
	// 直到通道关闭；stopRecord 不受影响。起录交错测试用它把 Host 的
	// startRecord 按在媒体面里，等目标的离开在信令侧清掉录制槽后再放行，
	// 让这次起录的成功落在失配状态之后。测试返回前必须关闭通道，让处理器
	// 退出。
	// HoldStartRecord, when non-nil, blocks the startRecord handler after the
	// request is recorded, until the channel is closed; stopRecord is not
	// affected. Record-start interleave tests use it to hold the Host's
	// startRecord inside the media plane while the target's leave clears the
	// recording slot on the signaling side, so the start's success lands onto a
	// state that no longer matches. Close it before the test returns so the
	// handler exits.
	HoldStartRecord <-chan struct{}

	// hook 触发旋钮。HookBaseURL 设置后，negotiate 会在请求中途像真媒体面
	// 在 room_plugin 里那样——传输尚未建立时——去问信令服务的 on_room_join 门，
	// 门拒绝就不建传输。HookStreamOverride 让询问的流不是被协商的那条，模拟
	// 一个任何 Room 都没声明过的入会。
	// Hook-firing knobs. When HookBaseURL is set, negotiate consults the
	// Signaling Service's on_room_join gate mid-request the way the real media
	// plane does inside room_plugin, before the transport exists, and refuses
	// to create the transport when the gate denies. HookStreamOverride asks
	// about a different stream than the negotiated one, modelling a join
	// no Room declares.
	HookBaseURL        string
	HookStreamOverride string
	hookCall           JoinHookCall

	// RequireBindSecret 非空时，要求 bind 的查询串带上该密钥（对应真媒体面
	// 的 CHECK_SECRET）。
	// RequireBindSecret, when non-empty, requires the bind query to carry
	// that secret (CHECK_SECRET on the real media plane).
	RequireBindSecret string
}

// JoinHookCall 记录最近一次 on_room_join 询问。
// JoinHookCall records the last on_room_join consultation.
type JoinHookCall struct {
	App       string
	Stream    string
	Consulted bool
	Allowed   bool
}

// Request 是一次被记录的媒体面调用。Query 是解析后的查询串，URL 转义过的
// id 与 token 能否原样往返靠它证明。
// Request is one recorded media-plane call. Query is the parsed query string,
// which is what proves URL-escaped ids and tokens round-trip.
type Request struct {
	Method string
	Path   string
	Query  url.Values
	Body   string
	Header http.Header
}

// New 起一个假媒体面，随测试一起关闭。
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

// URL 是给信令服务指路的媒体面基址。
// URL is the media-plane base URL to point the Signaling Service at.
func (f *Plane) URL() string { return f.ts.URL }

// Requests 返回请求日志的副本。
// Requests returns a copy of the recorded request log.
func (f *Plane) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

// ResetRequests 清空请求日志，例如入会之后清一次，好断言被拒的 offer 一个
// 媒体面请求都没产生。
// ResetRequests clears the request log, e.g. after a join so a test can assert
// that a rejected offer produced zero media-plane requests.
func (f *Plane) ResetRequests() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

// SetAlreadyPublishing 在 fake 自己的锁下设置接管窗口旋钮。
// SetAlreadyPublishing sets the takeover-window knob under the fake's lock.
func (f *Plane) SetAlreadyPublishing(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.AlreadyPublishingTimes = n
}

// SetHoldNegotiate 在 fake 自己的锁下装上或撤掉 negotiate 的闸门。
// SetHoldNegotiate arms or clears the negotiate hold under the fake's lock.
func (f *Plane) SetHoldNegotiate(hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HoldNegotiate = hold
	f.holdNegotiateStream = ""
	f.holdNegotiateOnce = false
}

// SetHoldNextNegotiateStream 只拦住指定流的第一次 negotiate；它一到闸门
// 就消耗掉闸门，之后的协商（包括同一流的新共享）照常通过。
// SetHoldNextNegotiateStream holds only the first negotiate for stream; the
// gate is consumed when that request reaches it, so later negotiations —
// including a new share on the same stream — pass freely.
func (f *Plane) SetHoldNextNegotiateStream(stream string, hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HoldNegotiate = hold
	f.holdNegotiateStream = stream
	f.holdNegotiateOnce = true
}

// SetHoldNextBindFor 只拦住指定传输的第一次 bind；到闸门即消耗，后续整表
// 绑定照常通过。
// SetHoldNextBindFor holds only the first bind for transportID; the gate is
// consumed on arrival so later whole-table binds pass.
func (f *Plane) SetHoldNextBindFor(transportID string, hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdBind = hold
	f.holdBindID = transportID
	f.holdBindOnce = true
}

// SetHoldDelete 在 fake 自己的锁下装上或撤掉 delete 的闸门。
// SetHoldDelete arms or clears the delete hold under the fake's lock.
func (f *Plane) SetHoldDelete(hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HoldDelete = hold
}

// SetHoldAll 在 fake 自己的锁下装上或撤掉全局卡死闸门。连接中途装上即可：
// 已在闸门上的请求仍要等通道关闭。
// SetHoldAll arms or clears the global wedge under the fake's lock. Arming
// mid-test is fine: requests already stopped on the gate still wait for the
// channel to close.
func (f *Plane) SetHoldAll(hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HoldAll = hold
}

// SetHoldStartRecord 在 fake 自己的锁下装上或撤掉 startRecord 的闸门。
// SetHoldStartRecord arms or clears the startRecord hold under the fake's
// lock.
func (f *Plane) SetHoldStartRecord(hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HoldStartRecord = hold
}

// holdAll 把当前请求停在全局闸门上直到通道关闭；闸门未装时立即返回。
// holdAll blocks the current request on the global gate until the channel
// closes; unarmed it returns at once.
func (f *Plane) holdAll() {
	f.mu.Lock()
	hold := f.HoldAll
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
}

// HookState 返回已记录的入会 hook 询问的副本。
// HookState returns a copy of the recorded join-hook consultation.
func (f *Plane) HookState() JoinHookCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hookCall
}

func (f *Plane) record(r *http.Request) Request {
	body, _ := io.ReadAll(r.Body)
	req := Request{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: string(body), Header: r.Header.Clone()}
	f.mu.Lock()
	f.requests = append(f.requests, req)
	f.mu.Unlock()
	return req
}

// drop 不应答直接杀掉连接，调用方那边表现为传输层失败。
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
	mux.HandleFunc("/index/api/webRoomBinding", f.handleBind)
	mux.HandleFunc("/index/api/delete_webrtc", f.handleDelete)
	mux.HandleFunc("/index/api/getServerConfig", f.handleServerConfig)
	mux.HandleFunc("/index/api/startRecord", f.handleRecord)
	mux.HandleFunc("/index/api/stopRecord", f.handleRecord)
	mux.HandleFunc("/index/api/getMP4RecordFile", f.handleListMP4)
	mux.HandleFunc("/index/api/downloadFile", f.handleDownloadFile)
	return mux
}

// handleRecord 记录这次调用并按 startRecord/stopRecord 信封应答。请求在拒绝
// 之前先入日志，所以「录制不可用」对测试仍然可见。
// handleRecord records the call and answers the startRecord/stopRecord
// envelope. The request is logged before the refusal, so a disabled recording
// is still visible to the test.
func (f *Plane) handleRecord(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	f.holdAll()
	f.mu.Lock()
	hold := f.HoldStartRecord
	f.mu.Unlock()
	if hold != nil && r.URL.Path == "/index/api/startRecord" {
		<-hold
	}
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

// handleListMP4 记录 getMP4RecordFile。不带 period 列出日期文件夹；10 字符
// 的 period 列出那天的 mp4 文件名。密钥会被记录，但不写回 JSON。
// handleListMP4 records getMP4RecordFile. No period lists the day folder;
// a 10-character period lists the mp4 names in that day. The secret is
// recorded and is not written back into the JSON.
func (f *Plane) handleListMP4(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	f.holdAll()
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

// handleDownloadFile 记录 downloadFile 并返回既不是密钥也不是文件系统路径的
// 字节。单个字节区间按 206 应答且 total 比这份载荷大，让「缓冲整个 body
// 再重算 Content-Range」的代理不可能碰巧对上。
// handleDownloadFile records downloadFile and returns bytes that are not the
// secret and not a filesystem path. A single byte range is answered as 206
// with a total larger than this payload, so a proxy that buffers the body
// and recomputes Content-Range cannot accidentally match.
func (f *Plane) handleDownloadFile(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	f.holdAll()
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

// downloadRange 只接受落在 payload 内的一条 bytes=start-end 区间。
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

// fireJoinHook 像真媒体面在协商期间那样去问信令服务的 on_room_join 门
// （WebHook.cpp 在 room_plugin 里、传输建立之前发这个 hook）。应答按
// parse_http_response 的口径解析：只有 HTTP 200 且 JSON 体的 code 为整数 0
// 才放行建传输，其余一律拒绝。
// fireJoinHook consults the Signaling Service's on_room_join gate the way the
// real media plane does during negotiation (WebHook.cpp fires the hook inside
// room_plugin before the transport is created). The response is parsed per
// parse_http_response: only HTTP 200 with a JSON body whose code is the
// integer 0 allows the transport; anything else is a rejection.
func (f *Plane) fireJoinHook(app, stream string) (allow bool, reason string) {
	body := fmt.Sprintf(`{"app":%q,"stream":%q,"ip":"192.0.2.1","port":40000}`, app, stream)
	resp, err := http.Post(f.HookBaseURL+"/hook/on_room_join", "application/json", strings.NewReader(body))
	if err != nil {
		f.T.Errorf("join hook POST: %v", err)
		return false, "hook unreachable"
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	allow = resp.StatusCode == http.StatusOK && json.Unmarshal(raw, &env) == nil && env.Code == 0
	if !allow {
		reason = env.Msg
	}
	f.mu.Lock()
	f.hookCall = JoinHookCall{App: app, Stream: stream, Consulted: true, Allowed: allow}
	f.mu.Unlock()
	return allow, reason
}

func (f *Plane) handleNegotiate(w http.ResponseWriter, r *http.Request) {
	req := f.record(r)
	f.holdAll()
	f.mu.Lock()
	hold := f.HoldNegotiate
	if hold != nil && f.holdNegotiateStream != "" {
		if req.Query.Get("stream") != f.holdNegotiateStream {
			hold = nil
		} else if f.holdNegotiateOnce {
			f.HoldNegotiate = nil
			f.holdNegotiateStream = ""
			f.holdNegotiateOnce = false
		}
	}
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}

	if f.HookBaseURL != "" {
		app, stream := req.Query.Get("app"), req.Query.Get("stream")
		if f.HookStreamOverride != "" {
			stream = f.HookStreamOverride
		}
		if allow, reason := f.fireJoinHook(app, stream); !allow {
			// 真媒体面把 hook 的拒绝变成调用方的 err，再按
			// {"code":-400,"msg":<err>} 应答 API——传输没有建。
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
		// 镜像 offer：m-line 条数一致。
		// mirror the offer: same m-line count.
		answer = req.Body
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

// bindEcho 是成功绑定回显中的一个 Seat。就地声明而不 import，让 fake 不依赖
// 客户端的类型。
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
	f.holdAll()
	var bindID struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal([]byte(req.Body), &bindID)
	f.mu.Lock()
	holdBind := f.holdBind
	if holdBind != nil && f.holdBindID != "" {
		if bindID.ID != f.holdBindID {
			holdBind = nil
		} else if f.holdBindOnce {
			f.holdBind = nil
			f.holdBindID = ""
			f.holdBindOnce = false
		}
	}
	f.mu.Unlock()
	if holdBind != nil {
		<-holdBind
	}
	if f.RequireBindSecret != "" && req.Query.Get("secret") != f.RequireBindSecret {
		// 真媒体面的路径是 CHECK_SECRET → AuthException → API::AuthFailed
		// （-100）。
		// CHECK_SECRET → AuthException → API::AuthFailed (-100).
		f.writeJSON(w, map[string]any{"code": -100, "msg": "Incorrect secret"})
		return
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
	case "unauthorized":
		f.writeJSON(w, map[string]any{"code": -100, "msg": "Incorrect secret"})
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
		// Resolved 恒为 false：这就是迟到发布者的已知状态。
		// Resolved is always false: the documented late-publisher state.
		seats = append(seats, bindEcho{
			SeatID:   s.SeatID,
			RTPID:    s.RTPID,
			Bound:    s.RTPID != nil,
			Resolved: false,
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
	f.holdAll()
	f.mu.Lock()
	hold := f.HoldDelete
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	// 真端点用裸状态码加纯文本体应答：成功是 200 加空体。
	// The real endpoint answers bare status codes with plain-text bodies:
	// 200 with an empty body on success.
	if f.DeleteStatus != 0 {
		w.WriteHeader(f.DeleteStatus)
	}
	io.WriteString(w, f.DeleteBody)
}

func (f *Plane) handleServerConfig(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	f.holdAll()
	f.writeJSON(w, map[string]any{
		"code": 0,
		"data": []map[string]string{{
			"rtc.icePort":    f.IcePort,
			"rtc.externIP":   f.ExternIP,
			"rtc.enableTurn": f.EnableTurn,
		}},
	})
}

// AssertRequest 按期望的方法与路径核对一条被记录的请求。
// AssertRequest checks the recorded request at index i against the expected
// method and path.
func AssertRequest(t *testing.T, req Request, method, path string) {
	t.Helper()
	if req.Method != method || req.Path != path {
		t.Fatalf("request = %s %s, want %s %s", req.Method, req.Path, method, path)
	}
}

// BodyIsJSON 在请求体不等于 want 的 JSON 时报失败。
// BodyIsJSON fails unless the request body is JSON equal to want.
func BodyIsJSON(t *testing.T, req Request, want string) {
	t.Helper()
	JSONEqual(t, []byte(req.Body), want)
}

// JSONEqual 在 got 不等于 want 的 JSON 时报失败。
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

// Filter 按方法与路径过滤请求日志，保持到达顺序。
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

// Count 统计日志里给定方法与路径的请求数。
// Count counts the logged requests with the given method and path.
func Count(reqs []Request, method, path string) int {
	return len(Filter(reqs, method, path))
}

// TrimForCompare 抹掉空白差异，供原始 body 比对。
// TrimForCompare removes whitespace differences for raw-body comparisons.
func TrimForCompare(s string) string { return strings.TrimSpace(s) }
