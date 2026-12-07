// Package layout defines the Layout: the m-line inventory a Member receives
// at join and that never changes afterwards.
package layout

import "strconv"

// Layout is the m-line inventory a Member receives in join_accept and that
// never changes afterwards: the Member's Uplink plus every Seat that is not
// their own (occupied or not). mid values are contiguous from 0, because a
// browser assigns them sequentially in transceiver creation order and the only
// way to write a non-contiguous set would be to munge the SDP text, which the
// specification forbids.
type Layout struct {
	Mids     []Mid `json:"mids"`
	MaxPeers int   `json:"max_peers"`
}

// Mid is one m= section of a Layout. SeatID groups a downlink video/audio pair
// into one Seat; it is null for the Uplink pair. mid is contiguous but carries
// no seat meaning: the Seat is identified by SeatID alone.
type Mid struct {
	Mid       string  `json:"mid"`
	Kind      string  `json:"kind"`
	SeatID    *string `json:"seat_id"`
	Type      string  `json:"type"`
	Direction string  `json:"direction"`
}

// Wire values for Mid. The Uplink pair is asymmetric with the downlink pairs:
// mid 0 carries audio and mid 1 carries video, while a Seat's pair is video
// first, then audio.
const (
	KindUplink   = "uplink"
	KindDownlink = "downlink"

	TypeAudio = "audio"
	TypeVideo = "video"

	DirectionSendonly = "sendonly"
	DirectionRecvonly = "recvonly"
)

// Build builds the Layout for a Member holding seat in a Room with maxPeers
// Seats. Precondition: 1 <= seat <= maxPeers.
func Build(maxPeers, seat int) Layout {
	mids := make([]Mid, 0, 2*maxPeers)
	// mid values run 0,1,2,... with no gaps, so each new m-line takes the
	// current count. Skipping a value would produce the holes a browser cannot
	// reproduce. The count is captured before each append because Go evaluates
	// all arguments before the call, so two Mids in one append would otherwise
	// read the same length.
	emit := func(m Mid) Mid {
		m.Mid = strconv.Itoa(len(mids))
		mids = append(mids, m)
		return m
	}

	// Uplink: mid 0 (audio) and mid 1 (video), both sendonly.
	emit(Mid{Kind: KindUplink, SeatID: nil, Type: TypeAudio, Direction: DirectionSendonly})
	emit(Mid{Kind: KindUplink, SeatID: nil, Type: TypeVideo, Direction: DirectionSendonly})

	// Downlink: every Seat except the Member's own, ascending by seat_id,
	// video first then audio, both recvonly.
	for k := 1; k <= maxPeers; k++ {
		if k == seat {
			continue
		}
		id := strconv.Itoa(k)
		emit(Mid{Kind: KindDownlink, SeatID: &id, Type: TypeVideo, Direction: DirectionRecvonly})
		emit(Mid{Kind: KindDownlink, SeatID: &id, Type: TypeAudio, Direction: DirectionRecvonly})
	}
	return Layout{Mids: mids, MaxPeers: maxPeers}
}

// OwnSeat reports the Seat the Layout belongs to: a Layout carries every Seat
// except the Member's own, so it is the one seat_id in 1..MaxPeers that no Mid
// names. It returns false when the Layout does not describe such a seat, which
// means it was not produced by Build. It panics on a seat_id that is not a
// decimal number, because Build never emits one and a malformed Layout would
// otherwise silently report the wrong Seat.
func (l Layout) OwnSeat() (seat int, ok bool) {
	present := make(map[int]bool, len(l.Mids))
	for _, m := range l.Mids {
		if m.SeatID == nil {
			continue
		}
		k, err := strconv.Atoi(*m.SeatID)
		if err != nil {
			panic("layout: seat_id is not a decimal number: " + *m.SeatID)
		}
		present[k] = true
	}
	for k := 1; k <= l.MaxPeers; k++ {
		if !present[k] {
			return k, true
		}
	}
	return 0, false
}
