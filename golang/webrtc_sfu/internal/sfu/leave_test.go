package sfu

import (
	"testing"

	"encoding/json"
	"github.com/gorilla/websocket"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
	"net/http/httptest"
)

// The eager-leave transaction (ticket 07): a departure — an explicit leave or
// the WebSocket dying — goes through one and the same path. The departed
// Member's transport is deleted from the media plane with the id and token
// retained at join, the Seat is freed, every remaining Member's whole table is
// re-pushed with the freed Seat's declaration cleared, and the updated table
// reaches every remaining Member over WS. A media-plane failure never blocks
// the Seat from being freed nor the remaining Members from being updated.

// joinAndNegotiate drives one Member through join + offer to a delivered
// answer, so their transport credentials are retained and their table bound.
// The fake auto-numbers transports per negotiate call, so the Nth Member to
// negotiate holds transport-N. The post-answer seat_update (ticket 06: the
// table the client renders from) is consumed here so callers can sync on the
// next frame they care about; joinAndNegotiateWithTable returns it.
func joinAndNegotiate(t *testing.T, ts *httptest.Server, roomID, userID string) (*websocket.Conn, protocol.JoinAccept) {
	conn, acc, _ := joinAndNegotiateWithTable(t, ts, roomID, userID)
	return conn, acc
}

// joinAndNegotiateWithTable is joinAndNegotiate plus the post-answer
// seat_update frame the Member received.
func joinAndNegotiateWithTable(t *testing.T, ts *httptest.Server, roomID, userID string) (*websocket.Conn, protocol.JoinAccept, json.RawMessage) {
	t.Helper()
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", roomID, userID))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("%s got %+v, want join_accept", userID, acc)
	}
	writeMsg(t, conn, offerMsg("tx-"+userID, testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, conn, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("%s got %+v, want answer", userID, ans)
	}
	var table json.RawMessage
	readMsg(t, conn, &table)
	assertSeatUpdateMethod(t, table)
	return conn, acc, table
}

// assertSeatUpdateMethod fails unless the frame is a seat_update.
func assertSeatUpdateMethod(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var env struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("frame %s is not JSON: %v", raw, err)
	}
	if env.Method != protocol.MethodSeatUpdate {
		t.Fatalf("frame %s is not a seat_update", raw)
	}
}

func TestLeaveDeletesTransportAndClearsFreedSeatDeclaration(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	joinAndNegotiate(t, ts, "room-a", "bob")
	joinAndNegotiate(t, ts, "room-a", "carol")

	// Drain what earlier joins pushed to alice before syncing on her leave.
	collectUntilPong(t, alice, "pre-leave")
	fake.ResetRequests()
	leaveAndSync(t, alice)

	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (1 delete + 2 rebinds): %+v", len(reqs), reqs)
	}

	// The departure deletes exactly the transport whose credentials were
	// retained at join, before anyone is re-bound.
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// Every remaining Member's whole table is pushed, in Seat order, with
	// alice's freed Seat 1 carried as a cleared declaration (present, empty
	// rtp_id) rather than dropped — so the media plane stops reading her
	// source — and every other Seat keeps its Occupant.
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webrtc_sfu_bind")
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":"carol","stream":"carol"}
	]}`)
	fakeplane.AssertRequest(t, reqs[2], "POST", "/index/api/webrtc_sfu_bind")
	fakeplane.BodyIsJSON(t, reqs[2], `{"id":"transport-3","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"2","video_mid":"4","audio_mid":"5","rtp_id":"bob","stream":"bob"}
	]}`)
}

func TestLeaveBroadcastsSeatUpdateToRemainingMembers(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")

	collectUntilPong(t, alice, "pre-leave")
	// Every earlier join pushed a table to the Members already in the Room;
	// drain those first so the assertions below see only the leave's fan-out.
	collectUntilPong(t, bob, "pre-bob")
	collectUntilPong(t, carol, "pre-carol")
	leaveAndSync(t, alice)

	// bob holds Seat 2: his table covers Seats 1 and 3 — never his own Slot.
	// alice's freed Seat 1 is vacant and unresolved; carol still holds 3.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	if len(bobMsgs) != 1 {
		t.Fatalf("bob got %d messages before the pong, want exactly 1 seat_update: %s", len(bobMsgs), bobMsgs)
	}
	fakeplane.JSONEqual(t, bobMsgs[0], `{"method":"seat_update","host_user_id":"bob","seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false},
		{"seat_id":"3","user_id":"carol","stream":"carol","resolved":false}
	]}`)

	// carol holds Seat 3: her table covers Seats 1 and 2, bob on 2.
	carolMsgs := collectUntilPong(t, carol, "sync-carol")
	if len(carolMsgs) != 1 {
		t.Fatalf("carol got %d messages before the pong, want exactly 1 seat_update: %s", len(carolMsgs), carolMsgs)
	}
	fakeplane.JSONEqual(t, carolMsgs[0], `{"method":"seat_update","host_user_id":"bob","seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false},
		{"seat_id":"2","user_id":"bob","stream":"bob","resolved":false}
	]}`)

	// The departing Member gets no leave response and no table.
	if msgs := collectUntilPong(t, alice, "sync-alice"); len(msgs) != 0 {
		t.Fatalf("alice got %s after leaving, want nothing", msgs)
	}
}

func TestLeaveDeleteFailureStillFreesSeatAndUpdatesMembers(t *testing.T) {
	fake := fakeplane.New(t)
	fake.DeleteStatus = 500 // a delete_webrtc failure must not block the departure
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	// Drain what earlier joins pushed to alice before syncing on her leave.
	collectUntilPong(t, alice, "pre-leave")
	fake.ResetRequests()
	leaveAndSync(t, alice)

	// The deletion was attempted with the retained credentials; its failure
	// changes nothing about the departure.
	reqs := fake.Requests()
	deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != 1 {
		t.Fatalf("got %d deletes, want exactly 1 attempt: %+v", len(deletes), deletes)
	}
	if q := deletes[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// The remaining Member is still updated: the media plane still gets the
	// cleared whole table ...
	binds := fakeplane.Filter(reqs, "POST", "/index/api/webrtc_sfu_bind")
	if len(binds) != 1 {
		t.Fatalf("got %d binds, want 1 (the delete failure must not skip it): %+v", len(binds), binds)
	}
	fakeplane.BodyIsJSON(t, binds[0], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null}
	]}`)
	// ... and the client still gets the updated table.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	if len(bobMsgs) != 1 {
		t.Fatalf("bob got %d messages, want exactly 1 seat_update: %s", len(bobMsgs), bobMsgs)
	}
	fakeplane.JSONEqual(t, bobMsgs[0], `{"method":"seat_update","host_user_id":"bob","seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false}
	]}`)

	// And the Seat was freed: the next join lands in it.
	dave := dialWS(t, ts)
	writeMsg(t, dave, joinMsg("", "room-a", "dave"))
	var daveAcc protocol.JoinAccept
	readMsg(t, dave, &daveAcc)
	if daveAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("dave got %+v, want join_accept despite the delete failure", daveAcc)
	}
	if got := testkit.SeatFromLayout(t, daveAcc.Layout); got != 1 {
		t.Errorf("dave seat = %d, want 1 (freed despite the failed deletion)", got)
	}
}

func TestSecondLeaveIsNoOp(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")

	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-"+name)
	}
	collectUntilPong(t, alice, "pre-alice")
	leaveAndSync(t, alice)
	fake.ResetRequests()

	// A second leave for the same Member is ignored: no deletion, no
	// re-bind, no second update to anyone.
	leaveAndSync(t, alice)
	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("a repeated leave hit the media plane, want a no-op: %+v", reqs)
	}
	for name, conn := range map[string]*websocket.Conn{"bob": bob, "carol": carol} {
		msgs := collectUntilPong(t, conn, "sync-"+name+"-2")
		if len(msgs) != 1 {
			t.Fatalf("%s got %d messages, want exactly the one seat_update from the first leave: %s", name, len(msgs), msgs)
		}
	}

	// The Seat was freed exactly once: one more Member fits, one more does
	// not.
	dave := dialWS(t, ts)
	writeMsg(t, dave, joinMsg("", "room-a", "dave"))
	var daveAcc protocol.JoinAccept
	readMsg(t, dave, &daveAcc)
	if got := testkit.SeatFromLayout(t, daveAcc.Layout); got != 1 {
		t.Fatalf("dave seat = %d, want 1", got)
	}
	eve := dialWS(t, ts)
	writeMsg(t, eve, joinMsg("", "room-a", "eve"))
	var eveRej protocol.JoinReject
	readMsg(t, eve, &eveRej)
	if eveRej.Method != protocol.MethodJoinReject || eveRej.Code != protocol.ErrCodeRoomFull {
		t.Fatalf("eve got %+v, want join_reject %s (only one Seat was freed)", eveRej, protocol.ErrCodeRoomFull)
	}
}

func TestWebSocketDeathGoesThroughTheSameLeavePath(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	fake.ResetRequests()
	// The connection dies without a leave message: that is all the server
	// sees. The departure must go through the very same path — same
	// deletion, same cleared table, same seat_update.
	alice.Close()

	// The departure surfaces at bob as the same seat_update an explicit
	// leave produces (the server notices the dead connection asynchronously;
	// the read blocks until the update arrives).
	var raw json.RawMessage
	readMsg(t, bob, &raw)
	fakeplane.JSONEqual(t, raw, `{"method":"seat_update","host_user_id":"bob","seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false}
	]}`)
	if msgs := collectUntilPong(t, bob, "sync-bob"); len(msgs) != 0 {
		t.Fatalf("bob got %s after the seat_update, want nothing else", msgs)
	}

	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("media plane got %d requests, want 2 (1 delete + 1 rebind): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webrtc_sfu_bind")
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null}
	]}`)
}

func TestLastLeaveDestroysRoomAndDeletesTransport(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")

	// Drain what earlier joins pushed to alice before syncing on her leave.
	collectUntilPong(t, alice, "pre-leave")
	fake.ResetRequests()
	leaveAndSync(t, alice)

	// The last Member's transport is deleted like any other — and nobody is
	// re-bound or updated, because the Room is gone.
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1 (just the delete): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// The Room is destroyed: a later join to the same room_id starts a
	// fresh Room at the lowest Seat.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("bob got %+v, want join_accept in a fresh room", bobAcc)
	}
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 1 {
		t.Errorf("bob seat = %d, want 1 (fresh room)", got)
	}
}

func TestFreedSeatReusedBeforeHigherFreeSeat(t *testing.T) {
	ts := newTestServer(t, func(c *config.Config) { c.MaxPeers = 3 })

	// joinSeat joins one Member and reports the Seat their layout.Layout reveals.
	joinSeat := func(userID string) (*websocket.Conn, int) {
		conn := dialWS(t, ts)
		writeMsg(t, conn, joinMsg("", "room-a", userID))
		var acc protocol.JoinAccept
		readMsg(t, conn, &acc)
		if acc.Method != protocol.MethodJoinAccept {
			t.Fatalf("%s got %+v, want join_accept", userID, acc)
		}
		return conn, testkit.SeatFromLayout(t, acc.Layout)
	}

	if _, got := joinSeat("alice"); got != 1 {
		t.Fatalf("alice seat = %d, want 1", got)
	}
	bob, got := joinSeat("bob")
	if got != 2 {
		t.Fatalf("bob seat = %d, want 2", got)
	}
	carol, got := joinSeat("carol")
	if got != 3 {
		t.Fatalf("carol seat = %d, want 3", got)
	}

	// Leave Seats 3 and then 2, so two Seats are free and the next join
	// must take the lower one — not the first freed, not the highest.
	leaveAndSync(t, carol)
	// carol's departure left one seat_update pending on bob; drain it (and
	// assert it) before bob's own leave syncs on its pong.
	if msgs := collectUntilPong(t, bob, "drain-bob"); len(msgs) != 1 {
		t.Fatalf("bob got %d messages from carol's leave, want 1: %s", len(msgs), msgs)
	}
	leaveAndSync(t, bob)

	if _, got := joinSeat("dave"); got != 2 {
		t.Errorf("dave seat = %d, want 2 (the lower of two free Seats)", got)
	}
	if _, got := joinSeat("eve"); got != 3 {
		t.Errorf("eve seat = %d, want 3", got)
	}
}
