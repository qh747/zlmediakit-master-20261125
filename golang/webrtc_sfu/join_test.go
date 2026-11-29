package main

import (
	"fmt"
	"net/http/httptest"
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

// The narrow rollback contract (ticket 04 criteria 7, 9 and 15): a real
// media-plane failure — the call failing, a non-200 status, an unknown or
// duplicated mid in the bind body, a hook denial surfaced as an error, or an
// answer that dropped an m-line — rolls the join back. The newcomer's
// transport is deleted, nothing half-applied is left on the media plane or in
// the Room, and the client is rejected with ZLM_ERROR. Every failing attempt
// restores exactly the same pre-join snapshot (idempotent), and the released
// Seat is handed out again on the next join.

func TestOfferRollbackMatrix(t *testing.T) {
	cases := []struct {
		name         string
		fail         []string // bind failure modes consumed per bind call, per attempt
		dropAnsMLine bool
	}{
		{name: "transport failure on the newcomer's own bind", fail: []string{"drop"}},
		{name: "transport failure on an existing Member's bind", fail: []string{"", "drop"}},
		{name: "non-200 status on an existing Member's bind", fail: []string{"", "status"}},
		{name: "unknown mid in the bind response body", fail: []string{"", "unknown_mid"}},
		{name: "duplicate mid in the bind response body", fail: []string{"", "duplicate_mid"}},
		{name: "hook denial surfaced as a bind error", fail: []string{"", "hook_denied"}},
		{name: "answer dropped an m-line (codec mismatch)", dropAnsMLine: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake, ts := roomWithAlice(t)

			// Two identical failing attempts: each must restore the same
			// pre-join snapshot, whatever the previous one left behind.
			var lastRestore string
			for attempt := 1; attempt <= 2; attempt++ {
				bob := dialWS(t, ts)
				writeMsg(t, bob, joinMsg("", "room-a", "bob"))
				var bobAcc joinAccept
				readMsg(t, bob, &bobAcc)

				fake.ResetRequests()
				fake.bindFailures = append(fake.bindFailures, c.fail...)
				fake.dropAnsMLine = c.dropAnsMLine
				txn := fmt.Sprintf("tx-bad-%d", attempt)
				writeMsg(t, bob, offerMsg(txn, offerFor(bobAcc.Layout)))
				var em errorMessage
				readMsg(t, bob, &em)
				if em.Method != methodError || em.Code != ErrCodeZLMError {
					t.Fatalf("attempt %d: got %+v, want error %s", attempt, em, ErrCodeZLMError)
				}
				if em.TransactionID != txn {
					t.Errorf("transaction_id = %q, want %s", em.TransactionID, txn)
				}
				if em.Reason == "" {
					t.Errorf("attempt %d: ZLM_ERROR carries no reason", attempt)
				}

				reqs := fake.Requests()
				if len(reqs) == 0 {
					t.Fatal("a failed join produced no media-plane requests")
				}
				assertRequest(t, reqs[0], "POST", "/index/api/webrtc") // negotiate

				// The binds attempted before the rollback, and the restore
				// pushes that follow it. The newcomer's own failing bind
				// touches no existing Member, so there is nothing to
				// re-push; once an existing Member's table went out, their
				// pre-join table is re-pushed over whatever stuck.
				wantBinds := len(c.fail)
				wantRestores := 0
				if len(c.fail) > 1 {
					wantRestores = 1
				}
				if c.dropAnsMLine {
					wantBinds, wantRestores = 0, 0
				}
				binds := filterMethodPath(reqs, "POST", "/index/api/webrtc_sfu_bind")
				if len(binds) != wantBinds+wantRestores {
					t.Fatalf("attempt %d: media plane got %d binds, want %d (%d attempted + %d restored): %+v",
						attempt, len(binds), wantBinds+wantRestores, wantBinds, wantRestores, binds)
				}

				// The rollback deleted the newcomer's transport — and
				// nothing else did.
				deletes := filterMethodPath(reqs, "DELETE", "/index/api/delete_webrtc")
				if len(deletes) != 1 {
					t.Fatalf("attempt %d: got %d deletes, want exactly 1: %+v", attempt, len(deletes), deletes)
				}
				if q := deletes[0].Query; q.Get("id") != fmt.Sprintf("transport-%d", attempt+1) ||
					q.Get("token") != fmt.Sprintf("token-%d", attempt+1) {
					t.Errorf("delete query = %v, want the newcomer's transport-%d/token-%d",
						q, attempt+1, attempt+1)
				}

				if wantRestores > 0 {
					// The restore is the last bind and carries the pre-join
					// table: the newcomer's Seat vacant again, as an empty
					// declaration, not skipped.
					restore := binds[len(binds)-1]
					bodyIsJSON(t, restore, `{"id":"transport-1","seats":[
						{"seat_id":"2","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
					]}`)
					if attempt > 1 && restore.Body != lastRestore {
						t.Errorf("attempt %d: restore body = %s, want the identical pre-join snapshot %s",
							attempt, restore.Body, lastRestore)
					}
					lastRestore = restore.Body
				}
			}

			// Idempotence proven and the state fully released: the same Seat
			// is handed out again and a clean offer completes the whole
			// transaction, re-binding the existing Member's table with the
			// newcomer back on their Seat.
			bob := dialWS(t, ts)
			writeMsg(t, bob, joinMsg("", "room-a", "bob"))
			var bobAcc joinAccept
			readMsg(t, bob, &bobAcc)

			fake.ResetRequests()
			fake.dropAnsMLine = false
			writeMsg(t, bob, offerMsg("tx-good", offerFor(bobAcc.Layout)))
			var ans answerMessage
			readMsg(t, bob, &ans)
			if ans.Method != methodAnswer {
				t.Fatalf("after rollback: got %+v, want answer on retry", ans)
			}
			binds := filterMethodPath(fake.Requests(), "POST", "/index/api/webrtc_sfu_bind")
			bodyIsJSON(t, binds[len(binds)-1], `{"id":"transport-1","seats":[
				{"seat_id":"2","video_mid":"4","audio_mid":"5","rtp_id":"bob","stream":"bob"}
			]}`)
		})
	}
}

// roomWithAlice starts a two-seat room with alice joined and negotiated on
// transport-1, her table bound once. The rollback tests drive bob's failed
// join attempts against it.
func roomWithAlice(t *testing.T) (*fakeMediaPlane, *httptest.Server) {
	t.Helper()
	fake := newFakeMediaPlane(t)
	ts := newTestServer(t, func(c *Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var acc joinAccept
	readMsg(t, alice, &acc)
	writeMsg(t, alice, offerMsg("tx-a", offerFor(acc.Layout)))
	var ans answerMessage
	readMsg(t, alice, &ans)
	if ans.Method != methodAnswer || ans.TransportID != "transport-1" {
		t.Fatalf("alice got %+v, want answer with transport-1", ans)
	}
	return fake, ts
}

// filterMethodPath returns the recorded requests matching method and path, in
// arrival order.
func filterMethodPath(reqs []fakeRequest, method, path string) []fakeRequest {
	var out []fakeRequest
	for _, r := range reqs {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}
