package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// methodHostMute 是协作静音的线上方法名。它是 WebSocket 方法，不是
// DataChannel 类型。
// methodHostMute is the wire name of a collaborative mute. It is a WebSocket
// method, not a DataChannel kind.
const methodHostMute = "host_mute"

func writeHostMute(t *testing.T, conn *websocket.Conn, txn, target string, audio, video bool) {
	t.Helper()
	writeMsg(t, conn, map[string]any{
		"method":         methodHostMute,
		"transaction_id": txn,
		"user_id":        target,
		"audio":          audio,
		"video":          video,
	})
}

func readHostMuteError(t *testing.T, conn *websocket.Conn, txn, target string, audio, video bool) protocol.ErrorMessage {
	t.Helper()
	writeHostMute(t, conn, txn, target, audio, video)
	var em protocol.ErrorMessage
	readMsg(t, conn, &em)
	if em.Method != protocol.MethodError {
		t.Fatalf("host_mute %s got %+v, want error", txn, em)
	}
	if em.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", em.TransactionID, txn)
	}
	return em
}

// requireHostMute 断言 raw 是目标会话必须看到的那次转发：同一方法、目标
// user_id，且轨道恰是 Host 点名的那些，否则测试失败。
// requireHostMute fails unless raw is the relay the target session must see:
// the same method, the target user_id, and exactly the tracks the Host named.
func requireHostMute(t *testing.T, raw json.RawMessage, txn, userID string, audio, video bool) {
	t.Helper()
	var msg struct {
		Method        string `json:"method"`
		TransactionID string `json:"transaction_id"`
		UserID        string `json:"user_id"`
		Audio         bool   `json:"audio"`
		Video         bool   `json:"video"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("frame %s is not JSON: %v", raw, err)
	}
	if msg.Method != methodHostMute {
		t.Fatalf("frame %s method = %q, want %s", raw, msg.Method, methodHostMute)
	}
	if msg.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", msg.TransactionID, txn)
	}
	if msg.UserID != userID {
		t.Errorf("user_id = %q, want %s", msg.UserID, userID)
	}
	if msg.Audio != audio || msg.Video != video {
		t.Fatalf("host_mute audio=%t video=%t, want audio=%t video=%t (frame %s)",
			msg.Audio, msg.Video, audio, video, raw)
	}
}

func TestHostCanMuteAudioVideoOrBothAndTargetReceivesTheRelay(t *testing.T) {
	fake, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	carol, _, _ := joinHostMember(t, ts, "room-a", "carol")
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-mute-"+name)
	}

	fake.ResetRequests()

	writeHostMute(t, alice, "tx-audio", "bob", true, false)
	requireHostMute(t, nextFrame(t, bob), "tx-audio", "bob", true, false)
	if msgs := collectUntilPong(t, alice, "alice-audio"); len(msgs) != 0 {
		t.Fatalf("audio mute was not only a relay to bob: alice saw %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "carol-audio"); len(msgs) != 0 {
		t.Fatalf("audio mute reached carol: %s", msgs)
	}

	writeHostMute(t, alice, "tx-video", "carol", false, true)
	requireHostMute(t, nextFrame(t, carol), "tx-video", "carol", false, true)
	if msgs := collectUntilPong(t, bob, "bob-video"); len(msgs) != 0 {
		t.Fatalf("video mute reached bob: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-video"); len(msgs) != 0 {
		t.Fatalf("video mute was not only a relay to carol: alice saw %s", msgs)
	}

	writeHostMute(t, alice, "tx-both", "bob", true, true)
	requireHostMute(t, nextFrame(t, bob), "tx-both", "bob", true, true)
	if msgs := collectUntilPong(t, carol, "carol-both"); len(msgs) != 0 {
		t.Fatalf("mute of both reached carol: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-both"); len(msgs) != 0 {
		t.Fatalf("mute of both was not only a relay to bob: alice saw %s", msgs)
	}

	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("host_mute touched the media plane, want no request: %+v", reqs)
	}
}

func TestNonHostMuteIsRejectedAndDoesNotReachTheTarget(t *testing.T) {
	_, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	carol, _, _ := joinHostMember(t, ts, "room-a", "carol")
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-reject-"+name)
	}

	outsider := dialWS(t, ts)
	outsiderErr := readHostMuteError(t, outsider, "tx-out", "bob", true, true)
	if outsiderErr.Code != protocol.ErrCodeInvalidArgument || !strings.Contains(outsiderErr.Reason, "not joined") {
		t.Fatalf("unjoined mute got %+v, want %s saying the connection has not joined",
			outsiderErr, protocol.ErrCodeInvalidArgument)
	}

	bobErr := readHostMuteError(t, bob, "tx-bob", "carol", true, false)
	if bobErr.Code != codeNotHost {
		t.Fatalf("non-Host mute got %+v, want %s", bobErr, codeNotHost)
	}
	if msgs := collectUntilPong(t, carol, "carol-untouched"); len(msgs) != 0 {
		t.Fatalf("a rejected mute reached carol: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-untouched"); len(msgs) != 0 {
		t.Fatalf("a rejected mute changed alice's view: %s", msgs)
	}

	for _, spec := range []struct {
		txn, target  string
		audio, video bool
	}{
		{"tx-self", "alice", true, true},
		{"tx-missing", "mallory", true, false},
		{"tx-empty", "", false, true},
		{"tx-neither", "bob", false, false},
	} {
		em := readHostMuteError(t, alice, spec.txn, spec.target, spec.audio, spec.video)
		if em.Code != protocol.ErrCodeInvalidArgument {
			t.Fatalf("mute %s got %+v, want %s", spec.txn, em, protocol.ErrCodeInvalidArgument)
		}
	}
	if msgs := collectUntilPong(t, bob, "bob-no-relay"); len(msgs) != 0 {
		t.Fatalf("a rejected mute still reached bob: %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "carol-no-relay"); len(msgs) != 0 {
		t.Fatalf("a rejected mute still reached carol: %s", msgs)
	}
}
