package main

import (
	"testing"
)

// The join transaction (spec 入场事务): the offer is linted against the
// Layout first, negotiated, every Member's whole Seat table is bound, and the
// answer is delivered only after every binding has succeeded.

func offerMsg(txn, sdp string) map[string]any {
	return map[string]any{"method": "offer", "transaction_id": txn, "sdp": sdp}
}

// answerFor builds the answer SDP the fake returns: the Layout's m-lines
// mirrored with the directions flipped, the way a real answer mirrors an
// offer.
func answerFor(l Layout) string {
	sections := make([]sdpSection, 0, len(l.Mids))
	for _, m := range l.Mids {
		dir := directionRecvonly
		if m.Direction == directionRecvonly {
			dir = directionSendonly
		}
		sections = append(sections, sdpSection{kind: m.Type, mid: m.Mid, direction: dir})
	}
	return makeSDP(sections)
}

func TestOfferNegotiatesBindsAndAnswers(t *testing.T) {
	fake := newFakeMediaPlane(t)
	answer := answerFor(buildLayout(3, 1)) // any 6-m-line answer: only the count is checked
	fake.answerSDP = answer
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	// alice joins and offers.
	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-a", "room-a", "alice"))
	var aliceAcc joinAccept
	readMsg(t, alice, &aliceAcc)
	offerA := offerFor(aliceAcc.Layout)

	fake.ResetRequests()
	writeMsg(t, alice, offerMsg("tx-a-offer", offerA))
	var aliceAns answerMessage
	readMsg(t, alice, &aliceAns)
	if aliceAns.Method != methodAnswer || aliceAns.TransactionID != "tx-a-offer" {
		t.Fatalf("alice got %+v, want answer echoing tx-a-offer", aliceAns)
	}
	if aliceAns.SDP != answer {
		t.Errorf("answer SDP = %q, want the media plane's SDP unchanged", aliceAns.SDP)
	}
	if aliceAns.TransportID != "transport-1" {
		t.Errorf("transport_id = %q, want transport-1", aliceAns.TransportID)
	}

	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("media plane got %d requests, want 2 (negotiate + bind): %+v", len(reqs), reqs)
	}
	assertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "alice" {
		t.Errorf("negotiate query = %v, want app=room-a&stream=alice", q)
	}
	if trimForCompare(reqs[0].Body) != trimForCompare(offerA) {
		t.Errorf("negotiate body = %q, want the offer SDP", reqs[0].Body)
	}
	assertRequest(t, reqs[1], "POST", "/index/api/webrtc_sfu_bind")
	// alice holds Seat 1: her table is Seats 2 and 3, both vacant, carried
	// as empty declarations rather than skipped.
	bodyIsJSON(t, reqs[1], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)

	// bob joins and offers: now every Member's table is bound, the newcomer
	// included.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-b", "room-a", "bob"))
	var bobAcc joinAccept
	readMsg(t, bob, &bobAcc)
	offerB := offerFor(bobAcc.Layout)

	fake.ResetRequests()
	writeMsg(t, bob, offerMsg("tx-b-offer", offerB))
	var bobAns answerMessage
	readMsg(t, bob, &bobAns)
	if bobAns.Method != methodAnswer || bobAns.SDP != answer || bobAns.TransportID != "transport-2" {
		t.Fatalf("bob got %+v, want answer with the media plane SDP and transport-2", bobAns)
	}

	reqs = fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (negotiate + 2 binds): %+v", len(reqs), reqs)
	}
	assertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "bob" {
		t.Errorf("negotiate query = %v, want app=room-a&stream=bob", q)
	}
	// The newcomer's own table first: every Seat but their own, stream ==
	// user_id, vacant Seats as empty declarations.
	assertRequest(t, reqs[1], "POST", "/index/api/webrtc_sfu_bind")
	bodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":"alice","stream":"alice"},
		{"seat_id":"3","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
	// Then the existing Member's whole table on their own transport.
	assertRequest(t, reqs[2], "POST", "/index/api/webrtc_sfu_bind")
	bodyIsJSON(t, reqs[2], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"4","audio_mid":"5","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
}

func TestJoinCompletesWithUnresolvedBinds(t *testing.T) {
	// Every echoed Seat is resolved=false — the documented late-publisher
	// state. The join must complete and deliver the answer anyway.
	fake := newFakeMediaPlane(t)
	fake.answerSDP = answerFor(buildLayout(2, 1))
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, conn, &acc)

	writeMsg(t, conn, offerMsg("tx", offerFor(acc.Layout)))
	var ans answerMessage
	readMsg(t, conn, &ans)
	if ans.Method != methodAnswer {
		t.Fatalf("got %+v, want answer despite unresolved binds", ans)
	}
}

// The lint contract (ticket 04 criteria 1-3): a structurally wrong offer is
// rejected as BAD_LAYOUT or BAD_DIRECTION and the media plane receives ZERO
// requests — no transport is created that would then need deleting. The
// Member stays joined and may retry with a corrected offer.

func TestOfferLintRejectsWithoutTouchingMediaPlane(t *testing.T) {
	fake := newFakeMediaPlane(t)
	fake.answerSDP = answerFor(buildLayout(3, 1))
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, conn, &acc)
	offer := offerFor(acc.Layout)
	sections := sectionsOf(offer)

	unknownMid := func(in []sdpSection) []sdpSection {
		out := append([]sdpSection(nil), in...)
		out[len(out)-1].mid = "99"
		return out
	}
	wrongDirection := func(in []sdpSection) []sdpSection {
		out := append([]sdpSection(nil), in...)
		out[0].direction = directionRecvonly // uplink must be sendonly
		return out
	}

	cases := []struct {
		name   string
		code   string
		mutate func([]sdpSection) []sdpSection
	}{
		{name: "m-line count differs", code: ErrCodeBadLayout, mutate: dropLastOf},
		{name: "mid set differs", code: ErrCodeBadLayout, mutate: unknownMid},
		{name: "direction differs", code: ErrCodeBadDirection, mutate: wrongDirection},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.ResetRequests()
			writeMsg(t, conn, offerMsg("tx-bad", makeSDP(c.mutate(sections))))
			var em errorMessage
			readMsg(t, conn, &em)
			if em.Method != methodError || em.Code != c.code {
				t.Fatalf("got %+v, want error %s", em, c.code)
			}
			if em.TransactionID != "tx-bad" {
				t.Errorf("transaction_id = %q, want tx-bad", em.TransactionID)
			}
			if n := len(fake.Requests()); n != 0 {
				t.Fatalf("media plane got %d requests, want 0: %+v", n, fake.Requests())
			}
		})
	}

	// The rejected offers changed nothing: the Member is still joined and a
	// conforming offer completes the transaction.
	fake.ResetRequests()
	writeMsg(t, conn, offerMsg("tx-ok", offer))
	var ans answerMessage
	readMsg(t, conn, &ans)
	if ans.Method != methodAnswer {
		t.Fatalf("got %+v, want answer after a corrected offer", ans)
	}
	if len(fake.Requests()) == 0 {
		t.Fatal("a corrected offer produced no media-plane requests")
	}
}
