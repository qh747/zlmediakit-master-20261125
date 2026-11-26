#!/usr/bin/env python3
"""Single-transport SFU conference integration test (design.md §12).

Starts a local MediaServer on loopback with a temporary config, then checks the
`type=sfu` negotiation path end to end:

  - a full-occupancy offer (2 * max_peers m-lines) gets an answer without
    the connection dropping (the offer must pass [http] maxReqSize);
  - the answer mirrors the offer m-line by m-line (mid, type, direction);
  - a=group:BUNDLE contains every mid;
  - downlink SSRCs do not collide (mline_index * 4 offset, WebRtcTransport.cpp).

Usage: test_webrtc_sfu.py --server <MediaServer binary>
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


def make_sfu_offer():
    """Layout per design.md §6.1: uplink first (audio, video), then one
    recvonly pair per downlink seat (video first)."""
    mids = range(2 * MAX_PEERS)
    sdp = (
        'v=0\r\n'
        'o=- 0 0 IN IP4 127.0.0.1\r\n'
        's=-\r\n'
        't=0 0\r\n'
        'a=group:BUNDLE %s\r\n' % ' '.join(str(m) for m in mids)
    )
    sdp += make_audio_mline(0, 'sendonly')
    sdp += make_video_mline(1, 'sendonly')
    for seat in range(1, MAX_PEERS):
        sdp += make_video_mline(2 * seat, 'recvonly')
        sdp += make_audio_mline(2 * seat + 1, 'recvonly')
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


def check_sfu_answer(http_port, secret):
    offer = make_sfu_offer()
    api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=alice&secret=%s'
           % (http_port, secret))
    answer_body = post_sdp(api, offer)
    assert answer_body['code'] == 0, 'type=sfu should succeed, got: %s' % answer_body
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
    print('type=sfu answer mirrors the full-occupancy offer (%d m-lines)' % len(offer_records))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--server', type=Path, required=True)
    args = parser.parse_args()
    server = args.server.resolve()
    processes = []
    logs = []
    with tempfile.TemporaryDirectory(prefix='zlm-sfu-') as tmp:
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

        def start(command, name):
            logfile = (work / (name + '.log')).open('w+')
            logs.append((name, logfile))
            process = subprocess.Popen(command, cwd=work, stdout=logfile, stderr=subprocess.STDOUT)
            processes.append(process)
            return process

        try:
            http_port = start_server(server, cfg, work, start)
            check_sfu_answer(http_port, secret)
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
    print('test_webrtc_sfu passed')


if __name__ == '__main__':
    main()
