// Package layout 定义 Layout：Member 入会时收到的那份 m-line 清单，此后不再
// 变化。
// Package layout defines the Layout: the m-line inventory a Member receives
// at join and that never changes afterwards.
package layout

import "strconv"

// Layout 是 Member 在 join_accept 里收到、之后永远不变的 m-line 清单：自己
// 的 Uplink 加上除自己以外的每个 Seat（无论有没有人坐），再加尾部预留的一对
// Share Slot。mid 从 0 连续编号，因为浏览器按 transceiver 的创建顺序分配
// mid，想写出不连续的集合只能去改 SDP 原文，而规范禁止这样做。
// Layout is the m-line inventory a Member receives in join_accept and that
// never changes afterwards: the Member's Uplink, every Seat that is not their
// own (occupied or not), and a reserved Share Slot pair at the tail. mid values
// are contiguous from 0, because a browser assigns them sequentially in
// transceiver creation order and the only way to write a non-contiguous set
// would be to munge the SDP text, which the specification forbids.
type Layout struct {
	Mids     []Mid `json:"mids"`
	MaxPeers int   `json:"max_peers"`
}

// Mid 是 Layout 中的一条 m= section。SeatID 把下行的一对视频/音频 m-line 归
// 成一个 Seat，Uplink 与 Share Slot 则为 null。mid 连续但不含座位含义：Seat
// 只认 SeatID。
// Mid is one m= section of a Layout. SeatID groups a downlink video/audio pair
// into one Seat; it is null for the Uplink and the Share Slot. mid is
// contiguous but carries no seat meaning: the Seat is identified by SeatID
// alone.
type Mid struct {
	Mid       string  `json:"mid"`
	Kind      string  `json:"kind"`
	SeatID    *string `json:"seat_id"`
	Type      string  `json:"type"`
	Direction string  `json:"direction"`
}

// Mid 的线上取值。Uplink 一对与下行各对顺序不对称：mid 0 是音频、mid 1 是
// 视频，而 Seat 与 Share Slot 的一对都是先视频后音频。
// Wire values for Mid. The Uplink pair is asymmetric with the downlink pairs:
// mid 0 carries audio and mid 1 carries video, while the pairs of a Seat and a
// Share Slot both carry video first, then audio.
const (
	KindUplink   = "uplink"
	KindDownlink = "downlink"
	KindShare    = "share"

	TypeAudio = "audio"
	TypeVideo = "video"

	DirectionSendonly = "sendonly"
	DirectionRecvonly = "recvonly"
)

// Build 为坐在 seat 号座位、房间共 maxPeers 个 Seat 的 Member 生成 Layout。
// 除 Uplink 与远端 Seat 外，尾部固定追加一对 Share Slot。
// 前置条件：1 <= seat <= maxPeers。
// Build builds the Layout for a Member holding seat in a Room with maxPeers
// Seats. Beyond the Uplink and remote Seats it always appends one Share Slot
// pair at the tail. Precondition: 1 <= seat <= maxPeers.
func Build(maxPeers, seat int) Layout {
	mids := make([]Mid, 0, 2*maxPeers+2)
	// mid 按 0,1,2,… 无空洞推进，每条新 m-line 取当前计数。跳一个值就会造出
	// 浏览器复现不出的洞。计数在每次 append 前取：Go 在调用前求值所有参数，
	// 若一次 append 写两个 Mid，它们会读到同一个长度。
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

	// Uplink：mid 0（音频）与 mid 1（视频），都是 sendonly。
	// Uplink: mid 0 (audio) and mid 1 (video), both sendonly.
	emit(Mid{Kind: KindUplink, SeatID: nil, Type: TypeAudio, Direction: DirectionSendonly})
	emit(Mid{Kind: KindUplink, SeatID: nil, Type: TypeVideo, Direction: DirectionSendonly})

	// 下行：除 Member 自己以外的每个 Seat，seat_id 升序，先视频后音频，都是
	// recvonly。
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

	// Share Slot 是 Layout 尾部预留的一对收流 m-line：先视频后音频，seat_id
	// 留空。它不属于任何 Seat，留空让本人座位仍只从数字 seat_id 推算，也不会
	// 把它混进座位名单。
	// The Share Slot is a reserved receive pair at the Layout tail: video first
	// then audio, with an empty seat_id. It belongs to no Seat; leaving seat_id
	// empty keeps own-Seat derivation limited to numbered seat_ids and keeps the
	// slot out of the seat list.
	emit(Mid{Kind: KindShare, SeatID: nil, Type: TypeVideo, Direction: DirectionRecvonly})
	emit(Mid{Kind: KindShare, SeatID: nil, Type: TypeAudio, Direction: DirectionRecvonly})
	return Layout{Mids: mids, MaxPeers: maxPeers}
}

// OwnSeat 报告这份 Layout 属于哪个 Seat：Layout 装着除 Member 自己以外的每个
// Seat，所以它就是 1..MaxPeers 里唯一没有被任何 Mid 点名的 seat_id。Layout
// 描述不出这样的座位时返回 false，说明它不是 Build 生成的。seat_id 不是十进
// 制数时直接 panic：Build 不会发出这种值，容忍它会让畸形的 Layout 静默报出
// 错误的 Seat。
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
