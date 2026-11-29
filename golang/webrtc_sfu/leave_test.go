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
