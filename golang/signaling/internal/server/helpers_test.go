package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// newTestConfig 是每个进程内测试服务器共用的配置。
// newTestConfig is the config every in-process test server runs with.
func newTestConfig() config.Config {
	return config.Config{
		Addr:     "ignored-in-tests",
		ZLMURL:   "http://127.0.0.1:80",
		Secret:   "test-secret",
		MaxPeers: 3,
		// 由调用方用 t.TempDir() 填上。
		// filled by the caller with t.TempDir().
		WWW:         "",
		ReadTimeout: 5 * time.Second,
	}
}

// newTestServer 在进程内跑生产的 HTTP handler，只返回 httptest 服务器——大多
// 数测试要的也就这么多。静态相关测试在建服务器之前改配置（如 WWW）。
// newTestServer runs the production HTTP handler in-process and returns only
// the httptest server, which is all most tests need. Static tests mutate the
// config (e.g. WWW) before the server is built.
func newTestServer(t *testing.T, mutate func(*config.Config)) *httptest.Server {
	t.Helper()
	_, ts := newTestServerWith(t, mutate)
	return ts
}

// newTestServerWith 是 newTestServer 再加服务句柄，给要断言内部状态迁移
// （会话注册表）的测试用。
// newTestServerWith is newTestServer plus the server handle, for tests that
// assert internal state transitions (the session registry).
func newTestServerWith(t *testing.T, mutate func(*config.Config)) (*server, *httptest.Server) {
	t.Helper()
	cfg := newTestConfig()
	cfg.WWW = t.TempDir()
	if mutate != nil {
		mutate(&cfg)
	}
	s := newServer(cfg)
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return s, ts
}

func dialWS(t *testing.T, ts *httptest.Server) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// writeMsg 发送一个 JSON 文本帧。消息形状即线上信封：扁平 method 加可选的
// transaction_id。
// writeMsg sends one JSON text frame. Message shape is the wire envelope:
// flat method plus optional transaction_id.
func writeMsg(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := conn.WriteJSON(v); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// readMsg 把一个 JSON 文本帧读进 v，2 秒读不到就失败。
// readMsg reads one JSON text frame into v, failing the test after 2s.
func readMsg(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	readMsgWithin(t, conn, v, 2*time.Second)
}

// readMsgWithin 是带显式期限的 readMsg。要等好几秒的预算耗尽后才发出的帧，
// 期限就得比那个预算更长。
// readMsgWithin is readMsg with an explicit deadline. A frame that is only
// sent once a multi-second budget ends needs a deadline longer than that budget.
func readMsgWithin(t *testing.T, conn *websocket.Conn, v any, d time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(d))
	if err := conn.ReadJSON(v); err != nil {
		t.Fatalf("read: %v", err)
	}
}

// leaveAndSync 在同一条连接上先发 leave 再发 ping。pong 要等 leave 处理完才
// 会被应答（一条会话按顺序处理消息），所以收到它就证明 Seat 已释放。
// leaveAndSync sends a leave, then a ping on the same connection. The pong is
// only answered after the leave has been processed (one session handles its
// messages in order), so receiving it proves the Seat is already freed.
func leaveAndSync(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	writeMsg(t, conn, map[string]any{"method": protocol.MethodLeave})
	writeMsg(t, conn, map[string]any{"method": protocol.MethodPing, "transaction_id": "sync"})
	var pong protocol.Pong
	readMsg(t, conn, &pong)
	if pong.Method != protocol.MethodPong || pong.TransactionID != "sync" {
		t.Fatalf("got %+v, want pong echoing sync", pong)
	}
}

// collectUntilPong 用一个 ping 对齐节奏，返回它的 pong 之前收到的所有消息，
// 测试由此能断言「送到了什么」，也能断言「没多送别的」。
// collectUntilPong syncs on a ping and returns every message received before
// the pong, so a test can assert exactly what was delivered — and that
// nothing else was.
func collectUntilPong(t *testing.T, conn *websocket.Conn, txn string) []json.RawMessage {
	t.Helper()
	writeMsg(t, conn, map[string]any{"method": protocol.MethodPing, "transaction_id": txn})
	var out []json.RawMessage
	for {
		var raw json.RawMessage
		readMsg(t, conn, &raw)
		var env struct {
			Method        string `json:"method"`
			TransactionID string `json:"transaction_id"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("message %s is not JSON: %v", raw, err)
		}
		if env.Method == protocol.MethodPong && env.TransactionID == txn {
			return out
		}
		out = append(out, raw)
	}
}

// defaultTestToken 是每个助手入会都带的 Room 口令。空串不再表示「没有口
// 令」：第一个 Member 把这个 token 写上 Room，后来者必须匹配它。
// defaultTestToken is the Room password every helper join carries. Empty no
// longer means "no password": the first Member writes this token onto the
// Room and later Members must match it.
const defaultTestToken = "testpass1"

func joinMsg(txn, roomID, userID string) map[string]any {
	m := map[string]any{
		"method":  protocol.MethodJoin,
		"user_id": userID,
		"token":   defaultTestToken,
	}
	if txn != "" {
		m["transaction_id"] = txn
	}
	if roomID != "" {
		m["room_id"] = roomID
	}
	return m
}

func offerMsg(txn, sdp string) map[string]any {
	return map[string]any{"method": protocol.MethodOffer, "transaction_id": txn, "sdp": sdp}
}

// joinOne 经 WS 让一个 Member 入会并返回他的 join_accept，测试要老老实实搭
// Room 状态，靠的就是它。
// joinOne joins one Member over WS and returns their join_accept, which is
// what tests need to set up Room state the honest way.
func joinOne(t *testing.T, ts *httptest.Server, roomID, userID string) protocol.JoinAccept {
	t.Helper()
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("txn-"+userID, roomID, userID))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Layout.Mids == nil {
		t.Fatalf("%s got %+v, want join_accept with a Layout", userID, acc)
	}
	return acc
}
