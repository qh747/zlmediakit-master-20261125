package sdp

import (
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
)

func TestParse(t *testing.T) {
	text := testkit.MakeSDP([]testkit.Section{
		{Kind: "audio", Mid: "0", Direction: "sendonly"},
		{Kind: "video", Mid: "1", Direction: "recvonly"},
		{Kind: "application", Mid: "6", Direction: "inactive"},
		{Kind: "video", Mid: "7"},
	})
	got := Parse(text)
	want := []Media{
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

// sectionsOf rebuilds the section list of an SDP built by testkit.MakeSDP, so
// a case can mutate it before handing it back.
func sectionsOf(text string) []testkit.Section {
	var out []testkit.Section
	for _, m := range Parse(text) {
		dir := m.Direction
		if dir == "sendrecv" {
			dir = ""
		}
		out = append(out, testkit.Section{Kind: m.Kind, Mid: m.Mid, Direction: dir})
	}
	return out
}

func TestLint(t *testing.T) {
	// A Member holding Seat 2 in a 3-Seat Room: mids 0,1 then 2,3,6,7.
	l := layout.Build(3, 2)
	base := testkit.OfferFor(l)

	// Mutations applied to the conforming offer.
	dropLast := func(sections []testkit.Section) []testkit.Section { return testkit.DropLast(sections) }
	addExtra := func(sections []testkit.Section) []testkit.Section {
		return append(sections, testkit.Section{Kind: "video", Mid: "9", Direction: "recvonly"})
	}
	unknownMid := func(sections []testkit.Section) []testkit.Section {
		out := append([]testkit.Section(nil), sections...)
		out[len(out)-1].Mid = "9"
		return out
	}
	duplicateMid := func(sections []testkit.Section) []testkit.Section {
		out := append([]testkit.Section(nil), sections...)
		out[len(out)-1].Mid = out[0].Mid
		return out
	}
	setDirection := func(mid, dir string) func([]testkit.Section) []testkit.Section {
		return func(sections []testkit.Section) []testkit.Section {
			out := append([]testkit.Section(nil), sections...)
			for i := range out {
				if out[i].Mid == mid {
					out[i].Direction = dir
				}
			}
			return out
		}
	}
	noDirection := func(sections []testkit.Section) []testkit.Section {
		out := append([]testkit.Section(nil), sections...)
		out[0].Direction = ""
		return out
	}

	cases := []struct {
		name     string
		mutate   func([]testkit.Section) []testkit.Section
		wantCode string // empty means the offer passes
	}{
		{name: "conforming offer passes", mutate: nil},
		{name: "fewer m-lines than the layout", mutate: dropLast, wantCode: protocol.ErrCodeBadLayout},
		{name: "more m-lines than the layout", mutate: addExtra, wantCode: protocol.ErrCodeBadLayout},
		{name: "mid set differs (unknown mid)", mutate: unknownMid, wantCode: protocol.ErrCodeBadLayout},
		{name: "mid set differs (duplicated mid)", mutate: duplicateMid, wantCode: protocol.ErrCodeBadLayout},
		{name: "uplink direction differs", mutate: setDirection("0", "recvonly"), wantCode: protocol.ErrCodeBadDirection},
		{name: "downlink direction differs", mutate: setDirection("2", "sendonly"), wantCode: protocol.ErrCodeBadDirection},
		{name: "missing direction attribute", mutate: noDirection, wantCode: protocol.ErrCodeBadDirection},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sections := sectionsOf(base)
			if c.mutate != nil {
				sections = c.mutate(sections)
			}
			err := Lint(testkit.MakeSDP(sections), l)
			if c.wantCode == "" {
				if err != nil {
					t.Fatalf("Lint = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Lint = nil, want %s", c.wantCode)
			}
			if err.Code != c.wantCode {
				t.Errorf("Lint code = %s, want %s (reason %q)", err.Code, c.wantCode, err.Reason)
			}
		})
	}
}

func TestLintRejectsWrongCountBeforeDirection(t *testing.T) {
	// A structurally wrong offer is a layout error even when its directions
	// are also wrong: the count/mid-set verdict comes first.
	l := layout.Build(3, 2)
	sections := sectionsOf(testkit.OfferFor(l))
	sections = testkit.DropLast(sections)
	sections[0].Direction = "recvonly"
	err := Lint(testkit.MakeSDP(sections), l)
	if err == nil || err.Code != protocol.ErrCodeBadLayout {
		t.Fatalf("Lint = %v, want %s", err, protocol.ErrCodeBadLayout)
	}
}
