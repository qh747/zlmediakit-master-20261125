"""真实 DTLS 通路验证：座位绑定后下行必须真的有 RTP 包发出去。

为什么需要这个脚本：tests/integration/test_webrtc_sfu.py 只做 SDP 交换，
不建立 DTLS，因此 WebRtcTransportImp::_ssrc_to_track_send 永远是空表，
findSendTrackByMid() 恒为 nullptr，ring->attach() 从未被执行过。
那套用例验证的只是内存里的座位表结构，媒体通路完全未被覆盖。

本脚本用 aiortc 建真实 PeerConnection：DTLS 握手完成后 onStartWebRTC()
才会填充 track 表，绑定才能挂上 reader。run 场景判据有两条：绑定之后，
被绑定座位的 packets 必须从 0 增长；且客户端必须在绑定完成后 ≤2.0s 内
实际收到首个下行 RTP。前者只证明 bind->attach->onSendRtp 链路活着——
服务端 info 的 packets 计数在 onSendRtp 里即时递增、先于 flush 决策，
分辨不了任何 flush 缺陷；后者锚在客户端真实收包时刻上，把绑定到首包的
时延钉在 2 秒内。注意：这不是 flush 缺陷（H-2）的判别门禁——连续源下
ring 批次以单类型连续段为主，纯批各自 flush，缺陷态同样能 0.5s 收到
首包；缺陷的真实影响是混排批次上多等一个批次间隔（最坏到周期 SR ~5s，
仅在源恰好停在混排批尾时出现）。此断言守住的是绑定链路的时延回归：
任何让首包慢于 2 秒的回归（挂读延迟、批末 flush 被整体破坏等）都会红灯。
"""
import argparse
import asyncio
import configparser
import fractions
import json
import re
import secrets
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

import av
from aiortc import RTCPeerConnection, RTCSessionDescription
from aiortc.mediastreams import AudioStreamTrack

ROOT = Path(__file__).resolve().parents[2]

# 绑定完成到客户端实际收到首个下行 RTP 的时延预算。健康链路实测 ~0.5s
# （首个轮询周期）；2.0s 容忍慢机上的调度抖动，同时拦得住挂读延迟、批末
# flush 被整体破坏这类时延回归。
# Budget from bind completion to the client actually receiving the first
# downlink RTP. A healthy path measures ~0.5s (the first poll); 2.0s tolerates
# scheduling jitter on slow machines while still catching regressions such as
# a slow reader attach or a broken end-of-batch flush.
BIND_FIRST_PACKET_BUDGET_S = 2.0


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

    与 docs/webrtc_sfu/overview/architecture.md「入会」及 ADR 0005 的 m-line 布局一致：mid 0/1 是上行，之后每两个 mid 一个座位。
    """
    pc.addTransceiver('audio', direction='sendonly')
    pc.addTransceiver('video', direction='sendonly')
    for _ in range(seat_count):
        pc.addTransceiver('video', direction='recvonly')
        pc.addTransceiver('audio', direction='recvonly')


# 注入到上行 video m-line（mid 1），与 webrtc/offer-simulcast.sdp 同形。
# answer 会镜像 rtp_rids，触发 WebRtcSfuTransport::onStartWebRTC 的 simulcast 拒绝。
# Injected onto the uplink video m-line (mid 1), same shape as
# webrtc/offer-simulcast.sdp. The answer mirrors rtp_rids and trips the
# simulcast rejection in WebRtcSfuTransport::onStartWebRTC.
SIMULCAST_UPLINK_ATTRS = (
    'a=rid:q send',
    'a=rid:h send',
    'a=rid:f send',
    'a=simulcast:send q;h;f',
)


def munge_simulcast_uplink_video(sdp):
    """Append rid+simulcast attrs to the SFU uplink video section (a=mid:1)."""
    normalized = sdp.replace('\r\n', '\n').rstrip('\n') + '\n'
    sections = re.split(r'(?=^m=)', normalized, flags=re.M)
    session, media = sections[0], sections[1:]
    for idx, section in enumerate(media):
        if section.startswith('m=video') and 'a=mid:1\n' in section:
            media[idx] = section.rstrip('\n') + '\n' + '\n'.join(SIMULCAST_UPLINK_ATTRS) + '\n'
            break
    else:
        raise AssertionError('uplink video mid:1 not found for simulcast munge')
    return ''.join([session] + media).replace('\n', '\r\n')


def count_log(log_file, needle):
    """Count occurrences of `needle` in one MediaServer log copy.

    The logger writes every line to both the console and its own log
    directory, so only the console copy (work/server.log) is counted and a
    single event is never counted twice.
    """
    try:
        return log_file.read_text(errors='replace').count(needle)
    except OSError:
        return 0


def start_pusher(rtsp_port, stream, work, vhost=None):
    """Start ffmpeg pushing real audio+video into /room1/<stream>.

    Every call creates a fresh publisher and therefore a fresh MediaSource
    instance for the same MediaTuple — the "source replacement" unit for the
    reconcile source_switch log scenario.

    `vhost` appends the `vhost` query parameter, which is how a stream gets
    registered under a non-default virtual host (enableVhost=1 only).
    """
    url = 'rtsp://127.0.0.1:%d/room1/%s' % (rtsp_port, stream)
    if vhost:
        url += '?vhost=' + vhost
    return subprocess.Popen(
        ['ffmpeg', '-re', '-f', 'lavfi', '-i', 'testsrc=size=320x240:rate=15',
         '-f', 'lavfi', '-i', 'sine=frequency=800', '-t', '120',
         '-c:v', 'libx264', '-preset', 'ultrafast', '-tune', 'zerolatency', '-g', '30',
         '-pix_fmt', 'yuv420p', '-c:a', 'aac',
         '-f', 'rtsp', '-rtsp_transport', 'tcp',
         url],
        cwd=work, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def stop_pusher(pusher):
    pusher.terminate()
    try:
        pusher.wait(timeout=5)
    except subprocess.TimeoutExpired:
        pusher.kill()
        pusher.wait()


async def wait_media_state(http_port, secret, stream, present, timeout):
    """Poll getMediaList until `stream` is registered (present=True) or gone.

    The sleep must yield. close_stream's publisher is a ToneTrack on this
    same loop: demux (directProxy=0) only regist()s the muxer sibling after
    MediaSink has seen frames for wait_track_ready_ms, and that check runs
    when a frame arrives. A blocking sleep freezes the sender, the video
    m-line never becomes ready, and the source stays unregistered until the
    transport times out.
    """
    deadline = time.time() + timeout
    while True:
        media = json.loads(urllib.request.urlopen(
            'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, secret),
            timeout=5).read())
        if any(d['stream'] == stream for d in media.get('data', [])) == present:
            return
        if time.time() > deadline:
            raise AssertionError('stream %r did not become %s in time'
                                 % (stream, 'registered' if present else 'deregistered'))
        await asyncio.sleep(0.5)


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

        # 时延零点：绑定完成的时刻。绑定链路健康时，客户端收到首包必须紧贴它。
        # Latency zero point: the moment binding completes. With a healthy
        # bind path the client's first received packet must sit right at it.
        t_bind = time.monotonic()
        # 服务端 info 的 packets 计数在 onSendRtp 里即时递增、先于 flush 决策，
        # flush 缺陷下同样很快非零：它只证明 bind->attach->onSendRtp 链路活着。
        # 真实的收包时延只能在客户端观测（aiortc 入站统计每包更新），所以 ≤2.0s
        # 断言锚在客户端接收上，成功返回也以它为必要条件。
        # The server-side info `packets` counter increments inside onSendRtp,
        # before any flush decision, so it goes non-zero quickly even under a
        # flush defect: it only proves the bind->attach->onSendRtp path is
        # alive. Real delivery latency is observable only at the client (aiortc
        # inbound stats update per packet), so the <=2.0s assertion anchors on
        # client reception, and the success return requires it too.
        video_rx = next(t.receiver for t in pc.getTransceivers() if t.mid == '2')

        async def client_video_packets():
            stats = await video_rx.getStats()
            return max((s.packetsReceived for s in stats.values()
                        if s.type == 'inbound-rtp'), default=0)

        # 判据：packets 必须增长。这是唯一能证明 ring->attach 真的执行了的信号。
        first = None
        client_first_at = None
        for _ in range(wait_seconds * 2):
            await asyncio.sleep(0.5)
            # token 是该 transport 的凭据；查询串里的 secret 不能代替它。
            # The token is this transport's credential; the secret in the query is not a substitute.
            info = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                             {'id': answer['id'], 'token': answer['token']})
            seat = next(s for s in info['seats'] if s['seat_id'] == '1')
            packets = seat['video'].get('packets')
            received = await client_video_packets()
            if packets and first is None:
                first = packets
                print('video packets=%s (first non-zero %.1fs after bind)'
                      % (packets, time.monotonic() - t_bind))
            if received and client_first_at is None:
                client_first_at = time.monotonic()
                elapsed = client_first_at - t_bind
                print('client received first video packets %.1fs after bind' % elapsed)
                assert elapsed <= BIND_FIRST_PACKET_BUDGET_S, (
                    'first downlink RTP reached the client %.1fs after bind, expected '
                    '<=%.1fs: the bind->attach->first-media path is too slow'
                    % (elapsed, BIND_FIRST_PACKET_BUDGET_S))
            if first is not None and packets and packets > first and client_first_at is not None:
                print('video packets grew %s -> %s' % (first, packets))
                print('REAL MEDIA PATH OK')
                return
        if first is not None:
            raise AssertionError('the server counted downlink packets but the client '
                                 'never received any: the socket send buffer was never flushed')
        raise AssertionError('no downlink RTP was sent: bound seat never produced packets')

    finally:
        await pc.close()


class ToneTrack(AudioStreamTrack):
    """最小音频推流实现：不依赖 numpy，按 20ms 节拍产出静音帧。

    用于让一个已协商但尚未开流的成员发出首个 RTP 包，
    这正是触发 RtspMediaSource 建 ring 并 regist() 的唯一途径。
    """

    def __init__(self):
        super().__init__()
        self._pts = 0
        # 闸门：bind 完成前不发帧，确保 alice 绑定的是"还没有 ring 的源"，
        # 这样补挂只能由 regist() 触发，也就是跨线程路径。
        self.gate = asyncio.Event()

    async def recv(self):
        await self.gate.wait()
        await asyncio.sleep(0.02)
        frame = av.AudioFrame(format='s16', layout='mono', samples=960)
        frame.sample_rate = 48000
        frame.pts = self._pts
        frame.time_base = fractions.Fraction(1, 48000)
        frame.planes[0].update(bytes(frame.planes[0].buffer_size))
        self._pts += frame.samples
        return frame


async def run_late_publisher(http_port, secret, wait_seconds):
    """alice 先绑定 bob 的源，随后 bob 才发出首个 RTP 包。

    这是唯一能覆盖跨线程补挂的场景：alice 的 transport 在 pool 线程 A 上，
    bob 的 transport 在 pool 线程 B 上。bob 的首包让 RtspMediaSource 建 ring 并调
    regist()，kBroadcastMediaChanged 因此在线程 B 触发 alice 的监听器。补挂 reader
    走 ring->attach，而 RingBuffer 断言只能在 ring 所属 poller（线程 A）调用。
    若监听器直接在 B 线程上补挂，attach 抛出的异常会穿过 NOTICE_EMIT 打断 bob 的
    推流链路，alice 座位永远收不到包。判据：alice 座位 packets 必须增长。
    """
    # alice：接收方 transport，绑定一个尚未开流的成员
    alice = RTCPeerConnection()
    # bob：发布方 transport，稍后才开始发帧
    bob = RTCPeerConnection()
    bob_tone = ToneTrack()
    try:
        # 两个 peer 都必须协商出上行 m-line（mid 0/1），否则座位 mid 布局不一致。
        # 但只有 bob 真的挂 track 发帧，alice 的上行保持静默，避免它自己也被当作发布者占用同名源。
        for pc in (alice, bob):
            pc.addTransceiver('audio', direction='sendonly')
            pc.addTransceiver('video', direction='sendonly')
            for _ in range(2):
                pc.addTransceiver('video', direction='recvonly')
                pc.addTransceiver('audio', direction='recvonly')
        # bob 用真实 track 发包，首包触发其源建 ring 并 regist()
        bob_sender = bob.addTrack(bob_tone)

        async def negotiate(pc, stream):
            offer = await pc.createOffer()
            await pc.setLocalDescription(offer)
            api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=%s&secret=%s'
                   % (http_port, stream, secret))
            resp = post_sdp(api, pc.localDescription.sdp)
            assert resp.get('code') == 0, 'sfu offer rejected for %s: %s' % (stream, resp)
            await pc.setRemoteDescription(RTCSessionDescription(sdp=resp['sdp'], type='answer'))
            deadline = time.time() + 45
            while pc.connectionState not in ('connected', 'completed'):
                if time.time() > deadline:
                    raise AssertionError('%s DTLS did not complete, state=%s' % (stream, pc.connectionState))
                await asyncio.sleep(0.2)
            return resp

        alice_resp = await negotiate(alice, 'alice')
        bob_resp = await negotiate(bob, 'bob')

        # 此刻 bob 的源已登记（transport 构造时登记），但一个 RTP 包都没发，所以没有 ring
        bind = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                         {'id': alice_resp['id'], 'seats': [
                             {'seat_id': '1', 'video_mid': '2', 'audio_mid': '3',
                              'rtp_id': 'bob', 'stream': 'bob'},
                         ]})
        assert bind.get('code') == 0, 'binding a not-yet-published member must be accepted: %s' % bind

        info = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                         {'id': alice_resp['id'], 'token': alice_resp['token']})
        seat = next(s for s in info['seats'] if s['seat_id'] == '1')
        assert seat['bound'] is True, 'declarative bind must echo bound=true before media starts: %s' % seat
        # bind 已完成，且此刻 bob 一个 RTP 包都还没发（源无 ring）。现在才开闸，
        # 首包将触发 regist()，从 bob 的线程走跨线程补挂。
        bob_tone.gate.set()

        # bob 开始发帧：其源建 ring 并 regist()，从 bob 的线程触发 alice 的补挂
        first = None
        for _ in range(wait_seconds * 2):
            await asyncio.sleep(0.5)
            info = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                             {'id': alice_resp['id'], 'token': alice_resp['token']})
            if not info.get('seats'):
                continue
            seat = next(s for s in info['seats'] if s['seat_id'] == '1')
            packets = seat['audio'].get('packets')
            if packets and first is None:
                first = packets
            elif packets and first is not None and packets > first:
                print('cross-thread attach: packets grew %s -> %s' % (first, packets))
                print('LATE PUBLISHER PATH OK (cross-thread attach survived)')
                return
        raise AssertionError('cross-thread attach failed: bound seat never produced downlink packets')
    finally:
        await alice.close()
        await bob.close()


async def run_datachannel_relay(http_port, secret, wait_seconds):
    """alice 经 DataChannel 发的聊天帧必须真的中继到 bob（解析顺序的判别门禁）。

    两个 peer 各建一条协商好的 DataChannel（id 0）。alice 是本场景唯一的推流者，
    也是发送方：她先推音频，让上行源建出 ring——中继要求上行 ring 已存在。bob 把
    座位 1 绑到 alice 的流上，座位的 reader 回调把每条聊天转发一次。

    判据三条：bob 收到同一条文本；收到的 from 是服务端覆盖后的 alice，不是客户端
    伪造的值；非对象 JSON（这里发一个数组）不中继，也不影响随后那条正常帧。解析
    顺序写反时第一帧就被判成「不是 json 对象」，三条全不成立。
    """
    alice = RTCPeerConnection()
    bob = RTCPeerConnection()
    tone = ToneTrack()
    try:
        # 两侧都要有 id 0 的协商通道：协商模式跳过 DCEP 握手，服务端按 streamId 0 发。
        alice_dc = alice.createDataChannel('chat', negotiated=True, id=0)
        bob_dc = bob.createDataChannel('chat', negotiated=True, id=0)
        received = []

        @bob_dc.on('message')
        def on_message(message):
            received.append(message)

        # alice 推真实音频：上行源在首个 RTP 才建 ring，而中继要求 ring 已存在。
        # 布局照 build_offer：mid 0/1 是上行，之后每两个 mid 一个座位。这里用 addTrack
        # 让 mid 0 直接是那条会发帧的音频轨，视频上行只做声明。
        alice.addTrack(tone)
        tone.gate.set()
        alice.addTransceiver('video', direction='sendonly')
        for _ in range(2):
            alice.addTransceiver('video', direction='recvonly')
            alice.addTransceiver('audio', direction='recvonly')
        # bob 只接收，不推流。
        build_offer(bob, 2)

        async def negotiate(pc, stream):
            offer = await pc.createOffer()
            await pc.setLocalDescription(offer)
            api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=%s&secret=%s'
                   % (http_port, stream, secret))
            resp = post_sdp(api, pc.localDescription.sdp)
            assert resp.get('code') == 0, 'sfu offer rejected for %s: %s' % (stream, resp)
            await pc.setRemoteDescription(RTCSessionDescription(sdp=resp['sdp'], type='answer'))
            deadline = time.time() + 45
            while pc.connectionState not in ('connected', 'completed'):
                if time.time() > deadline:
                    raise AssertionError('%s DTLS did not complete, state=%s' % (stream, pc.connectionState))
                await asyncio.sleep(0.2)
            return resp

        alice_resp = await negotiate(alice, 'alice')
        bob_resp = await negotiate(bob, 'bob')

        # 源注册之后座位才能一次挂上 reader；否则要等 reconcile 补挂。
        await wait_media_state(http_port, secret, 'alice', True, wait_seconds * 3)

        bind = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                         {'id': bob_resp['id'], 'seats': [
                             {'seat_id': '1', 'video_mid': '2', 'audio_mid': '3',
                              'rtp_id': 'alice', 'stream': 'alice'},
                         ]})
        assert bind.get('code') == 0, 'bind failed: %s' % bind

        # 等 SCTP 关联就绪，否则 send 是空操作。
        deadline = time.time() + 30
        while alice_dc.readyState != 'open' or bob_dc.readyState != 'open':
            if time.time() > deadline:
                raise AssertionError('DataChannel did not open, alice=%s bob=%s'
                                     % (alice_dc.readyState, bob_dc.readyState))
            await asyncio.sleep(0.2)

        # 非对象 JSON：解析成功但不是对象，仍走同一条丢弃告警，不中继。
        alice_dc.send(json.dumps(['not', 'an', 'object']))
        await asyncio.sleep(1.5)
        assert not received, ('a non-object JSON frame must not be relayed, got %s' % received)

        alice_dc.send(json.dumps({'kind': 'chat', 'text': 'relay me', 'from': 'spoofed'}))
        deadline = time.time() + wait_seconds
        while not received:
            if time.time() > deadline:
                raise AssertionError('the chat frame never reached the other peer: '
                                     'the datachannel relay is unreachable')
            await asyncio.sleep(0.2)

        relayed = json.loads(received[0])
        assert relayed.get('kind') == 'chat' and relayed.get('text') == 'relay me', \
            'the relayed frame must carry the original kind and text: %s' % relayed
        assert relayed.get('from') == 'alice', \
            'the server must overwrite from with the sender stream, got %s' % relayed.get('from')
        print('DATACHANNEL RELAY OK (chat relayed, from overwritten by the server)')
    finally:
        await alice.close()
        await bob.close()


async def run_close_stream(seed, http_port, secret, server_proc, wait_seconds):
    """Bound seats + /index/api/close_stream after the uplink MediaSource regist()'s.

    Publishes real audio (ToneTrack) so getMediaList can see alice and
    close_stream can find her. Asserts the transport disappears and
    MediaServer stays alive.
    """
    pc = RTCPeerConnection()
    tone = ToneTrack()
    try:
        seat_count = 2
        build_offer(pc, seat_count)
        # 照 late_publisher 的做法补挂真实音频并立即开闸：RtspMediaSource 的 ring
        # 只在首个 RTP 到达时创建，setSdp 只在 ring 存在时才 regist()——不发一包，
        # getMediaList 永远看不到 alice，close_stream 无从找起。
        # Attach a real audio track and open the gate right away (the
        # late_publisher recipe): the RtspMediaSource ring is created only when
        # the first RTP arrives and setSdp regist()s only once the ring exists,
        # so without a single packet getMediaList never sees alice and
        # close_stream has nothing to find.
        pc.addTrack(tone)
        tone.gate.set()
        offer = await pc.createOffer()
        await pc.setLocalDescription(offer)

        api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=alice&secret=%s'
               % (http_port, secret))
        answer = post_sdp(api, pc.localDescription.sdp)
        assert answer.get('code') == 0, 'sfu offer rejected: %s' % answer
        alice_id = answer['id']
        await pc.setRemoteDescription(RTCSessionDescription(sdp=answer['sdp'], type='answer'))

        deadline = time.time() + 45
        while pc.connectionState not in ('connected', 'completed'):
            if time.time() > deadline:
                raise AssertionError('DTLS did not complete, state=%s' % pc.connectionState)
            await asyncio.sleep(0.2)

        bind = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                         {'id': alice_id, 'seats': [
                             {'seat_id': '1', 'video_mid': '2', 'audio_mid': '3',
                              'rtp_id': seed, 'stream': seed},
                         ]})
        assert bind.get('code') == 0, 'bind failed: %s' % bind

        # Uplink regist() needs RTP after DTLS. directProxy=1 regist()s on the
        # first packet; directProxy=0 waits out wait_track_ready_ms because the
        # declared video m-line never sends a frame. The wait has to yield or
        # that timer never sees another frame.
        await wait_media_state(http_port, secret, 'alice', True, wait_seconds * 3)

        media = json.loads(urllib.request.urlopen(
            'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, secret),
            timeout=5).read())
        alice_src = next(d for d in media.get('data', []) if d.get('stream') == 'alice')
        close_api = (
            'http://127.0.0.1:%d/index/api/close_stream?schema=%s&vhost=%s'
            '&app=%s&stream=%s&force=1&secret=%s' % (
                http_port, alice_src['schema'], alice_src['vhost'],
                alice_src['app'], alice_src['stream'], secret))
        closed = json.loads(urllib.request.urlopen(close_api, timeout=5).read())
        assert closed.get('code') == 0, 'close_stream should succeed: %s' % closed

        info = None
        for _ in range(50):
            assert server_proc.poll() is None, 'MediaServer must stay alive during close_stream'
            info = post_json(
                'http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                {'id': alice_id, 'token': answer['token']})
            if info.get('code') != 0:
                break
            await asyncio.sleep(0.05)
        assert info is not None and info.get('code') != 0, \
            'after close_stream the transport must be gone: %s' % info
        assert server_proc.poll() is None, 'MediaServer must still be alive after close_stream'
        print('CLOSE STREAM PATH OK (bound seats cleared, process alive)')
    finally:
        await pc.close()


async def run_reconcile_source_switch(http_port, secret, rtsp_port, work, wait_seconds):
    """Reconcile-time source replacement must be logged exactly once (ticket 01).

    A Takeover necessarily replaces a Seat's MediaSource instance — the old
    transport's destruction destroys the old object, and the rejoining member
    registers a fresh one for the same MediaTuple — but reconcileSeatLocked
    used to do that substitution silently. This scenario replaces seat 2's
    source the same way (the old publisher dies, a new one appears) and locks
    down the log contract:

      - the replacement emits exactly one `[seat=N] reconcile source_switch`
        line, and the line names the Seat;
      - re-resolution to the same instance emits no such line;
      - a bare deregistration with no replacement emits no such line.

    Seat 2 is used so this scenario cannot collide with the seat-1 log lines
    the other scenarios in this file may produce.
    """
    log_file = work / 'server.log'
    needle = '[seat=2] reconcile source_switch'
    pusher = start_pusher(rtsp_port, 'repl', work)
    pc = RTCPeerConnection()
    try:
        # The publisher must be registered before the bind, so the bind
        # resolves the seat right away and the replacement below is the only
        # reconcile-time resolution change this scenario produces.
        await wait_media_state(http_port, secret, 'repl', True, 30)

        build_offer(pc, 2)
        offer = await pc.createOffer()
        await pc.setLocalDescription(offer)
        api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=viewer&secret=%s'
               % (http_port, secret))
        answer = post_sdp(api, pc.localDescription.sdp)
        assert answer.get('code') == 0, 'sfu offer rejected: %s' % answer
        await pc.setRemoteDescription(RTCSessionDescription(sdp=answer['sdp'], type='answer'))
        deadline = time.time() + 45
        while pc.connectionState not in ('connected', 'completed'):
            if time.time() > deadline:
                raise AssertionError('DTLS did not complete, state=%s' % pc.connectionState)
            await asyncio.sleep(0.2)

        table = [{'seat_id': '2', 'video_mid': '4', 'audio_mid': '5',
                  'rtp_id': 'repl', 'stream': 'repl'}]
        bind = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                         {'id': answer['id'], 'seats': table})
        assert bind.get('code') == 0, 'bind failed: %s' % bind
        seat = next(s for s in bind['seats'] if s['seat_id'] == '2')
        assert seat['resolved'] is True, 'seat 2 must resolve the live source at bind: %s' % seat
        assert count_log(log_file, needle) == 0, \
            'bind-time resolution must not log a reconcile source_switch'

        # (c) Deregistration alone: the seat drops its resolution cache, which
        # is not a source switch and must stay silent.
        stop_pusher(pusher)
        pusher = None
        await wait_media_state(http_port, secret, 'repl', False, 30)
        await asyncio.sleep(2)  # let the queued deregistration event be handled
        assert count_log(log_file, needle) == 0, \
            'a bare source deregistration must not log a reconcile source_switch'

        # (a) Replacement: a fresh publisher registers a fresh instance for
        # the same tuple. Exactly one line, naming seat 2.
        pusher = start_pusher(rtsp_port, 'repl', work)
        await wait_media_state(http_port, secret, 'repl', True, 30)
        deadline = time.time() + wait_seconds * 3
        while count_log(log_file, needle) < 1:
            if time.time() > deadline:
                raise AssertionError('no reconcile source_switch line for the replaced source')
            await asyncio.sleep(0.5)
        await asyncio.sleep(2)  # catch spurious extra lines
        assert count_log(log_file, needle) == 1, \
            'a replaced source must log exactly one reconcile source_switch, got %d' \
            % count_log(log_file, needle)
        assert count_log(log_file, 'reconcile source_switch rtp_id=repl') == 1, \
            'the line must name the seat and its rtp_id exactly once'

        # (b) Re-resolution to the same instance: the unchanged branch of a
        # whole-table rebind goes through reconcileSeatLocked again and must
        # stay silent.
        replay = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                           {'id': answer['id'], 'seats': table})
        assert replay.get('code') == 0, 'replay should succeed: %s' % replay
        await asyncio.sleep(1)
        assert count_log(log_file, needle) == 1, \
            're-resolving the same instance must not log a reconcile source_switch'
        print('RECONCILE SOURCE SWITCH LOG OK (one line on replacement, none otherwise)')
    finally:
        await pc.close()
        if pusher:
            stop_pusher(pusher)


async def run_sibling_record_stop(http_port, secret, rtsp_port, work, wait_seconds):
    """A sibling source's deregistration must not tear down a live seat (ticket 03).

    startRecord(hls) then stopRecord(hls) on the upstream stream is the
    deterministic way to kill one sibling source while the RTSP source stays
    registered: MultiMediaSourceMuxer::setupRecord drops only _hls, and the
    HlsMediaSource unregisters from its destructor, while the RTSP source
    keeps serving. The seat reconcile listener used to match
    kBroadcastMediaChanged by tuple only, so that HLS deregistration tore
    down readers still attached to the live RTSP source — the remote picture
    froze and resolved flipped to false. Assertions: resolved stays true
    across the sibling deregistration and the seat's packets keep growing.
    """
    pusher = start_pusher(rtsp_port, 'sibl', work)
    pc = RTCPeerConnection()
    try:
        # The publisher must be registered before the bind, so the bind
        # resolves the seat right away; the scenario is only about the
        # sibling lifecycle that follows.
        await wait_media_state(http_port, secret, 'sibl', True, 30)

        build_offer(pc, 2)
        offer = await pc.createOffer()
        await pc.setLocalDescription(offer)
        api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=siblviewer&secret=%s'
               % (http_port, secret))
        answer = post_sdp(api, pc.localDescription.sdp)
        assert answer.get('code') == 0, 'sfu offer rejected: %s' % answer
        await pc.setRemoteDescription(RTCSessionDescription(sdp=answer['sdp'], type='answer'))
        deadline = time.time() + 45
        while pc.connectionState not in ('connected', 'completed'):
            if time.time() > deadline:
                raise AssertionError('DTLS did not complete, state=%s' % pc.connectionState)
            await asyncio.sleep(0.2)

        bind = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                         {'id': answer['id'], 'seats': [
                             {'seat_id': '1', 'video_mid': '2', 'audio_mid': '3',
                              'rtp_id': 'sibl', 'stream': 'sibl'},
                         ]})
        assert bind.get('code') == 0, 'bind failed: %s' % bind

        async def seat_state():
            # token 是该 transport 的凭据；查询串里的 secret 不能代替它。
            # The token is this transport's credential; the secret in the query is not a substitute.
            info = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                             {'id': answer['id'], 'token': answer['token']})
            return next(s for s in info['seats'] if s['seat_id'] == '1')

        # 基线：兄弟源生命周期开始前，座位必须已解析且开始出包，否则后面的
        # 增长断言什么也证明不了。
        # Baseline: the seat must be resolved and flowing before the sibling
        # lifecycle starts, or the growth assertion below proves nothing.
        first = None
        deadline = time.time() + wait_seconds * 3
        while True:
            seat = await seat_state()
            assert seat['resolved'] is True, 'seat must resolve the live RTSP source: %s' % seat
            packets = seat['video'].get('packets')
            if packets:
                first = packets
                break
            if time.time() > deadline:
                raise AssertionError('no downlink packets before the sibling lifecycle')
            await asyncio.sleep(0.5)

        # 源实际登记的 vhost（enableVhost 关闭时一切并进 __default_vhost__）。
        # The vhost the sources actually registered under (enableVhost off
        # collapses everything into __default_vhost__).
        media = json.loads(urllib.request.urlopen(
            'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, secret),
            timeout=5).read())
        sibl = next(d for d in media.get('data', []) if d.get('stream') == 'sibl')
        # Recorder::type_hls == 0
        record_args = 'type=0&vhost=%s&app=%s&stream=sibl&secret=%s' % (
            sibl['vhost'], sibl['app'], secret)

        async def wait_schema(schema, present, timeout):
            deadline = time.time() + timeout
            while True:
                media = json.loads(urllib.request.urlopen(
                    'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, secret),
                    timeout=5).read())
                seen = any(d.get('schema') == schema and d.get('stream') == 'sibl'
                           for d in media.get('data', []))
                if seen == present:
                    return
                if time.time() > deadline:
                    raise AssertionError('the %s sibling of sibl did not become %s in time'
                                         % (schema, 'registered' if present else 'deregistered'))
                await asyncio.sleep(0.5)

        # startRecord 建 muxer 内的 HLS 兄弟源；首个切片写出时它 regist。
        # startRecord creates the HLS sibling inside the muxer; it registers
        # once the first segment is written.
        started = json.loads(urllib.request.urlopen(
            'http://127.0.0.1:%d/index/api/startRecord?%s' % (http_port, record_args),
            timeout=5).read())
        assert started.get('code') == 0, 'startRecord(hls) failed: %s' % started
        await wait_schema('hls', True, 30)

        # stopRecord 只拆 _hls：HLS 兄弟源注销而 RTSP 源仍注册——
        # “兄弟先死、RTSP 仍活”的确定路径。
        # stopRecord drops only _hls: the HLS sibling unregisters while the
        # RTSP source stays registered — the "sibling dies first, RTSP alive"
        # deterministic path.
        stopped = json.loads(urllib.request.urlopen(
            'http://127.0.0.1:%d/index/api/stopRecord?%s' % (http_port, record_args),
            timeout=5).read())
        assert stopped.get('code') == 0, 'stopRecord(hls) failed: %s' % stopped
        await wait_schema('hls', False, 30)

        # 让排队的注销事件落到 transport poller 上（与换源日志场景相同的
        # settle），然后守线：RTSP 源没死，座位必须保持 resolved。
        # Let the queued deregistration event land on the transport poller
        # (the same settle the reconcile log scenario uses), then hold the
        # line: the RTSP source never died, so the seat must stay resolved.
        await asyncio.sleep(2)
        seat = await seat_state()
        assert seat['resolved'] is True, (
            'a sibling (hls) deregistration must not clear the seat resolution '
            'while the RTSP source is still registered: %s' % seat)

        # reader 也不能被拆：packets 继续增长。
        # The readers must not have been dropped either: packets keep growing.
        deadline = time.time() + wait_seconds * 3
        while True:
            seat = await seat_state()
            assert seat['resolved'] is True, (
                'a sibling (hls) deregistration must not clear the seat resolution '
                'while the RTSP source is still registered: %s' % seat)
            packets = seat['video'].get('packets')
            if packets and packets > first:
                print('SIBLING RECORD STOP PATH OK (resolved stayed true, packets grew %s -> %s)'
                      % (first, packets))
                return
            if time.time() > deadline:
                raise AssertionError(
                    'downlink packets stopped growing after the sibling (hls) '
                    'deregistration: %s' % seat)
            await asyncio.sleep(0.5)
    finally:
        await pc.close()
        stop_pusher(pusher)


async def run_cross_vhost_deregistration(http_port, secret, rtsp_port, work, wait_seconds):
    """另一个 vhost 下同名流的注销不得拆掉本传输的座位（ticket 03）。

    enableVhost=1 时 MediaChanged 事件带的是事件自己的 tuple.vhost。座位监听器
    早先把 vhost 归一化条件写反了（「开启虚拟主机或为空」才折叠），两侧全被折叠成
    `__defaultVhost__`，过滤整体失效：另一个 vhost 下同名 app+stream 的注销被当成
    本传输那颗源之死，存活座位的读环被拆掉，画面冻结、resolved 变假。

    归一化条件改成与 MediaSource 构造同口径之后，只有「关闭虚拟主机或 vhost 为
    空」才折叠，`other` 的事件被挡在外面。

    搭法照兄弟源注销场景：先让推流器注册、座位绑上并开始出包，再在另一个 vhost 下
    起一路同名流并停掉它——确定性的「别人的源死了」事件。判据：座位 resolved 保持
    为真、包继续增长。enableVhost 只在本场景打开，结束时恢复，其余场景仍跑默认配置。
    """
    stream = 'vht'
    pusher = start_pusher(rtsp_port, stream, work)
    other_pusher = None
    pc = RTCPeerConnection()
    settings_api = 'http://127.0.0.1:%d/index/api/setServerConfig?secret=%s&general.enableVhost=' % (
        http_port, secret)
    try:
        await wait_media_state(http_port, secret, stream, True, 30)

        # 必须先开 vhost 再入会：transport 的 _media_info.vhost 在入会时算定，
        # 而 enableVhost=0 时源头已把一切折叠成默认 vhost，事件侧就没有可区分的东西。
        # Enable vhosts before joining: the transport's _media_info.vhost is fixed at join,
        # and with enableVhost=0 every source is already folded into the default vhost,
        # leaving nothing for the event side to tell apart.
        flipped = json.loads(urllib.request.urlopen(settings_api + '1', timeout=5).read())
        assert flipped.get('code') == 0 and flipped.get('changed') == 1, \
            'enableVhost could not be turned on: %s' % flipped

        build_offer(pc, 2)
        offer = await pc.createOffer()
        await pc.setLocalDescription(offer)
        api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=vhtviewer&secret=%s'
               % (http_port, secret))
        answer = post_sdp(api, pc.localDescription.sdp)
        assert answer.get('code') == 0, 'sfu offer rejected: %s' % answer
        await pc.setRemoteDescription(RTCSessionDescription(sdp=answer['sdp'], type='answer'))
        deadline = time.time() + 45
        while pc.connectionState not in ('connected', 'completed'):
            if time.time() > deadline:
                raise AssertionError('DTLS did not complete, state=%s' % pc.connectionState)
            await asyncio.sleep(0.2)

        bind = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_bind?secret=%s' % (http_port, secret),
                         {'id': answer['id'], 'seats': [
                             {'seat_id': '1', 'video_mid': '2', 'audio_mid': '3',
                              'rtp_id': stream, 'stream': stream},
                         ]})
        assert bind.get('code') == 0, 'bind failed: %s' % bind

        async def seat_state():
            # token 是该 transport 的凭据；查询串里的 secret 不能代替它。
            # The token is this transport's credential; the secret in the query is not a substitute.
            info = post_json('http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                             {'id': answer['id'], 'token': answer['token']})
            return next(s for s in info['seats'] if s['seat_id'] == '1')

        # 基线：座位必须已解析且开始出包，否则后面的增长断言什么也证明不了。
        # Baseline: the seat must be resolved and flowing, or the growth assertion proves nothing.
        first = None
        deadline = time.time() + wait_seconds * 3
        while True:
            seat = await seat_state()
            assert seat['resolved'] is True, 'seat must resolve the live RTSP source: %s' % seat
            packets = seat['video'].get('packets')
            if packets:
                first = packets
                break
            if time.time() > deadline:
                raise AssertionError('no downlink packets before the cross-vhost lifecycle')
            await asyncio.sleep(0.5)

        # 另一个 vhost 下同名 app+stream：注册后立刻停掉，注销事件就此发出。
        # A same-name app+stream under another vhost: start it and stop it right away so the
        # deregistration event fires.
        other_pusher = start_pusher(rtsp_port, stream, work, vhost='other')
        deadline = time.time() + 30
        while True:
            media = json.loads(urllib.request.urlopen(
                'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, secret),
                timeout=5).read())
            if any(d.get('stream') == stream and d.get('vhost') == 'other'
                   for d in media.get('data', [])):
                break
            if time.time() > deadline:
                raise AssertionError('the other-vhost source of %r did not register in time' % stream)
            await asyncio.sleep(0.5)
        stop_pusher(other_pusher)
        other_pusher = None
        deadline = time.time() + 30
        while True:
            media = json.loads(urllib.request.urlopen(
                'http://127.0.0.1:%d/index/api/getMediaList?secret=%s' % (http_port, secret),
                timeout=5).read())
            if not any(d.get('stream') == stream and d.get('vhost') == 'other'
                       for d in media.get('data', [])):
                break
            if time.time() > deadline:
                raise AssertionError('the other-vhost source of %r did not deregister in time' % stream)
            await asyncio.sleep(0.5)

        # 让排队的注销事件落到 transport poller 上，然后守线：本传输那颗源没死，
        # 座位必须保持 resolved、reader 不被拆。
        # Let the queued deregistration land on the transport poller, then hold the line: this
        # transport's source never died, so the seat stays resolved and keeps its reader.
        await asyncio.sleep(2)
        seat = await seat_state()
        assert seat['resolved'] is True, (
            'a deregistration under another vhost must not clear this seat: %s' % seat)

        deadline = time.time() + wait_seconds * 3
        while True:
            seat = await seat_state()
            assert seat['resolved'] is True, (
                'a deregistration under another vhost must not clear this seat: %s' % seat)
            packets = seat['video'].get('packets')
            if packets and packets > first:
                print('CROSS VHOST DEREGISTRATION OK (resolved stayed true, packets grew %s -> %s)'
                      % (first, packets))
                return
            if time.time() > deadline:
                raise AssertionError(
                    'downlink packets stopped growing after another vhost\'s deregistration: %s'
                    % seat)
            await asyncio.sleep(0.5)
    finally:
        if other_pusher:
            stop_pusher(other_pusher)
        await pc.close()
        stop_pusher(pusher)
        # 恢复默认配置，后面的场景继续按 enableVhost=0 跑。
        # Restore the default so later scenarios keep running with enableVhost=0.
        try:
            urllib.request.urlopen(settings_api + '0', timeout=5).read()
        except OSError:
            pass


async def run_simulcast_rejected(http_port, secret, proc, dtls_timeout):
    """simulcast offer：negotiate 仍成功，DTLS 完成后传输被拆且进程存活。

    覆盖 WebRtcSfuTransport::onStartWebRTC 的 is_simulcast → onShutdown → CHECK
    路径。HTTP 步必须仍返回 code 0（answer 镜像 rid）；拒绝发生在 DTLS 之后。

    aiortc 的 setLocalDescription 会剥掉 a=rid / a=simulcast，所以本地描述用原
    offer，POST 体用 munge 后的 SDP（ICE/fingerprint 与 createOffer 一致）。
    aiortc's setLocalDescription strips a=rid / a=simulcast, so the local
    description stays the raw offer while the POST body is the munged SDP
    (ICE/fingerprint still match createOffer).
    """
    pc = RTCPeerConnection()
    try:
        build_offer(pc, seat_count=1)
        offer = await pc.createOffer()
        munged = munge_simulcast_uplink_video(offer.sdp)
        assert 'a=simulcast:send q;h;f' in munged.replace('\r\n', '\n'), \
            'munge must inject simulcast onto the uplink video m-line'
        await pc.setLocalDescription(offer)

        api = ('http://127.0.0.1:%d/index/api/webrtc?type=sfu&app=room1&stream=sim&secret=%s'
               % (http_port, secret))
        answer = post_sdp(api, munged)
        assert answer.get('code') == 0, \
            'simulcast offer must still negotiate (rejection is post-DTLS): %s' % answer
        assert answer.get('id') and answer.get('token'), \
            'negotiate must return id+token: %s' % answer
        answer_sdp = answer.get('sdp', '').replace('\r\n', '\n')
        assert 'a=simulcast:' in answer_sdp and 'a=rid:' in answer_sdp, \
            'answer must mirror simulcast/rid so onStartWebRTC will reject: %s' % answer_sdp

        await pc.setRemoteDescription(RTCSessionDescription(sdp=answer['sdp'], type='answer'))

        # 等 DTLS 走到服务端 onStartWebRTC：可能先 briefly connected，再被 onShutdown 拆掉。
        # 判据锚在管理器：transport 从 webrtc_sfu_info 消失（与 bind 同形的 code != 0）。
        deadline = time.time() + dtls_timeout
        saw_connected = False
        while time.time() < deadline:
            if pc.connectionState in ('connected', 'completed'):
                saw_connected = True
            info = post_json(
                'http://127.0.0.1:%d/index/api/webrtc_sfu_info?secret=%s' % (http_port, secret),
                {'id': answer['id'], 'token': answer['token']})
            if info.get('code', 0) != 0:
                assert proc.poll() is None, \
                    'MediaServer exited after rejecting simulcast (rc=%s)' % proc.poll()
                print('simulcast rejected after DTLS: info code=%s msg=%s saw_connected=%s'
                      % (info.get('code'), info.get('msg'), saw_connected))
                print('SIMULCAST REJECTION OK')
                return
            await asyncio.sleep(0.2)

        raise AssertionError(
            'simulcast transport still queryable after %.1fs (connectionState=%s); '
            'expected onShutdown to remove it from the manager'
            % (dtls_timeout, pc.connectionState))
    finally:
        await pc.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--server', type=Path, required=True)
    parser.add_argument('--wait-seconds', type=int, default=10)
    parser.add_argument('--dtls-timeout', type=int, default=45)
    # rtsp.directProxy=0 让源走解复用：真正承载媒体的是 muxer 内那颗 RtspMediaSource，
    # 而不是 SFU transport 持有的 RtspMediaSourceImp。座位必须按 tuple 找到它。
    # directProxy=0 makes the source go through demultiplexing: the source that
    # actually carries media is the RtspMediaSource inside the muxer, not the
    # RtspMediaSourceImp held by the SFU transport. Seats must resolve it by tuple.
    parser.add_argument('--rtsp-direct-proxy', type=int, choices=(0, 1), default=1,
                        help='value of [rtsp] directProxy (0 = demux/transcode path)')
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
            'general': {'listen_ip': '127.0.0.1',
                        # 解复用模式下，源要等 muxer 内所有 track 就绪才注册；late publisher
                        # 场景里 bob 只推音频，而 SDP 声明的 video m-line 永远没有帧，于是
                        # MediaSink 卡满 wait_track_ready_ms（默认 10s）才放行。这不是座位
                        # 解析的问题，但默认值会把本用例拖到超时边界，故在本场景收窄它。
                        # In the demultiplexing path a source registers only once every track
                        # inside the muxer is ready. In the late-publisher scenario bob sends
                        # audio only, while the video m-line declared in the SDP never carries
                        # a frame, so MediaSink waits out wait_track_ready_ms (10s by default).
                        # That is unrelated to seat resolution, but the default drags this case
                        # to its timeout edge, so narrow it here.
                        'wait_track_ready_ms': '2000'},
            'rtc': {'port': str(rtc_port), 'tcpPort': str(rtc_port),
                    'externIP': '127.0.0.1'},
            'api': {'secret': secret},
            'http': {'port': str(http_port), 'sslport': '0', 'rootPath': str(work), 'maxReqSize': '131072'},
            'rtmp': {'port': '0', 'sslport': '0'},
            'rtsp': {'port': str(rtsp_port), 'sslport': '0',
                     'directProxy': str(args.rtsp_direct_proxy)},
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

        # 发布配置里的 hook 指向信令服务，本测试不启动它；留着会让 type=sfu 的入会
        # 以 connection refused 失败（同 test_webrtc_sfu.py 的情况）。
        # The shipped config's hooks point at the signaling service, which this test does not
        # run; leaving them set fails the type=sfu join with connection refused (same as
        # test_webrtc_sfu.py).
        if 'hook' not in cfg:
            cfg.add_section('hook')
        for key in list(cfg['hook'].keys()):
            if key != 'enable':
                cfg['hook'][key] = ''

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
            print('--- close_stream with bound seats ---')
            asyncio.run(run_close_stream('seed', http_port, secret, proc, args.wait_seconds))
            print('--- late publisher scenario ---')
            asyncio.run(run_late_publisher(http_port, secret, args.wait_seconds))
            print('--- datachannel relay scenario ---')
            asyncio.run(run_datachannel_relay(http_port, secret, args.wait_seconds))
            print('--- reconcile source-switch log scenario ---')
            asyncio.run(run_reconcile_source_switch(http_port, secret, rtsp_port, work, args.wait_seconds))
            print('--- sibling record stop scenario ---')
            asyncio.run(run_sibling_record_stop(http_port, secret, rtsp_port, work, args.wait_seconds))
            print('--- cross vhost deregistration scenario ---')
            asyncio.run(run_cross_vhost_deregistration(http_port, secret, rtsp_port, work, args.wait_seconds))
            print('--- simulcast rejection scenario ---')
            asyncio.run(run_simulcast_rejected(http_port, secret, proc, args.dtls_timeout))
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
