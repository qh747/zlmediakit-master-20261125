/*
 * Copyright (c) 2016-present The ZLMediaKit project authors. All Rights Reserved.
 *
 * This file is part of ZLMediaKit(https://github.com/ZLMediaKit/ZLMediaKit).
 *
 * Use of this source code is governed by MIT-like license that can be found in the
 * LICENSE file in the root of the source tree. All contributing project authors
 * may be found in the AUTHORS file in the root of the source tree.
 */

#include <cstdlib>
#include <iostream>
#include <stdexcept>
#include <string>
#include <vector>

#include "../webrtc/DatachannelRelay.h"

using namespace std;
using namespace mediakit;

namespace {

void expect(bool cond, const string &msg) {
    if (!cond) {
        throw runtime_error(msg);
    }
}

// 每个用例单独跑，失败即抛异常，main 捕获后以非 0 退出。
// Each case runs in isolation and throws on failure; main catches and exits non-zero.
void testParseChat() {
    const string raw = R"({"kind":"chat","text":"hello","from":"mallory"})";
    DatachannelEnvelope env;
    auto r = parseDatachannelEnvelope(raw.data(), raw.size(), "alice", env);
    expect(r == DatachannelReject::None, "chat envelope was rejected");
    expect(env.kind == DatachannelEnvelope::Kind::Chat, "kind is not Chat");
    expect(env.text == "hello", "text mismatch: " + env.text);
    // 客户端自带的 from=mallory 必须被丢弃
    // The client-supplied from=mallory must be discarded
    expect(env.from == "alice", "sender was not overwritten: " + env.from);
}

void testParseState() {
    const string raw = R"({"kind":"state","audio_muted":true,"video_muted":false})";
    DatachannelEnvelope env;
    auto r = parseDatachannelEnvelope(raw.data(), raw.size(), "bob", env);
    expect(r == DatachannelReject::None, "state envelope was rejected");
    expect(env.kind == DatachannelEnvelope::Kind::State, "kind is not State");
    expect(env.audio_muted, "audio_muted should be true");
    expect(!env.video_muted, "video_muted should be false");
    expect(env.from == "bob", "sender mismatch: " + env.from);
}

void testRejectMalformed() {
    auto reject = [](const string &s) {
        DatachannelEnvelope env;
        return parseDatachannelEnvelope(s.data(), s.size(), "x", env);
    };
    expect(reject("not json") == DatachannelReject::Malformed, "plain text was accepted");
    expect(reject("[]") == DatachannelReject::Malformed, "a JSON array was accepted as an envelope");
    expect(reject("") == DatachannelReject::Malformed, "an empty frame was accepted");
}

void testRejectUnknownKind() {
    auto reject = [](const string &s) {
        DatachannelEnvelope env;
        return parseDatachannelEnvelope(s.data(), s.size(), "x", env);
    };
    expect(reject(R"({"kind":"typing"})") == DatachannelReject::UnknownKind, "unknown kind was accepted");
    expect(reject(R"({"text":"hi"})") == DatachannelReject::UnknownKind, "a missing kind was accepted");
    // kind 用数字形式也必须拒收
    // A numeric kind must be rejected too
    expect(reject(R"({"kind":1})") == DatachannelReject::UnknownKind, "a numeric kind was accepted");
}

void testRejectBadField() {
    auto reject = [](const string &s) {
        DatachannelEnvelope env;
        return parseDatachannelEnvelope(s.data(), s.size(), "x", env);
    };
    expect(reject(R"({"kind":"chat","text":""})") == DatachannelReject::BadField, "empty text was accepted");
    expect(reject(R"({"kind":"chat"})") == DatachannelReject::BadField, "chat without text was accepted");
    expect(reject(R"({"kind":"chat","text":42})") == DatachannelReject::BadField, "numeric text was accepted");
    // 状态字段必须是真的布尔，0/1 与 "false" 都不算
    // State fields must be real booleans; 0/1 and "false" do not count
    expect(reject(R"({"kind":"state","audio_muted":1,"video_muted":false})") == DatachannelReject::BadField,
           "numeric audio_muted was accepted");
    expect(reject(R"({"kind":"state","audio_muted":"false","video_muted":false})") == DatachannelReject::BadField,
           "string audio_muted was accepted");
    expect(reject(R"({"kind":"state","audio_muted":true})") == DatachannelReject::BadField,
           "state without video_muted was accepted");
}

void testRejectTooLarge() {
    // 恰好等于上限：接受
    // Exactly at the cap: accepted
    string atCap = R"({"kind":"chat","text":")";
    atCap += string(kDatachannelMaxMessageBytes - atCap.size() - 2, 'a');
    atCap += "\"}";
    expect(atCap.size() == kDatachannelMaxMessageBytes, "test fixture is not exactly at the cap");
    DatachannelEnvelope env;
    expect(parseDatachannelEnvelope(atCap.data(), atCap.size(), "x", env) == DatachannelReject::None,
           "a message exactly at the cap was rejected");

    // 超一个字节：拒绝，且必须在解析前就拒绝
    // One byte over: rejected, and it must be rejected before parsing
    string over = atCap + " ";
    expect(parseDatachannelEnvelope(over.data(), over.size(), "x", env) == DatachannelReject::TooLarge,
           "a message one byte over the cap was accepted");
}

void testEncodeRoundTrip() {
    DatachannelEnvelope chat;
    chat.kind = DatachannelEnvelope::Kind::Chat;
    chat.from = "alice";
    chat.text = "有中文和\"引号\"";
    auto wire = encodeDatachannelEnvelope(chat);

    // from 不参与往返：parse 永远用它自己的 from 覆盖，这正是「发送人不可伪造」
    // 的机制。往返只对载荷成立。
    // from does not survive the round trip: parse always overwrites it with its own
    // from, which is exactly the "sender cannot be forged" mechanism. The round trip
    // holds for the payload only.
    DatachannelEnvelope back;
    expect(parseDatachannelEnvelope(wire.data(), wire.size(), "alice", back) == DatachannelReject::None,
           "encoded chat did not parse back");
    expect(back.text == chat.text, "text survived the round trip wrong: " + back.text);
    expect(back.from == "alice", "sender was not the caller's: " + back.from);

    // 客户端伪造的 from 在解析后必然变成调用方给的值
    // A client-forged from necessarily becomes the caller's value after parsing
    DatachannelEnvelope forged;
    expect(parseDatachannelEnvelope(wire.data(), wire.size(), "carol", forged) == DatachannelReject::None,
           "encoded chat did not parse back for the forgery check");
    expect(forged.from == "carol", "a client-supplied sender survived parsing: " + forged.from);

    DatachannelEnvelope state;
    state.kind = DatachannelEnvelope::Kind::State;
    state.from = "bob";
    state.audio_muted = true;
    state.video_muted = true;
    auto wire2 = encodeDatachannelEnvelope(state);
    DatachannelEnvelope back2;
    expect(parseDatachannelEnvelope(wire2.data(), wire2.size(), "ignored", back2) == DatachannelReject::None,
           "encoded state did not parse back");
    expect(back2.audio_muted && back2.video_muted, "state flags survived the round trip wrong");
}

void testTokenBucketBoundary() {
    TokenBucket bucket(10.0);
    // 桶初始是满的：一次十连发全部放行
    // The bucket starts full: a burst of ten all pass
    for (int i = 0; i < 10; ++i) {
        expect(bucket.tryConsume(0.0), "burst of 10 was throttled at message " + to_string(i));
    }
    // 第 11 条立刻拒
    // The 11th is rejected immediately
    expect(!bucket.tryConsume(0.0), "the 11th message in a burst was allowed");

    // 恰好 100ms 补一个令牌
    // Exactly 100ms refills exactly one token
    expect(bucket.tryConsume(0.1), "one token did not accrue after 100ms");
    expect(!bucket.tryConsume(0.1), "a second token accrued at the same instant");
    // 再 50ms 不足一个
    // Another 50ms is not enough for a token
    expect(!bucket.tryConsume(0.15), "half a token was spent as a full one");
    // 到 200ms 累计够一个
    // By 200ms a token has accumulated
    expect(bucket.tryConsume(0.2), "the accumulated token was not available");
}

void testTokenBucketDoesNotOverfill() {
    TokenBucket bucket(10.0);
    for (int i = 0; i < 10; ++i) {
        bucket.tryConsume(0.0);
    }
    // 静置一小时，桶也只补到容量（10），不会积累 36000 个令牌
    // Idle for an hour, the bucket only refills to capacity (10), not 36000 tokens
    expect(bucket.tryConsume(3600.0), "the first message after an hour idle was rejected");
    for (int i = 0; i < 9; ++i) {
        expect(bucket.tryConsume(3600.0), "refill exceeded the bucket capacity at " + to_string(i));
    }
    expect(!bucket.tryConsume(3600.0), "the bucket accumulated more than its capacity");
}

void testTokenBucketClockRegression() {
    TokenBucket bucket(10.0);
    for (int i = 0; i < 10; ++i) {
        bucket.tryConsume(100.0);
    }
    // 时钟回跳：不补令牌
    // Clock jumps backwards: no refill
    expect(!bucket.tryConsume(50.0), "a backwards clock jump minted tokens");
    // 回到原时间点仍不补
    // Back at the original instant there is still no refill
    expect(!bucket.tryConsume(100.0), "returning to the original instant minted tokens");
}

// 收集某个成员的投递
// Collects what one member receives
struct Collector {
    vector<string> received;
    RoomRelayRegistry::RelayFn fn() {
        auto *self = this;
        return [self](const string &payload) { self->received.push_back(payload); };
    }
};

void testBroadcastExcludesSender() {
    RoomRelayRegistry registry;
    Collector a, b, c;

    // 注册顺序决定 sender 是第一个
    // Registration order decides who the sender is: the first
    auto ma = registry.join("room-1", a.fn());
    auto mb = registry.join("room-1", b.fn());
    auto mc = registry.join("room-1", c.fn());
    (void)mb;
    (void)mc;

    size_t delivered = registry.broadcast("room-1", ma.id(), "hi");
    expect(delivered == 2, "broadcast delivered to " + to_string(delivered) + " members, want 2");
    expect(a.received.empty(), "the sender received its own message");
    expect(b.received.size() == 1 && b.received[0] == "hi", "member b did not get exactly one copy");
    expect(c.received.size() == 1 && c.received[0] == "hi", "member c did not get exactly one copy");
}

void testBroadcastEmptyRoom() {
    RoomRelayRegistry registry;
    expect(registry.broadcast("nobody-home", nullptr, "x") == 0, "a broadcast to an empty Room delivered somewhere");
    expect(registry.memberCount("nobody-home") == 0, "an unknown Room reports members");
}

void testBroadcastSingleMember() {
    RoomRelayRegistry registry;
    Collector a;
    auto ma = registry.join("solo", a.fn());
    expect(registry.broadcast("solo", ma.id(), "x") == 0,
           "a sole member's broadcast was delivered to someone");
    expect(a.received.empty(), "the sole member received its own message");
}

void testRoomsAreIsolated() {
    RoomRelayRegistry registry;
    Collector a1, a2, b1;
    auto ma = registry.join("room-1", a1.fn());
    auto mb = registry.join("room-2", b1.fn());
    (void)ma;
    (void)mb;
    auto ma2 = registry.join("room-1", a2.fn());
    (void)ma2;

    registry.broadcast("room-1", nullptr, "to-one");
    expect(b1.received.empty(), "a message in room-1 leaked into room-2");
    expect(a1.received.size() == 1 && a2.received.size() == 1, "room-1 members did not both receive");
}

void testMembershipAutoDeregisters() {
    RoomRelayRegistry registry;
    Collector a, b;
    auto ma = registry.join("room-1", a.fn());
    {
        auto mb = registry.join("room-1", b.fn());
        expect(registry.memberCount("room-1") == 2, "two members were not counted");
        // mb 在这里析构
        // mb is destroyed here
    }
    expect(registry.memberCount("room-1") == 1, "a destroyed Membership stayed in the Room");
    registry.broadcast("room-1", nullptr, "x");
    expect(b.received.empty(), "a destroyed member still received a message");
    expect(a.received.size() == 1, "the surviving member stopped receiving");
}

void testMembershipReset() {
    RoomRelayRegistry registry;
    Collector a;
    auto ma = registry.join("room-1", a.fn());
    expect(registry.memberCount("room-1") == 1, "join did not register");
    ma.reset();
    expect(registry.memberCount("room-1") == 0, "reset did not deregister");
    // 重复 reset 必须安全（幂等）
    // A second reset must be safe (idempotent)
    ma.reset();
    expect(registry.memberCount("room-1") == 0, "a repeated reset corrupted the count");
}

void testRelayRunningOutsideLock() {
    // 回调里再进注册表，若 broadcast 持锁调用会自锁死；能跑完就说明回调在锁外。
    // The callback re-enters the registry; if broadcast called it under the lock
    // this would deadlock. Completing proves callbacks run outside the lock.
    RoomRelayRegistry registry;
    Collector b;
    size_t nested = 0;
    auto a = registry.join("room-1", [&registry, &nested](const string &) {
        nested = registry.memberCount("room-1");
    });
    auto mb = registry.join("room-1", b.fn());
    (void)a;
    (void)mb;
    auto delivered = registry.broadcast("room-1", nullptr, "x");
    expect(delivered == 2, "broadcast did not reach both members");
    expect(nested == 2, "the relay could not re-enter the registry (callbacks run under the lock)");
}

}// namespace

int main() {
    try {
        testParseChat();
        testParseState();
        testRejectMalformed();
        testRejectUnknownKind();
        testRejectBadField();
        testRejectTooLarge();
        testEncodeRoundTrip();
        testTokenBucketBoundary();
        testTokenBucketDoesNotOverfill();
        testTokenBucketClockRegression();
        testBroadcastExcludesSender();
        testBroadcastEmptyRoom();
        testBroadcastSingleMember();
        testRoomsAreIsolated();
        testMembershipAutoDeregisters();
        testMembershipReset();
        testRelayRunningOutsideLock();
        cout << "test_datachannel_relay passed" << endl;
        return 0;
    } catch (const exception &ex) {
        cerr << "test_datachannel_relay FAILED: " << ex.what() << endl;
        return 1;
    }
}
