package sfu

import (
	"fmt"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
	"net/http/httptest"
)

// The join transaction (spec 入场事务): the offer is linted against the
// layout.Layout first, negotiated, every Member's whole Seat table is bound, and the

// answerFor builds the answer SDP the fake returns: the layout.Layout's m-lines
// mirrored with the directions flipped, the way a real answer mirrors an
// offer.

func TestOfferNegotiatesBindsAndAnswers(t *testing.T) {
	fake := fakeplane.New(t)
	answer := testkit.AnswerFor(layout.Build(3, 1)) // any 6-m-line answer: only the count is checked
	fake.AnswerSDP = answer
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	// alice joins and offers.
	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-a", "room-a", "alice"))
	var aliceAcc protocol.JoinAccept
	readMsg(t, alice, &aliceAcc)
	offerA := testkit.OfferFor(aliceAcc.Layout)

	fake.ResetRequests()
	writeMsg(t, alice, offerMsg("tx-a-offer", offerA))
	var aliceAns protocol.Answer
	readMsg(t, alice, &aliceAns)
	if aliceAns.Method != protocol.MethodAnswer || aliceAns.TransactionID != "tx-a-offer" {
		t.Fatalf("alice got %+v, want answer echoing tx-a-offer", aliceAns)
	}
	if aliceAns.SDP != answer {
		t.Errorf("answer SDP = %q, want the media plane's SDP unchanged", aliceAns.SDP)
	}
	if aliceAns.TransportID != "transport-1" {
		t.Errorf("transport_id = %q, want transport-1", aliceAns.TransportID)
	}
	// The media-plane token is already on the negotiate result. Answer must
	// carry it so a member can call webrtc_sfu_info; the browser may ignore it.
	if aliceAns.Token != "token-1" {
		t.Errorf("token = %q, want the media-plane token token-1", aliceAns.Token)
	}

	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("media plane got %d requests, want 2 (negotiate + bind): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "alice" {
		t.Errorf("negotiate query = %v, want app=room-a&stream=alice", q)
	}
	if fakeplane.TrimForCompare(reqs[0].Body) != fakeplane.TrimForCompare(offerA) {
		t.Errorf("negotiate body = %q, want the offer SDP", reqs[0].Body)
	}
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webrtc_sfu_bind")
	// alice holds Seat 1: her table is Seats 2 and 3, both vacant, carried
	// as empty declarations rather than skipped. mid values are contiguous in
	// seat order, so Seat 2 takes 2,3 and Seat 3 takes 4,5.
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)

	// bob joins and offers: now every Member's table is bound, the newcomer
	// included.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("tx-b", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	offerB := testkit.OfferFor(bobAcc.Layout)

	fake.ResetRequests()
	writeMsg(t, bob, offerMsg("tx-b-offer", offerB))
	var bobAns protocol.Answer
	readMsg(t, bob, &bobAns)
	if bobAns.Method != protocol.MethodAnswer || bobAns.SDP != answer || bobAns.TransportID != "transport-2" {
		t.Fatalf("bob got %+v, want answer with the media plane SDP and transport-2", bobAns)
	}

	reqs = fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("media plane got %d requests, want 3 (negotiate + 2 binds): %+v", len(reqs), reqs)
	}
	fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	if q := reqs[0].Query; q.Get("app") != "room-a" || q.Get("stream") != "bob" {
		t.Errorf("negotiate query = %v, want app=room-a&stream=bob", q)
	}
	// The newcomer's own table first: every Seat but their own, stream ==
	// user_id, vacant Seats as empty declarations.
	fakeplane.AssertRequest(t, reqs[1], "POST", "/index/api/webrtc_sfu_bind")
	fakeplane.BodyIsJSON(t, reqs[1], `{"id":"transport-2","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":"alice","stream":"alice"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)
	// Then the existing Member's whole table on their own transport.
	fakeplane.AssertRequest(t, reqs[2], "POST", "/index/api/webrtc_sfu_bind")
	fakeplane.BodyIsJSON(t, reqs[2], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)
}

func TestJoinCompletesWithUnresolvedBinds(t *testing.T) {
	// Every echoed Seat is resolved=false — the documented late-publisher
	// state. The join must complete and deliver the answer anyway.
	fake := fakeplane.New(t)
	fake.AnswerSDP = testkit.AnswerFor(layout.Build(2, 1))
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)

	writeMsg(t, conn, offerMsg("tx", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, conn, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("got %+v, want answer despite unresolved binds", ans)
	}
}

// The lint contract (ticket 04 criteria 1-3): a structurally wrong offer is
// rejected as BAD_LAYOUT or BAD_DIRECTION and the media plane receives ZERO
// requests — no transport is created that would then need deleting. The
// Member stays joined and may retry with a corrected offer.

func TestOfferLintRejectsWithoutTouchingMediaPlane(t *testing.T) {
	fake := fakeplane.New(t)
	fake.AnswerSDP = testkit.AnswerFor(layout.Build(3, 1))
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	conn := dialWS(t, ts)
	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)
	offer := testkit.OfferFor(acc.Layout)
	sections := testkit.SectionsOf(offer)

	unknownMid := func(in []testkit.Section) []testkit.Section {
		out := append([]testkit.Section(nil), in...)
		out[len(out)-1].Mid = "99"
		return out
	}
	wrongDirection := func(in []testkit.Section) []testkit.Section {
		out := append([]testkit.Section(nil), in...)
		out[0].Direction = layout.DirectionRecvonly // uplink must be sendonly
		return out
	}

	cases := []struct {
		name   string
		code   string
		mutate func([]testkit.Section) []testkit.Section
	}{
		{name: "m-line count differs", code: protocol.ErrCodeBadLayout, mutate: testkit.DropLast},
		{name: "mid set differs", code: protocol.ErrCodeBadLayout, mutate: unknownMid},
		{name: "direction differs", code: protocol.ErrCodeBadDirection, mutate: wrongDirection},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake.ResetRequests()
			writeMsg(t, conn, offerMsg("tx-bad", testkit.MakeSDP(c.mutate(sections))))
			var em protocol.ErrorMessage
			readMsg(t, conn, &em)
			if em.Method != protocol.MethodError || em.Code != c.code {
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
	var ans protocol.Answer
	readMsg(t, conn, &ans)
	if ans.Method != protocol.MethodAnswer {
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
		{name: "Incorrect secret surfaced as a bind error", fail: []string{"", "unauthorized"}},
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
				var bobAcc protocol.JoinAccept
				readMsg(t, bob, &bobAcc)

				fake.ResetRequests()
				fake.BindFailures = append(fake.BindFailures, c.fail...)
				fake.DropAnsMLine = c.dropAnsMLine
				txn := fmt.Sprintf("tx-bad-%d", attempt)
				writeMsg(t, bob, offerMsg(txn, testkit.OfferFor(bobAcc.Layout)))
				var em protocol.ErrorMessage
				readMsg(t, bob, &em)
				if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeZLMError {
					t.Fatalf("attempt %d: got %+v, want error %s", attempt, em, protocol.ErrCodeZLMError)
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
				fakeplane.AssertRequest(t, reqs[0], "POST", "/index/api/webrtc") // negotiate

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
				binds := fakeplane.Filter(reqs, "POST", "/index/api/webrtc_sfu_bind")
				if len(binds) != wantBinds+wantRestores {
					t.Fatalf("attempt %d: media plane got %d binds, want %d (%d attempted + %d restored): %+v",
						attempt, len(binds), wantBinds+wantRestores, wantBinds, wantRestores, binds)
				}

				// The rollback deleted the newcomer's transport — and
				// nothing else did.
				deletes := fakeplane.Filter(reqs, "DELETE", "/index/api/delete_webrtc")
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
					fakeplane.BodyIsJSON(t, restore, `{"id":"transport-1","seats":[
						{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null}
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
			var bobAcc protocol.JoinAccept
			readMsg(t, bob, &bobAcc)

			fake.ResetRequests()
			fake.DropAnsMLine = false
			writeMsg(t, bob, offerMsg("tx-good", testkit.OfferFor(bobAcc.Layout)))
			var ans protocol.Answer
			readMsg(t, bob, &ans)
			if ans.Method != protocol.MethodAnswer {
				t.Fatalf("after rollback: got %+v, want answer on retry", ans)
			}
			binds := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webrtc_sfu_bind")
			fakeplane.BodyIsJSON(t, binds[len(binds)-1], `{"id":"transport-1","seats":[
				{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"}
			]}`)
		})
	}
}

// roomWithAlice starts a two-seat room with alice joined and negotiated on
// transport-1, her table bound once. The rollback tests drive bob's failed
// join attempts against it.
func roomWithAlice(t *testing.T) (*fakeplane.Plane, *httptest.Server) {
	t.Helper()
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 2
		c.ZLMURL = fake.URL()
	})
	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	writeMsg(t, alice, offerMsg("tx-a", testkit.OfferFor(acc.Layout)))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodAnswer || ans.TransportID != "transport-1" {
		t.Fatalf("alice got %+v, want answer with transport-1", ans)
	}
	return fake, ts
}

// filterMethodPath returns the recorded requests matching method and path, in
// arrival order.
