/*
 * Copyright (c) 2016-present The ZLMediaKit project authors. All Rights Reserved.
 *
 * This file is part of ZLMediaKit(https://github.com/ZLMediaKit/ZLMediaKit).
 *
 * Use of this source code is governed by MIT-like license that can be found in the
 * LICENSE file in the root of the source tree. All contributing project authors
 * may be found in the AUTHORS file in the root of the source tree.
 */

#include "DatachannelRelay.h"

#include <algorithm>
#include <cmath>
#include <memory>

#include "Util/logger.h"
#include "Util/util.h"
#include "json/json.h"

using namespace std;
using namespace toolkit;

namespace mediakit {

DatachannelReject parseDatachannelEnvelope(const char *data, size_t len, const string &from,
                                          DatachannelEnvelope &out) {
    if (len == 0) {
        return DatachannelReject::Malformed;
    }
    // 长度检查在解析之前：超限的消息不该进入 JSON 解析器，那本身就是分配。
    // The size check precedes parsing: an oversized message must not reach the
    // JSON parser at all, since parsing it is itself an allocation.
    if (len > kDatachannelMaxMessageBytes) {
        return DatachannelReject::TooLarge;
    }

    Json::Value root;
    Json::CharReaderBuilder builder;
    builder["collectComments"] = false;
    std::string errs;
    std::unique_ptr<Json::CharReader> reader(builder.newCharReader());
    if (!reader->parse(data, data + len, &root, &errs) || !root.isObject()) {
        return DatachannelReject::Malformed;
    }

    // kind 必填且必须已知。缺省一个默认值会让「客户端忘了发 kind」变成一条
    // 语义不明的消息，宁可拒收。
    // kind is required and must be known. Defaulting it would turn "the client
    // forgot kind" into a message with unclear semantics; rejecting is clearer.
    const auto &kind = root["kind"];
    if (!kind.isString()) {
        return DatachannelReject::UnknownKind;
    }
    const string kind_str = kind.asString();

    out = DatachannelEnvelope{};
    // 发送人一律以服务端已知的为准，客户端自带的 from 字段完全不读。
    // The sender always comes from what the server knows; a client-supplied
    // from field is never read.
    out.from = from;

    if (kind_str == "chat") {
        const auto &text = root["text"];
        if (!text.isString() || text.asString().empty()) {
            return DatachannelReject::BadField;
        }
        out.kind = DatachannelEnvelope::Kind::Chat;
        out.text = text.asString();
        return DatachannelReject::None;
    }
    if (kind_str == "state") {
        const auto &audio = root["audio_muted"];
        const auto &video = root["video_muted"];
        // 两个字段都必须是布尔。用 isBool() 而不是「能转成 bool」：数字 0/1
        // 与字符串 "false" 都会让类型检查失去意义。
        // Both fields must be booleans. isBool() rather than "convertible to bool":
        // 0/1 and the string "false" would make the type check meaningless.
        if (!audio.isBool() || !video.isBool()) {
            return DatachannelReject::BadField;
        }
        out.kind = DatachannelEnvelope::Kind::State;
        out.audio_muted = audio.asBool();
        out.video_muted = video.asBool();
        return DatachannelReject::None;
    }
    return DatachannelReject::UnknownKind;
}

string encodeDatachannelEnvelope(const DatachannelEnvelope &envelope) {
    Json::Value root;
    if (envelope.kind == DatachannelEnvelope::Kind::Chat) {
        root["kind"] = "chat";
        root["from"] = envelope.from;
        root["text"] = envelope.text;
    } else {
        root["kind"] = "state";
        root["from"] = envelope.from;
        root["audio_muted"] = envelope.audio_muted;
        root["video_muted"] = envelope.video_muted;
    }
    Json::StreamWriterBuilder builder;
    builder["indentation"] = "";
    return Json::writeString(builder, root);
}

TokenBucket::TokenBucket(double rate_per_second) : _rate(rate_per_second), _capacity(rate_per_second) {
    // rate <= 0 是调用方的编程错误；退化成「全拒」而不是除零。
    // A rate <= 0 is a caller programming error; degrade to "reject everything"
    // rather than dividing by zero.
    if (_rate <= 0) {
        _rate = 0;
        _capacity = 0;
    }
    _tokens = _capacity;
}

bool TokenBucket::tryConsume(double now_seconds) {
    if (_capacity <= 0) {
        return false;
    }
    // 首次调用不补发历史令牌：桶以满状态开始，但时间基准从这一刻起算，
    // 否则一个很早就创建、很久不用 的桶会瞬间积累无限令牌。
    // The first call does not backfill: the bucket starts full, but the time
    // baseline starts now, or a bucket created long ago and unused would
    // accumulate unlimited tokens.
    if (!_primed) {
        _primed = true;
        _last = now_seconds;
    }
    // 时间倒退（时钟回跳）时按「没经过时间」处理，不补令牌也不清空。
    // A backwards clock jump is treated as "no time passed": no refill, no reset.
    if (now_seconds > _last) {
        _tokens = std::min(_capacity, _tokens + (now_seconds - _last) * _rate);
        _last = now_seconds;
    }
    if (_tokens < 1.0) {
        return false;
    }
    _tokens -= 1.0;
    return true;
}

/**
 * 房间注册表的成员令牌。它持有房间名与转发回调，析构时从注册表里摘掉自己。
 * 令牌由 registry 创建并返回，Membership 持有它的 shared_ptr。
 */
/*
 * A member token of the Room registry. It carries the Room name and the relay
 * callback, and removes itself from the registry on destruction. The registry
 * creates it and returns it; a Membership holds its shared_ptr.
 */
struct RoomRelayRegistry::MemberToken {
    RoomRelayRegistry *registry = nullptr;
    string room_id;
    RelayFn relay;

    ~MemberToken() {
        if (registry) {
            registry->leave(this);
        }
    }
};

RoomRelayRegistry::RoomRelayRegistry() = default;
RoomRelayRegistry::~RoomRelayRegistry() = default;

void RoomRelayRegistry::Membership::reset() {
    _token.reset();
}

RoomRelayRegistry::Membership RoomRelayRegistry::join(const string &room_id, RelayFn relay) {
    auto token = make_shared<MemberToken>();
    token->registry = this;
    token->room_id = room_id;
    token->relay = std::move(relay);

    lock_guard<mutex> lock(_mtx);
    _members[room_id].push_back(token);
    _relays[token.get()] = {room_id, token->relay};
    return Membership(token);
}

void RoomRelayRegistry::leave(const void *token) {
    lock_guard<mutex> lock(_mtx);
    auto it = _relays.find(token);
    if (it == _relays.end()) {
        return;
    }
    auto room_id = it->second.first;
    _relays.erase(it);

    auto members_it = _members.find(room_id);
    if (members_it == _members.end()) {
        return;
    }
    auto &list = members_it->second;
    list.erase(std::remove_if(list.begin(), list.end(),
                              [token](const weak_ptr<MemberToken> &weak) {
                                  auto strong = weak.lock();
                                  return !strong || strong.get() == token;
                              }),
               list.end());
    if (list.empty()) {
        _members.erase(members_it);
    }
}

size_t RoomRelayRegistry::broadcast(const string &room_id, const void *sender, const string &payload) {
    // 在锁内只做「拷贝出接收方列表」这一件事，回调放到锁外。回调会发 SCTP，
    // 如果在锁内，一个慢接收方会阻塞所有房间的加入与离开。
    // Inside the lock we only copy out the recipient list; callbacks run outside.
    // A callback sends SCTP, and doing that under the lock would let one slow
    // receiver block joins and leaves in every Room.
    vector<RelayFn> targets;
    {
        lock_guard<mutex> lock(_mtx);
        auto it = _members.find(room_id);
        if (it == _members.end()) {
            return 0;
        }
        auto &list = it->second;
        // 顺手清理已析构的弱引用，避免一个长期存在的房间无限积累死条目。
        // Drop already-destroyed weak entries as we go, so a long-lived Room
        // does not accumulate dead entries forever.
        list.erase(std::remove_if(list.begin(), list.end(),
                                  [](const weak_ptr<MemberToken> &weak) { return weak.expired(); }),
                   list.end());
        for (const auto &weak : list) {
            auto strong = weak.lock();
            if (!strong || strong.get() == sender) {
                continue;
            }
            if (strong->relay) {
                targets.push_back(strong->relay);
            }
        }
    }

    for (auto &relay : targets) {
        relay(payload);
    }
    return targets.size();
}

size_t RoomRelayRegistry::memberCount(const string &room_id) {
    lock_guard<mutex> lock(_mtx);
    auto it = _members.find(room_id);
    if (it == _members.end()) {
        return 0;
    }
    auto &list = it->second;
    list.erase(std::remove_if(list.begin(), list.end(),
                              [](const weak_ptr<MemberToken> &weak) { return weak.expired(); }),
               list.end());
    return list.size();
}

}// namespace mediakit
