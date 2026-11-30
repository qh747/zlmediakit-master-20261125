package sfu

import "sync"

// bindGate tracks the transports whose whole-table bind is currently in
// flight. The on_sfu_bind hook authorizes a bind against exactly this set: an
// enumerated transport id cannot rewrite someone else's Seat.
type bindGate struct {
	mu       sync.Mutex
	inflight map[string]int
}

func newBindGate() *bindGate {
	return &bindGate{inflight: make(map[string]int)}
}

func (g *bindGate) begin(transportID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.inflight[transportID]++
}

func (g *bindGate) end(transportID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inflight[transportID] <= 1 {
		delete(g.inflight, transportID)
		return
	}
	g.inflight[transportID]--
}

// InFlight reports whether this process is currently issuing a bind for the
// transport. The bind gate answers exactly this question.
func (g *bindGate) InFlight(transportID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inflight[transportID] > 0
}
