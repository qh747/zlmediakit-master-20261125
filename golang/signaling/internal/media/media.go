// Package media 是信令服务面向媒体面的 HTTP 客户端：协商、整表 Seat 绑定、
// 传输删除、MP4 录制的开始/停止/列表/下载，以及拼装 join_accept 里
// ice_servers 所读的服务器配置。
// Package media is the Signaling Service's HTTP client for the media plane:
// negotiation, whole-table Seat binding, transport deletion, MP4 record
// start/stop/list/download, and the config read join_accept's ice_servers
// is assembled from.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// Client 与媒体面的 HTTP API 通信：协商、整表绑定、传输删除，以及拼装
// ice_servers 的 getServerConfig 读取。全部调用共用一个 http.Client。
//
// API 错误以 HTTP 200 加非零 "code" 与 "msg" 的形式到达；只有 delete_webrtc
// 用裸状态码应答（成功 200 空体，失败 404/401 纯文本）。id 与 token 里会有
// URL 保留字符，所以每个查询值都过一遍 url.Values。
// Client talks to the media plane's HTTP API: negotiation, whole-table
// binding, transport deletion, and the getServerConfig read that ice_servers
// is assembled from. One http.Client serves every call.
//
// API errors arrive as HTTP 200 with a non-zero "code" and a "msg"; only
// delete_webrtc answers with bare status codes (200 empty body on success,
// 404/401 plain text otherwise). Ids and tokens contain URL-reserved
// characters, so every query value goes through url.Values.
type Client struct {
	base   *url.URL
	secret string
	client *http.Client

	// controlTimeout 与 downloadTimeout 是每次请求的超时预算，随 context
	// 挂在请求上。下载预算覆盖从发请求到读完整个文件的全程。
	// controlTimeout and downloadTimeout are the per-request budgets, carried
	// on the request's context. The download budget covers the whole span
	// from sending the request to reading the file to its end.
	controlTimeout  time.Duration
	downloadTimeout time.Duration

	mu       sync.Mutex
	iceCache []protocol.ICEServer
	iceAt    time.Time
}

// NewClient 为 baseURL 处的媒体面构造客户端（绝对 http(s) URL、主机为 IP 或
// localhost，由 config.Validate 把关）。
// NewClient builds a client for the media plane at baseURL (an absolute
// http(s) URL with an IP or localhost host; config.Validate enforces that).
func NewClient(baseURL, secret string) *Client {
	return NewClientWithTimeouts(baseURL, secret, defaultControlTimeout, defaultDownloadTimeout)
}

// NewClientWithTimeouts 按显式预算构造客户端。生产路径走 NewClient 的
// 10 秒控制面 / 300 秒下载；测试注入毫秒级预算，免得为一个超时等上十秒。
// NewClientWithTimeouts builds a client with explicit budgets. Production
// paths take NewClient's 10s control / 300s download; tests inject
// millisecond budgets so nobody waits ten seconds to see one expire.
func NewClientWithTimeouts(baseURL, secret string, control, download time.Duration) *Client {
	base, err := url.Parse(baseURL)
	if err != nil {
		// 走不到这里：解析不了的 URL 在启动时就被 config.Validate 拦下。
		// Unreachable: config.Validate rejects unparseable URLs at startup.
		base = &url.URL{Scheme: "http", Host: "127.0.0.1"}
	}
	return &Client{base: base, secret: secret, client: &http.Client{},
		controlTimeout: control, downloadTimeout: download}
}

// Timeouts 返回两个预算，供需要核对等待上限的一方读取。
// Timeouts returns the two budgets for anyone checking the wait ceilings.
func (c *Client) Timeouts() (control, download time.Duration) {
	return c.controlTimeout, c.downloadTimeout
}

const (
	// defaultControlTimeout 是控制面调用（negotiate、bind、delete_webrtc、
	// start/stopRecord、列录制目录、读服务器配置）的默认预算。媒体面卡死
	// ——接受连接、不回包——时，调用在这个预算内失败并给客户端一个写明
	// 操作与等待时长的可读错误，而不是把发调用的 goroutine 永久按住。
	// defaultControlTimeout is the default budget for every control-plane
	// call (negotiate, bind, delete_webrtc, start/stopRecord, the recording
	// list, the server-config read). When the media plane is wedged —
	// connections accepted, never an answer — the call fails inside this
	// budget with a readable error naming the operation and the wait,
	// instead of pinning the calling goroutine forever.
	defaultControlTimeout = 10 * time.Second

	// defaultDownloadTimeout 是录制文件下载的默认预算，覆盖从发请求到
	// 读完整个文件的全程：大文件慢网络也要有界，且远比控制面宽。
	// defaultDownloadTimeout is the default budget for one recording
	// download, covering the whole span from the request to the last byte:
	// a big file on a slow link must stay bounded too, far wider than the
	// control plane.
	defaultDownloadTimeout = 300 * time.Second
)

// do 在预算内执行请求并把响应体一次读完，交回状态码与字节。响应体若留
// 给调用方慢慢读，会跟预算的取消赛跑：真媒体面的 negotiate 应答有 5KB 上
// 下，读完之前预算一取消，读就断在半截。所以控制面调用的收尾——读完、
// 关掉、取消——全部在预算内这里完成，调用方只见字节，没有可漏管的生命
// 周期。预算耗尽时返回写明操作与等待时长的可读错误；其余传输错误经
// transportErr 脱敏后返回。
// do runs the request inside the budget and drains the whole response body
// before returning, handing back the status and the bytes. A body left for
// the caller to read at its own pace races the budget's cancel: a real
// negotiate answer runs about 5KB, and the read breaks halfway once the
// budget cancels. Control calls therefore finish here — drain, close,
// cancel — all inside the budget, and callers see bytes only, with no
// lifetime left to drop. When the budget ends the error names the operation
// and the wait; other transport failures go through transportErr redacted.
func (c *Client) do(op string, budget time.Duration, req *http.Request) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	resp, err := c.client.Do(req.WithContext(ctx))
	if err != nil {
		return nil, nil, c.callErr(op, budget, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, c.callErr(op, budget, err)
	}
	return resp, body, nil
}

// doStream 执行请求并原样交出响应，预算随响应交给调用方：Body 读完关闭
// 时取消才发生，下载的全程都在预算内。只有流式消费的下载走这条路，控制
// 面响应由 do() 在预算内读完。
// doStream runs the request and hands the response out as is, with the
// budget attached: the cancel fires when Body is drained and closed, so
// the caller's whole download stays inside the budget. Only streaming
// downloads take this path; do() drains control-plane responses inside
// the budget.
func (c *Client) doStream(op string, budget time.Duration, req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	resp, err := c.client.Do(req.WithContext(ctx))
	if err != nil {
		defer cancel()
		return nil, c.callErr(op, budget, err)
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// callErr 把一次调用的失败归成两样：预算耗尽写成带操作名与等待时长的
// 可读错误，其余传输错误经 transportErr 脱敏。
// callErr sorts one call's failure into two shapes: a spent budget becomes
// a readable error naming the operation and the wait, everything else goes
// through transportErr redacted.
func (c *Client) callErr(op string, budget time.Duration, err error) *Error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Msg: fmt.Sprintf("%s: media plane did not answer within %s", op, budget)}
	}
	return c.transportErr(op, err)
}

// cancelOnClose 在 Close 时同时取消挂着的预算，流式下载的取消由此跟着
// 响应的生命周期走。
// cancelOnClose also cancels the attached budget on Close, so a streaming
// download's cancel follows the response's own lifetime.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// Error 表示一次媒体面失败。它的 Msg 就是 ErrCodeZLMError 递给客户端的内容：
// API 拒绝时是媒体面自己的 msg 原文。
// Error is a media-plane failure. Its message is what ErrCodeZLMError carries
// to the client: for API rejections it is the media plane's own msg verbatim.
type Error struct {
	Msg string
	// AlreadyPublishing 标记接管窗口：旧传输已销毁但媒体面仍持有源，销毁落地
	// 之前 negotiate 会被当作重复发布拒绝。
	// AlreadyPublishing marks the takeover window: the transport was destroyed
	// but the media plane still owns the source, so a negotiate is rejected as
	// a duplicate publish until the destruction lands.
	AlreadyPublishing bool
	// RecordingDisabled 标记媒体面以「MP4 录制不可用」驳回的开始/停止。调用方
	// 要把这件事呈现给 Host，而不是当作成功。
	// RecordingDisabled marks a start/stop the media plane refused because
	// MP4 recording is not available. Callers surface that to the Host; they
	// do not treat it as success.
	RecordingDisabled bool
}

func (e *Error) Error() string { return e.Msg }

// isAlreadyPublishing 判断媒体面拒绝 negotiate 是否因为该 (app, stream) 的
// 旧传输仍在发布。按消息文本匹配而不是错误码：媒体面把它当普通的 -400 API
// 拒绝上报。
// isAlreadyPublishing reports whether the media plane rejected a negotiate
// because the previous transport of that (app, stream) is still publishing.
// The message is matched rather than a code: the media plane reports this as
// an ordinary -400 API rejection.
func isAlreadyPublishing(msg string) bool {
	return strings.Contains(msg, "already publishing")
}

// webrtcResponse 是 /index/api/webrtc 的应答信封。成功时带 answer SDP 与该
// 传输的删除凭据（id + token，仅 room）。
// webrtcResponse is the /index/api/webrtc envelope. Success carries the answer
// SDP and the transport's delete credentials (id + token, room only).
type webrtcResponse struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	SDP   string `json:"sdp"`
	ID    string `json:"id"`
	Token string `json:"token"`
}

// NegotiateResult 是一次成功的协商：answer SDP 加传输的删除凭据，留在
// Member 上备后续使用。
// NegotiateResult is a successful negotiation: the answer SDP plus the
// transport's delete credentials, retained on the Member for later use.
type NegotiateResult struct {
	SDP         string
	TransportID string
	Token       string
}

// Negotiate 把原始 offer SDP 发到 /index/api/webrtc?type=room 并返回 answer。
// type=room 由 room_plugin 处理；入会鉴权走 on_room_join。app 是 Room id，
// stream 是 user id：本服务从不产生其他流名。
// Negotiate posts the raw offer SDP to /index/api/webrtc?type=room and returns
// the answer. type=room is handled by room_plugin; join auth is on_room_join.
// The app is the Room id and the stream is the user id: the service never
// produces any other stream name.
func (c *Client) Negotiate(app, stream, offerSDP string) (*NegotiateResult, error) {
	query := url.Values{}
	query.Set("type", "room")
	query.Set("app", app)
	query.Set("stream", stream)
	query.Set("secret", c.secret)

	req, err := http.NewRequest(http.MethodPost, c.endpoint("/index/api/webrtc", query), strings.NewReader(offerSDP))
	if err != nil {
		return nil, &Error{Msg: fmt.Sprintf("negotiate: %v", err)}
	}
	req.Header.Set("Content-Type", "application/sdp")
	resp, bodyBytes, err := c.do("negotiate", c.controlTimeout, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Msg: fmt.Sprintf("negotiate: media plane answered HTTP %d", resp.StatusCode)}
	}

	var body webrtcResponse
	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		return nil, &Error{Msg: fmt.Sprintf("negotiate: response is not valid JSON: %v", err)}
	}
	if body.Code != 0 {
		msg := c.redact(body.Msg)
		return nil, &Error{Msg: msg, AlreadyPublishing: isAlreadyPublishing(msg)}
	}
	if body.SDP == "" || body.ID == "" || body.Token == "" {
		return nil, &Error{Msg: "negotiate: response is missing sdp, id or token"}
	}
	return &NegotiateResult{SDP: body.SDP, TransportID: body.ID, Token: body.Token}, nil
}

// transportErr 上报一次失败的 HTTP 调用且不带 API 密钥。net/http 会把完整请求
// URL（含查询串）写进错误文本，所以要抹掉。
// transportErr reports a failed HTTP call without the API secret. net/http
// puts the full request URL, query included, into the error text.
func (c *Client) transportErr(op string, err error) *Error {
	return &Error{Msg: op + ": " + c.redact(err.Error())}
}

// endpoint 把一条路径接到媒体面基址上，并附上编码后的查询串。
// endpoint joins a path onto the media-plane base URL with an encoded query.
func (c *Client) endpoint(path string, query url.Values) string {
	u := *c.base
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	u.RawQuery = query.Encode()
	return u.String()
}

// BindSeat 是整表绑定声明中的一行：Seat 的固定 mid 对加上它的声明，或
// Layout 尾部保留的 share 行（不属于任何 Seat）。RTPID 与 Stream 是
// Occupant 的 user id（本服务从不产生其他流名）；空座或没有共享时的 share
// 行两者皆为 null，按「空声明」携带而不是整行省略。
// BindSeat is one row of a whole-table bind declaration: a Seat's fixed mid
// pair plus its Declaration, or the reserved share row from the Layout tail
// (which belongs to no Seat). RTPID and Stream are the Occupant's user id (the
// service never produces any other stream name); both are null for a vacant
// Seat or the share row while no share is active, carried as an empty
// declaration rather than omitted.
type BindSeat struct {
	SeatID   string  `json:"seat_id"`
	VideoMid string  `json:"video_mid"`
	AudioMid string  `json:"audio_mid"`
	RTPID    *string `json:"rtp_id"`
	Stream   *string `json:"stream"`
}

// bindRequest 是 webRoomBinding 的请求体：每个传输一张整表。设计上幂等，
// 重试不需要知道上一次的任何状态。
// bindRequest is the webRoomBinding body: one whole table per transport,
// idempotent by design so a retry needs no knowledge of a previous attempt.
type bindRequest struct {
	ID    string     `json:"id"`
	Seats []BindSeat `json:"seats"`
}

// bindResponse 是 webRoomBinding 的应答信封。成功回显里每个声明的 Seat
// 一项（媒体面侧是 fillSeatState）。
// bindResponse is the webRoomBinding envelope. The success echo repeats one
// entry per declared Seat (fillSeatState on the media plane).
type bindResponse struct {
	Code  int        `json:"code"`
	Msg   string     `json:"msg"`
	Seats []bindEcho `json:"seats"`
}

// bindEcho 是成功绑定回显中的一个 Seat。
// bindEcho is one echoed Seat of a successful bind.
type bindEcho struct {
	SeatID   string  `json:"seat_id"`
	RTPID    *string `json:"rtp_id"`
	Bound    bool    `json:"bound"`
	Resolved bool    `json:"resolved"`
	Stream   *string `json:"stream"`
}

// Bind 把一名 Member 的整张 Seat 表推到他的传输上。查询串带 api 密钥（媒体面
// 侧走 CHECK_SECRET）；绑定没有 hook。失败形态：调用本身失败、非 200 状态、
// API 拒绝（未知/重复 mid、密钥错误），或成功体里出现未知/重复的 Seat。
// resolved=false 是有文档说明的迟到发布者状态，不算失败。
// Bind pushes one Member's whole Seat table to their transport. The query
// carries api secret (CHECK_SECRET on the media plane); there is no bind hook.
// Failure shapes: the call itself failing, a non-200 status, an API rejection
// (unknown/duplicated mid, bad secret), or a success body naming an unknown or
// duplicated Seat. resolved=false is the documented late-publisher state and
// is not a failure.
func (c *Client) Bind(transportID string, seats []BindSeat) error {
	payload, err := json.Marshal(bindRequest{ID: transportID, Seats: seats})
	if err != nil {
		return &Error{Msg: fmt.Sprintf("bind: %v", err)}
	}
	query := url.Values{}
	query.Set("secret", c.secret)
	req, err := http.NewRequest(http.MethodPost, c.endpoint("/index/api/webRoomBinding", query), strings.NewReader(string(payload)))
	if err != nil {
		return &Error{Msg: fmt.Sprintf("bind: %v", err)}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, bodyBytes, err := c.do("bind", c.controlTimeout, req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &Error{Msg: fmt.Sprintf("bind: media plane answered HTTP %d", resp.StatusCode)}
	}

	var body bindResponse
	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		return &Error{Msg: fmt.Sprintf("bind: response is not valid JSON: %v", err)}
	}
	if body.Code != 0 {
		return &Error{Msg: c.redact(body.Msg)}
	}

	// 对成功体做结构检查：每个回显 Seat 必须是声明过的，且不得出现两次。
	// Structural check on the success body: every echoed Seat must be one
	// that was declared, and none may appear twice.
	declared := make(map[string]bool, len(seats))
	for _, s := range seats {
		declared[s.SeatID] = true
	}
	seen := make(map[string]bool, len(body.Seats))
	for _, echo := range body.Seats {
		if !declared[echo.SeatID] {
			return &Error{Msg: fmt.Sprintf("bind: response names an unknown seat %q", echo.SeatID)}
		}
		if seen[echo.SeatID] {
			return &Error{Msg: fmt.Sprintf("bind: response names seat %q more than once", echo.SeatID)}
		}
		seen[echo.SeatID] = true
	}
	return nil
}

// DeleteTransport 通过 DELETE /index/api/delete_webrtc 销毁一条传输。id 与
// token 含 URL 保留字符，所以要过 url.Values。这个端点用裸状态码应答——成功
// 200 空体、失败 404/401 纯文本——不是 JSON 信封。失败要不要紧由调用方定：
// 回滚与离开把「本来就没有」当成功。
// DeleteTransport destroys a transport via DELETE /index/api/delete_webrtc.
// The id and token contain URL-reserved characters, so they go through
// url.Values. The endpoint answers with bare status codes — 200 and an empty
// body on success, 404/401 plain text on failure — not the JSON envelope.
// Callers decide whether a failure matters: rollback and leave treat "already
// gone" as success.
func (c *Client) DeleteTransport(id, token string) error {
	query := url.Values{}
	query.Set("id", id)
	query.Set("token", token)

	req, err := http.NewRequest(http.MethodDelete, c.endpoint("/index/api/delete_webrtc", query), nil)
	if err != nil {
		return &Error{Msg: fmt.Sprintf("delete: %v", err)}
	}
	resp, bodyBytes, err := c.do("delete", c.controlTimeout, req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &Error{Msg: fmt.Sprintf("delete: media plane answered HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(bodyBytes)))}
	}
	return nil
}

// iceCacheTTL 是拼装好的 ice_servers 的复用时长，到期后重读媒体面配置。
// iceCacheTTL is how long an assembled ice_servers set is reused before the
// media plane's config is read again.
const iceCacheTTL = 60 * time.Second

// serverConfigResponse 是 getServerConfig 的应答信封：data 是单元素数组，
// 里面是 "section.key" 形式的扁平字符串对（api.secret 已被媒体面抹去）。
// serverConfigResponse is the getServerConfig envelope: data is a
// single-element array of flat "section.key" string pairs (api.secret is
// stripped by the media plane).
type serverConfigResponse struct {
	Code int                 `json:"code"`
	Msg  string              `json:"msg"`
	Data []map[string]string `json:"data"`
}

// ICEServers 从媒体面自己的 rtc.* 配置拼装 join_accept 的 ice_servers，缓存
// 约一分钟。rtc.icePort 为 0（ICE 关闭）时结果是空数组，绝不是一个坏条目。
// rtc.externIP 为空时用媒体面 URL 的主机——不是本服务自己的地址。媒体面连
// 不上也返回空数组（不缓存）：入会不能因为读配置失败而失败。
// ICEServers assembles join_accept's ice_servers from the media plane's own
// rtc.* configuration, cached for about a minute. When rtc.icePort is 0 (ICE
// disabled) the result is an empty array, never a broken entry. When
// rtc.externIP is empty the media-plane URL's host is used — not this
// service's own address. An unreachable media plane also yields an empty
// array (uncached): a join must not fail over a config read.
func (c *Client) ICEServers() []protocol.ICEServer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.iceCache != nil && time.Since(c.iceAt) < iceCacheTTL {
		return c.iceCache
	}

	query := url.Values{}
	query.Set("secret", c.secret)
	req, err := http.NewRequest(http.MethodGet, c.endpoint("/index/api/getServerConfig", query), nil)
	if err != nil {
		return []protocol.ICEServer{}
	}
	resp, bodyBytes, err := c.do("getServerConfig", c.controlTimeout, req)
	if err != nil {
		return []protocol.ICEServer{}
	}
	if resp.StatusCode != http.StatusOK {
		return []protocol.ICEServer{}
	}
	var body serverConfigResponse
	if err := json.Unmarshal(bodyBytes, &body); err != nil || body.Code != 0 {
		return []protocol.ICEServer{}
	}
	cfg := map[string]string{}
	if len(body.Data) > 0 {
		cfg = body.Data[0]
	}

	port, err := strconv.Atoi(strings.TrimSpace(cfg["rtc.icePort"]))
	if err != nil || port == 0 {
		// ICE 关闭（或值坏掉）：给空数组，绝不是一个坏条目。
		// ICE disabled (or a broken value): an empty array, never a broken
		// entry.
		c.iceCache = []protocol.ICEServer{}
		c.iceAt = time.Now()
		return c.iceCache
	}

	host := strings.TrimSpace(cfg["rtc.externIP"])
	if i := strings.IndexByte(host, ','); i >= 0 {
		// externIP 是逗号分隔的列表，只取第一个。
		// externIP is a comma-separated list; take the first.
		host = strings.TrimSpace(host[:i])
	}
	if host == "" {
		host = c.base.Hostname()
	}
	scheme := "stun"
	if turn, err := strconv.ParseBool(cfg["rtc.enableTurn"]); err != nil || turn {
		// 媒体面自己的拼装先例（WebRtcSignalingSession）是除非显式关闭，
		// TURN 一律启用。
		// The media plane's own assembly precedent (WebRtcSignalingSession)
		// enables TURN unless explicitly disabled.
		scheme = "turn"
	}
	// 形状照媒体面的先例：两个 URI 都带 ?transport=udp。
	// Shape mirrors the media plane's precedent: both URIs carry
	// ?transport=udp.
	url := fmt.Sprintf("%s:%s:%d?transport=udp", scheme, host, port)

	c.iceCache = []protocol.ICEServer{{URLs: []string{url}}}
	c.iceAt = time.Now()
	return c.iceCache
}

// defaultVhost 与 MediaSource 的 DEFAULT_VHOST 同值（定义在
// src/Common/macros.h）。general.enableVhost 为 0 时 startRecord 也要求
// vhost，所以要显式带上。
// defaultVhost is MediaSource's DEFAULT_VHOST (src/Common/macros.h).
// startRecord requires vhost even when general.enableVhost is 0.
const defaultVhost = "__defaultVhost__"

// recordTypeMP4 与 Recorder::type_mp4 同值（定义在 src/Record/Recorder.h）。
// 同枚举里 HLS 是 0，MP4 是 1。
// recordTypeMP4 is Recorder::type_mp4 (src/Record/Recorder.h). HLS is 0.
const recordTypeMP4 = "1"

// recordResponse 是 startRecord/stopRecord 的应答信封。成功是 code 0 且
// result true。编译未开 MP4 时拒绝文案在 msg 里。
// recordResponse is the startRecord/stopRecord envelope. Success is code 0
// and result true. A disabled build puts the refusal in msg.
type recordResponse struct {
	Code   int    `json:"code"`
	Msg    string `json:"msg"`
	Result bool   `json:"result"`
}

// StartRecord 开始一条上行流（Uplink）的 MP4 录制。app 是房间 id，stream 是
// 用户 id。API 密钥只在这一跳附上，不回传给调用方。
// StartRecord starts an MP4 recording of one uplink. app is the room id and
// stream is the user id. The API secret is attached here and is not returned
// to the caller.
func (c *Client) StartRecord(app, stream string) error {
	return c.postRecord("startRecord", app, stream)
}

// StopRecord 停止一条上行流（Uplink）的 MP4 录制。参数与 StartRecord 一致，
// 含 type=1。
// StopRecord stops the MP4 recording of one uplink. The arguments match
// StartRecord, including type=1.
func (c *Client) StopRecord(app, stream string) error {
	return c.postRecord("stopRecord", app, stream)
}

func (c *Client) postRecord(op, app, stream string) error {
	query := url.Values{}
	query.Set("type", recordTypeMP4)
	query.Set("vhost", defaultVhost)
	query.Set("app", app)
	query.Set("stream", stream)
	query.Set("secret", c.secret)

	req, err := http.NewRequest(http.MethodPost, c.endpoint("/index/api/"+op, query), nil)
	if err != nil {
		return &Error{Msg: fmt.Sprintf("%s: %v", op, err)}
	}
	resp, bodyBytes, err := c.do(op, c.controlTimeout, req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		msg := c.redact(strings.TrimSpace(string(bodyBytes)))
		if recordingDisabled(msg) {
			return &Error{Msg: msg, RecordingDisabled: true}
		}
		return &Error{Msg: fmt.Sprintf("%s: media plane answered HTTP %d", op, resp.StatusCode)}
	}
	var body recordResponse
	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		return &Error{Msg: fmt.Sprintf("%s: response is not valid JSON: %v", op, err)}
	}
	if body.Code != 0 || !body.Result {
		msg := body.Msg
		if msg == "" {
			msg = op + " failed"
		}
		msg = c.redact(msg)
		return &Error{Msg: msg, RecordingDisabled: recordingDisabled(msg)}
	}
	return nil
}

// recordingDisabled 判断媒体面的原话是否说明 MP4 录制不可用。单凭
// "start record failed" 不算。编译期拒绝的文案里带「未打开」（ENABLE_MP4
// 关闭时）。
// recordingDisabled reports whether the media plane's own message says MP4
// recording is unavailable. "start record failed" alone is not that case.
// The compile-time refusal contains 未打开 (ENABLE_MP4 is off).
func recordingDisabled(msg string) bool {
	if msg == "" {
		return false
	}
	if strings.Contains(msg, "未打开") || strings.Contains(msg, "未启用") {
		return true
	}
	low := strings.ToLower(msg)
	return strings.Contains(low, "disabled") || strings.Contains(low, "enable_mp4")
}

// MP4File 是媒体面列出的一条录制。Name 是文件名，Path 是给 downloadFile 用
// 的服务端 file_path。两者都不是浏览器 URL，也都不允许把 API 密钥带回给会
// 继续转发它的调用方。
// MP4File is one recording the media plane listed. Name is the file name.
// Path is the server-side file_path for downloadFile. Neither is a browser
// URL, and neither is allowed to carry the API secret back to a caller that
// would forward it.
type MP4File struct {
	Name string
	Path string
}

// mp4ListResponse 是 getMP4RecordFile 的应答信封。rootPath 是媒体面上的目录。
// paths 是日期文件夹名；period 长度为 10 时则是 mp4 文件名。
// mp4ListResponse is the getMP4RecordFile envelope. rootPath is a directory
// on the media plane. paths are day-folder names, or mp4 file names when
// period has length 10.
type mp4ListResponse struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		RootPath string   `json:"rootPath"`
		Paths    []string `json:"paths"`
	} `json:"data"`
}

// ListMP4 列出一条上行流（Uplink）的 MP4 文件。app 是房间 id，stream 是用户
// id。不带 period 的调用返回日期文件夹；每个日期再带 period 查一次，返回的
// 就是文件名。API 密钥只在这一跳附上，不进返回的名字或路径。
// ListMP4 lists one uplink's MP4 files. app is the room id and stream is the
// user id. A call with no period returns day folders; each day is listed
// again with period set so the names are files. The API secret is attached
// here and is not part of the returned names or paths.
func (c *Client) ListMP4(app, stream string) ([]MP4File, error) {
	names, root, err := c.getMP4(app, stream, "")
	if err != nil {
		return nil, err
	}
	var files []MP4File
	var days []string
	for _, name := range names {
		switch {
		case isMP4Name(name):
			files = append(files, MP4File{Name: name, Path: joinRecordPath(root, name)})
		case isRecordDay(name):
			days = append(days, name)
		}
	}
	sort.Strings(days)
	for _, day := range days {
		dayNames, dayRoot, err := c.getMP4(app, stream, day)
		if err != nil {
			return nil, err
		}
		for _, name := range dayNames {
			if !isMP4Name(name) {
				continue
			}
			files = append(files, MP4File{Name: name, Path: joinRecordPath(dayRoot, name)})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func (c *Client) getMP4(app, stream, period string) ([]string, string, error) {
	query := url.Values{}
	query.Set("vhost", defaultVhost)
	query.Set("app", app)
	query.Set("stream", stream)
	query.Set("secret", c.secret)
	if period != "" {
		query.Set("period", period)
	}
	req, err := http.NewRequest(http.MethodGet, c.endpoint("/index/api/getMP4RecordFile", query), nil)
	if err != nil {
		return nil, "", &Error{Msg: fmt.Sprintf("listRecord: %v", err)}
	}
	resp, bodyBytes, err := c.do("listRecord", c.controlTimeout, req)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", &Error{Msg: fmt.Sprintf("listRecord: media plane answered HTTP %d", resp.StatusCode)}
	}
	var body mp4ListResponse
	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		return nil, "", &Error{Msg: fmt.Sprintf("listRecord: response is not valid JSON: %v", err)}
	}
	if body.Code != 0 {
		msg := body.Msg
		if msg == "" {
			msg = "listRecord failed"
		}
		return nil, "", &Error{Msg: c.redact(msg)}
	}
	return body.Data.Paths, c.redact(body.Data.RootPath), nil
}

// DownloadFile 拉取一条录制。filePath 是 ListMP4 给的服务端路径。API 密钥是
// 这一跳的查询参数，任何错误都会先抹掉它。返回的 body 就是文件字节。
// DownloadFile fetches one recording. filePath is the server-side path from
// ListMP4. The API secret is a query parameter on this hop and is redacted
// from any error. The returned body is the file bytes.
func (c *Client) DownloadFile(filePath string) (io.ReadCloser, error) {
	resp, err := c.Download(filePath, "")
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// Download 拉取一条录制，浏览器要字节区间时转发 rangeHeader。调用方自己流式
// 读完并关闭 resp.Body。206 算成功：切片媒体面已经做好，本进程不必为切片
// 把文件整个缓冲一遍。下载预算覆盖调用方读完 resp.Body 的全程：预算耗尽时
// 流上的读取同样以超时错误中断。
// Download fetches one recording and forwards rangeHeader when the browser
// asked for a byte range. The caller streams resp.Body and closes it. A 206
// is success: the media plane already sliced the file, so this process does
// not buffer it to do that itself. The download budget covers the caller's
// whole read of resp.Body: when it ends, reads on the stream stop with the
// timeout error too.
func (c *Client) Download(filePath, rangeHeader string) (*http.Response, error) {
	if filePath == "" || strings.Contains(filePath, "..") {
		return nil, &Error{Msg: "download: file path is not allowed"}
	}
	query := url.Values{}
	query.Set("file_path", filePath)
	query.Set("secret", c.secret)
	req, err := http.NewRequest(http.MethodGet, c.endpoint("/index/api/downloadFile", query), nil)
	if err != nil {
		return nil, c.transportErr("download", err)
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	resp, err := c.doStream("download", c.downloadTimeout, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("download: media plane answered HTTP %d", resp.StatusCode)
		}
		return nil, &Error{Msg: c.redact(msg)}
	}
	return resp, nil
}

// querySecret 匹配查询参数 secret 和 hook_secret。键前的边界挡住 secret 去配
// hook_secret 里的那一段，交替项谁在前都一样。同一边界也让 mysecret= 碰不上。
// 等号可以是原文，也可以是百分号编码。
// querySecret matches the query parameters secret and hook_secret. The boundary
// in front of the key stops secret from matching the tail of hook_secret,
// whichever alternative comes first. The same boundary leaves mysecret= alone.
// The equals sign may be raw or percent-encoded.
var querySecret = regexp.MustCompile(`(?i)(^|[?&\s])(hook_secret|secret)(=|%3[Dd])[^&\s]*`)

// RedactQuerySecrets 把文本里 secret 和 hook_secret 的查询值换成 redacted。
// 不依赖配置里的密钥字面值：媒体面带回的 URL 可能用了另一把。
// RedactQuerySecrets replaces the query values of secret and hook_secret with
// redacted. It does not depend on the configured secret text: a URL the media
// plane sent back may carry a different one.
func RedactQuerySecrets(msg string) string {
	return querySecret.ReplaceAllString(msg, "${1}${2}${3}redacted")
}

// redact 把可能展示给客户端的字符串里的查询密钥和 API 密钥抹掉。
// redact removes query secrets and the API secret from a string that might be
// shown to a client.
func (c *Client) redact(msg string) string {
	msg = RedactQuerySecrets(msg)
	if c.secret == "" || msg == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, c.secret, "redacted")
	if enc := url.QueryEscape(c.secret); enc != c.secret {
		msg = strings.ReplaceAll(msg, enc, "redacted")
	}
	return msg
}

func joinRecordPath(root, name string) string {
	if strings.HasSuffix(root, "/") {
		return root + name
	}
	return root + "/" + name
}

// isMP4Name 判断名字是不是单个文件名。斜杠或 ".." 会让列出的路径逃出
// getMP4RecordFile 返回的目录。
// isMP4Name reports a single file name. A slash or ".." would let a listed
// path escape the directory getMP4RecordFile returned.
func isMP4Name(name string) bool {
	if name == "" || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return false
	}
	return strings.HasSuffix(strings.ToLower(name), ".mp4")
}

// isRecordDay 判断名字是不是不带 period 时 getMP4RecordFile 返回的文件夹名。
// 媒体面把这个长度的 period 当作文件列表请求。
// isRecordDay reports a folder name getMP4RecordFile returns when period is
// omitted. The media plane treats a period of that length as a file listing.
func isRecordDay(name string) bool {
	if len(name) != 10 || name[4] != '-' || name[7] != '-' {
		return false
	}
	for i := 0; i < len(name); i++ {
		if i == 4 || i == 7 {
			continue
		}
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}
