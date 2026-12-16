package server

import (
	"net"
	"testing"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/testkit"
)

// 保活契约：客户端每 30 秒发一次 ping（测试把时间尺度压缩），服务端回
// pong，沉默的客户端在读超时后被丢弃，服务端从不主动发 ping。
// The keepalive contract: the client sends ping every 30s (tests compress the
// time scale), the server replies pong, a silent client is dropped after the
// read deadline, and the server never originates pings.

func TestKeepalivePingKeepsConnectionAlive(t *testing.T) {
	// 经配置注入一个短读超时，测试不用等 75 秒。
	// Short read deadline via config injection so the test does not wait 75s.
	ts := newTestServer(t, func(c *config.Config) { c.ReadTimeout = 150 * time.Millisecond })
	conn := dialWS(t, ts)

	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)

	// 跨越多个读超时窗口反复 ping。
	// Ping repeatedly across several read deadlines.
	deadline := time.Now().Add(800 * time.Millisecond)
	pongs := 0
	for time.Now().Before(deadline) {
		writeMsg(t, conn, map[string]any{"method": "ping", "transaction_id": "keepalive"})
		var pong protocol.Pong
		readMsg(t, conn, &pong)
		if pong.Method != protocol.MethodPong || pong.TransactionID != "keepalive" {
			t.Fatalf("got %+v, want pong echoing keepalive", pong)
		}
		pongs++
		time.Sleep(30 * time.Millisecond)
	}
	if pongs < 3 {
		t.Fatalf("only %d pong round-trips in 800ms, the connection did not stay up", pongs)
	}

	// 结束时仍活着：再走一次往返就通。
	// Still alive at the end: one more round-trip works.
	writeMsg(t, conn, map[string]any{"method": "ping", "transaction_id": "final"})
	var pong protocol.Pong
	readMsg(t, conn, &pong)
	if pong.Method != protocol.MethodPong {
		t.Fatalf("got %+v, want pong", pong)
	}
}

func TestKeepaliveSilentClientIsDropped(t *testing.T) {
	// 长到调度抖动不会让丢弃落在探测窗口内，短到测试仍然够快。
	// Long enough that scheduling jitter cannot fire the drop inside the
	// probe window, short enough to keep the test fast.
	const readTimeout = 600 * time.Millisecond
	ts := newTestServer(t, func(c *config.Config) { c.ReadTimeout = readTimeout })
	conn := dialWS(t, ts)

	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)

	// 客户端保持沉默。服务端不得主动发任何帧（它从不发 ping），且必须在读
	// 超时后丢弃该客户端。
	// The client stays silent. The server must not originate any frame (it
	// never sends pings) and must drop the client after the read deadline.
	start := time.Now()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, payload, err := conn.ReadMessage()
	if err == nil {
		t.Fatalf("server sent an unsolicited frame to a silent client: %s", payload)
	}
	if ne, isNet := err.(net.Error); isNet && ne.Timeout() {
		t.Fatalf("read = %v after %v, want a close error well before the client deadline", err, time.Since(start))
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("drop took %v, want shortly after the %v read deadline", elapsed, readTimeout)
	}

	// 被丢弃的 Member 的 Seat 已释放：下一次入会拿最低号。
	// The dropped Member's Seat is freed: the next join takes the lowest one.
	bob := dialWS(t, ts)
	writeMsg(t, bob, joinMsg("", "room-a", "bob"))
	var bobAcc protocol.JoinAccept
	readMsg(t, bob, &bobAcc)
	if bobAcc.Method != protocol.MethodJoinAccept {
		t.Fatalf("bob got %+v, want join_accept", bobAcc)
	}
	if got := testkit.SeatFromLayout(t, bobAcc.Layout); got != 1 {
		t.Errorf("bob seat = %d, want 1 (freed by the dropped client)", got)
	}
}
