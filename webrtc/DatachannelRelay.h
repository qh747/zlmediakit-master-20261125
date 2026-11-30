/*
 * Copyright (c) 2016-present The ZLMediaKit project authors. All Rights Reserved.
 *
 * This file is part of ZLMediaKit(https://github.com/ZLMediaKit/ZLMediaKit).
 *
 * Use of this source code is governed by MIT-like license that can be found in the
 * LICENSE file in the root of the source tree. All contributing project authors
 * may be found in the AUTHORS file in the root of the source tree.
 */

#ifndef ZLMEDIAKIT_DATACHANNELRELAY_H
#define ZLMEDIAKIT_DATACHANNELRELAY_H

#include <chrono>
#include <functional>
#include <map>
#include <memory>
#include <mutex>
#include <string>
#include <utility>
#include <vector>

namespace mediakit {

/**
 * 会议 datachannel 的信封与转发策略（design.md §7.6）。
 *
 * 这个文件不含 SCTP、不含 poller、不含 WebRtcSfuTransport：信封怎么解析、
 * 限流怎么算、房间里有谁，都是可以在普通单测里跑的纯逻辑。transport 只做
 * 两件事——把收到的字节喂进来，把判定要转发的字节发给对端。
 *
 * 之所以把「谁收到」也放进来而不是留给 transport 自己遍历：一个房间的成员
 * 集合是跨 transport 的状态，transport 看不见彼此。注册表是这个模块唯一
 * 有内部可变状态的部分。
 */
/*
 * Envelope and forwarding policy for conference datachannel messages
 * (design.md §7.6).
 *
 * Nothing here touches SCTP, pollers, or WebRtcSfuTransport: parsing the
 * envelope, rate limiting, and room membership are plain logic that runs in a
 * normal unit test. The transport does two things only: hand in the received
 * bytes, and send the bytes this module says to forward.
 *
 * Membership lives here rather than in the transport because a Room's member
 * set is cross-transport state, and transports cannot see each other. The
 * registry is the only part of this module with mutable internal state.
 */

// 单条消息上限 4 KB。聊天是短文本，超过这个量级只可能是误用或攻击。
// The per-message cap is 4 KB. Chat is short text; anything larger is a
// misuse or an attack.
constexpr size_t kDatachannelMaxMessageBytes = 4 * 1024;

// RFC 8832 §8.3 的 payload protocol identifier。转发的是重新编码过的 JSON 文本，
// 所以固定用 string 的那个：浏览器按 PPID 决定 onmessage 收到的是字符串还是
// ArrayBuffer，发成 binary 会让前端拿到 ArrayBuffer 而不是可以直接 JSON.parse
// 的字符串。
// The payload protocol identifiers from RFC 8832 §8.3. What we forward is
// re-encoded JSON text, so the string one is used: a browser decides whether
// onmessage delivers a string or an ArrayBuffer from the PPID, and sending
// binary would hand the front end an ArrayBuffer instead of a string it can
// JSON.parse directly.
constexpr uint32_t kDatachannelPpidString = 51;

// 每个 transport 的发送速率上限：10 条/秒，桶容量与速率相同（允许一次性
// 十连发，不许持续超速）。
// Per-transport send rate: 10 messages per second, with a bucket capacity
// equal to the rate (a burst of ten is fine, sustained excess is not).
constexpr double kDatachannelRatePerSecond = 10.0;

/**
 * 解析并校验后的信封。发送人字段由服务端填写，客户端自带的同名字段被丢弃。
 */
/*
 * A parsed and validated envelope. The sender field is filled by the server;
 * any same-named field the client sent is discarded.
 */
struct DatachannelEnvelope {
    enum class Kind {
        // 聊天文本，text 非空
        // Chat text; text is non-empty
        Chat,
        // 状态自报（静音、摄像头开关），audio_muted / video_muted 均为布尔
        // State report (mute, camera); both audio_muted and video_muted are booleans
        State,
    };

    Kind kind = Kind::Chat;
    // 服务端填写的发送人 user_id
    // The sender user_id, filled by the server
    std::string from;
    // Kind::Chat 时的文本
    // The text when kind is Chat
    std::string text;
    bool audio_muted = false;
    bool video_muted = false;
};

/**
 * 信封解析的失败原因。每一种都对应一行日志；分开命名是为了让测试断言
 * 具体拒绝理由，而不是笼统的「失败了」。
 */
/*
 * Why parsing an envelope failed. Each kind maps to one log line; they are
 * named separately so tests can assert the specific rejection reason instead of
 * a blanket failure.
 */
enum class DatachannelReject {
    // 接受
    // Accepted
    None,
    // 超过 kDatachannelMaxMessageBytes
    // Exceeded kDatachannelMaxMessageBytes
    TooLarge,
    // 不是合法 JSON，或顶层不是对象
    // Not valid JSON, or the top level is not an object
    Malformed,
    // kind 字段缺失或不是已知取值
    // The kind field is missing or not a known value
    UnknownKind,
    // 必填字段缺失或类型不符
    // A required field is missing or has the wrong type
    BadField,
};

/**
 * 把一帧字节解析成信封。from 是调用方（transport）已知的发送人，覆盖客户端
 * 自带的任何发送人字段——这是「发送人不可伪造」的实现方式。
 *
 * 不抛异常：所有失败路径都返回 DatachannelReject。
 */
/*
 * Parse one frame into an envelope. `from` is the sender the caller (the
 * transport) already knows; it overwrites anything the client put in the
 * message. That is how "the sender cannot be forged" is implemented.
 *
 * Throws nothing: every failure path returns a DatachannelReject.
 */
DatachannelReject parseDatachannelEnvelope(const char *data, size_t len, const std::string &from,
                                          DatachannelEnvelope &out);

/**
 * 把信封序列化成要转发的字节。发送人已由 parse 填好，这里只负责编码。
 */
/*
 * Serialize an envelope into the bytes to forward. The sender was already
 * filled in by parse; this only encodes.
 */
std::string encodeDatachannelEnvelope(const DatachannelEnvelope &envelope);

/**
 * 令牌桶。时间以秒为单位由调用方注入，因此边界行为可以精确测试，不依赖
 * 真实时钟。
 */
/*
 * A token bucket. Time is injected in seconds by the caller, so boundary
 * behaviour is tested exactly without depending on a real clock.
 */
class TokenBucket {
public:
    // rate_per_second 同时也是桶容量
    // rate_per_second is also the bucket capacity
    explicit TokenBucket(double rate_per_second = kDatachannelRatePerSecond);

    /**
     * 尝试取一个令牌。now_seconds 必须单调不减；首调用任意值都可以。
     * @return true 表示放行
     */
    /*
     * Try to take one token. now_seconds must be monotonically non-decreasing;
     * the first call may pass any value.
     * @return true means allowed
     */
    bool tryConsume(double now_seconds);

private:
    double _rate;
    double _capacity;
    double _tokens;
    bool _primed = false;
    double _last = 0;
};

/**
 * 一个房间的活跃 transport 集合。弱引用：transport 析构后自动出队，不会留下
 * 悬空指针。选择弱引用而非显式注销，是因为 transport 的析构路径有多条
 * （正常关闭、异常析构、poller 上的延迟清理），漏掉任何一条都会让房间永久
 * 留着一个死成员，而弱引用对每条路径都成立。
 */
/*
 * The live transports of one Room. Weak references: a destroyed transport drops
 * out on its own and cannot leave a dangling pointer. Weak is chosen over
 * explicit deregistration because a transport has several destruction paths
 * (clean close, abnormal destruction, delayed cleanup on the poller) and
 * missing any one of them would leave a dead member in the Room forever, while
 * weak handles every path.
 */
class RoomRelayRegistry {
public:
    using RelayFn = std::function<void(const std::string &payload)>;

    RoomRelayRegistry();
    ~RoomRelayRegistry();

    RoomRelayRegistry(const RoomRelayRegistry &) = delete;
    RoomRelayRegistry &operator=(const RoomRelayRegistry &) = delete;

    /**
     * 一个已注册的成员。它持有唯一的强引用，因此 transport 侧只要持有一个
     * Membership 就在房间里；Membership 析构即自动注销。
     */
    /*
     * One registered member. It holds the only strong reference, so the
     * transport stays in the Room exactly as long as it keeps the Membership;
     * destroying the Membership deregisters.
     */
    class Membership {
    public:
        Membership() = default;
        // 显式离开房间，供 transport 在 onShutdown 时提前注销
        // Leave the Room explicitly, for a transport that deregisters early in onShutdown
        void reset();

        // 本成员的身份指针，作为 broadcast 的 sender 参数传入以排除自己。
        // 未加入时返回 nullptr，而 nullptr 表示「不排除任何人」。
        // This member's identity pointer, passed as broadcast's sender argument to
        // exclude oneself. nullptr when not joined, and nullptr means "exclude nobody".
        const void *id() const { return _token.get(); }

    private:
        friend class RoomRelayRegistry;
        explicit Membership(std::shared_ptr<void> token) : _token(std::move(token)) {}
        std::shared_ptr<void> _token;
    };

    /**
     * 加入房间，返回的 Membership 活着期间本成员就在房间里。
     */
    /*
     * Join a Room. The member stays while the returned Membership is alive.
     */
    Membership join(const std::string &room_id, RelayFn relay);

    /**
     * 向房间里除 sender 之外的所有成员各投递一次。
     *
     * 回调在锁外执行：转发要发 SCTP，持锁调用会拖住所有其他房间的注册。
     *
     * @return 实际投递的成员数（不含 sender）
     */
    /*
     * Deliver once to every member of the Room except `sender`.
     *
     * Callbacks run outside the lock: forwarding touches SCTP, and holding the
     * lock would stall registration in every other Room.
     *
     * @return the number of members delivered to (sender excluded)
     */
    size_t broadcast(const std::string &room_id, const void *sender, const std::string &payload);

    // 房间当前成员数，供测试与排查
    // Current member count of a Room, for tests and diagnostics
    size_t memberCount(const std::string &room_id);

private:
    struct MemberToken;

    // 由 MemberToken 的析构调用；必须能在任意线程、任意时刻安全执行
    // Called from MemberToken's destructor; must be safe on any thread at any time
    void leave(const void *token);

    std::mutex _mtx;
    std::map<std::string, std::vector<std::weak_ptr<MemberToken>>> _members;
    std::map<const void *, std::pair<std::string, RelayFn>> _relays;
};

}// namespace mediakit

#endif //ZLMEDIAKIT_DATACHANNELRELAY_H
