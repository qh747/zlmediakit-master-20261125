package main

import (
	"fmt"
	"strings"
)

// sdpMedia is one parsed m= section: the only SDP facts the join transaction
// needs. Mid comes from a=mid:, direction from the section's direction
// attribute (the SDP default is sendrecv when the attribute is absent).
type sdpMedia struct {
	Mid       string
	Kind      string
	Direction string
}

// directionSendrecv is the SDP default direction of an m= section with no
// direction attribute. The Layout only ever uses sendonly/recvonly, so such a
// section never matches and is rejected as a direction error.
const directionSendrecv = "sendrecv"

// parseSDP extracts the m-line inventory of an SDP: one entry per m= section,
// in order. Only the m= line's kind, the a=mid: label and the direction
// attribute are read; codecs and everything else belong to the media plane.
func parseSDP(sdp string) []sdpMedia {
	var medias []sdpMedia
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "m=") {
			kind := ""
			if fields := strings.Fields(strings.TrimPrefix(line, "m=")); len(fields) > 0 {
				kind = fields[0]
			}
			medias = append(medias, sdpMedia{Kind: kind, Direction: directionSendrecv})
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

// lintError is a rejected offer carrying its wire error code: BAD_LAYOUT for a
// wrong m-line count or mid set, BAD_DIRECTION for a wrong per-m-line
// direction.
type lintError struct {
	Code   string
	Reason string
}

func (e *lintError) Error() string { return e.Code + ": " + e.Reason }

// lintOffer compares the offer's structure against the Layout before any
// media-plane call is made. The m-line count must equal the Layout's, the mid
// set must match the Layout's mids as an exact set, and each m-line's
// direction must match the Layout's. Layout verdicts (count, mid set) are
// decided before direction verdicts.
func lintOffer(offerSDP string, layout Layout) *lintError {
	medias := parseSDP(offerSDP)
	if len(medias) != len(layout.Mids) {
		return &lintError{
			Code:   ErrCodeBadLayout,
			Reason: fmt.Sprintf("offer has %d m-lines, the layout expects %d", len(medias), len(layout.Mids)),
		}
	}

	byMid := make(map[string]sdpMedia, len(medias))
	for _, m := range medias {
		byMid[m.Mid] = m
	}
	// Equal counts plus every Layout mid present proves the mid set matches
	// exactly: a duplicated mid would leave another one missing.
	for _, want := range layout.Mids {
		if _, ok := byMid[want.Mid]; !ok {
			return &lintError{
				Code:   ErrCodeBadLayout,
				Reason: fmt.Sprintf("offer mid set differs from the layout: mid %s missing", want.Mid),
			}
		}
	}
	for _, want := range layout.Mids {
		got := byMid[want.Mid]
		if got.Direction != want.Direction {
			return &lintError{
				Code:   ErrCodeBadDirection,
				Reason: fmt.Sprintf("mid %s has direction %q, the layout wants %q", want.Mid, got.Direction, want.Direction),
			}
		}
	}
	return nil
}
