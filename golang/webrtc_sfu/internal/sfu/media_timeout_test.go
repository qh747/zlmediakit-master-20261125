package sfu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/media"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
)

// 媒体面卡死（接受连接、收下请求、不回包）时的客户端形态：offer 在预算内
// 收到一帧 ZLM_ERROR，reason 写明是哪一步、等了多久，连接本身还活着；录制
// 开关同理，且 start 失败会把录制槽清掉；文件下载在预算内对浏览器回 502。
// 预算经 NewClientWithTimeouts 注入成 50 毫秒，生产值 10s/300s 在 media 包
// 的测试里钉住。
// The client-visible shapes against a wedged media plane (connection
// accepted, request recorded, never an answer): an offer gets one ZLM_ERROR
// frame within the budget, the reason naming the step and the wait, and the
// connection stays alive; the record switches behave the same way and a
// failed start clears the recording slot; a file download answers the browser
// with 502 within the budget. The budget is injected as 50ms through
// NewClientWithTimeouts; the production values 10s/300s are pinned in the
// media package's own tests.

const stuckBudget = 50 * time.Millisecond

// stuckServer 起一个从头就卡死、预算 50ms 的进程内服务。
// stuckServer runs the in-process service against a plane wedged from the
// start, on a 50ms budget.
func stuckServer(t *testing.T) (*fakeplane.Plane, *server, *httptest.Server) {
	t.Helper()
	fake := fakeplane.New(t)
	hold := make(chan struct{})
	fake.SetHoldAll(hold)
	t.Cleanup(func() { close(hold) })
	s, ts := newTestServerWith(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})
	s.media = media.NewClientWithTimeouts(fake.URL(), "test-secret", stuckBudget, stuckBudget)
	return fake, s, ts
}

func TestOfferAgainstStuckMediaPlaneAnswersZLMError(t *testing.T) {
	_, _, ts := stuckServer(t)

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("txn-join", "room-a", "alice"))
	var acc protocol.JoinAccept
	// join_accept 照常到达：卡住的配置读取只让 ice_servers 为空，入会不失败。
	// join_accept still arrives: the stuck config read only leaves
	// ice_servers empty, the join does not fail.
	readMsgWithin(t, conn, &acc, 2*time.Second)
	if len(acc.ICEServers) != 0 {
		t.Fatalf("ice_servers = %+v, want empty against a stuck plane", acc.ICEServers)
	}

	writeMsg(t, conn, offerMsg("txn-offer", testkit.OfferFor(acc.Layout)))
	var em protocol.ErrorMessage
	readMsgWithin(t, conn, &em, 2*time.Second)
	if em.Code != protocol.ErrCodeZLMError {
		t.Fatalf("code = %q, want %s (frame %+v)", em.Code, protocol.ErrCodeZLMError, em)
	}
	if em.TransactionID != "txn-offer" {
		t.Errorf("transaction_id = %q, want txn-offer", em.TransactionID)
	}
	if !strings.Contains(em.Reason, "negotiate") || !strings.Contains(em.Reason, "did not answer within") {
		t.Fatalf("reason = %q, want a readable no-answer reason naming negotiate", em.Reason)
	}
	if strings.Contains(em.Reason, "test-secret") {
		t.Fatalf("reason leaked the secret: %q", em.Reason)
	}

	// 读循环没死：ping 仍有 pong，这条连接还能继续用。
	// The read loop is alive: ping still answers, the connection remains
	// usable.
	writeMsg(t, conn, map[string]any{"method": protocol.MethodPing, "transaction_id": "alive"})
	var pong protocol.Pong
	readMsg(t, conn, &pong)
	if pong.Method != protocol.MethodPong || pong.TransactionID != "alive" {
		t.Fatalf("got %+v, want a pong echoing alive", pong)
	}
}

func TestRecordStartAgainstStuckMediaPlaneAnswersZLMError(t *testing.T) {
	fake := fakeplane.New(t)
	s, ts := newTestServerWith(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	s.media = media.NewClientWithTimeouts(fake.URL(), "test-secret", stuckBudget, stuckBudget)

	// 录制的门槛用不卡的媒体面照常过完，只在 startRecord 之前把媒体面卡死。
	// The recording gates pass against a healthy plane; only startRecord
	// itself meets the wedge.
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	drainPair(t, alice, bob, "joined")
	resolveUser(t, ts, "alice", alice, bob)
	resolveUser(t, ts, "bob", alice, bob)
	reportState(t, alice, "alice-state", false, false)
	reportState(t, bob, "bob-state", false, false)

	hold := make(chan struct{})
	fake.SetHoldAll(hold)
	t.Cleanup(func() { close(hold) })

	writeRecord(t, alice, methodRecordStart, "tx-stuck", "bob")
	em := readError(t, alice)
	if em.Code != protocol.ErrCodeZLMError {
		t.Fatalf("code = %q, want %s (frame %+v)", em.Code, protocol.ErrCodeZLMError, em)
	}
	if em.TransactionID != "tx-stuck" {
		t.Errorf("transaction_id = %q, want tx-stuck", em.TransactionID)
	}
	if !strings.Contains(em.Reason, "startRecord") || !strings.Contains(em.Reason, "did not answer within") {
		t.Fatalf("reason = %q, want a readable no-answer reason naming startRecord", em.Reason)
	}
	if strings.Contains(em.Reason, "test-secret") {
		t.Fatalf("reason leaked the secret: %q", em.Reason)
	}

	// start 失败要清掉录制槽：Host 的 leave 不再被挡。
	// A failed start must clear the recording slot: the Host's leave is not
	// blocked any more.
	if s.rooms.RecordingBlocksLeave("room-a", "alice") {
		t.Fatal("record_start timeout left the recording slot stuck")
	}
	leaveAndSync(t, alice)
}

func TestRecordDownloadAgainstStuckMediaPlaneIs502(t *testing.T) {
	_, s, ts := stuckServer(t)
	// token 随房间生死：先造一间活着的房，这条 token 才活得过读取路径的
	// 回收检查，下载才会真的撞上卡死的媒体面。
	// A token lives and dies with its Room: create a live Room first so the
	// token survives the read path's reclaim check and the download really
	// meets the wedged media plane.
	if _, _, err := s.rooms.Join("room-a", "alice", "testpass1"); err != nil {
		t.Fatalf("join: %v", err)
	}
	s.keepRecord("stuck-token", "room-a", "/data/mp4/room-a/alice/2020-02-01/12-00-00-0.mp4")

	start := time.Now()
	resp, err := http.Get(ts.URL + "/record/stuck-token")
	if err != nil {
		t.Fatalf("GET /record/: %v", err)
	}
	defer resp.Body.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("download took %v, want a fast failure at a %v budget", elapsed, stuckBudget)
	}
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 when the media plane is stuck", resp.StatusCode)
	}
}
