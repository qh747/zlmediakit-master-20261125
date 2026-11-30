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

#include <cstddef>
#include <cstdint>
#include <string>

namespace mediakit {

/**
 * 会议 datachannel 的信封与限流（design.md §7.6.1）。
 *
 * 这里只做 RingBuffer 不管的那一半：验证语义、盖发送人、限速。消息怎么送到
 * 别人手里由既有机制负责——发送方对自己的上行源调 broadcastMessage，房间内
 * 其他成员的座位 reader 就会收到（RingBuffer::sendMessage 遍历每个 poller 上的
 * 每个 reader，与 WebRtcTalk / WebRtcPlayer 的做法一致）。因此本文件没有房间
 * 成员表，也没有跨 transport 的注册。
 *
 * 之所以单独成文件而不是塞进 transport：信封规则要能在普通单测里跑，不必起
 * 一条真 SCTP 连接。
 */
/*
 * Envelope and rate limiting for conference datachannel messages
 * (design.md §7.6.1).
 *
 * This handles only the half RingBuffer does not: validating semantics, stamping
 * the sender, and rate limiting. Delivery is the existing mechanism's job — the
 * sender calls broadcastMessage on its own uplink source and the seat readers of
 * the other Room members receive it (RingBuffer::sendMessage walks every reader on
 * every poller, exactly as WebRtcTalk and WebRtcPlayer do). Hence no Room member
 * table and no cross-transport registry here.
 *
 * It is a separate file rather than part of the transport so the envelope rules
 * run in a plain unit test without a real SCTP connection.
 */

// 单条消息上限 4 KB。聊天是短文本，超过这个量级只可能是误用或攻击。
// The per-message cap is 4 KB. Chat is short text; anything larger is a
// misuse or an attack.
constexpr size_t kDatachannelMaxMessageBytes = 4 * 1024;

// RFC 8832 §8.3 的 payload protocol identifier。转发的是重新编码过的 JSON 文本，
// 所以固定用 string 的那个：浏览器按 PPID 决定 onmessage 收到的是字符串还是
// ArrayBuffer，发成 binary 会让前端拿到 ArrayBuffer 而不是可以直接 JSON.parse
// 的字符串。仓库里 WebRtcTalk.cpp 与 WebRtcPlayer.cpp 用的也是这个值。
// The payload protocol identifier from RFC 8832 §8.3. What we forward is
// re-encoded JSON text, so the string one is used: a browser decides whether
// onmessage delivers a string or an ArrayBuffer from the PPID, and sending binary
// would hand the front end an ArrayBuffer instead of a string it can JSON.parse
// directly. WebRtcTalk.cpp and WebRtcPlayer.cpp in this repo use the same value.
constexpr uint32_t kDatachannelPpidString = 51;

// 每个 transport 的发送速率上限：10 条/秒，桶容量与速率相同（允许一次性
// 十连发，不许持续超速）。
// Per-transport send rate: 10 messages per second, with a bucket capacity equal
// to the rate (a burst of ten is fine, sustained excess is not).
constexpr double kDatachannelRatePerSecond = 10.0;

/**
 * 解析并校验后的信封。发送人字段由服务端填写，客户端自带的同名字段被丢弃。
 */
/*
 * A parsed and validated envelope. The sender is filled by the server; any
 * same-named field the client sent is discarded.
 */
struct DatachannelEnvelope {
    enum class Kind {
        // 聊天文本，text 非空
        // Chat text; text is non-empty
        Chat,
        // 状态自报（静音、摄像头开关），audio_muted / video_muted 均为布尔
        // State report (mute, camera); both are booleans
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
 * 信封解析的失败原因。每一种对应一行日志；分开命名是为了让测试断言具体
 * 拒绝理由，而不是笼统的「失败了」。
 */
/*
 * Why parsing an envelope failed. Each maps to one log line; they are named
 * separately so tests assert the specific rejection reason, not a blanket failure.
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
 * 把一帧字节解析成信封。from 是调用方已知的发送人（transport 的 stream，即
 * user_id），覆盖客户端自带的任何发送人字段——这是「发送人不可伪造」的实现。
 *
 * 不抛异常：所有失败路径都返回 DatachannelReject。
 */
/*
 * Parse one frame into an envelope. `from` is the sender the caller already knows
 * (the transport's stream, i.e. the user_id) and overwrites anything the client
 * put in the message. That is how "the sender cannot be forged" is implemented.
 *
 * Throws nothing: every failure path returns a DatachannelReject.
 */
DatachannelReject parseDatachannelEnvelope(const char *data, size_t len, const std::string &from,
                                           DatachannelEnvelope &out);

/**
 * 把信封序列化成要广播的字节。发送人已由 parse 填好，这里只负责编码。
 */
/*
 * Serialize an envelope into the bytes to broadcast. The sender was already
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
     * 尝试取一个令牌。now_seconds 必须单调不减；首次调用任意值都可以。
     * @return true 表示放行
     */
    /*
     * Try to take one token. now_seconds must be monotonically non-decreasing; the
     * first call may pass any value.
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

}// namespace mediakit

#endif //ZLMEDIAKIT_DATACHANNELRELAY_H
