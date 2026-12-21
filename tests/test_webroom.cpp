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

#include "../webrtc/Sdp.h"

using namespace std;
using namespace mediakit;

namespace {

void expect(bool cond, const string &msg) {
    if (!cond) {
        throw runtime_error(msg);
    }
}

// 满员会议的 layout：Uplink 占前两条(audio、video 各一条 sendonly)，
// 每个下行 Seat 一对 recvonly m-line(video 在前、audio 在后)，尾部再有一对
// recvonly 的 Share Slot(video 在前、audio 在后)，共 2 * max_peers + 2 条。
// Full-occupancy conference layout: the Uplink takes the first two m-lines
// (one sendonly audio + one sendonly video); every downlink Seat takes a
// recvonly pair (video first, audio second), and the tail carries one recvonly
// Share Slot pair (video first, audio second). Total: 2 * max_peers + 2 m-lines.
const int kMaxPeers = 9;

string makeMline(int mid, const char *type, const char *direction, const char *payloads,
                 const char *rtpmap_line, const char *fmtp_line) {
    string s;
    s += string("m=") + type + " 9 UDP/TLS/RTP/SAVPF " + payloads + "\r\n";
    s += "c=IN IP4 0.0.0.0\r\n";
    s += "a=rtcp-mux\r\n";
    s += string("a=mid:") + to_string(mid) + "\r\n";
    s += string("a=") + direction + "\r\n";
    s += "a=ice-ufrag:remoteUfrag\r\n";
    s += "a=ice-pwd:remotePassword1234567890\r\n";
    s += "a=fingerprint:sha-256 "
         "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:"
         "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF\r\n";
    s += "a=setup:actpass\r\n";
    s += rtpmap_line;
    s += fmtp_line;
    return s;
}

string makeAudioMline(int mid, const char *direction) {
    return makeMline(mid, "audio", direction, "111",
                     "a=rtpmap:111 opus/48000/2\r\n",
                     "a=fmtp:111 minptime=10;useinbandfec=1\r\n");
}

string makeVideoMline(int mid, const char *direction) {
    return makeMline(mid, "video", direction, "96",
                     "a=rtpmap:96 H264/90000\r\n",
                     "a=fmtp:96 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f\r\n");
}

// 构造满员 offer：mid 从 0 连续编号，每个座位一对视频和音频 m-line。
// Build a full-capacity offer: mids are contiguous from 0, and each seat has one video m-line and one audio m-line.
string makeRoomOffer() {
    string s;
    s += "v=0\r\n";
    s += "o=- 0 0 IN IP4 127.0.0.1\r\n";
    s += "s=-\r\n";
    s += "t=0 0\r\n";
    string bundle = "a=group:BUNDLE";
    for (int mid = 0; mid < 2 * kMaxPeers + 2; ++mid) {
        bundle += " " + to_string(mid);
    }
    s += bundle + "\r\n";

    // Uplink：mid 0 audio、mid 1 video，均为 sendonly
    // Uplink: mid 0 is audio and mid 1 is video, both sendonly
    s += makeAudioMline(0, "sendonly");
    s += makeVideoMline(1, "sendonly");
    // 下行 Seat：seat n 占 mid 2n(video) 与 2n+1(audio)，均为 recvonly
    // Downlink seats: seat n owns mid 2n (video) and mid 2n+1 (audio), both recvonly
    for (int seat = 1; seat <= kMaxPeers - 1; ++seat) {
        s += makeVideoMline(2 * seat, "recvonly");
        s += makeAudioMline(2 * seat + 1, "recvonly");
    }
    // Share Slot：尾部一对 recvonly，mid 从 2 * kMaxPeers 起，先视频后音频
    // Share Slot: the tail recvonly pair starts at mid 2 * kMaxPeers, video first
    s += makeVideoMline(2 * kMaxPeers, "recvonly");
    s += makeAudioMline(2 * kMaxPeers + 1, "recvonly");
    return s;
}

// answer 必须逐条镜像 offer：m-line 数相同、mid 一一对应、direction 反转，且 BUNDLE 组包含全部 mid。
// The answer must mirror the offer one-to-one: the same number of m-lines, mids corresponding one-to-one, directions inverted, and the BUNDLE group containing every mid.
void testRoomAnswerMirrorsOffer() {
    RtcSession offer;
    offer.loadFrom(makeRoomOffer());

    expect(offer.media.size() == 2 * kMaxPeers + 2, "offer should have 2 * max_peers + 2 m-lines");
    int audio_count = 0, video_count = 0, sendonly_count = 0, recvonly_count = 0;
    for (auto &m : offer.media) {
        audio_count += m.type == TrackAudio;
        video_count += m.type == TrackVideo;
        sendonly_count += m.direction == RtpDirection::sendonly;
        recvonly_count += m.direction == RtpDirection::recvonly;
    }
    expect(audio_count == kMaxPeers + 1, "offer should have max_peers + 1 audio m-lines");
    expect(video_count == kMaxPeers + 1, "offer should have max_peers + 1 video m-lines");
    expect(sendonly_count == 2, "offer uplink should be exactly two sendonly m-lines");
    expect(recvonly_count == 2 * (kMaxPeers - 1) + 2,
           "offer downlink should be max_peers - 1 recvonly pairs plus the Share Slot pair");
    auto &share_video = offer.media[2 * kMaxPeers];
    expect(share_video.mid == to_string(2 * kMaxPeers) && share_video.type == TrackVideo &&
               share_video.direction == RtpDirection::recvonly,
           "tail Share Slot should start with video recvonly at mid 2 * max_peers");
    auto &share_audio = offer.media[2 * kMaxPeers + 1];
    expect(share_audio.mid == to_string(2 * kMaxPeers + 1) && share_audio.type == TrackAudio &&
               share_audio.direction == RtpDirection::recvonly,
           "tail Share Slot should end with audio recvonly at mid 2 * max_peers + 1");

    SdpAttrFingerprint local_fingerprint;
    local_fingerprint.algorithm = "sha-256";
    local_fingerprint.hash =
        "FF:EE:DD:CC:BB:AA:99:88:77:66:55:44:33:22:11:00:"
        "FF:EE:DD:CC:BB:AA:99:88:77:66:55:44:33:22:11:00";

    RtcConfigure configure;
    configure.setDefaultSetting("localUfrag", "localPassword1234567890", RtpDirection::sendrecv, local_fingerprint);

    auto answer = configure.createAnswer(offer);
    expect(answer != nullptr, "createAnswer should return a session");
    expect(answer->media.size() == offer.media.size(), "answer should mirror every offer m-line");

    for (size_t i = 0; i < offer.media.size(); ++i) {
        auto &m_offer = offer.media[i];
        auto &m_answer = answer->media[i];
        expect(m_answer.mid == m_offer.mid, "answer mid should equal offer mid at the same index");
        expect(m_answer.type == m_offer.type, "answer type should equal offer type at the same index");
        if (m_offer.direction == RtpDirection::sendonly) {
            expect(m_answer.direction == RtpDirection::recvonly,
                   "offer sendonly should be answered recvonly");
        } else if (m_offer.direction == RtpDirection::recvonly) {
            expect(m_answer.direction == RtpDirection::sendonly,
                   "offer recvonly should be answered sendonly");
        } else {
            throw runtime_error("unexpected offer direction in room layout");
        }
    }

    expect(answer->group.mids.size() == offer.media.size(), "answer BUNDLE should contain every mid");
    for (auto &m : offer.media) {
        bool found = false;
        for (auto &mid : answer->group.mids) {
            found = found || mid == m.mid;
        }
        expect(found, "answer BUNDLE should contain mid " + m.mid);
    }
}

} // namespace

int main() {
    try {
        testRoomAnswerMirrorsOffer();
        cout << "test_webroom passed" << endl;
        return 0;
    } catch (const exception &ex) {
        cerr << "test_webroom failed: " << ex.what() << endl;
        return EXIT_FAILURE;
    }
}
