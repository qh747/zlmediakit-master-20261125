package main

import (
	"fmt"
	"strconv"
	"testing"
)

// midSet returns the set of mid strings in a Layout.
func midSet(l Layout) map[string]bool {
	m := make(map[string]bool, len(l.Mids))
	for _, e := range l.Mids {
		m[e.Mid] = true
	}
	return m
}

// seatFromLayout derives a Member's own Seat from the hole in their Layout:
// the unique seat k whose Layout Slot pair (2k, 2k+1) is entirely absent.
func seatFromLayout(t *testing.T, l Layout) int {
	t.Helper()
	mids := midSet(l)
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

func TestBuildLayoutGolden(t *testing.T) {
	// Design doc section 6.1: a Member holding Seat 2 in a 3-Seat Room gets
	// mids 0, 1, 2, 3, 6, 7 (4, 5 missing). Uplink: mid 0 audio, mid 1 video.
	// Seat k: mid 2k video first, mid 2k+1 audio.
	type golden struct {
		name     string
		maxPeers int
		seat     int
		want     []LayoutMid
	}
	str := func(s string) *string { return &s }
	cases := []golden{
		{
			name:     "3-seat room, interior seat is a hole",
			maxPeers: 3,
			seat:     2,
			want: []LayoutMid{
				{Mid: "0", Kind: "uplink", SeatID: nil, Type: "audio", Direction: "sendonly"},
				{Mid: "1", Kind: "uplink", SeatID: nil, Type: "video", Direction: "sendonly"},
				{Mid: "2", Kind: "downlink", SeatID: str("1"), Type: "video", Direction: "recvonly"},
				{Mid: "3", Kind: "downlink", SeatID: str("1"), Type: "audio", Direction: "recvonly"},
				{Mid: "6", Kind: "downlink", SeatID: str("3"), Type: "video", Direction: "recvonly"},
				{Mid: "7", Kind: "downlink", SeatID: str("3"), Type: "audio", Direction: "recvonly"},
			},
		},
		{
			name:     "2-seat room, last seat keeps mids contiguous",
			maxPeers: 2,
			seat:     2,
			want: []LayoutMid{
				{Mid: "0", Kind: "uplink", SeatID: nil, Type: "audio", Direction: "sendonly"},
				{Mid: "1", Kind: "uplink", SeatID: nil, Type: "video", Direction: "sendonly"},
				{Mid: "2", Kind: "downlink", SeatID: str("1"), Type: "video", Direction: "recvonly"},
				{Mid: "3", Kind: "downlink", SeatID: str("1"), Type: "audio", Direction: "recvonly"},
			},
		},
		{
			name:     "2-seat room, first seat makes mids non-contiguous",
			maxPeers: 2,
			seat:     1,
			want: []LayoutMid{
				{Mid: "0", Kind: "uplink", SeatID: nil, Type: "audio", Direction: "sendonly"},
				{Mid: "1", Kind: "uplink", SeatID: nil, Type: "video", Direction: "sendonly"},
				{Mid: "4", Kind: "downlink", SeatID: str("2"), Type: "video", Direction: "recvonly"},
				{Mid: "5", Kind: "downlink", SeatID: str("2"), Type: "audio", Direction: "recvonly"},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := buildLayout(c.maxPeers, c.seat)
			if got.MaxPeers != c.maxPeers {
				t.Errorf("MaxPeers = %d, want %d", got.MaxPeers, c.maxPeers)
			}
			if len(got.Mids) != len(c.want) {
				t.Fatalf("got %d mids, want %d: %v", len(got.Mids), len(c.want), got.Mids)
			}
			for i, w := range c.want {
				g := got.Mids[i]
				if g.Mid != w.Mid || g.Kind != w.Kind || g.Type != w.Type || g.Direction != w.Direction {
					t.Errorf("mids[%d] = %+v, want %+v", i, g, w)
				}
				switch {
				case w.SeatID == nil && g.SeatID != nil:
					t.Errorf("mids[%d].SeatID = %q, want null", i, *g.SeatID)
				case w.SeatID != nil && g.SeatID == nil:
					t.Errorf("mids[%d].SeatID = null, want %q", i, *w.SeatID)
				case w.SeatID != nil && *g.SeatID != *w.SeatID:
					t.Errorf("mids[%d].SeatID = %q, want %q", i, *g.SeatID, *w.SeatID)
				}
			}
		})
	}
}

func TestBuildLayoutInvariants(t *testing.T) {
	for maxPeers := 2; maxPeers <= 9; maxPeers++ {
		for seat := 1; seat <= maxPeers; seat++ {
			t.Run(fmt.Sprintf("max_peers=%d seat=%d", maxPeers, seat), func(t *testing.T) {
				l := buildLayout(maxPeers, seat)

				// Total m-line count is 2 * max_peers: two Uplink plus one
				// pair per remote Seat.
				if len(l.Mids) != 2*maxPeers {
					t.Fatalf("got %d mids, want %d", len(l.Mids), 2*maxPeers)
				}
				if l.MaxPeers != maxPeers {
					t.Errorf("MaxPeers = %d, want %d", l.MaxPeers, maxPeers)
				}

				mids := midSet(l)

				// Uplink: mid "0" is AUDIO, mid "1" is VIDEO, both sendonly.
				if g := l.Mids[0]; g.Mid != "0" || g.Kind != "uplink" || g.Type != "audio" || g.Direction != "sendonly" || g.SeatID != nil {
					t.Errorf("mids[0] = %+v, want uplink audio sendonly at mid 0", g)
				}
				if g := l.Mids[1]; g.Mid != "1" || g.Kind != "uplink" || g.Type != "video" || g.Direction != "sendonly" || g.SeatID != nil {
					t.Errorf("mids[1] = %+v, want uplink video sendonly at mid 1", g)
				}

				// Every Seat k != own seat occupies its fixed Layout Slot
				// (2k, 2k+1): video first, then audio, both recvonly.
				for k := 1; k <= maxPeers; k++ {
					videoMid := strconv.Itoa(2 * k)
					audioMid := strconv.Itoa(2*k + 1)
					if k == seat {
						// The Member's own Slot is a hole: no m-line at all.
						if mids[videoMid] || mids[audioMid] {
							t.Errorf("own seat %d leaked into layout: mids %v", k, mids)
						}
						continue
					}
					video := findMid(t, l, videoMid)
					audio := findMid(t, l, audioMid)
					if video.Type != "video" || video.Direction != "recvonly" || video.Kind != "downlink" {
						t.Errorf("seat %d video mid %s = %+v, want downlink video recvonly", k, videoMid, video)
					}
					if audio.Type != "audio" || audio.Direction != "recvonly" || audio.Kind != "downlink" {
						t.Errorf("seat %d audio mid %s = %+v, want downlink audio recvonly", k, audioMid, audio)
					}
					if video.SeatID == nil || *video.SeatID != strconv.Itoa(k) {
						t.Errorf("seat %d video mid %s seat_id = %v, want %d", k, videoMid, video.SeatID, k)
					}
					if audio.SeatID == nil || *audio.SeatID != strconv.Itoa(k) {
						t.Errorf("seat %d audio mid %s seat_id = %v, want %d", k, audioMid, audio.SeatID, k)
					}
				}

				// mids run in ascending order. The full mid space is
				// 0..2*max_peers+1 and the only hole is the Member's own
				// Slot pair; the values are non-contiguous exactly when that
				// hole is interior, i.e. when the Member does not hold the
				// last Seat.
				prev := -1
				for _, e := range l.Mids {
					n, err := strconv.Atoi(e.Mid)
					if err != nil {
						t.Fatalf("mid %q is not a decimal string", e.Mid)
					}
					if n <= prev {
						t.Errorf("mids not ascending: %v", l.Mids)
					}
					prev = n
				}
				holes := 0
				for n := 0; n <= 2*maxPeers+1; n++ {
					if !mids[strconv.Itoa(n)] {
						holes++
					}
				}
				if holes != 2 {
					t.Errorf("hole count in 0..%d = %d, want 2 (own Slot pair)", 2*maxPeers+1, holes)
				}
				contiguous := true
				for i := 1; i < len(l.Mids); i++ {
					a, _ := strconv.Atoi(l.Mids[i-1].Mid)
					b, _ := strconv.Atoi(l.Mids[i].Mid)
					if b != a+1 {
						contiguous = false
					}
				}
				if want := seat == maxPeers; contiguous != want {
					t.Errorf("contiguous = %v, want %v (seat %d of %d): %v", contiguous, want, seat, maxPeers, l.Mids)
				}
			})
		}
	}
}

func findMid(t *testing.T, l Layout, mid string) LayoutMid {
	t.Helper()
	for _, e := range l.Mids {
		if e.Mid == mid {
			return e
		}
	}
	t.Fatalf("mid %s missing from layout %v", mid, l.Mids)
	return LayoutMid{}
}
