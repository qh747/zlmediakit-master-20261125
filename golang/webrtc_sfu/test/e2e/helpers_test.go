package e2e

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/webrtc_sfu/internal/protocol"
)

// The end-to-end suite speaks the wire protocol directly, so it needs the same
// frame helpers the package-level tests use — but it must not import their
// _test.go, so they are duplicated here in their smallest form. Duplication is
// the price of the black-box boundary and is confined to this file.

// writeMsg sends one JSON text frame.
func writeMsg(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteJSON(v); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// readMsg reads one JSON text frame into v.
func readMsg(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := conn.ReadJSON(v); err != nil {
		t.Fatalf("read: %v", err)
	}
}

// defaultTestToken is the Room password every e2e join carries. Empty no
// longer means "no password".
const defaultTestToken = "testpass1"

// joinMsg builds a join envelope. Omitted room and transaction fields are
// left off the wire. The token is always set: a Room is created from it.
func joinMsg(txn, roomID, userID string) map[string]any {
	m := map[string]any{
		"method":  protocol.MethodJoin,
		"user_id": userID,
		"token":   defaultTestToken,
	}
	if txn != "" {
		m["transaction_id"] = txn
	}
	if roomID != "" {
		m["room_id"] = roomID
	}
	return m
}

// offerMsg builds an offer envelope carrying sdp.
func offerMsg(txn, sdp string) map[string]any {
	return map[string]any{"method": protocol.MethodOffer, "transaction_id": txn, "sdp": sdp}
}

// collectUntilPong sends a ping and returns every message received before its
// pong. Because one session handles its frames in order, the pong proves
// everything acked earlier has been delivered — and nothing later can be.
func collectUntilPong(t *testing.T, conn *websocket.Conn, txn string) []json.RawMessage {
	t.Helper()
	writeMsg(t, conn, map[string]any{"method": protocol.MethodPing, "transaction_id": txn})
	var out []json.RawMessage
	for {
		var raw json.RawMessage
		readMsg(t, conn, &raw)
		var env struct {
			Method        string `json:"method"`
			TransactionID string `json:"transaction_id"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("message %s is not JSON: %v", raw, err)
		}
		if env.Method == protocol.MethodPong && env.TransactionID == txn {
			return out
		}
		out = append(out, raw)
	}
}

// firstMessage reads one frame, used when a join is known to be followed by
// exactly one seat_update.
func firstMessage(t *testing.T, conn *websocket.Conn) json.RawMessage {
	t.Helper()
	var raw json.RawMessage
	readMsg(t, conn, &raw)
	return raw
}

// seatRow is one row of a seat_update table, as the wire spells it.
type seatRow struct {
	SeatID   string  `json:"seat_id"`
	UserID   *string `json:"user_id"`
	Stream   *string `json:"stream"`
	Resolved bool    `json:"resolved"`
}

// seatTable unmarshals one seat_update frame.
func seatTable(t *testing.T, raw json.RawMessage) []seatRow {
	t.Helper()
	var msg struct {
		Method string    `json:"method"`
		Seats  []seatRow `json:"seats"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("seat_update %s: %v", raw, err)
	}
	if msg.Method != protocol.MethodSeatUpdate {
		t.Fatalf("frame %s is not a seat_update", raw)
	}
	return msg.Seats
}

// seatsByID indexes a table by Seat id.
func seatsByID(table []seatRow) map[string]seatRow {
	out := make(map[string]seatRow, len(table))
	for _, r := range table {
		out[r.SeatID] = r
	}
	return out
}

// assertSeatUpdateMethod fails unless raw is a seat_update envelope.
func assertSeatUpdateMethod(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var env struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("message %s is not JSON: %v", raw, err)
	}
	if env.Method != protocol.MethodSeatUpdate {
		t.Fatalf("method = %q, want %q: %s", env.Method, protocol.MethodSeatUpdate, raw)
	}
}
