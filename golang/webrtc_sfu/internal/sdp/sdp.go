// Package sdp reads the m-line inventory of an SDP and lints an offer
// against a Layout. Codecs and everything else belong to the media plane.
package sdp

import (
	"fmt"
	"strings"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

// Media is one parsed m= section: the only SDP facts the join transaction
// needs. Mid comes from a=mid:, Direction from the section's direction
// attribute (the SDP default is sendrecv when the attribute is absent).
type Media struct {
	Mid       string
	Kind      string
	Direction string
}

// directionSendrecv is the SDP default direction of an m= section with no
// direction attribute. The Layout only ever uses sendonly/recvonly, so such a
// section never matches and is rejected as a direction error.
const directionSendrecv = "sendrecv"

// kindApplication is the m-line a browser adds for a data channel. The media
// plane negotiates it, but it carries no Seat, so Lint tolerates it.
const kindApplication = "application"

// Parse extracts the m-line inventory of an SDP: one entry per m= section, in
// order. Only the m= line's kind, the a=mid: label and the direction
// attribute are read.
func Parse(sdp string) []Media {
	var medias []Media
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "m=") {
			kind := ""
			if fields := strings.Fields(strings.TrimPrefix(line, "m=")); len(fields) > 0 {
				kind = fields[0]
			}
			medias = append(medias, Media{Kind: kind, Direction: directionSendrecv})
			continue
		}
		if len(medias) == 0 {
			continue // session-level attributes
		}
		current := &medias[len(medias)-1]
		if mid, ok := strings.CutPrefix(line, "a=mid:"); ok {
			current.Mid = strings.TrimSpace(mid)
			continue
		}
		switch line {
		case "a=sendonly", "a=recvonly", "a=sendrecv", "a=inactive":
			current.Direction = strings.TrimPrefix(line, "a=")
		}
	}
	return medias
}

// LintError is a rejected offer carrying its wire error code: BAD_LAYOUT for a
// wrong m-line count or mid set, BAD_DIRECTION for a wrong per-m-line
// direction.
type LintError struct {
	Code   string
	Reason string
}

func (e *LintError) Error() string { return e.Code + ": " + e.Reason }

// Lint compares the offer's structure against the Layout before any
// media-plane call is made. The audio/video m-line count must equal the
// Layout's, their mid set must match the Layout's mids as an exact set, and
// each one's direction must match the Layout's.
//
// An `application` m-line is tolerated, at most one. A browser adds it itself
// when the page opens a data channel, and its position in the m-line order is
// not predictable, so its mid is checked only for collision with the Layout's
// mids. Its direction is not checked: the browser may write sendrecv, inactive,
// or omit the attribute, and none of those say anything about a Seat.
func Lint(offerSDP string, l layout.Layout) *LintError {
	medias := Parse(offerSDP)

	// Split the application sections out before the counts are compared, so the
	// rest of this function stays exactly as strict as it was.
	var media, application []Media
	for _, m := range medias {
		if m.Kind == kindApplication {
			application = append(application, m)
			continue
		}
		media = append(media, m)
	}
	if len(application) > 1 {
		return &LintError{
			Code:   protocol.ErrCodeBadLayout,
			Reason: fmt.Sprintf("offer has %d application m-lines, at most 1 is allowed", len(application)),
		}
	}

	if len(media) != len(l.Mids) {
		return &LintError{
			Code:   protocol.ErrCodeBadLayout,
			Reason: fmt.Sprintf("offer has %d m-lines, the layout expects %d", len(media), len(l.Mids)),
		}
	}

	byMid := make(map[string]Media, len(media))
	for _, m := range media {
		byMid[m.Mid] = m
	}
	// Equal counts plus every Layout mid present proves the mid set matches
	// exactly: a duplicated mid would leave another one missing.
	for _, want := range l.Mids {
		if _, ok := byMid[want.Mid]; !ok {
			return &LintError{
				Code:   protocol.ErrCodeBadLayout,
				Reason: fmt.Sprintf("offer mid set differs from the layout: mid %s missing", want.Mid),
			}
		}
	}
	// The application m-line may carry any mid as long as it does not steal one
	// the Layout owns: a collision would make a Seat unaddressable.
	for _, a := range application {
		if _, taken := byMid[a.Mid]; taken {
			return &LintError{
				Code:   protocol.ErrCodeBadLayout,
				Reason: fmt.Sprintf("application m-line reuses the layout's mid %s", a.Mid),
			}
		}
	}
	for _, want := range l.Mids {
		got := byMid[want.Mid]
		if got.Direction != want.Direction {
			return &LintError{
				Code:   protocol.ErrCodeBadDirection,
				Reason: fmt.Sprintf("mid %s has direction %q, the layout wants %q", want.Mid, got.Direction, want.Direction),
			}
		}
	}
	return nil
}
