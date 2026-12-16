package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qh747/zlmediakit-master-20261125/golang/signaling/internal/protocol"
)

// methodHostUnmute 是协作恢复的线上方法名。它与 host_mute 镜像：同一套校验、
// 同样的单收件人转发、不留任何状态。
// methodHostUnmute is the wire name of a collaborative restore. It mirrors
// host_mute: same validation, same single-recipient relay, no stored state.
const methodHostUnmute = "host_unmute"

func writeHostUnmute(t *testing.T, conn *websocket.Conn, txn, target string, audio, video bool) {
	t.Helper()
	writeMsg(t, conn, map[string]any{
		"method":         methodHostUnmute,
		"transaction_id": txn,
		"user_id":        target,
		"audio":          audio,
		"video":          video,
	})
}

func readHostUnmuteError(t *testing.T, conn *websocket.Conn, txn, target string, audio, video bool) protocol.ErrorMessage {
	t.Helper()
	writeHostUnmute(t, conn, txn, target, audio, video)
	var em protocol.ErrorMessage
	readMsg(t, conn, &em)
	if em.Method != protocol.MethodError {
		t.Fatalf("host_unmute %s got %+v, want error", txn, em)
	}
	if em.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", em.TransactionID, txn)
	}
	return em
}

// requireHostUnmute 断言 raw 是目标会话必须看到的那次恢复：同一方法、目标
// user_id，且轨道恰是 Host 点名的那些，否则测试失败。
// requireHostUnmute fails unless raw is the restore the target session must
// see: the same method, the target user_id, and exactly the tracks the Host
// named.
func requireHostUnmute(t *testing.T, raw json.RawMessage, txn, userID string, audio, video bool) {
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
	if msg.Method != methodHostUnmute {
		t.Fatalf("frame %s method = %q, want %s", raw, msg.Method, methodHostUnmute)
	}
	if msg.TransactionID != txn {
		t.Errorf("transaction_id = %q, want %s", msg.TransactionID, txn)
	}
	if msg.UserID != userID {
		t.Errorf("user_id = %q, want %s", msg.UserID, userID)
	}
	if msg.Audio != audio || msg.Video != video {
		t.Fatalf("host_unmute audio=%t video=%t, want audio=%t video=%t (frame %s)",
			msg.Audio, msg.Video, audio, video, raw)
	}
}

func TestHostCanUnmuteAudioVideoOrBothAndTargetReceivesTheRelay(t *testing.T) {
	fake, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	carol, _, _ := joinHostMember(t, ts, "room-a", "carol")
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-unmute-"+name)
	}

	fake.ResetRequests()

	writeHostUnmute(t, alice, "tx-audio", "bob", true, false)
	requireHostUnmute(t, nextFrame(t, bob), "tx-audio", "bob", true, false)
	if msgs := collectUntilPong(t, alice, "alice-audio"); len(msgs) != 0 {
		t.Fatalf("audio restore was not only a relay to bob: alice saw %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "carol-audio"); len(msgs) != 0 {
		t.Fatalf("audio restore reached carol: %s", msgs)
	}

	writeHostUnmute(t, alice, "tx-video", "carol", false, true)
	requireHostUnmute(t, nextFrame(t, carol), "tx-video", "carol", false, true)
	if msgs := collectUntilPong(t, bob, "bob-video"); len(msgs) != 0 {
		t.Fatalf("video restore reached bob: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-video"); len(msgs) != 0 {
		t.Fatalf("video restore was not only a relay to carol: alice saw %s", msgs)
	}

	writeHostUnmute(t, alice, "tx-both", "bob", true, true)
	requireHostUnmute(t, nextFrame(t, bob), "tx-both", "bob", true, true)
	if msgs := collectUntilPong(t, carol, "carol-both"); len(msgs) != 0 {
		t.Fatalf("restore of both reached carol: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-both"); len(msgs) != 0 {
		t.Fatalf("restore of both was not only a relay to bob: alice saw %s", msgs)
	}

	if reqs := fake.Requests(); len(reqs) != 0 {
		t.Fatalf("host_unmute touched the media plane, want no request: %+v", reqs)
	}
}

func TestNonHostUnmuteIsRejectedAndDoesNotReachTheTarget(t *testing.T) {
	_, ts := newHostServer(t, 3)
	alice, _, _ := joinHostMember(t, ts, "room-a", "alice")
	bob, _, _ := joinHostMember(t, ts, "room-a", "bob")
	carol, _, _ := joinHostMember(t, ts, "room-a", "carol")
	for name, conn := range map[string]*websocket.Conn{"alice": alice, "bob": bob, "carol": carol} {
		collectUntilPong(t, conn, "pre-reject-"+name)
	}

	outsider := dialWS(t, ts)
	outsiderErr := readHostUnmuteError(t, outsider, "tx-out", "bob", true, true)
	if outsiderErr.Code != protocol.ErrCodeInvalidArgument || !strings.Contains(outsiderErr.Reason, "not joined") {
		t.Fatalf("unjoined restore got %+v, want %s saying the connection has not joined",
			outsiderErr, protocol.ErrCodeInvalidArgument)
	}

	bobErr := readHostUnmuteError(t, bob, "tx-bob", "carol", true, false)
	if bobErr.Code != codeNotHost {
		t.Fatalf("non-Host restore got %+v, want %s", bobErr, codeNotHost)
	}
	if msgs := collectUntilPong(t, carol, "carol-untouched"); len(msgs) != 0 {
		t.Fatalf("a rejected restore reached carol: %s", msgs)
	}
	if msgs := collectUntilPong(t, alice, "alice-untouched"); len(msgs) != 0 {
		t.Fatalf("a rejected restore changed alice's view: %s", msgs)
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
		em := readHostUnmuteError(t, alice, spec.txn, spec.target, spec.audio, spec.video)
		if em.Code != protocol.ErrCodeInvalidArgument {
			t.Fatalf("restore %s got %+v, want %s", spec.txn, em, protocol.ErrCodeInvalidArgument)
		}
	}
	if msgs := collectUntilPong(t, bob, "bob-no-relay"); len(msgs) != 0 {
		t.Fatalf("a rejected restore still reached bob: %s", msgs)
	}
	if msgs := collectUntilPong(t, carol, "carol-no-relay"); len(msgs) != 0 {
		t.Fatalf("a rejected restore still reached carol: %s", msgs)
	}
}
