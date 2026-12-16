package media_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/media"
)

// 媒体面客户端契约：negotiate 是带着 webroom 查询参数对原始 offer SDP 的 POST。
// API 错误以 HTTP 200 加非零 code 到达。msg 里的 secret 和 hook_secret 查询值
// 换成 redacted 之后才交给调用方。
// The media-plane client contract: negotiate is a POST of the raw offer SDP
// with the webroom query parameters. API errors arrive as HTTP 200 with a non-zero
// code. secret and hook_secret query values in msg are replaced with redacted
// before the caller sees them.

func TestNegotiateSendsOfferAndRetainsDeleteCredentials(t *testing.T) {
	fake := fakeplane.New(t)
	fake.NegotiateID = "tr+ans/port"
	fake.NegotiateToken = "to+ken/xy"
	fake.AnswerSDP = "v=0\r\nfake answer\r\n"

	client := media.NewClient(fake.URL(), "test-secret")
	offer := "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=mid:0\r\na=sendonly\r\n"
	res, err := client.Negotiate("room-a", "alice", offer)
	if err != nil {
		t.Fatalf("negotiate: %v", err)
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1", len(reqs))
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	q := reqs[0].Query
	if q.Get("type") != "room" || q.Get("app") != "room-a" || q.Get("stream") != "alice" || q.Get("secret") != "test-secret" {
		t.Errorf("query = %v, want type=room&app=room-a&stream=alice&secret=test-secret", q)
	}
	if fakeplane.TrimForCompare(reqs[0].Body) != fakeplane.TrimForCompare(offer) {
		t.Errorf("body = %q, want the raw offer SDP", reqs[0].Body)
	}

	if res.SDP != "v=0\r\nfake answer\r\n" {
		t.Errorf("answer SDP = %q, want the media plane's SDP unchanged", res.SDP)
	}
	if res.TransportID != "tr+ans/port" || res.Token != "to+ken/xy" {
		t.Errorf("credentials = %q/%q, want tr+ans/port and to+ken/xy", res.TransportID, res.Token)
	}
}

func TestNegotiateAPIErrorCarriesMsg(t *testing.T) {
	fake := fakeplane.New(t)
	fake.NegotiateCode = -400
	fake.NegotiateMsg = "already publishing"

	client := media.NewClient(fake.URL(), "test-secret")
	_, err := client.Negotiate("room-a", "alice", "v=0\r\n")
	if err == nil {
		t.Fatal("negotiate = nil, want an error carrying the media plane's msg")
	}
	if !strings.Contains(err.Error(), "already publishing") {
		t.Errorf("error = %q, want it to carry %q", err, "already publishing")
	}
}

func TestNegotiateNon200AndTransportFailure(t *testing.T) {
	t.Run("non-200 status", func(t *testing.T) {
		fake := fakeplane.New(t)
		fake.NegotiateStatus = 502
		client := media.NewClient(fake.URL(), "test-secret")
		if _, err := client.Negotiate("room-a", "alice", "v=0\r\n"); err == nil {
			t.Fatal("negotiate = nil, want an error on a non-200 status")
		}
	})
	t.Run("transport failure", func(t *testing.T) {
		fake := fakeplane.New(t)
		fake.DropNegotiate = true
		client := media.NewClient(fake.URL(), "test-secret")
		if _, err := client.Negotiate("room-a", "alice", "v=0\r\n"); err == nil {
			t.Fatal("negotiate = nil, want an error on a dropped connection")
		}
	})
}

// strPtr 与空座位哨兵相反：声明一个 Occupant。
// strPtr is the vacant-seat sentinel's opposite: a declared occupant.
func strPtr(s string) *string { return &s }

// 绑定契约：每个传输一条整表声明式请求，JSON 体；空座位按空声明携带
// （rtp_id/stream 为 null）而不是整行省略。体里出现未知或重复的 Seat 属于
// 结构失败。
// The bind contract: one whole-table declarative request per transport, JSON
// body, vacant Seats carried as empty declarations (rtp_id/stream null) rather
// than omitted. A body naming an unknown or duplicated Seat is a structural
// failure.

func TestBindSendsWholeTableDeclaration(t *testing.T) {
	fake := fakeplane.New(t)
	client := media.NewClient(fake.URL(), "test-secret")

	seats := []media.BindSeat{
		{SeatID: "1", VideoMid: "2", AudioMid: "3", RTPID: strPtr("bob"), Stream: strPtr("bob")},
		{SeatID: "3", VideoMid: "4", AudioMid: "5"}, // vacant: empty declaration
	}
	if err := client.Bind("transport-1", seats); err != nil {
		t.Fatalf("bind: %v", err)
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1", len(reqs))
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webRoomBinding")
	if reqs[0].Query.Get("secret") != "test-secret" {
		t.Errorf("bind secret = %q, want test-secret", reqs[0].Query.Get("secret"))
	}
	fakeplane.BodyIsJSON(t, reqs[0], `{"id":"transport-1","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)
}

func TestBindAPIErrorsCarryMsg(t *testing.T) {
	cases := []struct {
		name string
		mode string
		want string
	}{
		{name: "unknown mid", mode: "unknown_mid", want: "unknown video_mid"},
		{name: "duplicated mid", mode: "duplicate_mid", want: "video_mid used by more than one seat"},
		{name: "unauthorized", mode: "unauthorized", want: "Incorrect secret"},
		{name: "echo names an unknown seat", mode: "echo_unknown_seat", want: ""},
		{name: "echo names a duplicated seat", mode: "echo_duplicate_seat", want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := fakeplane.New(t)
			fake.BindFailures = []string{c.mode}
			client := media.NewClient(fake.URL(), "test-secret")
			err := client.Bind("transport-1", []media.BindSeat{{SeatID: "1", VideoMid: "2", AudioMid: "3"}})
			if err == nil {
				t.Fatal("bind = nil, want a structural failure")
			}
			if c.want != "" && !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to carry %q", err, c.want)
			}
		})
	}
}

func TestBindNon200AndTransportFailure(t *testing.T) {
	t.Run("non-200 status", func(t *testing.T) {
		fake := fakeplane.New(t)
		fake.BindFailures = []string{"status"}
		client := media.NewClient(fake.URL(), "test-secret")
		if err := client.Bind("transport-1", nil); err == nil {
			t.Fatal("bind = nil, want an error on a non-200 status")
		}
	})
	t.Run("transport failure", func(t *testing.T) {
		fake := fakeplane.New(t)
		fake.BindFailures = []string{"drop"}
		client := media.NewClient(fake.URL(), "test-secret")
		if err := client.Bind("transport-1", nil); err == nil {
			t.Fatal("bind = nil, want an error on a dropped connection")
		}
	})
}

func TestBindUnresolvedEchoSucceeds(t *testing.T) {
	// resolved=false 是有据可查的迟到发布者状态，不是失败：全部声明但全部未
	// 解析的绑定必须成功。
	// resolved=false is the documented late-publisher state, not a failure:
	// all-declared-but-unresolved binds must succeed.
	fake := fakeplane.New(t)
	client := media.NewClient(fake.URL(), "test-secret")
	if err := client.Bind("transport-1", []media.BindSeat{
		{SeatID: "1", VideoMid: "2", AudioMid: "3", RTPID: strPtr("bob"), Stream: strPtr("bob")},
	}); err != nil {
		t.Fatalf("bind = %v, want success despite resolved=false", err)
	}
}

// 删除契约：只用 DELETE，id 与 token 放查询串——base64 里有 '+' 与 '/'，必须
// 经得起 URL 保留字符——应答用裸状态码而不是 JSON 信封。
// The delete contract: DELETE-only, id and token in the query string where
// they must survive URL-reserved characters (base64 includes '+' and '/'),
// and bare status codes rather than the JSON envelope.

func TestDeleteEncodesReservedCharacters(t *testing.T) {
	fake := fakeplane.New(t)
	client := media.NewClient(fake.URL(), "test-secret")
	if err := client.DeleteTransport("id+with/slash", "to+ken/xy"); err != nil {
		t.Fatalf("DeleteTransport: %v", err)
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1", len(reqs))
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	// 假媒体面看到的是解析后的查询串：'+' 与 '/' 必须原样往返。
	// The fake sees the parsed query: '+' and '/' must round-trip.
	if got := reqs[0].Query.Get("id"); got != "id+with/slash" {
		t.Errorf("id = %q, want id+with/slash (URL escaping lost characters)", got)
	}
	if got := reqs[0].Query.Get("token"); got != "to+ken/xy" {
		t.Errorf("token = %q, want to+ken/xy (URL escaping lost characters)", got)
	}
}

func TestDeleteBareStatusShape(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{name: "success is 200 with an empty body", status: 200, body: "", wantOK: true},
		{name: "404 plain text is an error", status: 404, body: "id not found"},
		{name: "401 plain text is an error", status: 401, body: "token incorrect"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := fakeplane.New(t)
			fake.DeleteStatus = c.status
			fake.DeleteBody = c.body
			client := media.NewClient(fake.URL(), "test-secret")
			err := client.DeleteTransport("transport-1", "token-1")
			if c.wantOK && err != nil {
				t.Fatalf("DeleteTransport = %v, want nil", err)
			}
			if !c.wantOK && err == nil {
				t.Fatal("DeleteTransport = nil, want an error on a bare failure status")
			}
		})
	}
}

// ice_servers 契约：从媒体面自己的 rtc.* 配置拼装；rtc.icePort 为 0 时给空数
// 组（绝无坏条目）；rtc.externIP 为空时用媒体面 URL 的主机——不是信令服务
// 自己的地址。
// The ice_servers contract: assembled from the media plane's own rtc.* config,
// empty when rtc.icePort is 0 (never a broken entry), and when rtc.externIP is
// empty the media-plane URL's host is used — not the Signaling Service's own
// address.

func TestIceServersAssembledFromMediaPlaneConfig(t *testing.T) {
	cases := []struct {
		name       string
		icePort    string
		externIP   string
		enableTurn string
		want       []string
	}{
		{name: "turn with extern ip", icePort: "3478", externIP: "1.2.3.4", enableTurn: "1",
			want: []string{"turn:1.2.3.4:3478?transport=udp"}},
		{name: "stun when turn is disabled", icePort: "3478", externIP: "1.2.3.4", enableTurn: "0",
			want: []string{"stun:1.2.3.4:3478?transport=udp"}},
		{name: "empty extern ip falls back to the media-plane URL host", icePort: "3478", externIP: "", enableTurn: "1",
			want: []string{"turn:127.0.0.1:3478?transport=udp"}},
		{name: "ice disabled is an empty array", icePort: "0", externIP: "1.2.3.4", enableTurn: "1", want: nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := fakeplane.New(t)
			fake.IcePort = c.icePort
			fake.ExternIP = c.externIP
			fake.EnableTurn = c.enableTurn
			client := media.NewClient(fake.URL(), "test-secret")

			got := client.ICEServers()
			if len(got) != len(c.want) {
				t.Fatalf("ice_servers = %+v, want %v", got, c.want)
			}
			for i, w := range c.want {
				if len(got[i].URLs) != 1 || got[i].URLs[0] != w {
					t.Errorf("ice_servers[%d] = %+v, want %s", i, got[i], w)
				}
			}

			// getServerConfig 要求带密钥，且别的东西不漏进去。
			// getServerConfig requires the secret and nothing else leaks in.
			reqs := fake.Requests()
			if len(reqs) != 1 {
				t.Fatalf("media plane got %d requests, want 1", len(reqs))
			}
			fakeplane.AssertRequest(t, reqs[0], "GET", "/index/api/getServerConfig")
			if q := reqs[0].Query; q.Get("secret") != "test-secret" {
				t.Errorf("secret = %q, want test-secret", q.Get("secret"))
			}
		})
	}
}

func TestIceServersCached(t *testing.T) {
	fake := fakeplane.New(t)
	fake.IcePort = "3478"
	fake.ExternIP = "1.2.3.4"
	client := media.NewClient(fake.URL(), "test-secret")

	client.ICEServers()
	client.ICEServers()
	if n := len(fake.Requests()); n != 1 {
		t.Fatalf("getServerConfig was fetched %d times, want 1 (cached for ~60s)", n)
	}
}

func TestNegotiateErrorOmitsSecret(t *testing.T) {
	client := media.NewClient("http://127.0.0.1:1", "super-secret-value")
	_, err := client.Negotiate("room", "alice", "v=0")
	if err == nil {
		t.Fatal("Negotiate succeeded against a closed port")
	}
	if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("secret leaked in error: %v", err)
	}
}

func TestIceServersEmptyWhenConfigUnreachable(t *testing.T) {
	// 死掉的媒体面不得弄坏入会：ice_servers 返回空数组，而不是让入会应答报
	// 错。
	// A dead media plane must not break the join: ice_servers comes back
	// empty rather than erroring the join acceptance.
	client := media.NewClient("http://127.0.0.1:1", "test-secret")
	if got := client.ICEServers(); len(got) != 0 {
		t.Fatalf("ice_servers = %+v, want empty", got)
	}
}

// MP4 录制调用已有的 startRecord/stopRecord API。type=1 就是
// Recorder::type_mp4，vhost 是 DEFAULT_VHOST。密钥只作为这一跳的查询参数，
// 不得在错误文本里存活。
// MP4 record calls the existing startRecord/stopRecord API. type=1 is
// Recorder::type_mp4. vhost is DEFAULT_VHOST. The secret is a query parameter
// on this hop and must not survive into an error string.

func TestStartAndStopRecordSendMP4Tuple(t *testing.T) {
	fake := fakeplane.New(t)
	client := media.NewClient(fake.URL(), "test-secret")
	if err := client.StartRecord("room-a", "bob"); err != nil {
		t.Fatalf("StartRecord: %v", err)
	}
	if err := client.StopRecord("room-a", "bob"); err != nil {
		t.Fatalf("StopRecord: %v", err)
	}
	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("media plane got %d requests, want start then stop", len(reqs))
	}
	assertRecordTuple(t, reqs[0], "/index/api/startRecord", "room-a", "bob")
	assertRecordTuple(t, reqs[1], "/index/api/stopRecord", "room-a", "bob")
}

func TestStartRecordDisabledAndNotFound(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		fake := fakeplane.New(t)
		fake.RecordDisabled = true
		client := media.NewClient(fake.URL(), "test-secret")
		err := client.StartRecord("room-a", "bob")
		assertRecordingDisabled(t, err)
	})
	t.Run("compile-time mp4 message", func(t *testing.T) {
		fake := fakeplane.New(t)
		fake.RecordCode = -1
		fake.RecordMsg = "mp4相关功能未打开，请开启ENABLE_MP4宏后编译再测试"
		client := media.NewClient(fake.URL(), "test-secret")
		err := client.StartRecord("room-a", "bob")
		assertRecordingDisabled(t, err)
	})
	t.Run("missing stream is not disabled", func(t *testing.T) {
		fake := fakeplane.New(t)
		fake.RecordCode = -1
		fake.RecordMsg = "can not find the stream"
		client := media.NewClient(fake.URL(), "test-secret")
		err := client.StartRecord("room-a", "bob")
		if err == nil {
			t.Fatal("StartRecord = nil, want an error")
		}
		var me *media.Error
		if !errors.As(err, &me) {
			t.Fatalf("err = %T %v, want *media.Error", err, err)
		}
		if me.RecordingDisabled {
			t.Fatalf("not-found marked recording disabled: %v", err)
		}
		if !strings.Contains(err.Error(), "can not find the stream") {
			t.Fatalf("error = %q, want the media plane's msg", err)
		}
	})
}

func TestRecordErrorOmitsSecret(t *testing.T) {
	client := media.NewClient("http://127.0.0.1:1", "super-secret-value")
	for _, call := range []func() error{
		func() error { return client.StartRecord("room", "alice") },
		func() error { return client.StopRecord("room", "alice") },
		func() error {
			_, err := client.ListMP4("room", "alice")
			return err
		},
		func() error {
			body, err := client.DownloadFile("/data/mp4/room/alice/2020-02-01/12-00-00-0.mp4")
			if body != nil {
				body.Close()
			}
			return err
		},
	} {
		err := call()
		if err == nil {
			t.Fatal("record succeeded against a closed port")
		}
		if strings.Contains(err.Error(), "super-secret-value") {
			t.Fatalf("secret leaked in error: %v", err)
		}
	}
}

func assertRecordTuple(t *testing.T, req fakeplane.Request, path, app, stream string) {
	t.Helper()
	fakeplane.AssertRequest(t, req, "POST", path)
	q := req.Query
	if q.Get("type") != "1" || q.Get("vhost") != "__defaultVhost__" || q.Get("app") != app || q.Get("stream") != stream {
		t.Fatalf("%s tuple = %v, want type=1 vhost=__defaultVhost__ app=%s stream=%s", path, q, app, stream)
	}
	if q.Get("secret") != "test-secret" {
		t.Fatalf("secret = %q, want test-secret", q.Get("secret"))
	}
}

// 列表与下载走 getMP4RecordFile 和 downloadFile。API 密钥只作为那一跳的查询
// 参数；交回信令侧的值——文件名、服务端路径、body、错误——都不含它。
// List and download talk to getMP4RecordFile and downloadFile. The API secret
// is a query parameter on that hop. The values handed back to Signaling — file
// names, the server-side path, the body, and errors — do not contain it.
func TestListAndDownloadKeepSecretOnMediaHop(t *testing.T) {
	const secret = "test-secret"
	fake := fakeplane.New(t)
	client := media.NewClient(fake.URL(), secret)

	files, err := client.ListMP4("room-a", "bob")
	if err != nil {
		t.Fatalf("ListMP4: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("ListMP4 returned no files")
	}
	lists := fakeplane.Filter(fake.Requests(), "GET", "/index/api/getMP4RecordFile")
	if len(lists) == 0 {
		t.Fatalf("getMP4RecordFile was not called: %+v", fake.Requests())
	}
	sawDay := false
	for _, req := range lists {
		q := req.Query
		if q.Get("secret") != secret {
			t.Fatalf("list secret = %q, want %s", q.Get("secret"), secret)
		}
		if q.Get("vhost") != "__defaultVhost__" || q.Get("app") != "room-a" || q.Get("stream") != "bob" {
			t.Fatalf("list tuple = %v, want vhost=__defaultVhost__ app=room-a stream=bob", q)
		}
		if len(q.Get("period")) == 10 {
			sawDay = true
		}
	}
	if !sawDay {
		t.Fatal("list never asked for one day's mp4 files (period length 10)")
	}

	file := files[len(files)-1]
	if strings.Contains(file.Name, secret) || strings.Contains(file.Path, secret) {
		t.Fatalf("list result leaked the secret: %+v", file)
	}
	if file.Name == "" || strings.Contains(file.Name, "/") || strings.Contains(file.Name, "\\") {
		t.Fatalf("name = %q, want a single file name", file.Name)
	}
	if !strings.HasSuffix(strings.ToLower(file.Name), ".mp4") {
		t.Fatalf("name = %q, want an mp4", file.Name)
	}
	if !strings.Contains(file.Path, file.Name) {
		t.Fatalf("path %q does not contain name %q", file.Path, file.Name)
	}

	body, err := client.DownloadFile(file.Path)
	if err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	defer body.Close()
	payload, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read download: %v", err)
	}
	if len(payload) == 0 {
		t.Fatal("download body is empty")
	}
	if strings.Contains(string(payload), secret) {
		t.Fatalf("download body contains the secret: %q", payload)
	}
	downloads := fakeplane.Filter(fake.Requests(), "GET", "/index/api/downloadFile")
	if len(downloads) != 1 {
		t.Fatalf("downloadFile calls = %d, want 1: %+v", len(downloads), fake.Requests())
	}
	dq := downloads[0].Query
	if dq.Get("secret") != secret {
		t.Fatalf("download secret = %q, want %s", dq.Get("secret"), secret)
	}
	if dq.Get("file_path") != file.Path {
		t.Fatalf("file_path = %q, want %q", dq.Get("file_path"), file.Path)
	}
	if strings.Contains(file.Name, "file_path") || strings.Contains(string(payload), "file_path") {
		t.Fatal("client response echoed file_path")
	}
}

func assertRecordingDisabled(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("StartRecord = nil, want recording disabled")
	}
	var me *media.Error
	if !errors.As(err, &me) || !me.RecordingDisabled {
		t.Fatalf("err = %v, want *media.Error with RecordingDisabled", err)
	}
	if strings.Contains(err.Error(), "test-secret") {
		t.Fatalf("secret leaked in error: %v", err)
	}
}

// TestRedactQuerySecrets：hook URL 进了错误文本时，secret 和 hook_secret 的值
// 换成 redacted。路径和「必配」前缀留下。hook_secret 不能被切成 hook_ 再套
// secret 的规则。没有这两个参数的句子原样留下。
// TestRedactQuerySecrets: when a hook URL lands in an error, the secret and
// hook_secret values become redacted. The path and the 必配 prefix stay.
// hook_secret must not be sliced into hook_ plus the secret rule. A sentence
// with neither parameter is unchanged.
func TestRedactQuerySecrets(t *testing.T) {
	raw := "非法的http url:必配 http://192.168.31.168:8080/hook/on_room_join?hook_secret=qh747&secret=api-value"
	got := media.RedactQuerySecrets(raw)
	if strings.Contains(got, "qh747") || strings.Contains(got, "api-value") {
		t.Fatalf("query secret survived: %s", got)
	}
	if !strings.Contains(got, "必配 ") || !strings.Contains(got, "/hook/on_room_join?hook_secret=redacted") {
		t.Fatalf("path or prefix lost: %s", got)
	}
	if !strings.Contains(got, "secret=redacted") || strings.Contains(got, "hook_redacted") {
		t.Fatalf("hook_secret was sliced: %s", got)
	}

	encoded := "hook_secret%3Dqh747"
	if got := media.RedactQuerySecrets(encoded); got != "hook_secret%3Dredacted" {
		t.Fatalf("encoded key = %q", got)
	}
	plain := "negotiate: media plane did not answer within 10s"
	if got := media.RedactQuerySecrets(plain); got != plain {
		t.Fatalf("plain error changed: %q", got)
	}
}

func TestNegotiateRedactsHookSecretInMsg(t *testing.T) {
	fake := fakeplane.New(t)
	fake.NegotiateCode = -400
	fake.NegotiateMsg = "非法的http url:必配 http://127.0.0.1:8080/hook/on_room_join?hook_secret=qh747"
	client := media.NewClient(fake.URL(), "other-api-secret")
	_, err := client.Negotiate("room", "alice", "v=0")
	if err == nil {
		t.Fatal("Negotiate succeeded")
	}
	if strings.Contains(err.Error(), "qh747") {
		t.Fatalf("hook secret leaked in negotiate error: %v", err)
	}
	if !strings.Contains(err.Error(), "必配 ") || !strings.Contains(err.Error(), "hook_secret=redacted") {
		t.Fatalf("redacted negotiate error = %v", err)
	}
}
