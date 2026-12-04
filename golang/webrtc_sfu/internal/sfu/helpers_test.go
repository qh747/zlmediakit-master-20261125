package sfu

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

// newTestConfig is the config every in-process test server runs with.
func newTestConfig() config.Config {
	return config.Config{
		Addr:        "ignored-in-tests",
		ZLMURL:      "http://127.0.0.1:80",
		Secret:      "test-secret",
		MaxPeers:    3,
		WWW:         "", // filled by the caller with t.TempDir()
		ReadTimeout: 5 * time.Second,
	}
}

// newTestServer runs the production HTTP handler in-process and returns only
// the httptest server, which is all most tests need. Static tests mutate the
// config (e.g. WWW) before the server is built.
func newTestServer(t *testing.T, mutate func(*config.Config)) *httptest.Server {
	t.Helper()
	_, ts := newTestServerWith(t, mutate)
	return ts
}

// newTestServerWith is newTestServer plus the server handle, for tests that
// assert internal state transitions (liveness, the session registry).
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

// writeMsg sends one JSON text frame. Message shape is the wire envelope:
// flat method plus optional transaction_id.
func writeMsg(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := conn.WriteJSON(v); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// readMsg reads one JSON text frame into v, failing the test after 2s.
func readMsg(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	readMsgWithin(t, conn, v, 2*time.Second)
}

// readMsgWithin is readMsg with an explicit deadline. A frame that is only
// sent once a multi-second budget ends needs a deadline longer than that budget.
func readMsgWithin(t *testing.T, conn *websocket.Conn, v any, d time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(d))
	if err := conn.ReadJSON(v); err != nil {
		t.Fatalf("read: %v", err)
	}
}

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
