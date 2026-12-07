// Package media is the Signaling Service's HTTP client for the media plane:
// negotiation, whole-table Seat binding, transport deletion, MP4 record
// start/stop/list/download, and the config read join_accept's ice_servers
// is assembled from.
package media

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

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

	mu       sync.Mutex
	iceCache []protocol.ICEServer
	iceAt    time.Time
}

// NewClient builds a client for the media plane at baseURL (an absolute
// http(s) URL with an IP or localhost host; config.Validate enforces that).
func NewClient(baseURL, secret string) *Client {
	base, err := url.Parse(baseURL)
	if err != nil {
		// Unreachable: config.Validate rejects unparseable URLs at startup.
		base = &url.URL{Scheme: "http", Host: "127.0.0.1"}
	}
	return &Client{base: base, secret: secret, client: &http.Client{}}
}

// Error is a media-plane failure. Its message is what ErrCodeZLMError carries
// to the client: for API rejections it is the media plane's own msg verbatim.
type Error struct {
	Msg string
	// AlreadyPublishing marks the takeover window: the transport was destroyed
	// but the media plane still owns the source, so a negotiate is rejected as
	// a duplicate publish until the destruction lands.
	AlreadyPublishing bool
	// RecordingDisabled marks a start/stop the media plane refused because
	// MP4 recording is not available. Callers surface that to the Host; they
	// do not treat it as success.
	RecordingDisabled bool
}

func (e *Error) Error() string { return e.Msg }

// isAlreadyPublishing reports whether the media plane rejected a negotiate
// because the previous transport of that (app, stream) is still publishing.
// The message is matched rather than a code: the media plane reports this as
// an ordinary -400 API rejection.
func isAlreadyPublishing(msg string) bool {
	return strings.Contains(msg, "already publishing")
}

// webrtcResponse is the /index/api/webrtc envelope. Success carries the answer
// SDP and the transport's delete credentials (id + token, sfu only).
type webrtcResponse struct {
	Code  int    `json:"code"`
	Msg   string `json:"msg"`
	SDP   string `json:"sdp"`
	ID    string `json:"id"`
	Token string `json:"token"`
}

// NegotiateResult is a successful negotiation: the answer SDP plus the
// transport's delete credentials, retained on the Member for later use.
type NegotiateResult struct {
	SDP         string
	TransportID string
	Token       string
}

// Negotiate posts the raw offer SDP to /index/api/webrtc?type=sfu and returns
// the answer. type=sfu is handled by sfu_plugin; join auth is on_sfu_join.
// The app is the Room id and the stream is the user id: the service never
// produces any other stream name.
func (c *Client) Negotiate(app, stream, offerSDP string) (*NegotiateResult, error) {
	query := url.Values{}
	query.Set("type", "sfu")
	query.Set("app", app)
	query.Set("stream", stream)
	query.Set("secret", c.secret)

	resp, err := c.client.Post(c.endpoint("/index/api/webrtc", query), "application/sdp", strings.NewReader(offerSDP))
	if err != nil {
		return nil, c.transportErr("negotiate", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &Error{Msg: fmt.Sprintf("negotiate: media plane answered HTTP %d", resp.StatusCode)}
	}

	var body webrtcResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, &Error{Msg: fmt.Sprintf("negotiate: response is not valid JSON: %v", err)}
	}
	if body.Code != 0 {
		return nil, &Error{Msg: body.Msg, AlreadyPublishing: isAlreadyPublishing(body.Msg)}
	}
	if body.SDP == "" || body.ID == "" || body.Token == "" {
		return nil, &Error{Msg: "negotiate: response is missing sdp, id or token"}
	}
	return &NegotiateResult{SDP: body.SDP, TransportID: body.ID, Token: body.Token}, nil
}

// transportErr reports a failed HTTP call without the API secret. net/http
// puts the full request URL, query included, into the error text.
func (c *Client) transportErr(op string, err error) *Error {
	msg := err.Error()
	if c.secret != "" {
		msg = strings.ReplaceAll(msg, c.secret, "redacted")
		if enc := url.QueryEscape(c.secret); enc != c.secret {
			msg = strings.ReplaceAll(msg, enc, "redacted")
		}
	}
	return &Error{Msg: op + ": " + msg}
}

// endpoint joins a path onto the media-plane base URL with an encoded query.
func (c *Client) endpoint(path string, query url.Values) string {
	u := *c.base
	u.Path = strings.TrimSuffix(u.Path, "/") + path
	u.RawQuery = query.Encode()
	return u.String()
}

// BindSeat is one row of a whole-table bind declaration: the Seat's fixed mid
// pair plus its Declaration. RTPID and Stream are the Occupant's user id (the
// service never produces any other stream name); both are null for a vacant
// Seat, which is carried as an empty declaration rather than omitted.
type BindSeat struct {
	SeatID   string  `json:"seat_id"`
	VideoMid string  `json:"video_mid"`
	AudioMid string  `json:"audio_mid"`
	RTPID    *string `json:"rtp_id"`
	Stream   *string `json:"stream"`
}

// bindRequest is the webrtc_sfu_bind body: one whole table per transport,
// idempotent by design so a retry needs no knowledge of a previous attempt.
type bindRequest struct {
	ID    string     `json:"id"`
	Seats []BindSeat `json:"seats"`
}

// bindResponse is the webrtc_sfu_bind envelope. The success echo repeats one
// entry per declared Seat (fillSeatState on the media plane).
type bindResponse struct {
	Code  int        `json:"code"`
	Msg   string     `json:"msg"`
	Seats []bindEcho `json:"seats"`
}

// bindEcho is one echoed Seat of a successful bind.
type bindEcho struct {
	SeatID   string  `json:"seat_id"`
	RTPID    *string `json:"rtp_id"`
	Bound    bool    `json:"bound"`
	Resolved bool    `json:"resolved"`
	Stream   *string `json:"stream"`
}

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
	resp, err := c.client.Post(c.endpoint("/index/api/webrtc_sfu_bind", query), "application/json", strings.NewReader(string(payload)))
	if err != nil {
		return c.transportErr("bind", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &Error{Msg: fmt.Sprintf("bind: media plane answered HTTP %d", resp.StatusCode)}
	}

	var body bindResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return &Error{Msg: fmt.Sprintf("bind: response is not valid JSON: %v", err)}
	}
	if body.Code != 0 {
		return &Error{Msg: body.Msg}
	}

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
	resp, err := c.client.Do(req)
	if err != nil {
		return c.transportErr("delete", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return &Error{Msg: fmt.Sprintf("delete: media plane answered HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))}
	}
	return nil
}

// iceCacheTTL is how long an assembled ice_servers set is reused before the
// media plane's config is read again.
const iceCacheTTL = 60 * time.Second

// serverConfigResponse is the getServerConfig envelope: data is a
// single-element array of flat "section.key" string pairs (api.secret is
// stripped by the media plane).
type serverConfigResponse struct {
	Code int                 `json:"code"`
	Msg  string              `json:"msg"`
	Data []map[string]string `json:"data"`
}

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
	resp, err := c.client.Get(c.endpoint("/index/api/getServerConfig", query))
	if err != nil {
		return []protocol.ICEServer{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return []protocol.ICEServer{}
	}
	var body serverConfigResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Code != 0 {
		return []protocol.ICEServer{}
	}
	cfg := map[string]string{}
	if len(body.Data) > 0 {
		cfg = body.Data[0]
	}

	port, err := strconv.Atoi(strings.TrimSpace(cfg["rtc.icePort"]))
	if err != nil || port == 0 {
		// ICE disabled (or a broken value): an empty array, never a broken
		// entry.
		c.iceCache = []protocol.ICEServer{}
		c.iceAt = time.Now()
		return c.iceCache
	}

	host := strings.TrimSpace(cfg["rtc.externIP"])
	if i := strings.IndexByte(host, ','); i >= 0 {
		host = strings.TrimSpace(host[:i]) // externIP is a comma-separated list; take the first
	}
	if host == "" {
		host = c.base.Hostname()
	}
	scheme := "stun"
	if turn, err := strconv.ParseBool(cfg["rtc.enableTurn"]); err != nil || turn {
		// The media plane's own assembly precedent (WebRtcSignalingSession)
		// enables TURN unless explicitly disabled.
		scheme = "turn"
	}
	// Shape mirrors the media plane's precedent: both URIs carry
	// ?transport=udp.
	url := fmt.Sprintf("%s:%s:%d?transport=udp", scheme, host, port)

	c.iceCache = []protocol.ICEServer{{URLs: []string{url}}}
	c.iceAt = time.Now()
	return c.iceCache
}

// defaultVhost is MediaSource's DEFAULT_VHOST (src/Common/macros.h).
// startRecord requires vhost even when general.enableVhost is 0.
const defaultVhost = "__defaultVhost__"

// recordTypeMP4 is Recorder::type_mp4 (src/Record/Recorder.h). HLS is 0.
const recordTypeMP4 = "1"

// recordResponse is the startRecord/stopRecord envelope. Success is code 0
// and result true. A disabled build puts the refusal in msg.
type recordResponse struct {
	Code   int    `json:"code"`
	Msg    string `json:"msg"`
	Result bool   `json:"result"`
}

// StartRecord starts an MP4 recording of one uplink. app is the room id and
// stream is the user id. The API secret is attached here and is not returned
// to the caller.
func (c *Client) StartRecord(app, stream string) error {
	return c.postRecord("startRecord", app, stream)
}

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
	resp, err := c.client.Do(req)
	if err != nil {
		return c.transportErr(op, err)
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(bodyBytes))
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
		return &Error{Msg: msg, RecordingDisabled: recordingDisabled(msg)}
	}
	return nil
}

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

// MP4File is one recording the media plane listed. Name is the file name.
// Path is the server-side file_path for downloadFile. Neither is a browser
// URL, and neither is allowed to carry the API secret back to a caller that
// would forward it.
type MP4File struct {
	Name string
	Path string
}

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
	resp, err := c.client.Get(c.endpoint("/index/api/getMP4RecordFile", query))
	if err != nil {
		return nil, "", c.transportErr("listRecord", err)
	}
	defer resp.Body.Close()
	bodyBytes, _ := io.ReadAll(resp.Body)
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

// Download fetches one recording and forwards rangeHeader when the browser
// asked for a byte range. The caller streams resp.Body and closes it. A 206
// is success: the media plane already sliced the file, so this process does
// not buffer it to do that itself.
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
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, c.transportErr("download", err)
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

// redact removes the API secret from a string that might be shown to a client.
func (c *Client) redact(msg string) string {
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

// isMP4Name reports a single file name. A slash or ".." would let a listed
// path escape the directory getMP4RecordFile returned.
func isMP4Name(name string) bool {
	if name == "" || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) {
		return false
	}
	return strings.HasSuffix(strings.ToLower(name), ".mp4")
}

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
