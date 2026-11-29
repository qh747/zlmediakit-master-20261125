package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// newTestServer runs the production HTTP handler in-process. Static tests
// mutate the config (e.g. WWW) before the server is built.
func newTestServer(t *testing.T, mutate func(*Config)) *httptest.Server {
	t.Helper()
	cfg := Config{
		Addr:        "ignored-in-tests",
		ZLMURL:      "http://127.0.0.1:80",
		Secret:      "test-secret",
		MaxPeers:    3,
		WWW:         t.TempDir(),
		ReadTimeout: 5 * time.Second,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	ts := httptest.NewServer(newServer(cfg).handler())
	t.Cleanup(ts.Close)
	return ts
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
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := conn.ReadJSON(v); err != nil {
		t.Fatalf("read: %v", err)
	}
}

// leaveAndSync sends a leave, then a ping on the same connection. The pong is
// only answered after the leave has been processed (one session handles its
// messages in order), so receiving it proves the Seat is already freed.
func leaveAndSync(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	writeMsg(t, conn, map[string]any{"method": "leave"})
	writeMsg(t, conn, map[string]any{"method": "ping", "transaction_id": "sync"})
	var pong pongMessage
	readMsg(t, conn, &pong)
	if pong.Method != methodPong || pong.TransactionID != "sync" {
		t.Fatalf("got %+v, want pong echoing sync", pong)
	}
}

// collectUntilPong syncs on a ping and returns every message received before
// the pong, so a test can assert exactly what was delivered — and that
// nothing else was.
func collectUntilPong(t *testing.T, conn *websocket.Conn, txn string) []json.RawMessage {
	t.Helper()
	writeMsg(t, conn, map[string]any{"method": "ping", "transaction_id": txn})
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
		if env.Method == methodPong && env.TransactionID == txn {
			return out
		}
		out = append(out, raw)
	}
}

// jsonEqual fails unless the raw message is JSON equal to want.
func jsonEqual(t *testing.T, got []byte, want string) {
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

func joinMsg(txn, roomID, userID string) map[string]any {
	m := map[string]any{"method": "join", "user_id": userID}
	if txn != "" {
		m["transaction_id"] = txn
	}
	if roomID != "" {
		m["room_id"] = roomID
	}
	return m
}

func TestWSJoinTwoClientsGetDistinctSeats(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxPeers = 3 })

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-alice", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)
	if acc.Method != "join_accept" {
		t.Fatalf("method = %q, want join_accept", acc.Method)
	}
	if acc.TransactionID != "tx-alice" {
		t.Errorf("transaction_id = %q, want tx-alice", acc.TransactionID)
	}
	if acc.RoomID != "room-a" || acc.UserID != "alice" {
		t.Errorf("room_id/user_id = %q/%q, want room-a/alice", acc.RoomID, acc.UserID)
	}
	if got := len(acc.Layout.Mids); got != 2*3 {
		t.Errorf("alice got %d m-lines, want %d", got, 2*3)
	}
	aliceSeat := seatFromLayout(t, acc.Layout)
	if aliceSeat != 1 {
		t.Errorf("alice seat = %d, want 1 (lowest free)", aliceSeat)
	}
	// alice holds Seat 1 in a 3-Seat Room: mids 0,1 then 4,5,6,7.
	assertMidSet(t, acc.Layout, []string{"0", "1", "4", "5", "6", "7"})

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-bob", "room-a", "bob"))
	var bobAcc joinAccept
	readMsg(t, bob, &bobAcc)
	bobSeat := seatFromLayout(t, bobAcc.Layout)
	if bobSeat == aliceSeat {
		t.Errorf("bob got the same seat as alice: %d", bobSeat)
	}
	if bobSeat != 2 {
		t.Errorf("bob seat = %d, want 2", bobSeat)
	}
	// bob holds Seat 2: mids 0,1 then 2,3,6,7 (4,5 missing).
	assertMidSet(t, bobAcc.Layout, []string{"0", "1", "2", "3", "6", "7"})

	// Uplink pair sits at mid 0/1 in every Layout.
	for name, l := range map[string]Layout{"alice": acc.Layout, "bob": bobAcc.Layout} {
		if g := l.Mids[0]; g.Mid != "0" || g.Kind != "uplink" || g.Type != "audio" || g.Direction != "sendonly" {
			t.Errorf("%s uplink mid 0 = %+v", name, g)
		}
		if g := l.Mids[1]; g.Mid != "1" || g.Kind != "uplink" || g.Type != "video" || g.Direction != "sendonly" {
			t.Errorf("%s uplink mid 1 = %+v", name, g)
		}
	}
}

func TestWSJoinAcceptCarriesEmptyIceServers(t *testing.T) {
	ts := newTestServer(t, nil)
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))

	var raw map[string]json.RawMessage
	readMsg(t, conn, &raw)
	rawIce, ok := raw["ice_servers"]
	if !ok {
		t.Fatal("join_accept has no ice_servers field")
	}
	var ice []ICEServer
	if err := json.Unmarshal(rawIce, &ice); err != nil {
		t.Fatalf("ice_servers %s: %v", rawIce, err)
	}
	if len(ice) != 0 {
		t.Errorf("ice_servers = %v, want empty array at this stage", ice)
	}
	if strings.TrimSpace(string(rawIce)) != "[]" {
		t.Errorf("ice_servers = %s, want [] (present but empty)", rawIce)
	}
}

func TestWSRoomFullLeavesRoomUntouched(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxPeers = 2 })

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var aliceAcc joinAccept
	readMsg(t, alice, &aliceAcc)
	if aliceAcc.Method != methodJoinAccept {
		t.Fatalf("alice got %+v, want join_accept", aliceAcc)
	}

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc joinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.Method != methodJoinAccept {
		t.Fatalf("bob got %+v, want join_accept", bobAcc)
	}

	carol := dialWS(t, ts)
	writeMsg(t, carol, joinMsg("tx-carol", "room-a", "carol"))
	var rej joinReject
	readMsg(t, carol, &rej)
	if rej.Method != methodJoinReject || rej.Code != ErrCodeRoomFull {
		t.Fatalf("got %+v, want join_reject %s", rej, ErrCodeRoomFull)
	}
	if rej.TransactionID != "tx-carol" {
		t.Errorf("transaction_id = %q, want tx-carol", rej.TransactionID)
	}

	// The rejected join must not have touched the Room: carol is still
	// rejected, and one leave frees exactly one seat for her.
	writeMsg(t, carol, joinMsg("", "room-a", "carol"))
	var rej2 joinReject
	readMsg(t, carol, &rej2)
	if rej2.Code != ErrCodeRoomFull {
		t.Fatalf("second attempt code = %s, want %s", rej2.Code, ErrCodeRoomFull)
	}

	leaveAndSync(t, alice)

	writeMsg(t, carol, joinMsg("", "room-a", "carol"))
	var carolAcc joinAccept
	readMsg(t, carol, &carolAcc)
	if carolAcc.Method != methodJoinAccept {
		t.Fatalf("carol got %+v, want join_accept", carolAcc)
	}
	if got := seatFromLayout(t, carolAcc.Layout); got != 1 {
		t.Errorf("carol seat = %d, want 1 (alice's freed seat)", got)
	}
}

func TestWSLeaveFreesSeatForNextJoin(t *testing.T) {
	ts := newTestServer(t, func(c *Config) { c.MaxPeers = 2 })

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)

	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc joinAccept
	readMsg(t, bob, &bobAcc)

	leaveAndSync(t, alice)

	carol := dialWS(t, ts)
	writeMsg(t, carol, joinMsg("", "room-a", "carol"))
	var carolAcc joinAccept
	readMsg(t, carol, &carolAcc)
	if got := seatFromLayout(t, carolAcc.Layout); got != 1 {
		t.Errorf("carol seat = %d, want 1", got)
	}
}

func TestWSLastLeaveDestroysRoom(t *testing.T) {
	ts := newTestServer(t, nil)

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)
	if got := seatFromLayout(t, acc.Layout); got != 1 {
		t.Fatalf("alice seat = %d, want 1", got)
	}
	leaveAndSync(t, alice)

	// The Room is gone: a later join to the same room_id gets a fresh Layout
	// at the lowest Seat.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc joinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.RoomID != "room-a" {
		t.Errorf("room_id = %q, want room-a", bobAcc.RoomID)
	}
	if got := seatFromLayout(t, bobAcc.Layout); got != 1 {
		t.Errorf("bob seat = %d, want 1", got)
	}
}

func TestWSGeneratesRoomID(t *testing.T) {
	ts := newTestServer(t, nil)

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)
	if acc.RoomID == "" {
		t.Fatal("join_accept room_id empty, want a generated id")
	}
	if !idPattern.MatchString(acc.RoomID) {
		t.Errorf("generated room_id %q violates the permitted character set", acc.RoomID)
	}

	// The generated id addresses the Room: a second Member joining it lands
	// in the next seat.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", acc.RoomID, "bob"))
	var bobAcc joinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.RoomID != acc.RoomID {
		t.Errorf("bob room_id = %q, want %q", bobAcc.RoomID, acc.RoomID)
	}
	if got := seatFromLayout(t, bobAcc.Layout); got != 2 {
		t.Errorf("bob seat = %d, want 2", got)
	}
}

func TestWSRejectsBadCharset(t *testing.T) {
	ts := newTestServer(t, nil)
	cases := []struct {
		name   string
		roomID string
		userID string
	}{
		{name: "room_id with slash", roomID: "a/b", userID: "alice"},
		{name: "room_id with space", roomID: "a b", userID: "alice"},
		{name: "room_id non-ascii", roomID: "会议室", userID: "alice"},
		{name: "user_id empty", roomID: "room-a", userID: ""},
		{name: "user_id with slash", roomID: "room-a", userID: "a/b"},
		{name: "user_id with space", roomID: "room-a", userID: "a b"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			conn := dialWS(t, ts)
			writeMsg(t, conn, joinMsg("", c.roomID, c.userID))
			var rej joinReject
			readMsg(t, conn, &rej)
			if rej.Method != "join_reject" || rej.Code != ErrCodeInvalidArgument {
				t.Fatalf("got %+v, want join_reject %s", rej, ErrCodeInvalidArgument)
			}

			// A rejected join must not poison the connection: a valid join
			// afterwards succeeds.
			writeMsg(t, conn, joinMsg("", fmt.Sprintf("room-ok-%d", i), "alice"))
			var acc joinAccept
			readMsg(t, conn, &acc)
			if acc.Method != "join_accept" {
				t.Fatalf("got %+v, want join_accept", acc)
			}
		})
	}
}

func TestWSEnvelopeErrors(t *testing.T) {
	ts := newTestServer(t, nil)
	conn := dialWS(t, ts)

	// A malformed frame is answered with a non-fatal error message.
	conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if err := conn.WriteMessage(websocket.TextMessage, []byte("{not json")); err != nil {
		t.Fatalf("write: %v", err)
	}
	var em errorMessage
	readMsg(t, conn, &em)
	if em.Method != "error" || em.Code != ErrCodeInvalidArgument {
		t.Fatalf("got %+v, want error %s", em, ErrCodeInvalidArgument)
	}

	// An unknown method is answered the same way. `offer` is implemented
	// (ticket 04), so the unknown method here is anything else.
	writeMsg(t, conn, map[string]any{"method": "bogus", "transaction_id": "tx1", "sdp": "v=0"})
	readMsg(t, conn, &em)
	if em.Method != "error" || em.Code != ErrCodeInvalidArgument {
		t.Fatalf("got %+v, want error %s", em, ErrCodeInvalidArgument)
	}
	if em.TransactionID != "tx1" {
		t.Errorf("transaction_id = %q, want tx1", em.TransactionID)
	}

	// The connection survives both errors.
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, conn, &acc)
	if acc.Method != "join_accept" {
		t.Fatalf("got %+v, want join_accept", acc)
	}
}

func assertMidSet(t *testing.T, l Layout, want []string) {
	t.Helper()
	got := midSet(l)
	if len(got) != len(want) {
		t.Errorf("layout has %d mids %v, want %d %v", len(got), l.Mids, len(want), want)
		return
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("mid %s missing from layout %v", w, l.Mids)
		}
	}
}
