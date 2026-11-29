package main

import (
	"strings"
	"testing"
)

// The media-plane client contract (notes section 1): negotiate is a POST of
// the raw offer SDP with the SFU query parameters, and API errors arrive as
// HTTP 200 with a non-zero code whose msg is carried to the client.

func TestNegotiateSendsOfferAndRetainsDeleteCredentials(t *testing.T) {
	fake := newFakeMediaPlane(t)
	fake.negotiateID = "tr+ans/port"
	fake.negotiateToken = "to+ken/xy"
	fake.answerSDP = "v=0\r\nfake answer\r\n"

	media := newMediaClient(fake.URL(), "test-secret")
	offer := "v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=mid:0\r\na=sendonly\r\n"
	res, err := media.negotiate("room-a", "alice", offer)
	if err != nil {
		t.Fatalf("negotiate: %v", err)
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1", len(reqs))
	}
	assertRequest(t, reqs[0], "POST", "/index/api/webrtc")
	q := reqs[0].Query
	if q.Get("type") != "sfu" || q.Get("app") != "room-a" || q.Get("stream") != "alice" || q.Get("secret") != "test-secret" {
		t.Errorf("query = %v, want type=sfu&app=room-a&stream=alice&secret=test-secret", q)
	}
	if trimForCompare(reqs[0].Body) != trimForCompare(offer) {
		t.Errorf("body = %q, want the raw offer SDP", reqs[0].Body)
	}

	if res.SDP != "v=0\r\nfake answer\r\n" {
		t.Errorf("answer SDP = %q, want the media plane's SDP unchanged", res.SDP)
	}
	if res.TransportID != "tr+ans/port" || res.Token != "to+ken/xy" {
		t.Errorf("credentials = %q/%q, want tr+ans/port and to+ken/xy", res.TransportID, res.Token)
	}
}

func TestNegotiateAPIErrorCarriesMsg(t *testing.T) {
	fake := newFakeMediaPlane(t)
	fake.negotiateCode = -400
	fake.negotiateMsg = "already publishing"

	media := newMediaClient(fake.URL(), "test-secret")
	_, err := media.negotiate("room-a", "alice", "v=0\r\n")
	if err == nil {
		t.Fatal("negotiate = nil, want an error carrying the media plane's msg")
	}
	if !strings.Contains(err.Error(), "already publishing") {
		t.Errorf("error = %q, want it to carry %q", err, "already publishing")
	}
}

func TestNegotiateNon200AndTransportFailure(t *testing.T) {
	t.Run("non-200 status", func(t *testing.T) {
		fake := newFakeMediaPlane(t)
		fake.negotiateStatus = 502
		media := newMediaClient(fake.URL(), "test-secret")
		if _, err := media.negotiate("room-a", "alice", "v=0\r\n"); err == nil {
			t.Fatal("negotiate = nil, want an error on a non-200 status")
		}
	})
	t.Run("transport failure", func(t *testing.T) {
		fake := newFakeMediaPlane(t)
		fake.dropNegotiate = true
		media := newMediaClient(fake.URL(), "test-secret")
		if _, err := media.negotiate("room-a", "alice", "v=0\r\n"); err == nil {
			t.Fatal("negotiate = nil, want an error on a dropped connection")
		}
	})
}
