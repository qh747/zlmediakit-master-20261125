package testkit

import (
	"testing"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/layout"
)

// MidSet 返回 Layout 里 mid 字符串的集合。
// MidSet returns the set of mid strings in a Layout.
func MidSet(l layout.Layout) map[string]bool {
	m := make(map[string]bool, len(l.Mids))
	for _, e := range l.Mids {
		m[e.Mid] = true
	}
	return m
}

// SeatIDs 返回 Layout 点到名的 seat_id 集合，给那些只关心出现了哪些 Seat、
// 不关心它们在 mid 空间里坐哪的测试用。
// SeatIDs returns the seat_ids named by a Layout, for the tests that care about
// which Seats appear rather than where they sit in the mid space.
func SeatIDs(l layout.Layout) map[string]bool {
	out := make(map[string]bool, len(l.Mids))
	for _, m := range l.Mids {
		if m.SeatID != nil {
			out[*m.SeatID] = true
		}
	}
	return out
}

// SeatFromLayout 从 Member 的 Layout 报出他自己的 Seat，Layout 描述不出这样
// 的座位就让测试失败。推导在 layout.Layout.OwnSeat 里。Go 测试有的直接调用
// OwnSeat，有的经这个助手。会议页不调用它：远端按 seat_update 渲染，本地预览的
// id 是 local。
// SeatFromLayout reports a Member's own Seat from their Layout, failing the
// test when the Layout does not describe one. The derivation lives in
// layout.Layout.OwnSeat. Some Go tests call OwnSeat directly, others go through
// this helper. The meeting page does not call it: remotes render from
// seat_update, and the local preview's id is local.
func SeatFromLayout(t *testing.T, l layout.Layout) int {
	t.Helper()
	seat, ok := l.OwnSeat()
	if !ok {
		t.Fatalf("no hole found in layout with %d mids: %v", len(l.Mids), l.Mids)
	}
	return seat
}
