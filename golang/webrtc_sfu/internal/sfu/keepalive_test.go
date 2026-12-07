package sfu

import (
	"net"
	"testing"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/testkit"
)

// The keepalive contract: the client sends ping every 30s (tests compress the
// time scale), the server replies pong, a silent client is dropped after the
// read deadline, and the server never originates pings.

func TestKeepalivePingKeepsConnectionAlive(t *testing.T) {
	// Short read deadline via config injection so the test does not wait 75s.
	ts := newTestServer(t, func(c *config.Config) { c.ReadTimeout = 150 * time.Millisecond })
	conn := dialWS(t, ts)

	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)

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

	// Still alive at the end: one more round-trip works.
	writeMsg(t, conn, map[string]any{"method": "ping", "transaction_id": "final"})
	var pong protocol.Pong
	readMsg(t, conn, &pong)
	if pong.Method != protocol.MethodPong {
		t.Fatalf("got %+v, want pong", pong)
	}
}

func TestKeepaliveSilentClientIsDropped(t *testing.T) {
	// Long enough that scheduling jitter cannot fire the drop inside the
	// probe window, short enough to keep the test fast.
	const readTimeout = 600 * time.Millisecond
	ts := newTestServer(t, func(c *config.Config) { c.ReadTimeout = readTimeout })
	conn := dialWS(t, ts)

	writeMsg(t, conn, joinMsg("", "room-a", "alice"))
	var acc protocol.JoinAccept
	readMsg(t, conn, &acc)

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
