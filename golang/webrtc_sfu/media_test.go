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

// strPtr is the vacant-seat sentinel's opposite: a declared occupant.
func strPtr(s string) *string { return &s }

// The bind contract (notes section 1.2): one whole-table declarative request
// per transport, JSON body, vacant Seats carried as empty declarations
// (rtp_id/stream null) rather than omitted. A body naming an unknown or
// duplicated Seat is a structural failure.

func TestBindSendsWholeTableDeclaration(t *testing.T) {
	fake := newFakeMediaPlane(t)
	media := newMediaClient(fake.URL(), "test-secret")

	seats := []bindSeat{
		{SeatID: "1", VideoMid: "2", AudioMid: "3", RTPID: strPtr("bob"), Stream: strPtr("bob")},
		{SeatID: "3", VideoMid: "6", AudioMid: "7"}, // vacant: empty declaration
	}
	if err := media.bind("transport-1", seats); err != nil {
		t.Fatalf("bind: %v", err)
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1", len(reqs))
	}
	assertRequest(t, reqs[0], "POST", "/index/api/webrtc_sfu_bind")
	bodyIsJSON(t, reqs[0], `{"id":"transport-1","seats":[
		{"seat_id":"1","video_mid":"2","audio_mid":"3","rtp_id":"bob","stream":"bob"},
		{"seat_id":"3","video_mid":"6","audio_mid":"7","rtp_id":null,"stream":null}
	]}`)
}

func TestBindAPIErrorsCarryMsg(t *testing.T) {
	cases := []struct {
		name string
		mode string
		want string
	}{
		{name: "unknown mid", mode: "unknown_mid", want: "unknown video_mid"},
		{name: "duplicated mid", mode: "duplicate_mid", want: "video_mid used by more than one seat"},
		{name: "hook denial", mode: "hook_denied", want: "denied by on_sfu_bind hook"},
		{name: "echo names an unknown seat", mode: "echo_unknown_seat", want: ""},
		{name: "echo names a duplicated seat", mode: "echo_duplicate_seat", want: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := newFakeMediaPlane(t)
			fake.bindFailures = []string{c.mode}
			media := newMediaClient(fake.URL(), "test-secret")
			err := media.bind("transport-1", []bindSeat{{SeatID: "1", VideoMid: "2", AudioMid: "3"}})
			if err == nil {
				t.Fatal("bind = nil, want a structural failure")
			}
			if c.want != "" && !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to carry %q", err, c.want)
			}
		})
	}
}

func TestBindNon200AndTransportFailure(t *testing.T) {
	t.Run("non-200 status", func(t *testing.T) {
		fake := newFakeMediaPlane(t)
		fake.bindFailures = []string{"status"}
		media := newMediaClient(fake.URL(), "test-secret")
		if err := media.bind("transport-1", nil); err == nil {
			t.Fatal("bind = nil, want an error on a non-200 status")
		}
	})
	t.Run("transport failure", func(t *testing.T) {
		fake := newFakeMediaPlane(t)
		fake.bindFailures = []string{"drop"}
		media := newMediaClient(fake.URL(), "test-secret")
		if err := media.bind("transport-1", nil); err == nil {
			t.Fatal("bind = nil, want an error on a dropped connection")
		}
	})
}

func TestBindUnresolvedEchoSucceeds(t *testing.T) {
	// resolved=false is the documented late-publisher state (ADR-0003),
	// not a failure: all-declared-but-unresolved binds must succeed.
	fake := newFakeMediaPlane(t)
	media := newMediaClient(fake.URL(), "test-secret")
	if err := media.bind("transport-1", []bindSeat{
		{SeatID: "1", VideoMid: "2", AudioMid: "3", RTPID: strPtr("bob"), Stream: strPtr("bob")},
	}); err != nil {
		t.Fatalf("bind = %v, want success despite resolved=false", err)
	}
}

// The delete contract (notes section 1.4): DELETE-only, id and token in the
// query string where they must survive URL-reserved characters (base64
// includes '+' and '/'), and bare status codes rather than the JSON envelope.

func TestDeleteEncodesReservedCharacters(t *testing.T) {
	fake := newFakeMediaPlane(t)
	media := newMediaClient(fake.URL(), "test-secret")
	if err := media.deleteTransport("id+with/slash", "to+ken/xy"); err != nil {
		t.Fatalf("deleteTransport: %v", err)
	}

	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("media plane got %d requests, want 1", len(reqs))
	}
	assertRequest(t, reqs[0], "DELETE", "/index/api/delete_webrtc")
	// The fake sees the parsed query: '+' and '/' must round-trip.
	if got := reqs[0].Query.Get("id"); got != "id+with/slash" {
		t.Errorf("id = %q, want id+with/slash (URL escaping lost characters)", got)
	}
	if got := reqs[0].Query.Get("token"); got != "to+ken/xy" {
		t.Errorf("token = %q, want to+ken/xy (URL escaping lost characters)", got)
	}
}

func TestDeleteBareStatusShape(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{name: "success is 200 with an empty body", status: 200, body: "", wantOK: true},
		{name: "404 plain text is an error", status: 404, body: "id not found"},
		{name: "401 plain text is an error", status: 401, body: "token incorrect"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := newFakeMediaPlane(t)
			fake.deleteStatus = c.status
			fake.deleteBody = c.body
			media := newMediaClient(fake.URL(), "test-secret")
			err := media.deleteTransport("transport-1", "token-1")
			if c.wantOK && err != nil {
				t.Fatalf("deleteTransport = %v, want nil", err)
			}
			if !c.wantOK && err == nil {
				t.Fatal("deleteTransport = nil, want an error on a bare failure status")
			}
		})
	}
}
