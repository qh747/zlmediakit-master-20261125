package server

import "sync"

// joinGate 把同一个 room_id + user_id 的入会事务串起来。两条连接同时以同一
// user_id 进来时，后到者必须等先到者把 Member 登记完才继续——否则接管方在
// 登记表里找不到前一条连接，却照样把 Member 的凭据清空，两条连接双双自居已
// 入会，其中一条成为幽灵传输。
//
// 闸门按引用计数：第一个持有者创建它，最后一个持有者放掉时从表里删掉，不随
// 用户数增长。
//
// joinGate serializes admission transactions for one room_id + user_id pair.
// When two connections arrive with the same user_id, the later one must wait
// until the earlier one has registered the Member — otherwise the taker finds
// no previous connection in the registry yet still clears the Member's
// credentials, both connections consider themselves joined, and one becomes a
// ghost transport.
//
// The gate is reference counted: the first holder creates it and the last one
// removes it from the table, so the table does not grow with the user count.
type joinGate struct {
	// held 把真正的互斥放在结构体里，引用计数由 server.gatesMu 保护。
	// held carries the actual exclusion; the reference count is guarded by
	// server.gatesMu.
	held sync.Mutex
	// refs 是当前持有者与等待者的总数。
	// refs counts the current holder plus everyone waiting for it.
	refs int
}

// acquireJoinGate 拿到这对 room_id + user_id 的闸门，返回的函数必须调用且只
// 调用一次。表里没有就先建，引用计数归零时由最后一个放掉的人删掉。
//
// acquireJoinGate takes the gate for this room_id + user_id pair and returns a
// release function that must be called exactly once. A missing gate is created
// on demand; the last holder removes it when the count falls to zero.
func (s *server) acquireJoinGate(roomID, userID string) func() {
	key := sessionKey(roomID, userID)

	s.gatesMu.Lock()
	g := s.gates[key]
	if g == nil {
		g = &joinGate{}
		s.gates[key] = g
	}
	g.refs++
	s.gatesMu.Unlock()

	g.held.Lock()

	return func() {
		g.held.Unlock()

		s.gatesMu.Lock()
		g.refs--
		if g.refs == 0 {
			delete(s.gates, key)
		}
		s.gatesMu.Unlock()
	}
}
