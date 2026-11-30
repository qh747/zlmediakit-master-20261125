package sfu

import (
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/fakeplane"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
)

// TestOfferWithApplicationMLineIsAccepted is the shape a real browser produces:
// contiguous mids from its own transceiver creation order, plus one application
// m-line it appended itself for the data channel. Before this change every such
// offer was rejected as BAD_LAYOUT, so no browser could ever join.
func TestOfferWithApplicationMLineIsAccepted(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-a", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)
	if acc.Method != protocol.MethodJoinAccept {
		t.Fatalf("got %+v, want join_accept", acc)
	}

	// Build the offer the way the browser does: mirror the Layout section for
	// section, then append the data channel's m-line with a mid of its own.
	offer := testkit.OfferForWithDataChannel(acc.Layout, "6")
	fake.AnswerSDP = testkit.AnswerForWithDataChannel(acc.Layout, "6")

	fake.ResetRequests()
	writeMsg(t, alice, offerMsg("tx-offer", offer))
	var ans protocol.Answer
	readMsg(t, alice, &ans)
	if ans.Method != protocol.MethodAnswer {
		t.Fatalf("offer with an application m-line got %+v, want answer", ans)
	}
	if ans.TransportID == "" {
		t.Error("answer carries no transport_id")
	}

	// The bind must still carry only the audio/video Seats: the application
	// m-line has no Seat and must not leak into the table.
	binds := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webrtc_sfu_bind")
	if len(binds) != 1 {
		t.Fatalf("got %d binds, want 1", len(binds))
	}
	fakeplane.BodyIsJSON(t, binds[0], `{"id":"transport-1","seats":[
		{"seat_id":"2","video_mid":"2","audio_mid":"3","rtp_id":null,"stream":null},
		{"seat_id":"3","video_mid":"4","audio_mid":"5","rtp_id":null,"stream":null}
	]}`)
}

// TestOfferWithTwoApplicationMLinesIsRejected: the tolerance is exactly one.
// A second data-channel m-line is not something a browser produces, and
// accepting it would let a client add m-lines the Layout never accounted for.
func TestOfferWithTwoApplicationMLinesIsRejected(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-a", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)

	sections := testkit.SectionsOf(testkit.OfferFor(acc.Layout))
	sections = append(sections,
		testkit.Section{Kind: testkit.KindApplication, Mid: "6", Direction: "sendrecv"},
		testkit.Section{Kind: testkit.KindApplication, Mid: "7", Direction: "sendrecv"},
	)

	fake.ResetRequests()
	writeMsg(t, alice, offerMsg("tx-offer", testkit.MakeSDP(sections)))
	var em protocol.ErrorMessage
	readMsg(t, alice, &em)
	if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeBadLayout {
		t.Fatalf("got %+v, want error %s", em, protocol.ErrCodeBadLayout)
	}
	if reqs := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webrtc"); len(reqs) != 0 {
		t.Errorf("media plane got %d negotiate calls for a lint-rejected offer, want 0", len(reqs))
	}
}

// TestOfferWithStolenApplicationMidIsRejected: the tolerance is bounded. An
// application m-line may not take a mid the Layout owns, because that would
// make the Seat it names unaddressable.
func TestOfferWithStolenApplicationMidIsRejected(t *testing.T) {
	fake := fakeplane.New(t)
	ts := newTestServer(t, func(c *config.Config) {
		c.MaxPeers = 3
		c.ZLMURL = fake.URL()
	})

	alice := dialWS(t, ts)
	writeMsg(t, alice, joinMsg("tx-a", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, alice, &acc)

	sections := testkit.SectionsOf(testkit.OfferFor(acc.Layout))
	sections = append(sections, testkit.Section{Kind: testkit.KindApplication, Mid: "2", Direction: "sendrecv"})

	fake.ResetRequests()
	writeMsg(t, alice, offerMsg("tx-offer", testkit.MakeSDP(sections)))
	var em protocol.ErrorMessage
	readMsg(t, alice, &em)
	if em.Method != protocol.MethodError || em.Code != protocol.ErrCodeBadLayout {
		t.Fatalf("got %+v, want error %s", em, protocol.ErrCodeBadLayout)
	}
	// A rejected offer must never reach the media plane.
	if reqs := fakeplane.Filter(fake.Requests(), "POST", "/index/api/webrtc"); len(reqs) != 0 {
		t.Errorf("media plane got %d negotiate calls for a lint-rejected offer, want 0", len(reqs))
	}
}
