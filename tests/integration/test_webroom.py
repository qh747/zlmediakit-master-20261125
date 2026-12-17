#!/usr/bin/env python3
"""Single-transport webroom conference integration test (docs/webroom/overview/architecture.md "入会", ADR 0005).

Starts a local MediaServer on loopback with a temporary config, then checks the
`type=room` negotiation path end to end:

  - 满员 offer（2 * max_peers + 2 条 m-line）能拿到 answer 且连接不断开
    （offer 必须通过 [http] maxReqSize）；
  - a full-occupancy offer (2 * max_peers + 2 m-lines) gets an answer without
    the connection dropping (the offer must pass [http] maxReqSize);
  - the answer mirrors the offer m-line by m-line (mid, type, direction);
  - a=group:BUNDLE contains every mid;
  - downlink SSRCs do not collide (mline_index * 4 offset, WebRtcTransport.cpp).

Usage: test_webroom.py --server <MediaServer binary>
"""
import argparse
import configparser
import json
from contextlib import contextmanager
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

ROOT = Path(__file__).resolve().parents[2]

MAX_PEERS = 9
FINGERPRINT = ('a=fingerprint:sha-256 '
               '00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:'
               '00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF\r\n')


@contextmanager
def reserve_ports():
    with socket.socket() as http, socket.socket() as rtmp:
        http.bind(('127.0.0.1', 0))
        rtmp.bind(('127.0.0.1', 0))
        yield http.getsockname()[1], rtmp.getsockname()[1]


def make_mline(mid, mtype, direction, payloads, rtpmap, fmtp, ssrc_lines=''):
    return (
        'm=%s 9 UDP/TLS/RTP/SAVPF %s\r\n'
        'c=IN IP4 0.0.0.0\r\n'
        'a=rtcp-mux\r\n'
        'a=mid:%d\r\n'
        'a=%s\r\n'
        'a=ice-ufrag:remoteUfrag\r\n'
        'a=ice-pwd:remotePassword1234567890\r\n'
        '%s'
        'a=setup:actpass\r\n'
        '%s'
        '%s'
        '%s' % (mtype, payloads, mid, direction, FINGERPRINT, rtpmap, fmtp, ssrc_lines)
    )


def make_audio_mline(mid, direction):
    # offer 的 sendonly m-line 必须带 a=ssrc，真实浏览器 offer 如此（checkValid 要求）
    ssrc = 'a=ssrc:1111%d cname:remote\r\n' % mid if direction == 'sendonly' else ''
    return make_mline(mid, 'audio', direction, '111',
                      'a=rtpmap:111 opus/48000/2\r\n',
                      'a=fmtp:111 minptime=10;useinbandfec=1\r\n', ssrc)


def make_video_mline(mid, direction):
    ssrc = 'a=ssrc:2222%d cname:remote\r\n' % mid if direction == 'sendonly' else ''
    return make_mline(mid, 'video', direction, '96',
                      'a=rtpmap:96 H264/90000\r\n',
                      'a=fmtp:96 level-asymmetry-allowed=1;packetization-mode=1;'
                      'profile-level-id=42e01f\r\n', ssrc)


def make_room_offer():
    """Layout：先是上行（音频、视频），接着每个下行座位一对 recvonly（先视频），
    尾部再有一对 Share Slot（先视频后音频）。mid 从 0 连续编号，因为浏览器只能
    写出连续的 mid，造洞必须改 SDP 原文。
    Layout: uplink first (audio, video), then one recvonly pair per downlink
    seat (video first), then the tail Share Slot pair (video first, audio
    second). mid values are contiguous from 0 because that is all a browser can
    build — a hole would require munging the SDP text."""
    mids = range(2 * MAX_PEERS + 2)
    next_mid = 0
    sdp = (
        'v=0\r\n'
        'o=- 0 0 IN IP4 127.0.0.1\r\n'
        's=-\r\n'
        't=0 0\r\n'
        'a=group:BUNDLE %s\r\n' % ' '.join(str(m) for m in mids)
    )
    sdp += make_audio_mline(next_mid, 'sendonly')
    next_mid += 1
    sdp += make_video_mline(next_mid, 'sendonly')
    next_mid += 1
    # One pair per remote seat: this script plays the Member who holds the last
    # Seat, so every lower seat is a downlink.
    for _seat in range(1, MAX_PEERS):
        sdp += make_video_mline(next_mid, 'recvonly')
        next_mid += 1
        sdp += make_audio_mline(next_mid, 'recvonly')
        next_mid += 1
    # 尾部 Share Slot 一对：先视频后音频，都是 recvonly。
    # Tail Share Slot pair: video first, then audio, both recvonly.
    sdp += make_video_mline(next_mid, 'recvonly')
    next_mid += 1
    sdp += make_audio_mline(next_mid, 'recvonly')
    next_mid += 1
    return sdp


def parse_mlines(sdp):
    """Return one dict (mid, type, direction, ssrcs) per m-line section."""
    records = []
    for line in sdp.replace('\r', '').split('\n'):
        if line.startswith('m='):
            records.append({'type': line[2:].split()[0], 'mid': None, 'direction': None, 'ssrcs': set()})
        elif records:
            rec = records[-1]
            if line.startswith('a=mid:'):
                rec['mid'] = line[len('a=mid:'):]
            elif line in ('a=sendonly', 'a=recvonly', 'a=sendrecv', 'a=inactive'):
                rec['direction'] = line[len('a='):]
            elif line.startswith('a=ssrc:'):
                # 同一 ssrc 会有多行属性（cname/msid/label/mslabel），按值去重
                rec['ssrcs'].add(int(line[len('a=ssrc:'):].split()[0]))
    return records


def start_server(server, cfg, work, start):
    for attempt in range(3):
        with reserve_ports() as (http_port, rtmp_port):
            cfg['http']['port'] = str(http_port)
            cfg['rtmp']['port'] = str(rtmp_port)
            config_path = work / 'config.ini'
            with config_path.open('w') as out:
                cfg.write(out)
        srv = start([str(server), '-c', str(config_path), '-t', '2', '--affinity', '0',
                     '--log-dir', str(work / 'logs')], 'server-%d' % (attempt + 1))
        api = 'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, cfg['api']['secret'])
        for _ in range(100):
            if srv.poll() is not None:
                break
            try:
                with urllib.request.urlopen(api, timeout=1) as response:
                    if json.load(response).get('code') == 0 and srv.poll() is None:
                        return http_port
            except (OSError, ValueError):
                pass
            time.sleep(0.1)
        if srv.poll() is None:
            srv.terminate()
        try:
            srv.wait(timeout=5)
        except subprocess.TimeoutExpired:
            srv.kill()
            srv.wait()
        print('MediaServer startup attempt %d failed' % (attempt + 1), flush=True)
    raise RuntimeError('local MediaServer did not start after 3 attempts; see server logs')


def post_sdp(api, offer):
    request = urllib.request.Request(api, data=offer.encode(), method='POST')
    request.add_header('Content-Type', 'application/sdp')
    with urllib.request.urlopen(request, timeout=5) as response:
        return json.load(response)


def post_json(api, payload):
    request = urllib.request.Request(api, data=json.dumps(payload).encode(), method='POST')
    request.add_header('Content-Type', 'application/json')
    with urllib.request.urlopen(request, timeout=5) as response:
        return json.load(response)


def post_json_status(api, payload):
    """POST JSON and return (status, body text). webRoomInfo answers HTTP 401
    with a plain-text body when the token is wrong, which is not JSON."""
    request = urllib.request.Request(api, data=json.dumps(payload).encode(), method='POST')
    request.add_header('Content-Type', 'application/json')
    try:
        with urllib.request.urlopen(request, timeout=5) as response:
            return response.status, response.read().decode(errors='replace')
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode(errors='replace')


def request_status(api, method):
    """Perform a request and return (status, body text). Some APIs answer with an
    empty body on success (delete_webrtc), so the body is not parsed as JSON."""
    request = urllib.request.Request(api, method=method)
    try:
        with urllib.request.urlopen(request, timeout=5) as response:
            return response.status, response.read().decode(errors='replace')
    except urllib.error.HTTPError as error:
        return error.code, error.read().decode(errors='replace')


def count_log(work, needle):
    """Count occurrences in the MediaServer log directory only.

    stdout/stderr of the server process is redirected into work/*.log, and the
    logger writes the same line to both the console and --log-dir, so scanning
    all of work would count every event twice.
    """
    logs_dir = work / 'logs'
    total = 0
    if not logs_dir.exists():
        return total
    for path in logs_dir.rglob('*'):
        if not path.is_file():
            continue
        try:
            total += path.read_text(errors='replace').count(needle)
        except OSError:
            pass
    return total


def check_room_answer(http_port, secret):
    offer = make_room_offer()
    api = ('http://127.0.0.1:%d/index/api/webrtc?type=room&app=room1&stream=alice&secret=%s'
           % (http_port, secret))
    answer_body = post_sdp(api, offer)
    assert answer_body['code'] == 0, 'type=room should succeed, got: %s' % answer_body
    assert answer_body.get('id'), 'answer should carry a transport id'
    answer = answer_body['sdp']

    offer_records = parse_mlines(offer)
    answer_records = parse_mlines(answer)
    assert len(answer_records) == len(offer_records), \
        'answer should mirror every offer m-line (%d vs %d)' % (len(answer_records), len(offer_records))

    ssrcs = []
    for offered, answered in zip(offer_records, answer_records):
        assert answered['mid'] == offered['mid'], \
            'mid %s should be answered as mid %s' % (offered['mid'], answered['mid'])
        assert answered['type'] == offered['type'], \
            'mid %s type should stay %s' % (offered['mid'], offered['type'])
        expected = {'sendonly': 'recvonly', 'recvonly': 'sendonly'}[offered['direction']]
        assert answered['direction'] == expected, \
            'mid %s offer %s should be answered %s' % (offered['mid'], offered['direction'], expected)
        ssrcs.extend(answered['ssrcs'])

    bundle_line = next(l for l in answer.replace('\r', '').split('\n') if l.startswith('a=group:BUNDLE'))
    bundled = bundle_line.split()[1:]
    for rec in offer_records:
        assert rec['mid'] in bundled, 'BUNDLE should contain mid %s' % rec['mid']

    assert len(ssrcs) == len(set(ssrcs)), 'downlink SSRCs should not collide: %s' % ssrcs
    print('type=room answer mirrors the full-occupancy offer (%d m-lines)' % len(offer_records))


def check_seat_bind_api(work, http_port, secret):
    """Seat binding lifecycle (docs/webroom/overview/architecture.md "入会", ADR 0003): bind, info echo, differential
    replay without source switches, rebind with exactly one switch, invalid mid
    rejected without touching the table, unbind, and the delete token."""
    api_base = 'http://127.0.0.1:%d' % http_port

    # three members each get their own room transport and delete token
    members = {}
    for user in ('alice', 'bob', 'carol'):
        api = '%s/index/api/webrtc?type=room&app=room1&stream=%s&secret=%s' % (api_base, user, secret)
        resp = post_sdp(api, make_room_offer())
        assert resp['code'] == 0, 'type=room should succeed for %s' % user
        assert resp.get('token'), 'type=room response should carry a delete token'
        members[user] = resp

    bind_api = '%s/index/api/webRoomBinding?secret=%s' % (api_base, secret)
    info_api = '%s/index/api/webRoomInfo?secret=%s' % (api_base, secret)
    alice_id = members['alice']['id']

    def seat(seat_id, video_mid, audio_mid, user):
        return {'seat_id': seat_id, 'video_mid': video_mid, 'audio_mid': audio_mid,
                'rtp_id': user, 'stream': user}

    table_bob_carol = [
        seat('1', '2', '3', 'bob'),
        seat('2', '4', '5', 'carol'),
        seat('3', '6', '7', None),
    ]

    # 1. bind: seat 1 -> bob, seat 2 -> carol, seat 3 stays empty
    echo = post_json(bind_api, {'id': alice_id, 'seats': table_bob_carol})
    assert echo['code'] == 0, 'bind should succeed: %s' % echo
    echoed = {s['seat_id']: s for s in echo['seats']}
    assert echoed['1']['rtp_id'] == 'bob' and echoed['1']['bound'], 'seat 1 should be bound to bob'
    assert echoed['2']['rtp_id'] == 'carol' and echoed['2']['bound'], 'seat 2 should be bound to carol'
    assert echoed['3']['rtp_id'] is None and not echoed['3']['bound'], 'seat 3 should stay empty'
    # bound 与 resolved 正交（ADR 0003）：这三个成员都还没推过流，所以声明生效(bound=true)
    # 但源一颗都解析不到(resolved=false)。绑定必须在这种状态下成功，这是 late publisher 路径。
    # bound and resolved are orthogonal (ADR 0003): none of these members has published yet,
    # so the declarations are in effect (bound=true) while no source resolves
    # (resolved=false). Binding must succeed in exactly this state; that is the
    # late-publisher path.
    assert all(not echo_['resolved'] for echo_ in echoed.values()), \
        'seats must report resolved=false before any member publishes: %s' % echoed
    assert echoed['3'].get('stream') is None, 'vacant seat should echo no stream'
    assert not echoed['3']['resolved'], 'vacant seat must never resolve a source'
    assert echoed['1']['stream'] == 'bob', 'seat 1 should echo its declared stream'

    # 1b. 空位带上 stream 也必须被当作空位：rtp_id 为空即无声明，否则回显会出现
    # bound=false 却 resolved=true 这种自相矛盾的状态。
    # 1b. A vacant seat carrying a stream must still be treated as vacant: an empty rtp_id
    # means no declaration, otherwise the echo contradicts itself with bound=false and
    # resolved=true.
    vacant_with_stream = [table_bob_carol[0], table_bob_carol[1],
                          {'seat_id': '3', 'video_mid': '6', 'audio_mid': '7',
                           'rtp_id': None, 'stream': 'bob'}]
    echo_vacant = post_json(bind_api, {'id': alice_id, 'seats': vacant_with_stream})
    assert echo_vacant['code'] == 0, 'bind should succeed: %s' % echo_vacant
    seat3 = next(s for s in echo_vacant['seats'] if s['seat_id'] == '3')
    assert not seat3['bound'] and not seat3['resolved'] \
        and seat3.get('stream') is None, \
        'a seat declared without rtp_id must ignore its stream: %s' % seat3

    # info 只认该 transport 的 token。查询串里的 secret 不能代替它；错 token 是 HTTP 401，
    # 正文与 delete_webrtc 相同。缺 token 仍是参数错误（JSON code != 0），不是 401。
    # info accepts only this transport's token. The secret in the query is not a
    # substitute; a wrong token is HTTP 401 with the same body as delete_webrtc.
    # A missing token stays a parameter error (JSON code != 0), not 401.
    status, body = post_json_status(info_api, {'id': alice_id, 'token': 'not-the-token'})
    assert status == 401 and body.strip() == 'token incorrect', \
        'a wrong info token must be rejected: %s %s' % (status, body)
    missing = post_json(info_api, {'id': alice_id})
    assert missing.get('code') != 0, 'info without a token must fail: %s' % missing

    # 2. info echo matches the bind table
    info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
    assert info['code'] == 0, 'info should succeed: %s' % info
    seats = {s['seat_id']: s for s in info['seats']}
    assert seats['1']['rtp_id'] == 'bob' and seats['1']['video']['mid'] == '2' \
        and seats['1']['audio']['mid'] == '3', 'info should echo seat 1 as bob: %s' % seats['1']
    assert seats['2']['rtp_id'] == 'carol', 'info should echo seat 2 as carol'
    assert seats['3']['rtp_id'] is None, 'info should echo seat 3 as empty'
    assert count_log(work, '[seat=1] source_switch') == 1, 'initial bind should switch seat 1 once'

    # 3. replaying the same table must not disturb static seats
    replay = post_json(bind_api, {'id': alice_id, 'seats': table_bob_carol})
    assert replay['code'] == 0, 'replay should succeed: %s' % replay
    assert count_log(work, '[seat=1] source_switch') == 1, 'replay must not switch static seats'

    # 4. rebind seat 1 bob -> alice: exactly one more switch for seat 1
    table_alice_carol = [seat('1', '2', '3', 'alice'), table_bob_carol[1], table_bob_carol[2]]
    rebound = post_json(bind_api, {'id': alice_id, 'seats': table_alice_carol})
    assert rebound['code'] == 0, 'rebind should succeed: %s' % rebound
    assert count_log(work, '[seat=1] source_switch') == 2, 'rebind should switch seat 1 exactly once'
    info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
    assert {s['seat_id']: s for s in info['seats']}['1']['rtp_id'] == 'alice', \
        'info should echo the rebound occupant'

    # 5. a bind table with a mid that does not exist is rejected and changes nothing
    bad = [seat('1', '99', '3', 'bob'), table_bob_carol[1], table_bob_carol[2]]
    rejected = post_json(bind_api, {'id': alice_id, 'seats': bad})
    assert rejected['code'] != 0, 'a nonexistent mid must be rejected: %s' % rejected
    info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
    assert {s['seat_id']: s for s in info['seats']}['1']['rtp_id'] == 'alice', \
        'a rejected bind must not change the seat table'

    # 5b. two seats declaring the same mid pair is rejected as an invalid table
    duplicate = [seat('1', '2', '3', 'bob'), seat('2', '2', '3', 'carol')]
    rejected_dup = post_json(bind_api, {'id': alice_id, 'seats': duplicate})
    assert rejected_dup['code'] != 0, 'duplicate mid across seats must be rejected: %s' % rejected_dup

    # 5c. 上行 m-line（mid 0/1 是 sendonly 的上行，answer 里是 recvonly）不可作为座位。
    # 若放过，findSendTrackByMid 取不到 track，回显却会报 bound=true，让调用方误判成功。
    # Uplink m-lines (mid 0/1 carry the uplink, so the answer makes them recvonly) cannot
    # back a seat. Accepting one would make findSendTrackByMid return nothing while the echo
    # still reported bound=true, so the caller would mistake failure for success.
    uplink_mid = [seat('1', '1', '0', 'bob'), table_bob_carol[1], table_bob_carol[2]]
    rejected_uplink = post_json(bind_api, {'id': alice_id, 'seats': uplink_mid})
    assert rejected_uplink['code'] != 0, 'an uplink mid must be rejected: %s' % rejected_uplink
    # 断言失败原因确实是"不可发送"，而不是碰巧被别的校验挡下
    # Assert the rejection reason really is "not sendable", not some other check catching it
    assert 'not a sendable m-line' in rejected_uplink.get('msg', ''), \
        'rejection must cite the sendable check: %s' % rejected_uplink
    info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
    assert {s['seat_id']: s for s in info['seats']}['1']['rtp_id'] == 'alice', \
        'rejecting an uplink mid must not change the seat table'

    # 5d. 缺失 seats 或 seats 非数组必须整体拒绝：整表声明语义下，放行会被当成
    # 空表清场静默清掉所有座位。显式 [] 不在此列，它是合法清场，由 5e 直接验证。
    # A missing or non-array seats must be rejected wholesale: under wholesale-
    # declaration semantics, letting it through would silently wipe every seat as
    # if an explicit empty clear. An explicit [] is not in this category: it is a
    # legitimate clear-all and is verified directly in 5e.
    rejected_missing = post_json(bind_api, {'id': alice_id})
    assert rejected_missing['code'] != 0, 'a missing seats field must be rejected: %s' % rejected_missing
    assert 'seats array is required' in rejected_missing.get('msg', ''), \
        'rejection must cite the seats requirement: %s' % rejected_missing
    rejected_scalar = post_json(bind_api, {'id': alice_id, 'seats': 'nope'})
    assert rejected_scalar['code'] != 0, 'a non-array seats must be rejected: %s' % rejected_scalar
    info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
    assert {s['seat_id']: s for s in info['seats']}['1']['rtp_id'] == 'alice', \
        'rejecting a bad seats field must not change the seat table'

    # 5e. 显式空数组是合法清场：所有座位解绑为空置且正常回显，与 5d 的拒绝路径
    # 形成对照，证明校验收紧的只是"必须是数组"。
    # An explicit empty array is a legitimate clear-all: every seat unbinds to
    # vacant and the echo stays normal. This is the counterpart to 5d, proving the
    # tightened validation checks only "must be an array".
    cleared = post_json(bind_api, {'id': alice_id, 'seats': []})
    assert cleared['code'] == 0, 'an explicit empty seats must clear the table: %s' % cleared
    assert not any(s.get('bound') or s.get('rtp_id') for s in cleared['seats']), \
        'after an explicit clear every seat must be vacant: %s' % cleared['seats']
    info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
    assert not any(s.get('rtp_id') for s in info['seats']), \
        'the info view must show every seat vacant after the clear: %s' % info['seats']
    # 恢复 6 的前置状态，后续用例继续基于 alice/carol 的表操作
    # Restore the precondition for step 6, so later cases keep operating on the alice/carol table
    rebound = post_json(bind_api, {'id': alice_id, 'seats': table_alice_carol})
    assert rebound['code'] == 0, 'rebinding after the clear must succeed: %s' % rebound

    # 6. unbind seat 2
    table_unbound = [table_alice_carol[0], seat('2', '4', '5', None), table_bob_carol[2]]
    unbound = post_json(bind_api, {'id': alice_id, 'seats': table_unbound})
    assert unbound['code'] == 0, 'unbind should succeed: %s' % unbound
    info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
    assert {s['seat_id']: s for s in info['seats']}['2']['rtp_id'] is None, 'seat 2 should be empty again'

    # 7. the delete token works with the DELETE method; the response body is empty on success
    delete_api = '%s/index/api/delete_webrtc?id=%s&token=%s' % (api_base, members['bob']['id'],
                                                               members['bob']['token'])
    status, body = request_status(delete_api, 'DELETE')
    assert status == 200 and body == '', 'DELETE with id+token should succeed: %s %s' % (status, body)
    # a POST is rejected by method check (docs/webroom/reference/media-plane-api.md DELETE /index/api/delete_webrtc uses DELETE, not POST)
    status, body = request_status(delete_api, 'POST')
    assert status != 200 or 'method' in body.lower(), \
        'POST to delete_webrtc must be rejected: %s %s' % (status, body)
    print('seat bind lifecycle ok (bind/info/replay/rebind/invalid/unbind/token)')


def check_room_shutdown_with_seats(http_port, secret, server_proc):
    """Bound seats + DELETE delete_webrtc: seat table is gone, MediaServer stays up.

    The SDP-only suite never publishes RTP, so the uplink MediaSource is never
    regist()'d and /index/api/close_stream cannot find it. The close_stream path
    is covered in test_webroom_dtls.py once real media has registered the
    source. Here delete_webrtc is the HTTP-reachable shutdown that still clears
    a populated seat table (safeShutdown → onShutdown).
    """
    api_base = 'http://127.0.0.1:%d' % http_port
    members = {}
    for user in ('alice', 'bob'):
        api = '%s/index/api/webrtc?type=room&app=room1&stream=%s&secret=%s' % (
            api_base, user, secret)
        resp = post_sdp(api, make_room_offer())
        assert resp['code'] == 0, 'type=room should succeed for %s: %s' % (user, resp)
        members[user] = resp

    bind_api = '%s/index/api/webRoomBinding?secret=%s' % (api_base, secret)
    info_api = '%s/index/api/webRoomInfo?secret=%s' % (api_base, secret)
    alice_id = members['alice']['id']
    echo = post_json(bind_api, {
        'id': alice_id,
        'seats': [{'seat_id': '1', 'video_mid': '2', 'audio_mid': '3',
                   'rtp_id': 'bob', 'stream': 'bob'}],
    })
    assert echo['code'] == 0, 'bind before shutdown should succeed: %s' % echo

    delete_api = '%s/index/api/delete_webrtc?id=%s&token=%s' % (
        api_base, alice_id, members['alice']['token'])
    status, body = request_status(delete_api, 'DELETE')
    assert status == 200 and body == '', 'DELETE with bound seats should succeed: %s %s' % (
        status, body)

    info = None
    for _ in range(50):
        assert server_proc.poll() is None, 'MediaServer must stay alive during shutdown'
        info = post_json(info_api, {'id': alice_id, 'token': members['alice']['token']})
        if info.get('code') != 0:
            break
        time.sleep(0.05)
    assert info is not None and info.get('code') != 0, \
        'after DELETE the transport must be gone: %s' % info
    assert server_proc.poll() is None, 'MediaServer must still be alive after DELETE'
    with urllib.request.urlopen(
            '%s/index/api/getMediaList?secret=%s' % (api_base, secret), timeout=5) as response:
        assert json.load(response).get('code') == 0, 'getMediaList must still work'
    print('room shutdown with seats ok (DELETE clears bound seats, process alive)')


def check_room_bad_offer(http_port, secret, server_proc):
    """Unparseable type=room offer: error response, no usable transport left behind."""
    api_base = 'http://127.0.0.1:%d' % http_port
    api = ('%s/index/api/webrtc?type=room&app=room1&stream=bad_offer_user&secret=%s'
           % (api_base, secret))
    # Non-empty body that is not a valid SDP session: hits getAnswerSdp's parse path,
    # which calls onShutdown from the signaling thread (the cross-thread case in the fix).
    bad = post_sdp(api, 'this is not a session description\r\n')
    assert bad.get('code') != 0, 'unparseable offer must fail: %s' % bad
    assert not bad.get('id'), 'failed negotiate must not expose a transport id: %s' % bad
    assert not bad.get('sdp'), 'failed negotiate must not expose an answer: %s' % bad

    # Give a deferred safeShutdown (after the fix) one poller turn to finish.
    for _ in range(50):
        assert server_proc.poll() is None, 'MediaServer must stay alive on bad offer'
        time.sleep(0.05)
        # Same stream must be claimable again: leftover ownership would block re-join.
        retry = post_sdp(api, make_room_offer())
        if retry.get('code') == 0 and retry.get('id'):
            # Clean up the successful re-join so later checks are not polluted.
            delete_api = '%s/index/api/delete_webrtc?id=%s&token=%s' % (
                api_base, retry['id'], retry['token'])
            status, _body = request_status(delete_api, 'DELETE')
            assert status == 200, 'cleanup DELETE after re-join should succeed: %s' % status
            print('room bad offer ok (error response, stream reclaimable)')
            return
    raise AssertionError(
        'after a bad offer the same stream must become joinable again; last retry: %s' % retry)


def run_hook_server(state, hits):
    """Minimal on_room_join hook. `state['deny']` flips the verdict without restarting."""
    import http.server
    import threading

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_POST(self):
            length = int(self.headers.get('Content-Length', 0))
            body = self.rfile.read(length)
            try:
                parsed = json.loads(body or b'{}')
            except ValueError:
                parsed = {}
            hits.append(parsed)
            if state.get('deny'):
                payload = json.dumps({'code': -400, 'msg': 'denied by hook'}).encode()
            else:
                payload = json.dumps({'code': 0}).encode()
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

        def log_message(self, *args):
            pass

    srv = http.server.HTTPServer(('127.0.0.1', 0), Handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, srv.server_address[1]


def check_room_join_auth(server_binary, cfg_template, work, start):
    """on_room_join: deny blocks transport/source creation; allow lets type=room succeed."""
    state = {'deny': True}
    hits = []
    hook_srv, hook_port = run_hook_server(state, hits)
    try:
        cfg = configparser.ConfigParser(interpolation=None)
        cfg.optionxform = str
        for section in cfg_template.sections():
            cfg[section] = dict(cfg_template[section])
        if 'hook' not in cfg:
            cfg.add_section('hook')
        cfg['hook']['enable'] = '1'
        # 只留本用例要测的那一个 hook。
        for key in list(cfg['hook'].keys()):
            if key not in ('enable', 'on_room_join'):
                cfg['hook'][key] = ''
        cfg['hook']['on_room_join'] = 'http://127.0.0.1:%d/on_room_join' % hook_port
        hook_work = work / 'hook'
        hook_work.mkdir(parents=True, exist_ok=True)
        http_port = start_server(server_binary, cfg, hook_work, start)

        api_base = 'http://127.0.0.1:%d' % http_port
        secret = cfg['api']['secret']
        join_api = '%s/index/api/webrtc?type=room&app=room1&stream=alice&secret=%s' % (
            api_base, secret)

        # 1. hook denies: no id/sdp, and getMediaList must not list the stream
        denied = post_sdp(join_api, make_room_offer())
        assert denied.get('code', 0) != 0, 'a denied join must fail: %s' % denied
        assert 'id' not in denied or not denied.get('id'), 'denied join must not return id: %s' % denied
        assert 'sdp' not in denied or not denied.get('sdp'), 'denied join must not return sdp: %s' % denied
        assert hits, 'the join hook must have been called'
        assert hits[-1].get('app') == 'room1' and hits[-1].get('stream') == 'alice', \
            'hook body must carry app/stream: %s' % hits[-1]
        list_api = '%s/index/api/getMediaList?secret=%s' % (api_base, secret)
        with urllib.request.urlopen(list_api, timeout=5) as response:
            media = json.load(response)
        streams = media.get('data') or []
        assert not any(
            (s.get('app') == 'room1' and s.get('stream') == 'alice') for s in streams
        ), 'denied join must not create a MediaSource: %s' % streams

        # 2. hook allows: join succeeds
        state['deny'] = False
        hits.clear()
        allowed = post_sdp(join_api, make_room_offer())
        assert allowed.get('code', 0) == 0, 'an allowed join must succeed: %s' % allowed
        assert allowed.get('id') and allowed.get('sdp') and allowed.get('token'), \
            'allowed join must return id/sdp/token: %s' % allowed
        assert hits, 'the join hook must have been called for the allow'
        print('room join hook auth ok (deny creates no source, allow joins)')
    finally:
        hook_srv.shutdown()
        hook_srv.server_close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--server', type=Path, required=True)
    args = parser.parse_args()
    server = args.server.resolve()
    processes = []
    logs = []
    with tempfile.TemporaryDirectory(prefix='zlm-webroom-') as tmp:
        work = Path(tmp)
        cfg = configparser.ConfigParser(interpolation=None)
        cfg.optionxform = str
        cfg.read(ROOT / 'conf/config.ini')
        secret = secrets.token_hex(16)
        overrides = {
            'general': {'listen_ip': '127.0.0.1'},
            'api': {'secret': secret},
            'http': {'port': '0', 'sslport': '0', 'rootPath': str(work), 'maxReqSize': '131072'},
            'rtmp': {'port': '0', 'sslport': '0'},
            'rtsp': {'port': '0', 'sslport': '0'},
            'rtp_proxy': {'port': '0'},
            'rtc': {'port': '0', 'tcpPort': '0'},
            'srt': {'port': '0'},
            'shell': {'port': '0'},
            'protocol': {'continue_push_ms': '0', 'enable_audio': '1', 'add_mute_audio': '0',
                         'enable_rtmp': '1', 'enable_rtsp': '1', 'enable_hls': '0',
                         'enable_hls_fmp4': '0', 'enable_mp4': '0', 'enable_ts': '0', 'enable_fmp4': '0'},
        }
        for section, values in overrides.items():
            if section not in cfg:
                cfg.add_section(section)
            cfg[section].update(values)

        # 发布配置里的 hook 指向信令服务，本测试不启动它；留着会让 type=room 的入会
        # 以 connection refused 失败。整段清空，只保留开关。
        # The shipped config's hooks point at the signaling service, which this test does not
        # run; leaving them set fails the type=room join with connection refused. Clear the
        # whole section but the switch.
        if 'hook' not in cfg:
            cfg.add_section('hook')
        for key in list(cfg['hook'].keys()):
            if key != 'enable':
                cfg['hook'][key] = ''

        def start(command, name):
            logfile = (work / (name + '.log')).open('w+')
            logs.append((name, logfile))
            process = subprocess.Popen(command, cwd=work, stdout=logfile, stderr=subprocess.STDOUT)
            processes.append(process)
            return process

        try:
            http_port = start_server(server, cfg, work, start)
            server_proc = processes[-1]
            check_room_answer(http_port, secret)
            check_seat_bind_api(work, http_port, secret)
            check_room_shutdown_with_seats(http_port, secret, server_proc)
            check_room_bad_offer(http_port, secret, server_proc)
            check_room_join_auth(server, cfg, work, start)
        finally:
            for process in processes:
                if process.poll() is None:
                    process.terminate()
            for process in processes:
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
    print('test_webroom passed')


if __name__ == '__main__':
    main()
