"""真实 DTLS 通路验证：座位绑定后下行必须真的有 RTP 包发出去。

为什么需要这个脚本：tests/integration/test_webrtc_sfu.py 只做 SDP 交换，
不建立 DTLS，因此 WebRtcTransportImp::_ssrc_to_track_send 永远是空表，
getSendTrackByMid() 恒为 nullptr，ring->attach() 从未被执行过。
那套用例验证的只是内存里的座位表结构，媒体通路完全未被覆盖。

本脚本用 aiortc 建真实 PeerConnection：DTLS 握手完成后 onStartWebRTC()
才会填充 track 表，绑定才能挂上 reader。判据只有一条：
绑定之后，被绑定座位的 packets 必须从 0 增长。
"""
import argparse
import asyncio
import configparser
import json
import secrets
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

from aiortc import RTCPeerConnection, RTCSessionDescription

ROOT = Path(__file__).resolve().parents[3]


def reserve_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def post_json(url, payload, timeout=20):
    req = urllib.request.Request(url, data=json.dumps(payload).encode(), method='POST',
                                 headers={'Content-Type': 'application/json'})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read() or b'{}')


def post_sdp(url, sdp, timeout=20):
    req = urllib.request.Request(url, data=sdp.encode(), method='POST',
                                 headers={'Content-Type': 'application/sdp'})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read() or b'{}')


def build_offer(pc, seat_count):
    """1 组上行（audio+video sendonly）+ seat_count 组下行（audio+video recvonly）。

    与 design.md 的 m-line 布局一致：mid 0/1 是上行，之后每两个 mid 一个座位。
    """
    pc.addTransceiver('audio', direction='sendonly')
    pc.addTransceiver('video', direction='sendonly')
    for _ in range(seat_count):
        pc.addTransceiver('video', direction='recvonly')
        pc.addTransceiver('audio', direction='recvonly')


async def run(seed, http_port, secret, wait_seconds):
    pc = RTCPeerConnection()
    try:
        seat_count = 2
        build_offer(pc, seat_count)
        offer = await pc.createOffer()
        await pc.setLocalDescription(offer)

        api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=alice&secret=%s'
               % (http_port, secret))
        answer = post_sdp(api, pc.localDescription.sdp)
        assert answer.get('code') == 0, 'sfu offer rejected: %s' % answer
        await pc.setRemoteDescription(RTCSessionDescription(sdp=answer['sdp'], type='answer'))

        # 等 DTLS 握手完成。onStartWebRTC() 在这里之后才会填充 _ssrc_to_track_send。
        deadline = time.time() + 45
        while pc.connectionState not in ('connected', 'completed'):
            if time.time() > deadline:
                raise AssertionError('DTLS did not complete, state=%s' % pc.connectionState)
            await asyncio.sleep(0.2)
        print('DTLS connected, connectionState=%s' % pc.connectionState)

        # 绑定 seat 1 -> seed（seed 是那路真实推流的 stream 名）
        bind = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                         {'id': answer['id'], 'seats': [
                             {'seat_id': '1', 'video_mid': '2', 'audio_mid': '3',
                              'rtp_id': seed, 'stream': seed},
                         ]})
        assert bind.get('code') == 0, 'bind failed: %s' % bind

        # 判据：packets 必须增长。这是唯一能证明 ring->attach 真的执行了的信号。
        first = None
        for _ in range(wait_seconds * 2):
            await asyncio.sleep(0.5)
            info = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                             {'id': answer['id']})
            seat = next(s for s in info['seats'] if s['seat_id'] == '1')
            packets = seat['video'].get('packets')
            if packets:
                if first is None:
                    first = packets
                    print('video packets=%s (first non-zero)' % packets)
                elif packets > first:
                    print('video packets grew %s -> %s' % (first, packets))
                    print('REAL MEDIA PATH OK')
                    return
        raise AssertionError('no downlink RTP was sent: bound seat never produced packets')

    finally:
        await pc.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--server', type=Path, required=True)
    parser.add_argument('--wait-seconds', type=int, default=10)
    parser.add_argument('--dtls-timeout', type=int, default=45)
    args = parser.parse_args()

    server = args.server.resolve()
    with tempfile.TemporaryDirectory(prefix='zlm-sfu-dtls-') as tmp:
        work = Path(tmp)
        cfg = configparser.ConfigParser(interpolation=None)
        cfg.optionxform = str
        cfg.read(ROOT / 'conf/config.ini')
        secret = secrets.token_hex(16)
        http_port = reserve_port()
        rtsp_port = reserve_port()
        rtc_port = reserve_port()
        overrides = {
            'general': {'listen_ip': '127.0.0.1'},
            'rtc': {'port': str(rtc_port), 'tcpPort': str(rtc_port),
                    'externIP': '127.0.0.1'},
            'api': {'secret': secret},
            'http': {'port': str(http_port), 'sslport': '0', 'rootPath': str(work), 'maxReqSize': '131072'},
            'rtmp': {'port': '0', 'sslport': '0'},
            'rtsp': {'port': str(rtsp_port), 'sslport': '0'},
            'rtp_proxy': {'port': '0'},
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

        with (work / 'config.ini').open('w') as out:
            cfg.write(out)

        logfile = (work / 'server.log').open('w+')
        proc = subprocess.Popen([str(server), '-c', str(work / 'config.ini')], cwd=work,
                                stdout=logfile, stderr=subprocess.STDOUT)
        pusher = None
        try:
            # 等 HTTP 就绪
            deadline = time.time() + 20
            while True:
                try:
                    urllib.request.urlopen(
                        'http://127.0.0.1:%d/index/api/getServerConfig?secret=%s' % (http_port, secret),
                        timeout=1).read()
                    break
                except Exception:
                    if time.time() > deadline:
                        raise AssertionError('server did not start')
                    time.sleep(0.3)

            # 推一路真实流，让源产生 ring（RtspMediaSource 的 ring 在首个 RTP 包时才创建）
            pusher = subprocess.Popen(
                ['ffmpeg', '-re', '-f', 'lavfi', '-i', 'testsrc=size=320x240:rate=15',
                 '-f', 'lavfi', '-i', 'sine=frequency=800', '-t', '120',
                 '-c:v', 'libx264', '-preset', 'ultrafast', '-tune', 'zerolatency', '-g', '30',
                 '-pix_fmt', 'yuv420p', '-c:a', 'aac',
                 '-f', 'rtsp', '-rtsp_transport', 'tcp',
                 'rtsp://127.0.0.1:%d/room1/seed' % rtsp_port],
                cwd=work, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

            deadline = time.time() + 20
            while True:
                media = json.loads(urllib.request.urlopen(
                    'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, secret),
                    timeout=5).read())
                if any(d['stream'] == 'seed' for d in media.get('data', [])):
                    break
                if time.time() > deadline:
                    raise AssertionError('ffmpeg pusher did not register a source in time')
                time.sleep(0.5)
            print('seed source online')

            asyncio.run(run('seed', http_port, secret, args.wait_seconds))
        finally:
            if pusher:
                pusher.terminate()
            proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()
            logfile.close()


if __name__ == '__main__':
    try:
        main()
    except AssertionError as error:
        print("FAILED: %s" % error)
        sys.exit(1)
