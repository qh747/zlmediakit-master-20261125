package main

import (
	"net/http/httptest"
	"testing"

	"github.com/gorilla/websocket"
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
// negotiate holds transport-N.
func joinAndNegotiate(t *testing.T, ts *httptest.Server, roomID, userID string) (*websocket.Conn, joinAccept) {
	t.Helper()
	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", roomID, userID))
	var acc joinAccept
	readMsg(t, conn, &acc)
	if acc.Method != methodJoinAccept {
		t.Fatalf("%s got %+v, want join_accept", userID, acc)
	}
	writeMsg(t, conn, offerMsg("tx-"+userID, offerFor(acc.Layout)))
	var ans answerMessage
	readMsg(t, conn, &ans)
	if ans.Method != methodAnswer {
		t.Fatalf("%s got %+v, want answer", userID, ans)
	}
	return conn, acc
}

func TestLeaveDeletesTransportAndClearsFreedSeatDeclaration(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	joinAndNegotiate(t, ts, "room-a", "bob")
	joinAndNegotiate(t, ts, "room-a", "carol")

	fake.ResetRequests()
	leaveAndSync(t, alice)

	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (1 delete + 2 rebinds): %+v", len(reqs), reqs)
	}

	// The departure deletes exactly the transport whose credentials were
	// retained at join, before anyone is re-bound.
	assertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	if q := reqs[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// Every remaining Member's whole table is pushed, in Seat order, with
	// alice's freed Seat 1 carried as a cleared declaration (present, empty
	// rtp_id) rather than dropped — so the media plane stops reading her
	// source — and every other Seat keeps its Occupant.
	assertRequest(t, reqs[1], "POST", "/index/api/webrtc_sfu_bind")
	bodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"6","audio_mid":"7","rtp_id":"carol","stream":"carol"}
	]}`)
	assertRequest(t, reqs[2], "POST", "/index/api/webrtc_sfu_bind")
	bodyIsJSON(t, reqs[2], `{"id":"transport-3","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"2","video_mid":"4","audio_mid":"5","rtp_id":"bob","stream":"bob"}
	]}`)
}

func TestLeaveBroadcastsSeatUpdateToRemainingMembers(t *testing.T) {
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")
	carol, _ := joinAndNegotiate(t, ts, "room-a", "carol")

	leaveAndSync(t, alice)

	// bob holds Seat 2: his table covers Seats 1 and 3 — never his own Slot.
	// alice's freed Seat 1 is vacant and unresolved; carol still holds 3.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	if len(bobMsgs) != 1 {
		t.Fatalf("bob got %d messages before the pong, want exactly 1 seat_update: %s", len(bobMsgs), bobMsgs)
	}
	jsonEqual(t, bobMsgs[0], `{"method":"seat_update","seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false},
		{"seat_id":"3","user_id":"carol","stream":"carol","resolved":false}
	]}`)

	// carol holds Seat 3: her table covers Seats 1 and 2, bob on 2.
	carolMsgs := collectUntilPong(t, carol, "sync-carol")
	if len(carolMsgs) != 1 {
		t.Fatalf("carol got %d messages before the pong, want exactly 1 seat_update: %s", len(carolMsgs), carolMsgs)
	}
	jsonEqual(t, carolMsgs[0], `{"method":"seat_update","seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false},
		{"seat_id":"2","user_id":"bob","stream":"bob","resolved":false}
	]}`)

	// The departing Member gets no leave response and no table.
	if msgs := collectUntilPong(t, alice, "sync-alice"); len(msgs) != 0 {
		t.Fatalf("alice got %s after leaving, want nothing", msgs)
	}
}

func TestLeaveDeleteFailureStillFreesSeatAndUpdatesMembers(t *testing.T) {
	fake := newFakeMediaPlane(t)
	fake.deleteStatus = 500 // a delete_webrtc failure must not block the departure
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice, _ := joinAndNegotiate(t, ts, "room-a", "alice")
	bob, _ := joinAndNegotiate(t, ts, "room-a", "bob")

	fake.ResetRequests()
	leaveAndSync(t, alice)

	// The deletion was attempted with the retained credentials; its failure
	// changes nothing about the departure.
	reqs := fake.Requests()
	deletes := filterMethodPath(reqs, "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != 1 {
		t.Fatalf("got %d deletes, want exactly 1 attempt: %+v", len(deletes), deletes)
	}
	if q := deletes[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want the retained transport-1/token-1", q)
	}

	// The remaining Member is still updated: the media plane still gets the
	// cleared whole table ...
	binds := filterMethodPath(reqs, "POST", "/index/api/webrtc_sfu_bind")
	if len(binds) != 1 {
		t.Fatalf("got %d binds, want 1 (the delete failure must not skip it): %+v", len(binds), binds)
	}
	bodyIsJSON(t, binds[0], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null}
	]}`)
	// ... and the client still gets the updated table.
	bobMsgs := collectUntilPong(t, bob, "sync-bob")
	if len(bobMsgs) != 1 {
		t.Fatalf("bob got %d messages, want exactly 1 seat_update: %s", len(bobMsgs), bobMsgs)
	}
	jsonEqual(t, bobMsgs[0], `{"method":"seat_update","seats":[
		{"seat_id":"1","user_id":null,"stream":null,"resolved":false}
	]}`)

	// And the Seat was freed: the next join lands in it.
	dave := dialWS(t, ts)
	writeMsg(t, dave, joinMsg("", "room-a", "dave"))
	var daveAcc joinAccept
	readMsg(t, dave, &daveAcc)
	if daveAcc.Method != methodJoinAccept {
		t.Fatalf("dave got %+v, want join_accept despite the delete failure", daveAcc)
	}
	if got := seatFromLayout(t, daveAcc.Layout); got != 1 {
		t.Errorf("dave seat = %d, want 1 (freed despite the failed deletion)", got)
	}
}
