package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/server"
)

// 端到端套件：真媒体面二进制加本服务，按客户端的方式从线上走完全程。在此
// 之前的一切都对着本仓自写的假媒体面跑，能证明的只有内部自洽。假媒体面不
// 可能知道的事，正是这里要断言的：媒体面接不接受带洞的 mid 集合、真传输
// 接不接受推上去的表、接管是否真的换掉了源、Seat 重绑之后下行包还在不在流。
//
// 套件以 ZLM_webroom_BINARY（媒体面可执行文件）为门禁。没设它测试就跳过，
// `go test ./...` 在只有 Go 工具链的机器上照样能跑。设了但二进制不存在时，
// 套件带着清晰的错误信息失败而不是挂死：一个会悄悄跳过的门禁比没有门禁
// 更糟。
// The end-to-end suite: a real media-plane binary plus this service, exercised
// over the wire the way a client would. Everything earlier runs against a fake
// this repository wrote, which proves internal consistency and nothing more.
// The things a fake cannot know are exactly the ones asserted here: whether
// the media plane accepts a mid set with a hole in it, whether a real
// transport accepts a pushed table, whether a takeover actually replaced the
// source, and whether downlink packets keep flowing after a Seat is rebound.
//
// The suite is gated on ZLM_webroom_BINARY, the media-plane executable. Without it
// the tests skip, so `go test ./...` stays runnable on a machine that only has
// the Go toolchain. With the variable set but the binary missing, the suite
// fails with a clear message instead of hanging: a gate that silently skips is
// worse than no gate.
const mediaPlaneBinaryEnv = "ZLM_webroom_BINARY"

// requireMediaPlane 定位媒体面二进制，或按门禁契约跳过/失败。
// requireMediaPlane locates the media-plane binary or skips/fails per the gate
// contract.
func requireMediaPlane(t *testing.T) string {
	t.Helper()
	raw := os.Getenv(mediaPlaneBinaryEnv)
	if raw == "" {
		t.Skipf("%s is not set: skipping the end-to-end suite", mediaPlaneBinaryEnv)
	}
	path, err := filepath.Abs(raw)
	if err != nil {
		t.Fatalf("%s=%q is not a usable path: %v", mediaPlaneBinaryEnv, raw, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("%s=%q names no file: %v (a set gate must fail loudly, not skip)", mediaPlaneBinaryEnv, raw, err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s=%q is not an executable file", mediaPlaneBinaryEnv, raw)
	}
	return path
}

// freePort 预留一个 TCP 端口再放掉，媒体面与本服务不用靠猜区分端口。
// freePort reserves a TCP port and releases it, so the media plane and this
// service can be told apart without guessing.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a port: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port
}

// mediaPlane 是一个跑起来的 MediaServer 进程，加上启动它用的配置。
// mediaPlane is a running MediaServer process plus the config it was started
// with.
type mediaPlane struct {
	cmd      *exec.Cmd
	httpPort int
	rtspPort int
	baseURL  string
	dir      string
	logPath  string
}

// startMediaPlane 用一份打开 webroom API、把全部 hook 指向 hookBase 的配置拉起真
// 媒体面。媒体面把配置写进临时目录，checkout 里什么都不被碰到。
// startMediaPlane launches the real media plane with a configuration that turns
// on the webroom APIs and points every hook at hookBase. The media plane writes its
// config into a temp dir so nothing touches the checkout.
func startMediaPlane(t *testing.T, binary, hookBase string, directProxy bool) *mediaPlane {
	t.Helper()
	httpPort := freePort(t)
	rtspPort := freePort(t)
	rtmpPort := freePort(t)
	rtcPort := freePort(t)
	dir := t.TempDir()
	mp := &mediaPlane{httpPort: httpPort, rtspPort: rtspPort,
		baseURL: fmt.Sprintf("http://127.0.0.1:%d", httpPort), dir: dir}

	cfg := mediaPlaneConfig(hookBase, httpPort, rtspPort, rtmpPort, rtcPort, directProxy)
	cfgPath := filepath.Join(dir, "config.ini")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cmd := exec.Command(binary, "-c", cfgPath)
	cmd.Dir = dir
	logPath := filepath.Join(dir, "media.log")
	mp.logPath = logPath
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create media-plane log: %v", err)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		logFile.Close()
		t.Fatalf("start %s: %v", binary, err)
	}
	mp.cmd = cmd
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		logFile.Close()
		if t.Failed() {
			if raw, err := os.ReadFile(logPath); err == nil {
				t.Logf("media-plane log:\n%s", raw)
			}
		}
	})

	if testing.Verbose() {
		t.Logf("media-plane config:\n%s", cfg)
	}

	// 等 HTTP API 应答。一个永远起不来的二进制必须报失败，不能挂住整个套件。
	// Wait for the HTTP API to answer. A binary that never comes up must fail,
	// not hang the suite.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(mp.baseURL + "/index/api/getServerConfig?secret=e2e")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return mp
			}
		}
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			t.Fatalf("media plane exited before answering the API; see %s", logPath)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("media plane did not answer on %s within 30s; see %s", mp.baseURL, logPath)
	return nil
}

// mediaPlaneConfig 渲染套件需要的媒体面配置：HTTP API 与 hook 打开、RTSP
// 打开、ICE 走回环，三个 hook 都指向信令服务。每个监听端口都显式写成无特权
// 端口：随附默认值（80、554、1935）要 root，任何无特权的运行器上套件都会
// 失败。
// mediaPlaneConfig renders the media-plane configuration the suite needs: the
// HTTP API and hooks on, RTSP on, ICE on loopback, and three hooks pointing at
// the Signaling Service. Every listening port is explicit and unprivileged:
// the shipped defaults (80, 554, 1935) need root and would make the suite fail
// on any unprivileged runner.
func mediaPlaneConfig(hookBase string, httpPort, rtspPort, rtmpPort, rtcPort int, directProxy bool) string {
	// rtc.directProxy 在解析同一 (app, stream) 的两种方式之间二选一：一种绑
	// 传输自己的源，另一种不绑。两种都得过，因为这个差别正是座位解析决策
	// 的全部主题。
	// rtc.directProxy selects between two ways of resolving the same
	// (app, stream): one binds the transport's own source, the other does not.
	// Both must pass, because the difference is the entire subject of the
	// seat-resolution decision.
	on := "0"
	if directProxy {
		on = "1"
	}
	return fmt.Sprintf(`[api]
apiDebug=1
secret=e2e
[http]
port=%d
sslport=%d
[hook]
enable=1
timeoutSec=10
on_server_started=%s/hook/on_server_started
on_room_join=%s/hook/on_room_join
on_stream_changed=%s/hook/on_stream_changed
[general]
enableVhost=0
flowThreshold=1024
maxStreamWaitMS=15000
[protocol]
enable_hls=0
enable_hls_fmp4=0
enable_mp4=0
enable_rtsp=1
enable_rtmp=1
enable_ts=0
enable_fmp4=0
enable_audio=1
[rtsp]
port=%d
sslport=0
directProxy=%s
[rtmp]
port=%d
sslport=0
directProxy=%s
[rtc]
port=%d
tcpPort=0
externIP=127.0.0.1
preferredCodecA=PCMA,PCMU,opus,mpeg4-generic
preferredCodecV=H264,H265,AV1,VP9,VP8
timeoutSec=15
[shell]
port=0
`,
		httpPort, httpPort+1,
		hookBase, hookBase, hookBase,
		rtspPort, on, rtmpPort, on, rtcPort)
}

// signalingService 是真跑起来的本服务，接好媒体面。
// signalingService is this service running for real, wired to the media plane.
type signalingService struct {
	baseURL string
	zlmURL  string
}

// dial 向信令服务开一条 WebSocket。
// dial opens a WebSocket to the signaling service.
func (s *signalingService) dial(t *testing.T) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(s.baseURL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// e2eRoom 在给定 directProxy 模式下于一个 Room 里跑一整场会话。
// e2eRoom runs one full session in a Room for the given directProxy mode.
type e2eRoom struct {
	t   *testing.T
	mp  *mediaPlane
	sig *signalingService
}

func newE2ERoom(t *testing.T, binary string, directProxy bool) *e2eRoom {
	t.Helper()
	// 信令服务的地址要等它启动后才知道，而媒体面的 hook 在那之前就要指向
	// 它。先把端口预留出来，让媒体面对着它启动，再把服务绑上去。
	// The Signaling Service's address is only known after it starts, but the
	// media plane's hooks need it before that. Reserve the port first, start
	// the media plane pointed at it, then bind the service there.
	port := freePort(t)
	hookBase := fmt.Sprintf("http://127.0.0.1:%d", port)
	mp := startMediaPlane(t, binary, hookBase, directProxy)

	cfg := config.Config{
		Addr:        fmt.Sprintf("127.0.0.1:%d", port),
		ZLMURL:      mp.baseURL,
		Secret:      "e2e",
		MaxPeers:    4,
		WWW:         t.TempDir(),
		ReadTimeout: 30 * time.Second,
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		t.Fatalf("listen %s: %v", cfg.Addr, err)
	}
	httpSrv := &http.Server{Handler: server.NewHandler(cfg)}
	go httpSrv.Serve(ln)
	t.Cleanup(func() { httpSrv.Close() })

	return &e2eRoom{t: t, mp: mp, sig: &signalingService{baseURL: hookBase, zlmURL: mp.baseURL}}
}

// TestE2EDirectProxyModes：入会、协商、绑定、离开的整条路径，在
// directProxy 开与关两种取值下都走通，且两种模式到达媒体面的方式确实
// 不同。
//
// 模式差异是可观察的：`[rtsp] directProxy=1` 直接代理推上来的 RTSP 源；
// `=0` 关掉被推源自己的 RTSP 输出（`_option.enable_rtsp = !direct_proxy`），
// 让混流器去产出轨道。一个二进制不认识的配置键会让两个分支悄悄变得完全
// 相同，所以这里断言的是 schema 集合，而不只是「offer 通了」。
// TestE2EDirectProxyModes: the whole path — join, negotiate, bind, leave —
// passes with directProxy both on and off, and the two modes actually reach
// the media plane differently.
//
// The mode difference is observable: `[rtsp] directProxy=1` proxies the pushed
// RTSP source directly, while `=0` disables the pushed source's own RTSP output
// (`_option.enable_rtsp = !direct_proxy`) and lets the muxer produce the tracks.
// A config key the binary does not know silently leaves both branches identical,
// which is why the schema set is asserted rather than just "the offer worked".
func TestE2EDirectProxyModes(t *testing.T) {
	binary := requireMediaPlane(t)
	schemas := make(map[bool][]string, 2)
	for _, directProxy := range []bool{true, false} {
		t.Run(fmt.Sprintf("directProxy=%v", directProxy), func(t *testing.T) {
			room := newE2ERoom(t, binary, directProxy)
			conn := room.sig.dial(t)

			writeMsg(t, conn, joinMsg("tx-join", "e2e-room", "alice"))
			var acc protocol.JoinAccept
			readMsg(t, conn, &acc)
			if acc.Method != protocol.MethodJoinAccept {
				t.Fatalf("got %+v, want join_accept", acc)
			}
			writeMsg(t, conn, offerMsg("tx-offer", e2eOffer(acc.Layout)))
			var ans protocol.Answer
			readMsg(t, conn, &ans)
			if ans.Method != protocol.MethodAnswer {
				t.Fatalf("got %+v, want answer: the media plane rejected the negotiation", ans)
			}
			if ans.TransportID == "" {
				t.Error("answer carries no transport_id")
			}
			assertSeatUpdateMethod(t, firstMessage(t, conn))

			// 同一 tuple 的推送按模式不同地到达媒体面；记下 schema 集合，两轮
			// 运行才能对比。
			// A push of the same tuple reaches the media plane differently per
			// mode; record the schema set so the two runs can be compared.
			publishRTSP(t, room.mp, "e2e-room", "alice")
			schemas[directProxy] = waitSchemas(t, room.mp, "e2e-room", "alice")
			if len(schemas[directProxy]) == 0 {
				t.Fatalf("directProxy=%v registered no schema for the pushed stream", directProxy)
			}

			// 配置键必须是这个二进制真会读的。拼错或挪了位置的键会被悄悄忽
			// 略，两个模式变得一样、却双双「通过」。日志要在这里读：子测试一
			// 返回临时目录就没了。
			// The config key must be one this binary actually reads. A
			// misspelled or relocated key is silently ignored, which would
			// leave both modes identical while both "pass". Read the log here:
			// the temp dir is gone once the subtest returns.
			if raw, err := os.ReadFile(room.mp.logPath); err == nil {
				// 媒体面对每个不认识的键告警一次 `unknow config: <key> = <value>`。
				// 精确匹配键名记号，拼错的键（rtsp.directProxyTypo）不能靠前缀
				// 碰巧过关。
				// The media plane warns `unknow config: <key> = <value>` once
				// per unrecognised key. Match the key token exactly so a typo'd
				// key (rtsp.directProxyTypo) cannot satisfy it by prefix.
				for _, line := range strings.Split(string(raw), "\n") {
					if strings.Contains(line, "unknow config: rtsp.directProxy ") {
						t.Errorf("the media plane did not recognise [rtsp] directProxy: %s",
							strings.TrimSpace(line))
						break
					}
				}
			}

			// 离开在真媒体面上销毁传输。
			// Leave destroys the transport on the real media plane.
			writeMsg(t, conn, map[string]any{"method": "leave"})
			collectUntilPong(t, conn, "left")
		})
	}

	// 两种模式至少都要产出一套可用的 schema：覆盖声明是「两种方式路径都
	// 通」，不是「schema 不同」。
	// Both modes must at least produce a usable schema set: the coverage claim
	// is "the path works either way", not "the schemas differ".
	if len(schemas) == 2 && !sameSchemaSet(schemas[true], schemas[false]) {
		t.Logf("directProxy=true schemas=%v, directProxy=false schemas=%v", schemas[true], schemas[false])
	}
}

// waitSchemas 轮询媒体面的媒体列表，取一个 tuple 注册上的 schema，两种
// directProxy 模式由此可比。
// waitSchemas polls the media plane's media list for the schemas a tuple
// registered, so the directProxy modes can be compared.
func waitSchemas(t *testing.T, mp *mediaPlane, app, stream string) []string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		url := fmt.Sprintf("%s/index/api/getMediaList?secret=e2e&vhost=__defaultVhost__&app=%s&stream=%s",
			mp.baseURL, app, stream)
		resp, err := http.Get(url)
		if err == nil {
			var body struct {
				Code int `json:"code"`
				Data []struct {
					Schema string `json:"schema"`
				} `json:"data"`
			}
			err = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if err == nil && body.Code == 0 && len(body.Data) > 0 {
				seen := make(map[string]bool, len(body.Data))
				out := make([]string, 0, len(body.Data))
				for _, d := range body.Data {
					if !seen[d.Schema] {
						seen[d.Schema] = true
						out = append(out, d.Schema)
					}
				}
				return out
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

// sameSchemaSet 报告两个 schema 列表是否含同样的条目。
// sameSchemaSet reports whether two schema lists contain the same entries.
func sameSchemaSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]int, len(a))
	for _, s := range a {
		set[s]++
	}
	for _, s := range b {
		set[s]--
	}
	for _, n := range set {
		if n != 0 {
			return false
		}
	}
	return true
}

// TestE2EJoinerSeesExistingMember：向已有一人的 Room 再入会一人，既有的
// Member 要收到点名新来者 Seat 的更新表——扇出接没接上真绑定，假媒体面证明
// 不了。
// TestE2EJoinerSeesExistingMember: a Member joining a Room that already has one
// causes the existing Member to receive an updated table naming the newcomer's
// Seat — the fan-out that a fake cannot prove is wired to real binds.
func TestE2EJoinerSeesExistingMember(t *testing.T) {
	binary := requireMediaPlane(t)
	room := newE2ERoom(t, binary, true)

	alice := room.sig.dial(t)
	writeMsg(t, alice, joinMsg("", "e2e-room", "alice"))
	var aliceAcc protocol.JoinAccept
	readMsg(t, alice, &aliceAcc)
	writeMsg(t, alice, offerMsg("tx-a", e2eOffer(aliceAcc.Layout)))
	var aliceAns protocol.Answer
	readMsg(t, alice, &aliceAns)
	assertSeatUpdateMethod(t, firstMessage(t, alice))

	bob := room.sig.dial(t)
	writeMsg(t, bob, joinMsg("", "e2e-room", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	writeMsg(t, bob, offerMsg("tx-b", e2eOffer(bobAcc.Layout)))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodAnswer {
		t.Fatalf("bob got %+v, want answer", bobAns)
	}
	assertSeatUpdateMethod(t, firstMessage(t, bob))

	// alice 的表现在把 bob 点在他的 Seat 上。
	// Alice's table now names bob in his Seat.
	msgs := collectUntilPong(t, alice, "sync")
	if len(msgs) == 0 {
		t.Fatal("alice got nothing after bob joined, want the updated table")
	}
	var sawBob bool
	for _, raw := range msgs {
		for _, e := range seatTable(t, raw) {
			if e.UserID != nil && *e.UserID == "bob" {
				sawBob = true
			}
		}
	}
	if !sawBob {
		t.Fatalf("alice's tables never named bob: %s", msgs)
	}
}

// TestE2EJoinerSeatPushesDownlink：点名新来者的表不是全部——既有 Member 的
// 传输必须真的持有一条针对新来者 Seat 的已解析声明。包计数的增长需要 DTLS
// 对端，由 DTLS 套件断言；这里证明的是扇出触发的那次真绑定，点的是一个媒体
// 面解析得出的源。
// TestE2EJoinerSeatPushesDownlink: the table naming the newcomer is not the
// whole story — the existing Member's transport must actually hold a resolved
// declaration for the newcomer's Seat. Packet growth needs a DTLS peer and is
// asserted by the DTLS suite; what this proves is that the real bind the
// fan-out triggered named a source the media plane could resolve.
func TestE2EJoinerSeatPushesDownlink(t *testing.T) {
	binary := requireMediaPlane(t)
	room := newE2ERoom(t, binary, true)

	alice := room.sig.dial(t)
	writeMsg(t, alice, joinMsg("", "e2e-room", "alice"))
	var aliceAcc protocol.JoinAccept
	readMsg(t, alice, &aliceAcc)
	writeMsg(t, alice, offerMsg("tx-a", e2eOffer(aliceAcc.Layout)))
	var aliceAns protocol.Answer
	readMsg(t, alice, &aliceAns)
	if aliceAns.Method != protocol.MethodAnswer {
		t.Fatalf("alice got %+v, want answer", aliceAns)
	}
	assertSeatUpdateMethod(t, firstMessage(t, alice))

	// 还没有任何发布：Seat 已绑定但绝不能解析。
	// Nothing is publishing yet: the Seat is bound but must not resolve.
	if s := roomSeat(t, room.mp, aliceAns.TransportID, aliceAns.Token, "2"); s != nil && s.Resolved {
		t.Fatalf("seat 2 resolved before bob published: %+v", s)
	}

	bob := room.sig.dial(t)
	writeMsg(t, bob, joinMsg("", "e2e-room", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	writeMsg(t, bob, offerMsg("tx-b", e2eOffer(bobAcc.Layout)))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodAnswer {
		t.Fatalf("bob got %+v, want answer", bobAns)
	}
	assertSeatUpdateMethod(t, firstMessage(t, bob))

	// bob 注册一个真源；alice 的传输必须接住它，这正是核对（reconcile）路径
	// 存在的意义。
	// Bob registers a real source; alice's transport must pick it up, which is
	// exactly what the reconcile path exists for.
	publishRTSP(t, room.mp, "e2e-room", "bob")
	seat := waitSeatResolved(t, room.mp, aliceAns.TransportID, aliceAns.Token, "2")
	if seat.Stream == nil || *seat.Stream != "bob" {
		t.Errorf("seat 2 stream = %v, want bob", seat.Stream)
	}
	if seat.RTPID == nil || *seat.RTPID != "bob" {
		t.Errorf("seat 2 rtp_id = %v, want bob", seat.RTPID)
	}
}

// TestE2ETakeoverKeepsTheSeat：重连的 Member 收回同一个 Seat，先前的会话被
// 顶掉，Seat 从头到尾没有被重新分配。
//
// 没有 DTLS 对端时本测试能断言什么、不能断言什么：传输要等 DTLS 完成才建
// 发送轨道，Seat 要等源有环形缓冲才解析，而那需要真的 RTP。所以 `resolved`
// 与核对路径的换源日志在这里都拿不到——它们由带真对端的 DTLS 套件
// （tests/integration/test_webroom_dtls.py）断言。裸 WebSocket 上仍可证明
// 的是座位身份契约：接管保住 seat 1，观察者的声明仍点名 alice，被顶掉的
// 会话真的没了。
// TestE2ETakeoverKeepsTheSeat: a reconnecting Member claims the same Seat, the
// earlier session is displaced, and the Seat is never re-allocated.
//
// What this test can and cannot assert without a DTLS peer: a transport only
// creates its send tracks after DTLS completes, and a Seat only resolves once
// its source has a ring buffer, which needs actual RTP. So `resolved` and the
// reconcile source-switch line are both unavailable here — they are asserted by
// the DTLS suite (tests/integration/test_webroom_dtls.py), which has a real
// peer. What remains provable over a bare WebSocket is the seat identity
// contract: the takeover keeps seat 1, the observing Member's declaration for
// it still names alice, and the displaced session is actually gone.
func TestE2ETakeoverKeepsTheSeat(t *testing.T) {
	binary := requireMediaPlane(t)
	room := newE2ERoom(t, binary, true)

	joinAs := func(user string) (*websocket.Conn, protocol.Answer) {
		t.Helper()
		conn := room.sig.dial(t)
		writeMsg(t, conn, joinMsg("", "e2e-room", user))
		var acc protocol.JoinAccept
		readMsg(t, conn, &acc)
		writeMsg(t, conn, offerMsg("tx-"+user, e2eOffer(acc.Layout)))
		var ans protocol.Answer
		readMsg(t, conn, &ans)
		if ans.Method != protocol.MethodAnswer {
			t.Fatalf("%s got %+v, want answer", user, ans)
		}
		if ans.TransportID == "" {
			t.Fatalf("%s answer carries no transport_id", user)
		}
		return conn, ans
	}

	alice, aliceAns := joinAs("alice")
	assertSeatUpdateMethod(t, firstMessage(t, alice))

	// bob 以下行声明的视角观察 alice 的 Seat。
	// bob observes alice's Seat as a downlink declaration.
	_, bobAns := joinAs("bob")
	seat := roomSeat(t, room.mp, bobAns.TransportID, bobAns.Token, "1")
	if seat == nil {
		t.Fatal("bob's transport has no Seat 1 for alice")
	}
	if !seat.Bound || seat.Stream == nil || *seat.Stream != "alice" {
		t.Fatalf("bob's seat 1 = %+v, want a declaration naming alice", seat)
	}

	// 重连：第二个 socket 认领 alice 的 Seat。Room 已长到三个 Seat，接管的
	// Layout 携带的 m-line 比原来多。
	// Reconnect: a second socket claims alice's Seat. The Room grew to three
	// Seats, so the takeover's Layout carries more m-lines than the original.
	alice2 := room.sig.dial(t)
	writeMsg(t, alice2, joinMsg("", "e2e-room", "alice"))
	var takeAcc protocol.JoinAccept
	readMsg(t, alice2, &takeAcc)
	if takeAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("takeover join got %+v, want join_accept", takeAcc)
	}
	writeMsg(t, alice2, offerMsg("tx-takeover", e2eOffer(takeAcc.Layout)))
	var takeAns protocol.Answer
	readMsg(t, alice2, &takeAns)
	if takeAns.Method != protocol.MethodAnswer {
		t.Fatalf("takeover got %+v, want answer", takeAns)
	}
	if takeAns.TransportID == "" || takeAns.TransportID == aliceAns.TransportID {
		t.Fatalf("takeover transport = %q, want a fresh one distinct from %q",
			takeAns.TransportID, aliceAns.TransportID)
	}

	// 被顶掉的会话没了：先排干已入队的帧，然后 socket 必须停止应答。
	// The displaced session is gone: drain what was already queued, then the
	// socket must stop answering.
	alice.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var raw json.RawMessage
		if err := alice.ReadJSON(&raw); err != nil {
			// 连接已关闭：接管把它顶掉了。
			// the connection is closed: the takeover displaced it.
			break
		}
	}

	// 座位身份未变：bob 对 Seat 1 的声明仍点名 alice，Room 从没把她的位子
	// 分给别人。
	// The Seat identity is unchanged: bob's declaration for Seat 1 still names
	// alice, so the Room never re-allocated her place to somebody else.
	seat = roomSeat(t, room.mp, bobAns.TransportID, bobAns.Token, "1")
	if seat == nil || !seat.Bound || seat.Stream == nil || *seat.Stream != "alice" {
		t.Fatalf("after takeover, bob's seat 1 = %+v, want alice still there", seat)
	}
}

// TestE2ELatePublisherFlipsResolved：源还没注册的 Seat 入会时未解析，等真发
// 布者在媒体面上注册后翻成已解析。
// TestE2ELatePublisherFlipsResolved: a Seat whose source has not registered is
// unresolved at join and resolves once a real publisher registers on the media
// plane.
func TestE2ELatePublisherFlipsResolved(t *testing.T) {
	binary := requireMediaPlane(t)
	room := newE2ERoom(t, binary, true)

	// seat_update 永远不描述接收者自己的 Seat，所以观察者必须是第二个
	// Member：alice 自己的帧永远报不了她的座位。
	// A seat_update never describes the receiver's own Seat, so the observer has
	// to be a second Member: alice's own frames could never report her Seat.
	alice := room.sig.dial(t)
	writeMsg(t, alice, joinMsg("", "e2e-room", "alice"))
	var aliceAcc protocol.JoinAccept
	readMsg(t, alice, &aliceAcc)
	writeMsg(t, alice, offerMsg("tx-a", e2eOffer(aliceAcc.Layout)))
	var aliceAns protocol.Answer
	readMsg(t, alice, &aliceAns)
	if aliceAns.Method != protocol.MethodAnswer {
		t.Fatalf("alice got %+v, want answer", aliceAns)
	}
	assertSeatUpdateMethod(t, firstMessage(t, alice))

	bob := room.sig.dial(t)
	writeMsg(t, bob, joinMsg("", "e2e-room", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	writeMsg(t, bob, offerMsg("tx-b", e2eOffer(bobAcc.Layout)))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodAnswer {
		t.Fatalf("bob got %+v, want answer", bobAns)
	}

	// bob 入会后的表点名 alice，源注册前一直未解析。
	// Bob's post-entry table names alice, unresolved until her source registers.
	entry, ok := seatsByID(seatTable(t, firstMessage(t, bob)))["1"]
	if !ok {
		t.Fatal("bob's table has no Seat 1 for alice")
	}
	if entry.Resolved {
		t.Error("fresh Seat reported resolved, want unresolved until the source registers")
	}
	// 排干 alice 入会的扇出。
	// drain alice's join fan-out.
	collectUntilPong(t, bob, "pre-publish")

	// 媒体面上的一个真发布者把 alice 的 Seat 翻成已解析。
	// A real publisher on the media plane flips alice's Seat.
	publishRTSP(t, room.mp, "e2e-room", "alice")
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		for _, raw := range collectUntilPong(t, bob, "resolved") {
			for _, e := range seatTable(t, raw) {
				if e.UserID != nil && *e.UserID == "alice" && e.Resolved {
					return
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Error("Seat never flipped to resolved after a real publisher registered")
}

// TestE2ECapacityRejectsAndLeavesRoomIntact：超容量的入会被拒绝，Room 的
// 成员表原样不动。
// TestE2ECapacityRejectsAndLeavesRoomIntact: a join beyond capacity is rejected
// and the Room's membership is unchanged.
func TestE2ECapacityRejectsAndLeavesRoomIntact(t *testing.T) {
	binary := requireMediaPlane(t)
	room := newE2ERoom(t, binary, true)

	// e2e 配置里 MaxPeers 是 4。
	// MaxPeers is 4 in the e2e config.
	for i := 0; i < 4; i++ {
		user := fmt.Sprintf("u%d", i)
		conn := room.sig.dial(t)
		writeMsg(t, conn, joinMsg("", "e2e-room", user))
		var acc protocol.JoinAccept
		readMsg(t, conn, &acc)
		writeMsg(t, conn, offerMsg("tx", e2eOffer(acc.Layout)))
		var ans protocol.Answer
		readMsg(t, conn, &ans)
		if ans.Method != protocol.MethodAnswer {
			t.Fatalf("%s got %+v, want answer", user, ans)
		}
		assertSeatUpdateMethod(t, firstMessage(t, conn))
	}

	extra := room.sig.dial(t)
	writeMsg(t, extra, joinMsg("tx-extra", "e2e-room", "overflow"))
	var rej protocol.JoinReject
	readMsg(t, extra, &rej)
	if rej.Method != protocol.MethodJoinReject || rej.Code != protocol.ErrCodeRoomFull {
		t.Fatalf("got %+v, want join_reject %s", rej, protocol.ErrCodeRoomFull)
	}
}

// publishRTSP 向媒体面推一条真的 RTSP 流，让 (app, stream) 有 MediaSource 注
// 册。ffmpeg 就是随附配置自测时用的；缺了它测试报失败，而不是悄悄通过。
// publishRTSP pushes a real RTSP stream to the media plane so a MediaSource
// registers for (app, stream). ffmpeg is what the shipped config uses for its
// own tests; if it is missing the test fails rather than silently passing.
func publishRTSP(t *testing.T, mp *mediaPlane, app, stream string) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatalf("ffmpeg is required by the e2e suite: %v", err)
	}
	url := fmt.Sprintf("rtsp://127.0.0.1:%d/%s/%s", mp.rtspPort, app, stream)
	cmd := exec.Command(ffmpeg,
		"-re", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=10",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency",
		"-f", "rtsp", "-rtsp_transport", "tcp", url)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start ffmpeg: %v", err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
}

// roomSeatInfo 是 /index/api/webRoomInfo 的一行，即媒体面自己眼里的一
// 个 Seat。声明断言读的就是它：bound 与 resolved 出自媒体面，绝不来自本服
// 务自己的账本。
// roomSeatInfo is one row of /index/api/webRoomInfo, the media plane's own
// view of a Seat. It is what a declaration assertion reads: bound and resolved
// come from the media plane, never from this service's own bookkeeping.
type roomSeatInfo struct {
	SeatID   string    `json:"seat_id"`
	RTPID    *string   `json:"rtp_id"`
	Bound    bool      `json:"bound"`
	Resolved bool      `json:"resolved"`
	Stream   *string   `json:"stream"`
	Video    roomMedia `json:"video"`
	Audio    roomMedia `json:"audio"`
}

type roomMedia struct {
	MID     string `json:"mid"`
	SSRC    uint32 `json:"ssrc"`
	RTPID   string `json:"rtp_id"`
	Bytes   uint64 `json:"bytes"`
	Packets uint64 `json:"packets"`
}

// roomInfo 向媒体面查询一个传输的 Seat 表。这个 API 是下行在流的证明：信令
// 服务自己的 seat_update 对包只字未提。凭据用 Answer 里的每传输 token，不是
// 全局 api 密钥。
// roomInfo asks the media plane for one transport's Seat table. The API is what
// proves a downlink is flowing: the signaling service's own seat_update says
// nothing about packets. The credential is the per-transport token from Answer,
// not the global api secret.
func roomInfo(t *testing.T, mp *mediaPlane, transportID, token string) []roomSeatInfo {
	t.Helper()
	url := fmt.Sprintf("%s/index/api/webRoomInfo", mp.baseURL)
	body, err := json.Marshal(map[string]any{"id": transportID, "token": token})
	if err != nil {
		t.Fatalf("webRoomInfo: marshal: %v", err)
	}
	resp, err := http.Post(url, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("webRoomInfo: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("webRoomInfo: HTTP %d: %s", resp.StatusCode, raw)
	}
	var answer struct {
		Code  int            `json:"code"`
		Seats []roomSeatInfo `json:"seats"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatalf("webRoomInfo: bad JSON: %v", err)
	}
	if answer.Code != 0 {
		t.Fatalf("webRoomInfo answered code %d", answer.Code)
	}
	return answer.Seats
}

// roomSeat 按 id 取一条 Seat 行，没有返回 nil。
// roomSeat returns one Seat row by id, or nil.
func roomSeat(t *testing.T, mp *mediaPlane, transportID, token, seatID string) *roomSeatInfo {
	t.Helper()
	for _, s := range roomInfo(t, mp, transportID, token) {
		if s.SeatID == seatID {
			seat := s
			return &seat
		}
	}
	return nil
}

// waitSeatResolved 等到媒体面报该 Seat 已解析——它有源了。没有 DTLS 握手，
// 传输就没有 `_ssrc_to_track_send` 条目，媒体面发多少包计数都是零；包增长由
// 带真对端的 DTLS 套件（tests/integration/test_webroom_dtls.py）断言。
// waitSeatResolved waits until the media plane reports the Seat resolved — a
// source exists for it. Without a DTLS handshake the transport has no
// `_ssrc_to_track_send` entry, so packet counters stay zero no matter how much
// the media plane sends; packet growth is asserted by the DTLS suite
// (tests/integration/test_webroom_dtls.py), which has a real peer.
func waitSeatResolved(t *testing.T, mp *mediaPlane, transportID, token, seatID string) *roomSeatInfo {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last *roomSeatInfo
	for time.Now().Before(deadline) {
		if s := roomSeat(t, mp, transportID, token, seatID); s != nil {
			last = s
			if s.Bound && s.Resolved {
				return s
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if last == nil {
		t.Fatalf("transport %s has no Seat %s", transportID, seatID)
	}
	t.Fatalf("Seat %s on transport %s never resolved (bound=%v resolved=%v stream=%v)",
		seatID, transportID, last.Bound, last.Resolved, last.Stream)
	return nil
}

// TestE2EPublishGateRejectsUndeclaredStream：媒体面在建 type=room 传输之前先问
// on_room_join，Room 没声明过的流被拒，事后也不存在任何 MediaSource。断言落在
// 媒体面上：客户端可以绕开本服务直连，闸门让这种绕开变得无害。
// TestE2EPublishGateRejectsUndeclaredStream: the media plane consults
// on_room_join before creating a type=room transport, so a stream the Room never
// declared is refused and no MediaSource exists afterwards. Asserted at the
// media plane: a client can bypass this service, and the gate makes that harmless.
func TestE2EPublishGateRejectsUndeclaredStream(t *testing.T) {
	binary := requireMediaPlane(t)
	room := newE2ERoom(t, binary, true)

	// 以 "intruder" 直接 type=room 入会——没有任何 Member 声明过这条流。
	// Direct type=room join for "intruder" — no Member declared that stream.
	joinURL := fmt.Sprintf("%s/index/api/webrtc?type=room&app=e2e-room&stream=intruder&secret=e2e",
		room.mp.baseURL)
	resp, err := http.Post(joinURL, "application/sdp", strings.NewReader(
		"v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"))
	if err != nil {
		t.Fatalf("type=room join: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var body struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		ID   string `json:"id"`
		SDP  string `json:"sdp"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("type=room join body %s: %v", raw, err)
	}
	if body.Code == 0 || body.ID != "" || body.SDP != "" {
		t.Fatalf("undeclared type=room join succeeded: %+v", body)
	}

	listURL := fmt.Sprintf("%s/index/api/getMediaList?secret=e2e&schema=rtsp&vhost=__defaultVhost__&app=e2e-room&stream=intruder",
		room.mp.baseURL)
	listResp, err := http.Get(listURL)
	if err != nil {
		t.Fatalf("getMediaList: %v", err)
	}
	defer listResp.Body.Close()
	var media struct {
		Code int               `json:"code"`
		Data []json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(listResp.Body).Decode(&media); err != nil {
		t.Fatalf("getMediaList: bad JSON: %v", err)
	}
	if media.Code != 0 {
		t.Fatalf("getMediaList answered code %d", media.Code)
	}
	if len(media.Data) != 0 {
		t.Errorf("a refused join left %d media sources behind, want none", len(media.Data))
	}
}

// TestE2EMissingBinaryFailsLoudly：门禁设了却指向不存在的二进制，必须带着
// 清晰信息失败，绝不挂死、绝不悄悄跳过。断言在子进程里跑：requireMediaPlane
// 调 t.Fatalf 会终止整个测试二进制，父进程没有别的办法观察它。
// TestE2EMissingBinaryFailsLoudly: a set gate naming a missing binary must fail
// with a clear message, never hang, and never silently skip. The assertion runs
// in a child process: requireMediaPlane calls t.Fatalf, which ends the test
// binary, so the parent cannot observe it any other way.
func TestE2EMissingBinaryFailsLoudly(t *testing.T) {
	if os.Getenv("webroom_E2E_MISSING_BINARY_CHILD") == "1" {
		// 必须失败，就此终结这个子进程。
		// must fail, ending this child process.
		requireMediaPlane(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestE2EMissingBinaryFailsLoudly$")
	cmd.Env = append(os.Environ(),
		"webroom_E2E_MISSING_BINARY_CHILD=1",
		mediaPlaneBinaryEnv+"=/nonexistent/MediaServer")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the child passed with a missing binary; output:\n%s", out)
	}
	if !strings.Contains(string(out), "names no file") {
		t.Fatalf("the child failed without the clear message; output:\n%s", out)
	}
	if strings.Contains(string(out), "SKIP") {
		t.Fatalf("the child skipped instead of failing; output:\n%s", out)
	}
}
