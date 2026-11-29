package main

import (
	"fmt"
	"strings"
	"testing"
)

// sdpSection is one hand-built m= section. The construction mirrors the
// integration scripts' make_mline (tests/integration/test_webrtc_sfu.py):
// an m= line, then a=mid and the direction attribute.
type sdpSection struct {
	kind      string // "audio" | "video" | "application"
	mid       string
	direction string // empty means the section carries no direction attribute
}

// makeSDP assembles an SDP from hand-built m= sections.
func makeSDP(sections []sdpSection) string {
	var b strings.Builder
	b.WriteString("v=0\r\n")
	b.WriteString("o=- 0 0 IN IP4 127.0.0.1\r\n")
	b.WriteString("s=-\r\n")
	b.WriteString("t=0 0\r\n")
	b.WriteString("a=msid-semantic: WMS\r\n")
	for _, s := range sections {
		fmt.Fprintf(&b, "m=%s 9 UDP/TLS/RTP/SAVPF 111 103 9\r\n", s.kind)
		b.WriteString("c=IN IP4 0.0.0.0\r\na=rtcp-mux\r\n")
		if s.mid != "" {
			fmt.Fprintf(&b, "a=mid:%s\r\n", s.mid)
		}
		if s.direction != "" {
			fmt.Fprintf(&b, "a=%s\r\n", s.direction)
		}
	}
	return b.String()
}

// offerFor mirrors a Layout section for section: the offer a conforming
// client builds from its join_accept Layout.
func offerFor(l Layout) string {
	sections := make([]sdpSection, 0, len(l.Mids))
	for _, m := range l.Mids {
		sections = append(sections, sdpSection{kind: m.Type, mid: m.Mid, direction: m.Direction})
	}
	return makeSDP(sections)
}

func TestParseSDP(t *testing.T) {
	sdp := makeSDP([]sdpSection{
		{kind: "audio", mid: "0", direction: "sendonly"},
		{kind: "video", mid: "1", direction: "recvonly"},
		{kind: "application", mid: "6", direction: "inactive"},
		{kind: "video", mid: "7"},
	})
	got := parseSDP(sdp)
	want := []sdpMedia{
		{Mid: "0", Kind: "audio", Direction: "sendonly"},
		{Mid: "1", Kind: "video", Direction: "recvonly"},
		{Mid: "6", Kind: "application", Direction: "inactive"},
		// A section with no direction attribute defaults to sendrecv.
		{Mid: "7", Kind: "video", Direction: "sendrecv"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d m-lines %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("m-line %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLintOffer(t *testing.T) {
	// A Member holding Seat 2 in a 3-Seat Room: mids 0,1 then 2,3,6,7.
	layout := buildLayout(3, 2)
	base := offerFor(layout)

	// Mutations applied to the conforming offer.
	dropLast := func(sections []sdpSection) []sdpSection { return sections[:len(sections)-1] }
	addExtra := func(sections []sdpSection) []sdpSection {
		return append(sections, sdpSection{kind: "video", mid: "9", direction: "recvonly"})
	}
	unknownMid := func(sections []sdpSection) []sdpSection {
		out := append([]sdpSection(nil), sections...)
		out[len(out)-1].mid = "9"
		return out
	}
	duplicateMid := func(sections []sdpSection) []sdpSection {
		out := append([]sdpSection(nil), sections...)
		out[len(out)-1].mid = out[0].mid
		return out
	}
	setDirection := func(mid, dir string) func([]sdpSection) []sdpSection {
		return func(sections []sdpSection) []sdpSection {
			out := append([]sdpSection(nil), sections...)
			for i := range out {
				if out[i].mid == mid {
					out[i].direction = dir
				}
			}
			return out
		}
	}
	noDirection := func(sections []sdpSection) []sdpSection {
		out := append([]sdpSection(nil), sections...)
		out[0].direction = ""
		return out
	}

	cases := []struct {
		name     string
		mutate   func([]sdpSection) []sdpSection
		wantCode string // empty means the offer passes
	}{
		{name: "conforming offer passes", mutate: nil},
		{name: "fewer m-lines than the layout", mutate: dropLast, wantCode: ErrCodeBadLayout},
		{name: "more m-lines than the layout", mutate: addExtra, wantCode: ErrCodeBadLayout},
		{name: "mid set differs (unknown mid)", mutate: unknownMid, wantCode: ErrCodeBadLayout},
		{name: "mid set differs (duplicated mid)", mutate: duplicateMid, wantCode: ErrCodeBadLayout},
		{name: "uplink direction differs", mutate: setDirection("0", "recvonly"), wantCode: ErrCodeBadDirection},
		{name: "downlink direction differs", mutate: setDirection("2", "sendonly"), wantCode: ErrCodeBadDirection},
		{name: "missing direction attribute", mutate: noDirection, wantCode: ErrCodeBadDirection},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sections := sectionsOf(base)
			if c.mutate != nil {
				sections = c.mutate(sections)
			}
			err := lintOffer(makeSDP(sections), layout)
			if c.wantCode == "" {
				if err != nil {
					t.Fatalf("lintOffer = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("lintOffer = nil, want %s", c.wantCode)
			}
			if err.Code != c.wantCode {
				t.Errorf("lintOffer code = %s, want %s (reason %q)", err.Code, c.wantCode, err.Reason)
			}
		})
	}
}

// sectionsOf rebuilds the section list of an SDP built by makeSDP, so a case
// can mutate it before handing it back.
func sectionsOf(sdp string) []sdpSection {
	var out []sdpSection
	for _, m := range parseSDP(sdp) {
		dir := m.Direction
		if dir == "sendrecv" {
			dir = ""
		}
		out = append(out, sdpSection{kind: m.Kind, mid: m.Mid, direction: dir})
	}
	return out
}

func TestLintRejectsWrongCountBeforeDirection(t *testing.T) {
	// A structurally wrong offer is a layout error even when its directions
	// are also wrong: the count/mid-set verdict comes first.
	layout := buildLayout(3, 2)
	sections := sectionsOf(offerFor(layout))
	sections = dropLastOf(sections)
	sections[0].direction = "recvonly"
	err := lintOffer(makeSDP(sections), layout)
	if err == nil || err.Code != ErrCodeBadLayout {
		t.Fatalf("lintOffer = %v, want %s", err, ErrCodeBadLayout)
	}
}

func dropLastOf(sections []sdpSection) []sdpSection {
	return sections[:len(sections)-1]
}
