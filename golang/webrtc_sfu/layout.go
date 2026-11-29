package main

import "strconv"

// Layout is the m-line inventory a Member receives in join_accept and that
// never changes afterwards: the Member's Uplink plus every Seat that is not
// their own (occupied or not). Each Seat keeps its fixed Layout Slot in every
// Member's Layout, so a Member's own Slot is a hole and the mid values are
// non-contiguous whenever the Member does not occupy the last Seat.
type Layout struct {
	Mids     []LayoutMid `json:"mids"`
	MaxPeers int         `json:"max_peers"`
}

// LayoutMid is one m= section of a Layout. Mid values are decimal strings and
// may be non-contiguous. SeatID groups a downlink video/audio pair into one
// Seat; it is null for the Uplink pair.
type LayoutMid struct {
	Mid       string  `json:"mid"`
	Kind      string  `json:"kind"`
	SeatID    *string `json:"seat_id"`
	Type      string  `json:"type"`
	Direction string  `json:"direction"`
}

// Wire values for LayoutMid. The Uplink pair is asymmetric with the downlink
// pairs: mid 0 carries audio and mid 1 carries video, while a Seat's Slot pair
// (2k, 2k+1) is video first, then audio.
const (
	kindUplink   = "uplink"
	kindDownlink = "downlink"

	typeAudio = "audio"
	typeVideo = "video"

	directionSendonly = "sendonly"
	directionRecvonly = "recvonly"
)

// buildLayout builds the Layout for a Member holding seat in a Room with
// maxPeers Seats. Precondition: 1 <= seat <= maxPeers.
func buildLayout(maxPeers, seat int) Layout {
	mids := make([]LayoutMid, 0, 2*maxPeers)

	// Uplink: fixed at mid 0 (audio) and mid 1 (video), both sendonly.
	mids = append(mids,
		LayoutMid{Mid: "0", Kind: kindUplink, SeatID: nil, Type: typeAudio, Direction: directionSendonly},
		LayoutMid{Mid: "1", Kind: kindUplink, SeatID: nil, Type: typeVideo, Direction: directionSendonly},
	)

	// Downlink: every Seat except the Member's own occupies its fixed Layout
	// Slot (2k, 2k+1), video first, then audio, both recvonly. The Member's
	// own Slot is a hole: no m-line is emitted for it at all.
	for k := 1; k <= maxPeers; k++ {
		if k == seat {
			continue
		}
		id := strconv.Itoa(k)
		mids = append(mids,
			LayoutMid{Mid: strconv.Itoa(2 * k), Kind: kindDownlink, SeatID: &id, Type: typeVideo, Direction: directionRecvonly},
			LayoutMid{Mid: strconv.Itoa(2*k + 1), Kind: kindDownlink, SeatID: &id, Type: typeAudio, Direction: directionRecvonly},
		)
	}
	return Layout{Mids: mids, MaxPeers: maxPeers}
}
