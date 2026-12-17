package layout

import (
	"fmt"
	"strconv"
	"testing"
)

func TestBuildLayoutGolden(t *testing.T) {
	// 3 座房间坐 2 号座位的 Member 拿到 mids 0..7：Uplink 占 0 与 1，Seat 1
	// 占 2 与 3，Seat 3 占 4 与 5，尾部 Share Slot 占 6 与 7。Seat 2 是他自己
	// 的座位，一条 m-line 都不出。
	// A Member holding Seat 2 in a 3-Seat Room gets mids 0..7: Uplink takes 0
	// and 1, then Seat 1 takes 2 and 3, Seat 3 takes 4 and 5, and the tail
	// Share Slot takes 6 and 7. Seat 2 is the Member's own, so it contributes
	// no m-line at all.
	type golden struct {
		name     string
		maxPeers int
		seat     int
		want     []Mid
	}
	str := func(s string) *string { return &s }
	cases := []golden{
		{
			name:     "3-seat room, interior seat keeps mids contiguous",
			maxPeers: 3,
			seat:     2,
			want: []Mid{
				{Mid: "0", Kind: "uplink", SeatID: nil, Type: "audio", Direction: "sendonly"},
				{Mid: "1", Kind: "uplink", SeatID: nil, Type: "video", Direction: "sendonly"},
				{Mid: "2", Kind: "downlink", SeatID: str("1"), Type: "video", Direction: "recvonly"},
				{Mid: "3", Kind: "downlink", SeatID: str("1"), Type: "audio", Direction: "recvonly"},
				{Mid: "4", Kind: "downlink", SeatID: str("3"), Type: "video", Direction: "recvonly"},
				{Mid: "5", Kind: "downlink", SeatID: str("3"), Type: "audio", Direction: "recvonly"},
				{Mid: "6", Kind: "share", SeatID: nil, Type: "video", Direction: "recvonly"},
				{Mid: "7", Kind: "share", SeatID: nil, Type: "audio", Direction: "recvonly"},
			},
		},
		{
			name:     "2-seat room, last seat",
			maxPeers: 2,
			seat:     2,
			want: []Mid{
				{Mid: "0", Kind: "uplink", SeatID: nil, Type: "audio", Direction: "sendonly"},
				{Mid: "1", Kind: "uplink", SeatID: nil, Type: "video", Direction: "sendonly"},
				{Mid: "2", Kind: "downlink", SeatID: str("1"), Type: "video", Direction: "recvonly"},
				{Mid: "3", Kind: "downlink", SeatID: str("1"), Type: "audio", Direction: "recvonly"},
				{Mid: "4", Kind: "share", SeatID: nil, Type: "video", Direction: "recvonly"},
				{Mid: "5", Kind: "share", SeatID: nil, Type: "audio", Direction: "recvonly"},
			},
		},
		{
			name:     "2-seat room, first seat",
			maxPeers: 2,
			seat:     1,
			want: []Mid{
				{Mid: "0", Kind: "uplink", SeatID: nil, Type: "audio", Direction: "sendonly"},
				{Mid: "1", Kind: "uplink", SeatID: nil, Type: "video", Direction: "sendonly"},
				{Mid: "2", Kind: "downlink", SeatID: str("2"), Type: "video", Direction: "recvonly"},
				{Mid: "3", Kind: "downlink", SeatID: str("2"), Type: "audio", Direction: "recvonly"},
				{Mid: "4", Kind: "share", SeatID: nil, Type: "video", Direction: "recvonly"},
				{Mid: "5", Kind: "share", SeatID: nil, Type: "audio", Direction: "recvonly"},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Build(c.maxPeers, c.seat)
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

// TestBuildLayoutInvariants 是浏览器能复现的契约：mid 按 0,1,2,… 无空洞、
// 升序推进。出洞就得改 SDP 原文，所以这条性质永远不许回退。
// TestBuildLayoutInvariants is the contract a browser can reproduce: mid values
// run 0,1,2,... with no gaps, in ascending order. Any hole would be unwritable
// without munging the SDP, so this is the property that must never regress.
func TestBuildLayoutInvariants(t *testing.T) {
	for maxPeers := 2; maxPeers <= 9; maxPeers++ {
		for seat := 1; seat <= maxPeers; seat++ {
			t.Run(fmt.Sprintf("max_peers=%d seat=%d", maxPeers, seat), func(t *testing.T) {
				l := Build(maxPeers, seat)

				// m-line 总数是 2 * max_peers + 2：两条 Uplink、每个远端 Seat
				// 一对，再加尾部的 Share Slot 一对。
				// Total m-line count is 2 * max_peers + 2: two Uplink, one pair
				// per remote Seat, plus one Share Slot pair at the tail.
				if len(l.Mids) != 2*maxPeers+2 {
					t.Fatalf("got %d mids, want %d", len(l.Mids), 2*maxPeers+2)
				}
				if l.MaxPeers != maxPeers {
					t.Errorf("MaxPeers = %d, want %d", l.MaxPeers, maxPeers)
				}

				// Uplink：mid "0" 是音频、mid "1" 是视频，都是 sendonly。
				// Uplink: mid "0" is AUDIO, mid "1" is VIDEO, both sendonly.
				if g := l.Mids[0]; g.Mid != "0" || g.Kind != "uplink" || g.Type != "audio" || g.Direction != "sendonly" || g.SeatID != nil {
					t.Errorf("mids[0] = %+v, want uplink audio sendonly at mid 0", g)
				}
				if g := l.Mids[1]; g.Mid != "1" || g.Kind != "uplink" || g.Type != "video" || g.Direction != "sendonly" || g.SeatID != nil {
					t.Errorf("mids[1] = %+v, want uplink video sendonly at mid 1", g)
				}

				// 除 Member 自己以外的每个 Seat 恰好出现两次：一对视频/音频
				// 的 recvonly，带那个 seat_id。
				// Every Seat except the Member's own appears exactly twice, as
				// a video/audio recvonly pair carrying that seat_id.
				perSeat := make(map[string]int, maxPeers)
				for _, e := range l.Mids {
					if e.SeatID == nil {
						continue
					}
					perSeat[*e.SeatID]++
					if e.Kind != "downlink" || e.Direction != "recvonly" {
						t.Errorf("seat %s mid %s = %+v, want downlink recvonly", *e.SeatID, e.Mid, e)
					}
				}
				if len(perSeat) != maxPeers-1 {
					t.Errorf("layout names %d seats, want %d (own seat excluded)", len(perSeat), maxPeers-1)
				}
				for k := 1; k <= maxPeers; k++ {
					id := strconv.Itoa(k)
					if k == seat {
						if perSeat[id] != 0 {
							t.Errorf("own seat %d leaked into layout: %v", k, l.Mids)
						}
						continue
					}
					if perSeat[id] != 2 {
						t.Errorf("seat %d appears %d times, want 2 (video + audio)", k, perSeat[id])
					}
				}

				// 尾部 Share Slot 是一对收流 m-line：先视频后音频，seat_id 留空。
				// 它不属于任何 Seat，所以不进上面的座位统计，也不影响本人座位。
				// The tail Share Slot is a receive pair: video then audio, with
				// an empty seat_id. It belongs to no Seat, so it stays out of the
				// per-seat tally above and does not affect the own Seat.
				shareVideo := l.Mids[2*maxPeers]
				if shareVideo.Mid != strconv.Itoa(2*maxPeers) || shareVideo.Kind != KindShare ||
					shareVideo.SeatID != nil || shareVideo.Type != TypeVideo || shareVideo.Direction != DirectionRecvonly {
					t.Errorf("tail share video mid = %+v, want share video recvonly at mid %d with null seat_id", shareVideo, 2*maxPeers)
				}
				shareAudio := l.Mids[2*maxPeers+1]
				if shareAudio.Mid != strconv.Itoa(2*maxPeers+1) || shareAudio.Kind != KindShare ||
					shareAudio.SeatID != nil || shareAudio.Type != TypeAudio || shareAudio.Direction != DirectionRecvonly {
					t.Errorf("tail share audio mid = %+v, want share audio recvonly at mid %d with null seat_id", shareAudio, 2*maxPeers+1)
				}

				// 整个改动为之存在的那条性质：从 0 起连续且升序，任何座位都
				// 不留洞。
				// The property this whole change exists for: contiguous and
				// ascending from 0, with no gaps for any seat.
				for i, e := range l.Mids {
					if e.Mid != strconv.Itoa(i) {
						t.Errorf("mids[%d] = %q, want %q (contiguous from 0): %v", i, e.Mid, strconv.Itoa(i), l.Mids)
					}
				}

				// 自己的座位必须只凭 SeatIDs 就能找回来，因为连续的 mid 不含
				// 座位含义。
				// The own Seat must be recoverable from the SeatIDs alone,
				// since a contiguous mid carries no seat meaning.
				if got, ok := l.OwnSeat(); !ok || got != seat {
					t.Errorf("Layout.OwnSeat() = %d,%v, want %d,true", got, ok, seat)
				}
			})
		}
	}
}

// TestSeatReportsNoHole 覆盖退化输入：点名了每个 Seat 的 Layout 没有自己的
// 座位可报，调用方不得把它误当 Seat 1。
// TestSeatReportsNoHole covers the degenerate input: a Layout that names every
// Seat has no own Seat to report, and callers must not mistake that for Seat 1.
func TestSeatReportsNoHole(t *testing.T) {
	l := Build(2, 1)
	// 手工把缺的座位补上，让 Layout 不再有洞。
	// Fill in the missing seat by hand, so no hole remains.
	id := "1"
	l.Mids = append(l.Mids,
		Mid{Mid: strconv.Itoa(len(l.Mids)), Kind: KindDownlink, SeatID: &id, Type: TypeVideo, Direction: DirectionRecvonly},
	)
	if got, ok := l.OwnSeat(); ok {
		t.Errorf("OwnSeat() = %d,true, want false when the Layout has no hole", got)
	}
}
