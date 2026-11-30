package testkit

import (
	"strconv"
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
)

// MidSet returns the set of mid strings in a Layout.
func MidSet(l layout.Layout) map[string]bool {
	m := make(map[string]bool, len(l.Mids))
	for _, e := range l.Mids {
		m[e.Mid] = true
	}
	return m
}

// SeatFromLayout derives a Member's own Seat from the hole in their Layout:
// the unique seat k whose Layout Slot pair (2k, 2k+1) is entirely absent.
func SeatFromLayout(t *testing.T, l layout.Layout) int {
	t.Helper()
	mids := MidSet(l)
	for k := 1; k <= l.MaxPeers; k++ {
		video := strconv.Itoa(2 * k)
		audio := strconv.Itoa(2*k + 1)
		if !mids[video] && !mids[audio] {
			return k
		}
	}
	t.Fatalf("no hole found in layout with %d mids: %v", len(l.Mids), l.Mids)
	return 0
}
