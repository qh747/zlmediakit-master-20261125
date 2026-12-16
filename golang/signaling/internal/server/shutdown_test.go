package server

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/config"
	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/fakeplane"
)

// 退出（shutdown）关掉所有活着的 WebSocket，让每条会话自己的 cleanup 走急切
// 离开路径。协商过的 Member 传输被删；从未入会的连接在媒体面上没有可删的。
// 一个不返回的 delete 到截止时刻被放弃，而不是拖住整个进程。
// Shutdown closes every live WebSocket so each session's own cleanup runs the
// eager-leave path. A negotiated Member's transport is deleted; a connection
// that never joined has nothing on the media plane to delete. A delete that
// does not return is abandoned at the deadline instead of holding the process.

func TestDrainDeletesNegotiatedTransport(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	fake.ResetRequests()

	srv.drain(context.Background())

	deletes := fakeplane.Filter(fake.Requests(), "DELETE", "/index/api/delete_webrtc")
	if len(deletes) != 1 {
		t.Fatalf("delete_webrtc calls = %d, want 1: %+v", len(deletes), fake.Requests())
	}
	if q := deletes[0].Query; q.Get("id") != "transport-1" || q.Get("token") != "token-1" {
		t.Errorf("delete query = %v, want transport-1/token-1", q)
	}
	if srv.rooms.RoomState("room-a") != nil {
		t.Fatal("room-a still exists after shutdown leave")
	}
}

func TestDrainClosesUnjoinedConnectionWithoutDelete(t *testing.T) {
	fake := fakeplane.New(t)
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})
	conn := dialWS(t, ts)
	fake.ResetRequests()

	srv.drain(context.Background())

	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("unjoined connection still open after drain")
	}
	if deletes := fakeplane.Filter(fake.Requests(), "DELETE", "/index/api/delete_webrtc"); len(deletes) != 0 {
		t.Fatalf("delete_webrtc calls = %d, want 0", len(deletes))
	}
}

func TestDrainReturnsWhenDeleteBlocks(t *testing.T) {
	fake := fakeplane.New(t)
	hold := make(chan struct{})
	fake.HoldDelete = hold
	srv, ts := newTestServerWith(t, func(c *config.Config) {
		c.ZLMURL = fake.URL()
	})
	joinAndNegotiate(t, ts, "room-a", "alice")
	fake.ResetRequests()

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	srv.drain(ctx)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("drain took %s, want to return at the deadline", elapsed)
	}

	close(hold)
	deadline := time.Now().Add(2 * time.Second)
	for srv.rooms.RoomState("room-a") != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.rooms.RoomState("room-a") != nil {
		t.Fatal("room-a still exists after the blocked delete was released")
	}
}

func TestServeReturnsOnSignal(t *testing.T) {
	cfg := newTestConfig()
	cfg.Addr = "127.0.0.1:0"
	cfg.WWW = t.TempDir()
	sigs := make(chan os.Signal, 1)
	sigs <- syscall.SIGINT

	done := make(chan error, 1)
	go func() { done <- serve(cfg, sigs) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not return after SIGINT")
	}
}
