package testkit

import (
	"fmt"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
)

// Section is one hand-built m= section. The construction mirrors the
// integration scripts' make_mline (tests/integration/test_webrtc_sfu.py):
// an m= line, then a=mid and the direction attribute.
type Section struct {
	Kind      string // "audio" | "video" | "application"
	Mid       string
	Direction string // empty means the section carries no direction attribute
}

// KindApplication is the m-line kind a browser adds for a data channel.
const KindApplication = "application"

// MakeSDP assembles an SDP from hand-built m= sections.
func MakeSDP(sections []Section) string {
	var b strings.Builder
	b.WriteString("v=0\r\n")
	b.WriteString("o=- 0 0 IN IP4 127.0.0.1\r\n")
	b.WriteString("s=-\r\n")
	b.WriteString("t=0 0\r\n")
	b.WriteString("a=msid-semantic: WMS\r\n")
	for _, s := range sections {
		fmt.Fprintf(&b, "m=%s 9 UDP/TLS/RTP/SAVPF 111 103 9\r\n", s.Kind)
		b.WriteString("c=IN IP4 0.0.0.0\r\na=rtcp-mux\r\n")
		if s.Mid != "" {
			fmt.Fprintf(&b, "a=mid:%s\r\n", s.Mid)
		}
		if s.Direction != "" {
			fmt.Fprintf(&b, "a=%s\r\n", s.Direction)
		}
	}
	return b.String()
}

// OfferFor mirrors a Layout section for section: the offer a conforming
// client builds from its join_accept Layout.
func OfferFor(l layout.Layout) string {
	sections := make([]Section, 0, len(l.Mids))
	for _, m := range l.Mids {
		sections = append(sections, Section{Kind: m.Type, Mid: m.Mid, Direction: m.Direction})
	}
	return MakeSDP(sections)
}

// OfferForWithDataChannel mirrors a Layout and appends the application m-line a
// browser adds itself once the page opens a data channel. mid must not collide
// with any Layout mid; callers pass one past the Layout's last.
func OfferForWithDataChannel(l layout.Layout, mid string) string {
	sections := SectionsOf(OfferFor(l))
	sections = append(sections, Section{Kind: KindApplication, Mid: mid, Direction: "sendrecv"})
	return MakeSDP(sections)
}

// AnswerForWithDataChannel is AnswerFor plus the same application m-line, the
// way a real answer mirrors the offer's data-channel section.
func AnswerForWithDataChannel(l layout.Layout, mid string) string {
	sections := SectionsOf(AnswerFor(l))
	sections = append(sections, Section{Kind: KindApplication, Mid: mid, Direction: "sendrecv"})
	return MakeSDP(sections)
}

// AnswerFor builds the answer SDP the fake media plane returns: the Layout's
// m-lines mirrored with the directions flipped, the way a real answer mirrors
// an offer.
func AnswerFor(l layout.Layout) string {
	sections := make([]Section, 0, len(l.Mids))
	for _, m := range l.Mids {
		dir := layout.DirectionRecvonly
		if m.Direction == layout.DirectionRecvonly {
			dir = layout.DirectionSendonly
		}
		sections = append(sections, Section{Kind: m.Type, Mid: m.Mid, Direction: dir})
	}
	return MakeSDP(sections)
}

// DropLast removes the final section, the "one m-line short" mutation.
func DropLast(sections []Section) []Section {
	return sections[:len(sections)-1]
}

// SectionsOf rebuilds the section list of an SDP built by MakeSDP, so a case
// can mutate it before handing it back. It mirrors Parse's rules: a section
// with no direction attribute is reported as sendrecv.
func SectionsOf(sdp string) []Section {
	var out []Section
	current := -1
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimRight(line, "\r")
		if rest, ok := strings.CutPrefix(line, "m="); ok {
			kind := ""
			if fields := strings.Fields(rest); len(fields) > 0 {
				kind = fields[0]
			}
			out = append(out, Section{Kind: kind, Direction: directionSendrecv})
			current = len(out) - 1
			continue
		}
		if current < 0 {
			continue
		}
		if mid, ok := strings.CutPrefix(line, "a=mid:"); ok {
			out[current].Mid = strings.TrimSpace(mid)
			continue
		}
		switch line {
		case "a=sendonly", "a=recvonly", "a=sendrecv", "a=inactive":
			out[current].Direction = strings.TrimPrefix(line, "a=")
		}
	}
	// An absent direction attribute is the SDP default; report it as empty so
	// a mutation that omits the attribute reproduces the original text.
	for i := range out {
		if out[i].Direction == directionSendrecv {
			out[i].Direction = ""
		}
	}
	return out
}

// directionSendrecv is the SDP default direction of an m= section with no
// direction attribute.
const directionSendrecv = "sendrecv"
