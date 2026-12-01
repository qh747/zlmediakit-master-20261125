#!/usr/bin/env python3
"""Browser seam test for the SFU conference front end (design.md section 9).

Drives www/webrtc_sfu/index.html in a real Chromium with fake camera and
microphone, against a real MediaServer and a real Signaling Service. This is the
first place the browser meets the whole stack, so it asserts the two things that
can only be observed there:

  1. a wrong room password stops on the join screen with the matching message;
  2. a correct one enters the meeting screen with exactly one local preview.

The page's own Layout handling (transceiver count and mid ordering) is asserted
through the offer the browser actually produces, because that is the contract the
signaling service lints and ADR 0005 says the browser is the authority on mid
assignment.

Usage: test_web_frontend.py --media-server <MediaServer binary> \
                            --signaling <signaling service binary>
"""
import argparse
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[2]

# Fixed credentials: the assertions name the exact strings the UI must show.
ROOM_ID = "e2e-room"
USER_ID = "e2e-user"
ROOM_PASSWORD = "e2e-pass"
WRONG_PASSWORD = "wrong-pass"

# Max peers 2 keeps the offer small: this test is about the browser seam, not
# about occupancy, which the Go suite already covers.
MAX_PEERS = 2

# Chromium's fake device flags. The camera and microphone are synthetic but the
# whole negotiation, ICE, DTLS and SRTP path is real.
CHROME_ARGS = [
    "--no-sandbox",
    "--disable-dev-shm-usage",
    "--use-fake-device-for-media-stream",
    "--use-fake-ui-for-media-stream",
    "--autoplay-policy=no-user-gesture-required",
]


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def wait_http(url, deadline_seconds=30):
    deadline = time.time() + deadline_seconds
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=1) as response:
                response.read()
                return True
        except OSError:
            time.sleep(0.1)
    return False


MEDIA_CONFIG = """[api]
apiDebug=1
secret=e2e
[http]
port={http_port}
sslport=0
[hook]
enable=1
timeoutSec=10
on_publish={hook}/hook/on_publish
on_stream_changed={hook}/hook/on_stream_changed
on_sfu_bind={hook}/hook/on_sfu_bind
[general]
enableVhost=0
maxStreamWaitMS=15000
[protocol]
enable_hls=0
enable_hls_fmp4=0
enable_mp4=0
enable_rtsp=1
enable_rtmp=1
enable_ts=0
enable_fmp4=0
enable_audio=1
[rtsp]
port={rtsp_port}
sslport=0
directProxy=1
[rtmp]
port={rtmp_port}
sslport=0
directProxy=1
[rtc]
port={rtc_port}
# externIP 必须显式给。不给时媒体面从本机网卡推导候选地址，在回环环境下会得出
# 1.0.0.127 这类无效地址（实测，见 tests/integration/test_web_frontend.py 的注释），
# 浏览器连不上，ICE 永远停在 new，页面表现为「入会成功但没有任何画面」。
# externIP must be set explicitly. Without it the media plane derives the candidate
# from a local interface and, on loopback, produces an invalid address such as
# 1.0.0.127 (measured). The browser cannot reach it, ICE stays in "new", and the page
# shows "joined successfully but nothing arrives".
externIP=127.0.0.1
"""


class Stack:
    """A real MediaServer plus a real Signaling Service, wired together."""

    def __init__(self, media_binary, signaling_binary, work):
        self.work = work
        self.media_port = free_port()
        self.rtsp_port = free_port()
        self.rtmp_port = free_port()
        self.rtc_port = free_port()
        self.signal_port = free_port()
        self.hook_base = "http://127.0.0.1:%d" % self.signal_port
        self.media_binary = media_binary
        self.signaling_binary = signaling_binary
        self.media = None
        self.signaling = None

    def __enter__(self):
        cfg = MEDIA_CONFIG.format(
            http_port=self.media_port,
            rtsp_port=self.rtsp_port,
            rtmp_port=self.rtmp_port,
            rtc_port=self.rtc_port,
            hook=self.hook_base,
        )
        cfg_path = self.work / "config.ini"
        cfg_path.write_text(cfg)

        media_log = open(self.work / "media.log", "w")
        self.media = subprocess.Popen(
            [self.media_binary, "-c", str(cfg_path), "-t", "2"],
            cwd=str(self.work), stdout=media_log, stderr=media_log)
        self._media_log = media_log

        if not wait_http("http://127.0.0.1:%d/index/api/getServerConfig?secret=e2e" % self.media_port):
            raise RuntimeError("MediaServer did not start; see %s" % (self.work / "media.log"))

        signal_log = open(self.work / "signaling.log", "w")
        self.signaling = subprocess.Popen(
            [
                self.signaling_binary,
                "-addr", "127.0.0.1:%d" % self.signal_port,
                "-zlm", "http://127.0.0.1:%d" % self.media_port,
                "-secret", "e2e",
                "-max_peers", str(MAX_PEERS),
                "-room_password", ROOM_PASSWORD,
                "-www", str(ROOT / "www" / "webrtc_sfu"),
            ],
            cwd=str(ROOT), stdout=signal_log, stderr=signal_log)
        self._signal_log = signal_log

        if not wait_http("http://127.0.0.1:%d/" % self.signal_port):
            raise RuntimeError("Signaling Service did not start; see %s" % (self.work / "signaling.log"))

        return self

    @property
    def page_url(self):
        return "http://127.0.0.1:%d/" % self.signal_port

    def __exit__(self, *exc):
        for proc in (self.signaling, self.media):
            if proc is None:
                continue
            proc.terminate()
            try:
                proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
        self._signal_log.close()
        self._media_log.close()
        return False

    def dump_logs(self):
        for name in ("media.log", "signaling.log"):
            path = self.work / name
            if path.exists():
                print("--- %s ---" % name, flush=True)
                print(path.read_text(errors="replace")[-8000:], flush=True)


async def fill_join_form(page, room, user, token):
    await page.fill("#join-room", room)
    await page.fill("#join-user", user)
    await page.fill("#join-token", token)


async def test_wrong_password_stays_on_join_screen(page, stack):
    """Assertion 1: a wrong password stops on the join screen with the matching text.

    The point is that it does *not* enter the meeting screen. A rejection that
    swapped screens and then bounced back would still be a bug the user sees as a
    flicker, so the meeting screen is asserted hidden, not merely left.
    """
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, ROOM_ID, USER_ID, WRONG_PASSWORD)
    await page.click("#join-submit")

    await page.wait_for_function(
        "() => document.querySelector('#join-status').textContent.includes('口令')",
        timeout=20000)
    status = await page.text_content("#join-status")
    assert "口令" in status, "expected a password message, got %r" % status

    assert await page.is_hidden("#meeting-screen"), \
        "a rejected join must not reveal the meeting screen"
    assert await page.is_visible("#join-screen"), \
        "a rejected join must stay on the join screen"

    # The token field is cleared on failure? Not asserted: the requirement does not
    # say so, and a test that pins unspecified behaviour makes the next change
    # harder for no gain.
    print("ok wrong password stays on the join screen with %r" % status, flush=True)


async def test_correct_password_enters_with_one_local_preview(page, stack):
    """Assertion 2: a correct password enters the meeting screen with exactly one
    local preview video element."""
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, ROOM_ID, USER_ID + "-2", ROOM_PASSWORD)
    await page.click("#join-submit")

    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    # The local preview is rendered before the offer, so its presence proves the
    # media capture path ran; one element proves it did not run twice.
    await page.wait_for_selector("#grid .tile[data-mid='local'] video", timeout=30000)

    local_tiles = await page.eval_on_selector_all(
        "#grid .tile[data-mid='local']", "els => els.length")
    assert local_tiles == 1, "expected exactly one local preview, got %d" % local_tiles

    local_videos = await page.eval_on_selector_all(
        "#grid .tile[data-mid='local'] video", "els => els.length")
    assert local_videos == 1, "expected exactly one local video element, got %d" % local_videos

    # A muted local preview is not optional: an unmuted one feeds the microphone back
    # into the speakers, which is the single most common way this page becomes
    # unusable.
    muted = await page.evaluate(
        "() => document.querySelector(\"#grid .tile[data-mid='local'] video\").muted")
    assert muted is True, "the local preview must be muted"

    # The room and user names in the top bar prove join_accept was applied, not just
    # that the screen was unhidden.
    room_shown = await page.text_content("#meeting-room-name")
    assert room_shown == ROOM_ID, "expected room %r, got %r" % (ROOM_ID, room_shown)

    # Exactly one negotiation for the whole meeting. This is the constraint the whole
    # design rests on: if the page ever renegotiates, a Seat swap stops being a
    # srcObject change and starts being a renegotiation, which the media plane cannot
    # do mid-conference.
    count = await page.evaluate("() => window.__sfuNegotiationCount")
    assert count == 1, "expected exactly 1 negotiation, got %r" % count

    # The offer the browser produced must carry the Layout's mids in order plus one
    # application m-line. The server lints this, so asserting it here names the
    # contract at the place it is created rather than at the place it is rejected.
    info = await page.evaluate("() => window.__sfuTrackInfo")
    assert info["offerMids"] == ["0", "1", "2", "3"], \
        "unexpected Layout mids: %r" % (info["offerMids"],)

    # A vacant Seat must not produce a tile at all. Seat tiles are keyed by seat_id,
    # never by mid, so this selector also asserts the key change.
    # A vacant Seat fires ontrack too; without the seat_update gate it produced tiles.
    visible_remote = await page.eval_on_selector_all(
        "#grid .tile[data-seat-id]", "els => els.length")
    assert visible_remote == 0, \
        "a vacant Seat must not show a tile, %d did" % visible_remote

    print("ok joined with exactly one muted local preview and one negotiation", flush=True)


async def test_no_media_permission_still_joins(page, stack):
    """The listen-only branch: with capture blocked the join must still complete.

    The ticket requires that a denied camera or microphone still admits the Member
    and says so, rather than failing the join. The page reports it in the top bar.
    """
    await page.context.clear_permissions()
    await page.add_init_script(
        "navigator.mediaDevices.getUserMedia = () => Promise.reject("
        "new DOMException('denied', 'NotAllowedError'));")
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, ROOM_ID, USER_ID + "-3", ROOM_PASSWORD)
    await page.click("#join-submit")

    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    fallback = await page.text_content("#meeting-fallback")
    assert "只听" in fallback or "不可用" in fallback, \
        "expected a listen-only notice, got %r" % fallback
    print("ok joined in listen-only mode with %r" % fallback.strip(), flush=True)


async def join_as(page, stack, user_id):
    """Navigate, fill, and submit. Returns once the meeting is fully negotiated.

    The meeting screen unhides as soon as join_accept arrives, before startMeeting has
    finished: capture and the offer happen after it. So waiting on the screen alone
    returns while the Layout may still be unset, and an assertion that reads Layout
    state races the capture. That is what produced a null seat id in an earlier
    revision of these tests.
    """
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, ROOM_ID, user_id, ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    # The offer is the last thing startMeeting does before waiting for the answer, so
    # the negotiation counter is the readiness signal that does not depend on media
    # flowing.
    await page.wait_for_function("() => window.__sfuNegotiationCount === 1", timeout=30000)


async def seat_tiles(page):
    """The remote tiles currently shown, as {seat_id: {name, has_picture}}.

    has_picture is whether a video element is visible, which is the page's own answer
    to "am I showing a picture or a placeholder" — asserting a computed style instead
    would test the CSS rather than the decision.
    """
    return await page.evaluate("""() => {
      const out = {};
      document.querySelectorAll('#grid .tile[data-seat-id]').forEach(t => {
        const v = t.querySelector('video');
        const ph = t.querySelector('.tile-placeholder');
        const name = t.querySelector('.tile-name');
        out[t.dataset.seatId] = {
          name: name ? name.textContent : null,
          has_picture: !!(v && !v.hidden),
          has_placeholder: !!(ph && !ph.hidden),
          hint: (t.querySelector('.tile-hint') || {}).textContent || '',
        };
      });
      return out;
    }""")


async def test_second_joiner_appears_on_first(page, stack, context, browser):
    """Assertion: after a second browser joins, the first gains one tile with the
    other's name, and before that other publishes it shows a placeholder, not a black
    box."""
    await join_as(page, stack, USER_ID + "-a")

    # Alone in the Room: no remote tile at all. This is the state a vacant Seat must
    # not pollute.
    tiles = await seat_tiles(page)
    assert tiles == {}, "solo member should have no remote tiles, got %r" % (tiles,)

    other_ctx = await browser.new_context()
    try:
        other = await other_ctx.new_page()
        await join_as(other, stack, USER_ID + "-b")

        # The first browser learns about the newcomer from seat_update, not from media.
        await page.wait_for_function(
            "() => document.querySelectorAll('#grid .tile[data-seat-id]').length === 1",
            timeout=20000)

        tiles = await seat_tiles(page)
        assert len(tiles) == 1, "expected 1 remote tile, got %r" % (tiles,)
        seat = list(tiles.values())[0]
        assert seat["name"] == USER_ID + "-b", \
            "expected the newcomer's name, got %r" % (seat["name"],)

        # A placeholder rather than a black box while the source has not registered or
        # no video has arrived. Either the hint says so or the placeholder is visible.
        assert seat["has_placeholder"] or seat["hint"] == "接入中", \
            "a member with no picture yet must show a placeholder, got %r" % (seat,)

        print("ok second joiner appears on the first with a placeholder", flush=True)

        # And symmetrically: the newcomer sees the first member.
        await other.wait_for_function(
            "() => document.querySelectorAll('#grid .tile[data-seat-id]').length === 1",
            timeout=20000)
        other_tiles = await seat_tiles(other)
        assert list(other_tiles.values())[0]["name"] == USER_ID + "-a", \
            "the newcomer should see the first member, got %r" % (other_tiles,)
        print("ok first member appears on the second", flush=True)
    finally:
        await other_ctx.close()


async def test_departure_removes_tile(page, stack, context, browser):
    """Assertion: when one side leaves, the other loses exactly that tile."""
    await join_as(page, stack, USER_ID + "-c")

    other_ctx = await browser.new_context()
    other = await other_ctx.new_page()
    await join_as(other, stack, USER_ID + "-d")

    await page.wait_for_function(
        "() => document.querySelectorAll('#grid .tile[data-seat-id]').length === 1",
        timeout=20000)

    # Close the second browser's context: the WebSocket dies without a leave frame,
    # which exercises the same cleanup path a crashed tab does.
    await other_ctx.close()

    await page.wait_for_function(
        "() => document.querySelectorAll('#grid .tile[data-seat-id]').length === 0",
        timeout=20000)
    tiles = await seat_tiles(page)
    assert tiles == {}, "expected no remote tiles after departure, got %r" % (tiles,)
    print("ok departure removes the tile", flush=True)


async def test_repeated_seat_update_is_idempotent(page, stack):
    """Assertion: the same seat_update twice must not duplicate tiles.

    seat_update is a whole-Room snapshot, and a duplicated delivery is possible (a
    takeover pushes a table, then the media plane's resolved flip pushes another).
    Rendering toward a target set rather than appending is what makes this safe, so it
    is asserted directly by replaying a frame through the page's own handler.
    """
    await join_as(page, stack, USER_ID + "-e")

    count = await page.evaluate("""() => {
      const seats = [{seat_id: '1', user_id: 'ghost', stream: 'ghost', resolved: false}];
      window.__sfuTestSeatUpdate(seats);
      const first = document.querySelectorAll('#grid .tile[data-seat-id]').length;
      window.__sfuTestSeatUpdate(seats);
      const second = document.querySelectorAll('#grid .tile[data-seat-id]').length;
      /* 同一份快照重放两次之后，占位与名字不应变化。 */
      const name = document.querySelector('#grid .tile[data-seat-id] .tile-name');
      return { first, second, name: name ? name.textContent : null };
    }""")
    assert count["first"] == 1, "replaying a seat_update should create one tile, got %r" % count
    assert count["second"] == 1, "a repeated seat_update must not duplicate tiles, got %r" % count
    assert count["name"] == "ghost", "expected the replay's name, got %r" % count["name"]
    print("ok repeated seat_update is idempotent", flush=True)


async def test_resolution_flip_toggles_placeholder(page, stack):
    """Assertion: a Seat going resolved then unresolved toggles between picture and
    placeholder, and never leaves a frozen frame behind.

    This one needs a picture to exist before it can assert one is cleared, so the
    remote stream is faked: the page's own camera is handed in as the downlink stream
    for that mid. Media delivery is not what is under test here — the placeholder
    decision is — and faking the stream is what makes the "frozen frame" branch
    observable at all in an environment where ICE cannot complete.
    """
    await join_as(page, stack, USER_ID + "-f")

    # 这个测试只测渲染，不测信令。断开 WebSocket 之后服务端不会再推真实的 seat_update
    # 把伪造的座位表覆盖掉——否则断言会与一个仍在运行的推送流竞争（实测 1/3 概率失败）。
    # This test covers rendering only, not signaling. Closing the WebSocket stops the
    # server from pushing real seat_updates over the fabricated table, which otherwise
    # races the assertion (measured: 1 in 3 runs failed).
    await page.evaluate("() => { if (window.__sfuTestDisconnect) window.__sfuTestDisconnect(); }")

    result = await page.evaluate("""async () => {
      /* 座位号不能写死：Locale 里只有「除本人外」的座位，本人那一号不存在。写死 1 时
         若本人正好坐 1 号，bySeat 里就没有这一项，断言会静默退化成对空窗格的检查
         （第一版正是如此）。从 Layout 取一个真实存在的下行座位。
         The seat number must not be hard-coded: a Layout only carries Seats other than
         the recipient's own, so "1" is absent whenever the recipient holds Seat 1. With
         a hard-coded 1 the bySeat entry is missing and the assertion silently degrades
         into checking an empty tile (the first version did exactly that). Take a real
         downlink Seat from the Layout. */
      const seatID = window.__sfuTestFirstDownlinkSeat();
      if (seatID === null) return { error: 'no downlink seat in Layout' };
      const tile = () => document.querySelector('#grid .tile[data-seat-id="' + seatID + '"]');
      const waitTile = async () => {
        for (let i = 0; i < 100; i++) {
          if (tile()) return true;
          await new Promise(r => setTimeout(r, 20));
        }
        return false;
      };

      /* 先建窗格，再挂流：挂流要落到已存在的窗格上，顺序反了 attachStreamToSeat
         会因为没有窗格而静默返回。
         Tile first, stream second: attaching needs an existing tile, and the reverse
         order makes attachStreamToSeat return silently. */
      window.__sfuTestSeatUpdate([{seat_id: seatID, user_id: 'dave', stream: 'dave', resolved: true}]);
      if (!await waitTile()) return { error: 'tile never appeared for seat ' + seatID };
      /* 不能假设此刻还没有流：ontrack 在入会协商时就已触发，空座位的下行 m-line 同样
         会给出 track，所以窗格可能已经有画面。本节只观察「有流时的两种 resolved」，
         「没流时的占位」由下面的 unresolved 分支覆盖。
         Do not assume there is no stream yet: ontrack fires during join negotiation for
         every downlink m-line, vacant or not, so the tile may already have a picture.
         This section observes both resolved states with a stream present; the
         no-stream placeholder is covered by the unresolved branch below. */
      const mid = window.__sfuTestSeatVideoMid(seatID);      /* 用 canvas 造一条一定有 video track 的流。不能指望 getUserMedia：无摄像头的
         环境里它可能返回没有视频轨的流，那样 hasVideo 为假，断言就测不到「有画面」
         这一侧。
         A canvas stream guarantees a video track. getUserMedia cannot be relied on: on a
         machine with no camera it can return a stream without a video track, which makes
         hasVideo false and leaves the "picture is shown" branch untested. */
      const canvas = document.createElement('canvas');
      canvas.width = 64; canvas.height = 48;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#3a7'; ctx.fillRect(0, 0, 64, 48);
      const cam = canvas.captureStream(5);
      window.__sfuTestRemoteStream(mid, cam);
      await new Promise(r => setTimeout(r, 300));

      const afterResolved = {
        video_hidden: tile().querySelector('video').hidden,
        placeholder_hidden: tile().querySelector('.tile-placeholder').hidden,
        hint: tile().querySelector('.tile-hint').textContent,
      };

      window.__sfuTestSeatUpdate([{seat_id: seatID, user_id: 'dave', stream: 'dave', resolved: false}]);
      await new Promise(r => setTimeout(r, 100));
      const afterUnresolved = {
        video_hidden: tile().querySelector('video').hidden,
        placeholder_hidden: tile().querySelector('.tile-placeholder').hidden,
        hint: tile().querySelector('.tile-hint').textContent,
      };
      return { seatID, mid, afterResolved, afterUnresolved };
    }""")

    assert result.get("error") is None, "test setup failed: %r" % (result,)
    assert result["mid"] is not None, \
        "the Layout must map seat %r to a video mid: %r" % (result["seatID"], result)
    # With a real video track attached, resolved must show the picture.
    assert result["afterResolved"]["video_hidden"] is False, \
        "a resolved Seat with a video track must show it, got %r" % (result,)
    assert result["afterResolved"]["placeholder_hidden"] is True, \
        "a resolved Seat must hide its placeholder, got %r" % (result,)
    assert result["afterResolved"]["hint"] == "", \
        "a resolved Seat must drop the connecting hint, got %r" % (result,)

    # Going unresolved must hide the video element, or the last frame freezes on
    # screen and looks like a stalled picture rather than a departure.
    assert result["afterUnresolved"]["video_hidden"] is True, \
        "an unresolved Seat must hide its video element, got %r" % (result,)
    assert result["afterUnresolved"]["placeholder_hidden"] is False, \
        "an unresolved Seat must show its placeholder, got %r" % (result,)
    assert result["afterUnresolved"]["hint"] == "接入中", \
        "an unresolved Seat must say it is connecting, got %r" % (result,)

    print("ok resolution flip toggles picture and placeholder", flush=True)


async def test_resolved_without_video_keeps_placeholder(page, stack):
    """Assertion: a resolved Seat whose stream has no video track keeps the placeholder
    and says it is waiting, rather than showing an empty element.

    This is the state a member sits in between "the media plane registered my source"
    and "my first video frame arrived", and also the state of a member publishing audio
    only. Rendering a black rectangle here is the failure mode ticket 05 names.
    """
    await join_as(page, stack, USER_ID + "-g")
    await page.evaluate("() => window.__sfuTestDisconnect()")

    result = await page.evaluate("""async () => {
      const seatID = window.__sfuTestFirstDownlinkSeat();
      if (seatID === null) return { error: 'no downlink seat in Layout' };
      const tile = () => document.querySelector('#grid .tile[data-seat-id="' + seatID + '"]');

      window.__sfuTestSeatUpdate([{seat_id: seatID, user_id: 'erin', stream: 'erin', resolved: true}]);
      for (let i = 0; i < 100 && !tile(); i++) await new Promise(r => setTimeout(r, 20));
      if (!tile()) return { error: 'tile never appeared' };

      /* 用一条只有音频轨的流冒充该座位的下行流：这正是「已注册但没有画面」的形状。
         Install a stream with only an audio track: that is exactly the shape of
         "registered but no picture to show". */
      const ac = new AudioContext();
      const dest = ac.createMediaStreamDestination();
      const osc = ac.createOscillator();
      osc.connect(dest);
      osc.start();
      window.__sfuTestRemoteStream(window.__sfuTestSeatVideoMid(seatID), dest.stream);
      await new Promise(r => setTimeout(r, 200));

      return {
        seatID,
        video_hidden: tile().querySelector('video').hidden,
        placeholder_hidden: tile().querySelector('.tile-placeholder').hidden,
        hint: tile().querySelector('.tile-hint').textContent,
      };
    }""")

    assert result.get("error") is None, "test setup failed: %r" % (result,)
    assert result["video_hidden"] is True, \
        "a stream with no video track must not show a video element, got %r" % (result,)
    assert result["placeholder_hidden"] is False, \
        "a resolved Seat with no picture must keep its placeholder, got %r" % (result,)
    assert result["hint"] == "等待画面", \
        "a resolved Seat with no picture must say it is waiting, got %r" % (result,)
    print("ok resolved without a video track keeps the placeholder", flush=True)


async def media_state(page):
    """The media controls as the page currently presents them."""
    return await page.evaluate("""() => {
      const sel = document.querySelector('#select-tier');
      const field = sel.closest('.meeting-field');
      const local = document.querySelector('#grid .tile[data-mid="local"]');
      const video = local ? local.querySelector('video') : null;
      const track = (video && video.srcObject) ? video.srcObject.getVideoTracks()[0] : null;
      return {
        tiers: [...sel.querySelectorAll('option')].map(o => o.value),
        tier: sel.value,
        tier_hidden: !!(field && field.hidden),
        mic_text: document.querySelector('#btn-mic .meeting-btn-text').textContent,
        mic_disabled: document.querySelector('#btn-mic').disabled,
        cam_text: document.querySelector('#btn-cam .meeting-btn-text').textContent,
        cam_disabled: document.querySelector('#btn-cam').disabled,
        local_video_hidden: video ? video.hidden : null,
        local_hint: local ? (local.querySelector('.tile-hint') || {}).textContent : null,
        local_muted_badge: !!(local && local.querySelector('.tile-badge.muted')),
        track_settings: track ? track.getSettings() : null,
        toast: (() => { const t = document.querySelector('#meeting-toast');
                        return t && !t.hidden ? t.textContent : ''; })(),
        negotiations: window.__sfuNegotiationCount,
      };
    }""")


async def test_mute_does_not_renegotiate(page, stack):
    """Assertion: mute toggles track.enabled only — no SDP, no track removal.

    If mute were implemented with removeTrack or by renegotiating, the negotiation count
    would grow and the whole seat-swap model would break. Asserting the count is the only
    way to see that from outside.
    """
    await join_as(page, stack, USER_ID + "-mic")
    before = await media_state(page)
    assert before["mic_disabled"] is False, "the fake device provides a microphone: %r" % (before,)
    assert before["local_muted_badge"] is False, "should start unmuted: %r" % (before,)

    await page.click("#btn-mic")
    await page.wait_for_function(
        "() => document.querySelector('#btn-mic').getAttribute('aria-pressed') === 'true'",
        timeout=5000)
    muted = await media_state(page)

    assert muted["mic_text"] == "已静音", "expected the muted label, got %r" % (muted,)
    assert muted["local_muted_badge"] is True, \
        "the local tile must show the mute badge, got %r" % (muted,)
    assert muted["negotiations"] == 1, \
        "muting must not renegotiate, got %r" % (muted,)

    # The track is still attached, just disabled. A removed track would make the uplink
    # m-line inactive, which is indistinguishable from a renegotiation at the media plane.
    still_attached = await page.evaluate("""() => {
      const v = document.querySelector('#grid .tile[data-mid="local"] video');
      const t = v.srcObject.getAudioTracks()[0];
      return { exists: !!t, enabled: t ? t.enabled : null };
    }""")
    assert still_attached["exists"] is True, "the audio track must stay attached: %r" % (still_attached,)
    assert still_attached["enabled"] is False, \
        "mute must disable the track, not remove it: %r" % (still_attached,)

    await page.click("#btn-mic")
    await page.wait_for_function(
        "() => document.querySelector('#btn-mic').getAttribute('aria-pressed') === 'false'",
        timeout=5000)
    unmuted = await media_state(page)
    assert unmuted["negotiations"] == 1, "unmuting must not renegotiate either: %r" % (unmuted,)
    print("ok mute toggles the track without renegotiating", flush=True)


async def test_camera_off_shows_placeholder(page, stack):
    """Assertion: camera off hides the video and shows the avatar placeholder, with no
    frozen frame and no renegotiation."""
    await join_as(page, stack, USER_ID + "-cam")
    before = await media_state(page)
    assert before["local_video_hidden"] is False, "expected a visible preview: %r" % (before,)

    await page.click("#btn-cam")
    await page.wait_for_function(
        "() => document.querySelector('#grid .tile[data-mid=\"local\"] video').hidden === true",
        timeout=15000)
    off = await media_state(page)

    assert off["local_video_hidden"] is True, \
        "camera off must hide the video element, got %r" % (off,)
    assert off["local_hint"] == "摄像头已关", \
        "camera off must say so under the avatar, got %r" % (off,)
    assert off["cam_text"] == "摄像头关", "expected the off label, got %r" % (off,)
    assert off["negotiations"] == 1, \
        "turning the camera off must not renegotiate, got %r" % (off,)

    # The placeholder carries the initials, which is what makes the tile identifiable
    # without a picture.
    placeholder = await page.evaluate("""() => {
      const p = document.querySelector('#grid .tile[data-mid="local"] .tile-placeholder');
      return { hidden: p.hidden, text: p.textContent };
    }""")
    assert placeholder["hidden"] is False, "the avatar must be visible: %r" % (placeholder,)
    assert placeholder["text"] != "", "the avatar must carry initials: %r" % (placeholder,)

    # 轨必须真的停掉，而不是只置 enabled=false。置 false 只是不再编码，设备仍被占用，
    # 且「关摄像头」的语义是释放设备；只置 false 的实现能通过上面所有界面断言（实测），
    # 因为关掉后 video 元素的 srcObject 本来就是空的。所以这里查的是页面的会话状态，
    # 不是 DOM。
    # The track must actually be stopped, not merely disabled. Disabling stops encoding but
    # keeps the device open, and "camera off" means releasing it; a disable-only
    # implementation passes every UI assertion above (measured) because the video element's
    # srcObject is empty once the camera is off anyway. So this inspects the page's session
    # state, not the DOM.
    tracks_off = await page.evaluate("""() => {
      const s = window.__sfuTestMediaState();
      return { camOn: s.camOn, videoTrack: s.videoTrack };
    }""")
    assert tracks_off["camOn"] is False, "camera must be off: %r" % (tracks_off,)
    assert tracks_off["videoTrack"] in (None, "ended"), \
        "camera off must stop (not just disable) the video track, got %r" % (tracks_off,)

    await page.click("#btn-cam")
    await page.wait_for_function(
        "() => document.querySelector('#grid .tile[data-mid=\"local\"] video').hidden === false",
        timeout=20000)
    back = await media_state(page)
    assert back["negotiations"] == 1, "re-opening the camera must not renegotiate: %r" % (back,)
    assert back["local_hint"] == "", "the hint must clear once the picture is back: %r" % (back,)
    print("ok camera off shows the avatar placeholder without renegotiating", flush=True)


async def test_tier_switch_delivers_the_tier(page, stack):
    """Assertion: switching tiers changes the delivered long edge and never renegotiates.

    The long edge is read from the live track's settings, which is what actually reaches
    the encoder — asserting the select's value would only prove the UI moved.
    """
    await join_as(page, stack, USER_ID + "-tier")
    state = await media_state(page)
    assert state["tiers"] == ["480", "720", "1080"], \
        "the fake device supports all three tiers: %r" % (state,)
    assert state["tier"] == "720", "the default tier is 720p: %r" % (state,)

    expected = {"480": 480, "720": 720, "1080": 1080}
    for tier in ("1080", "480", "720"):
        await page.select_option("#select-tier", tier)
        await page.wait_for_function(
            "t => document.querySelector('#select-tier').value === t && !document.querySelector('#select-tier').disabled",
            arg=tier, timeout=25000)
        await page.wait_for_function(
            """t => {
                 const v = document.querySelector('#grid .tile[data-mid="local"] video');
                 const tr = v && v.srcObject ? v.srcObject.getVideoTracks()[0] : null;
                 if (!tr) return false;
                 const s = tr.getSettings();
                 return s && Math.min(s.width, s.height) >= t * 0.9;
               }""",
            arg=expected[tier], timeout=25000)
        got = await media_state(page)
        settings = got["track_settings"]
        short_edge = min(settings["width"], settings["height"])
        assert short_edge >= expected[tier] * 0.9, \
            "tier %s must deliver at least %d short edge, got %r" % (tier, expected[tier], settings)
        assert got["negotiations"] == 1, \
            "switching to %s must not renegotiate, got %r" % (tier, got)
        print("ok tier %s delivers %dx%d without renegotiating"
              % (tier, settings["width"], settings["height"]), flush=True)

    # The old track must be stopped, or the camera indicator stays lit.
    stopped = await page.evaluate("""() => {
      const v = document.querySelector('#grid .tile[data-mid="local"] video');
      const tracks = v.srcObject.getVideoTracks();
      return { count: tracks.length, readyState: tracks[0] ? tracks[0].readyState : null };
    }""")
    assert stopped["count"] == 1, \
        "only the current video track may remain attached, got %r" % (stopped,)
    assert stopped["readyState"] == "live", \
        "the current track must be live, got %r" % (stopped,)
    print("ok the replaced track is gone and the current one is live", flush=True)


async def test_failed_tier_switch_keeps_the_old_tier(page, stack):
    """Assertion: a failed switch keeps the previous tier and says why.

    Failing silently is the dangerous case: the select would show 1080p while the stream
    is still 480p, and the user would believe they had switched.
    """
    await join_as(page, stack, USER_ID + "-tierfail")

    # Make exactly one acquisition fail, the way an occupied camera does. The rollback
    # re-acquires at 720p and must succeed, so the patch keys on the requested height: a
    # blanket rejection would also kill the rollback and leave the camera off, which is a
    # different (also correct) outcome that this assertion is not about.
    await page.evaluate("""() => {
      window.__sfuTestOriginalGetUserMedia = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
      navigator.mediaDevices.getUserMedia = function (constraints) {
        const wants1080 = constraints && constraints.video &&
                          constraints.video.height && constraints.video.height.ideal >= 1080;
        if (wants1080) {
          return Promise.reject(new DOMException('in use', 'NotReadableError'));
        }
        return window.__sfuTestOriginalGetUserMedia(constraints);
      };
    }""")

    await page.select_option("#select-tier", "1080")
    await page.wait_for_function(
        "() => { const t = document.querySelector('#meeting-toast'); return t && !t.hidden; }",
        timeout=15000)

    # 回滚是「停旧轨 → 重取原档位」，轨要过一会儿才回来。等它到位再断言，否则读到的是
    # 中间态（实测：只等 toast 会拿到一条已 ended 的轨，getSettings 里没有尺寸）。
    # The rollback is "stop old, re-acquire the old tier", so the track takes a moment to
    # return. Waiting for it avoids asserting on the intermediate state (measured: waiting
    # only for the toast read a track already ended, with no size in getSettings).
    await page.wait_for_function(
        """() => {
             const v = document.querySelector('#grid .tile[data-mid="local"] video');
             const tr = v && v.srcObject ? v.srcObject.getVideoTracks()[0] : null;
             if (!tr || tr.readyState !== 'live') return false;
             const s = tr.getSettings();
             return !!(s && s.height);
           }""",
        timeout=20000)
    state = await media_state(page)

    assert "占用" in state["toast"], \
        "the failure must name the reason, got %r" % (state["toast"],)
    assert state["tier"] == "720", \
        "a failed switch must keep the old tier in the select, got %r" % (state,)
    assert state["track_settings"]["height"] == 720, \
        "a failed switch must keep the old stream, got %r" % (state,)
    assert state["negotiations"] == 1, \
        "a failed switch must not renegotiate, got %r" % (state,)
    print("ok failed tier switch keeps the old tier and explains why", flush=True)


async def test_tier_options_are_pruned_by_capability(page, stack):
    """Assertion: a device that cannot do 1080p never offers it.

    The pruning runs off getCapabilities, which is patched here to mimic a 480p-only
    camera. Faking the capability rather than the device keeps the rest of the join path
    real, so the assertion is about the pruning decision and nothing else.
    """
    # 必须是裸语句，不能包成 "() => {...}"：add_init_script 只求值这个表达式，不会
    # 调用箭头函数，补丁于是静默不生效（实测：包上之后 getCapabilities 仍是原生实现）。
    # Bare statements, not "() => {...}": add_init_script only evaluates the expression
    # and never calls the arrow function, so the patch silently does nothing (measured:
    # wrapped, getCapabilities stayed native).
    await page.add_init_script("""
      (() => {
        /* 只保留 480 这一档：getCapabilities 报出的高度上界卡在 480，而实际取流仍按
           无约束进行（不影响别的断言）。
           Keep only the 480 tier: getCapabilities reports a 480 ceiling while acquisition
           stays unconstrained, so no other assertion is affected. */
        const original = MediaStreamTrack.prototype.getCapabilities;
        Object.defineProperty(MediaStreamTrack.prototype, 'getCapabilities', {
          configurable: true, writable: true,
          value: function () {
            const caps = original.call(this);
            if (this.kind === 'video' && caps && caps.height) {
              caps.height = { max: 480, min: caps.height.min };
            }
            return caps;
          }
        });
      })();
    """)
    await join_as(page, stack, USER_ID + "-prune")
    state = await media_state(page)

    assert state["tiers"] == ["480"], \
        "a 480p-only camera must offer only 480p, got %r" % (state,)
    assert state["tier"] == "480", \
        "with only 480p available the default must fall back to it, got %r" % (state,)
    assert state["tier_hidden"] is False, "the control stays visible: %r" % (state,)
    print("ok tier options are pruned to the device capability", flush=True)


async def test_listen_only_hides_media_controls(page, stack):
    """Assertion: with no video track there are no tiers and no camera button.

    Listen-only is a supported mode, so the controls must degrade rather than pretend:
    an empty tier select or a camera button that does nothing is worse than no control.
    """
    await page.context.clear_permissions()
    await page.add_init_script(
        "navigator.mediaDevices.getUserMedia = () => Promise.reject("
        "new DOMException('denied', 'NotAllowedError'));")
    await join_as(page, stack, USER_ID + "-listen")
    state = await media_state(page)

    assert state["tier_hidden"] is True, \
        "no video track means no tier control, got %r" % (state,)
    assert state["cam_disabled"] is True, \
        "no video track means the camera button is disabled, got %r" % (state,)
    assert state["mic_disabled"] is True, \
        "no audio track means the mic button is disabled, got %r" % (state,)
    print("ok listen-only hides the tier control and disables the device buttons", flush=True)


async def layout_view(page):
    """The view shape the renderer currently has."""
    return await page.evaluate("() => window.__sfuTestView()")


async def seed_seats(page, seat_ids):
    """Fabricate occupied Seats through the real seat_update path.

    The grid geometry and pinning are pure client logic; what matters here is that the
    renderer builds one tile per occupied Seat. Fabricating the snapshot is the only way to
    reach 5+ tiles, since a real room would need that many browsers.

    The WebSocket is detached first: the server keeps pushing its own seat_update, and a
    push landing between the fabricate and the assertion silently restores the real (nearly
    empty) room. Measured — without this the pin assertions failed one round-trip later.
    """
    await page.evaluate("() => { if (window.__sfuTestDisconnect) window.__sfuTestDisconnect(); }")
    seats = [{"seat_id": sid, "user_id": "u" + sid, "resolved": False} for sid in seat_ids]
    await page.evaluate("s => window.__sfuTestSeatUpdate(s)", seats)
    await page.wait_for_function(
        "n => document.querySelectorAll('.tile[data-seat-id]').length >= n",
        arg=len(seat_ids), timeout=5000)


async def test_grid_columns_follow_the_occupancy_rule(page, stack):
    """Assertion: the grid's column count matches the ticket's table at every occupancy.

    Measured from the inline grid-template-columns the renderer writes, because that is what
    actually decides the layout — asserting columnsFor() alone would only re-test the pure
    function the unit suite already covers.
    """
    await join_as(page, stack, USER_ID + "-grid")

    # 本地预览本身算一个可见窗格，所以远端座位数取「目标人数 - 1」。
    # The local preview is itself a visible tile, so take (target - 1) remote Seats.
    cases = [
        (1, 1),  # only the local preview
        (2, 2),
        (4, 2),
        (6, 3),
        (9, 3),
    ]

    for total, expected_columns in cases:
        remote = ["%d" % (100 + i) for i in range(total - 1)]
        # 座位表是整房快照，重放会覆盖上一轮，所以每轮直接给全量。
        # The snapshot is whole-room, so replaying replaces the previous round.
        await seed_seats(page, remote)
        view = await layout_view(page)
        assert len(view["order"]) == total, \
            "%d people should yield %d tiles, got %r" % (total, total, view)
        assert view["columns"] == "repeat(%d, minmax(0px, 1fr))" % expected_columns, \
            "%d people need %d columns, got %r" % (total, expected_columns, view["columns"])
        assert view["gridHidden"] is False, "unpinned means the plain grid: %r" % (view,)
        assert view["stageViewHidden"] is True, \
            "unpinned must not show a strip, got %r" % (view,)
        print("ok %d people use %d columns" % (total, expected_columns), flush=True)


async def test_clicking_a_grid_tile_pins_it(page, stack):
    """Assertion: clicking a grid tile puts it on the stage and the rest in the strip."""
    await join_as(page, stack, USER_ID + "-pin")
    await seed_seats(page, ["201", "202"])
    before = await layout_view(page)
    assert before["pinned"] is None, "nothing is pinned at start: %r" % (before,)

    clicked = await page.evaluate("() => window.__sfuTestClickTile('201')")
    assert clicked is True, "the tile must exist to be clicked"
    after = await layout_view(page)

    assert after["pinned"] == "201", "the clicked tile becomes pinned: %r" % (after,)
    assert after["stageIDs"] == ["201"], "the stage holds just it: %r" % (after,)
    assert sorted(after["stripIDs"]) == ["202", "local"], \
        "everyone else goes to the strip: %r" % (after,)
    assert after["gridHidden"] is True, "pinned hides the grid: %r" % (after,)
    assert after["stageViewHidden"] is False, "pinned shows the stage view: %r" % (after,)
    count = await page.evaluate("() => window.__sfuNegotiationCount")
    assert count == 1, "pinning must not renegotiate, got %r" % (count,)
    print("ok clicking a grid tile pins it", flush=True)


async def test_clicking_the_stage_unpins(page, stack):
    """Assertion: clicking the stage returns to the plain grid."""
    await join_as(page, stack, USER_ID + "-unpin")
    await seed_seats(page, ["301", "302"])
    await page.evaluate("() => window.__sfuTestClickTile('301')")
    pinned = await layout_view(page)
    assert pinned["stageIDs"] == ["301"], "precondition: pinned on 301: %r" % (pinned,)

    await page.evaluate("() => window.__sfuTestClickTile('301')")
    after = await layout_view(page)

    assert after["pinned"] is None, "clicking the stage unpins: %r" % (after,)
    assert after["gridHidden"] is False, "the plain grid is back: %r" % (after,)
    assert after["stageViewHidden"] is True, "the stage view is gone: %r" % (after,)
    assert sorted(after["gridIDs"]) == ["301", "302", "local"], \
        "everyone is back in the grid: %r" % (after,)
    assert after["stripIDs"] == [], "no strip when unpinned: %r" % (after,)

    count = await page.evaluate("() => window.__sfuNegotiationCount")
    assert count == 1, "unpinning must not renegotiate, got %r" % (count,)
    print("ok clicking the stage unpins back to the grid", flush=True)


async def test_clicking_a_strip_tile_swaps_the_stage(page, stack):
    """Assertion: clicking a strip tile swaps the stage; the old stage returns to the strip."""
    await join_as(page, stack, USER_ID + "-swap")
    await seed_seats(page, ["401", "402"])
    await page.evaluate("() => window.__sfuTestClickTile('401')")
    first = await layout_view(page)
    assert first["stageIDs"] == ["401"], "precondition: 401 on the stage: %r" % (first,)

    await page.evaluate("() => window.__sfuTestClickTile('402')")
    after = await layout_view(page)

    assert after["pinned"] == "402", "the strip tile takes the stage: %r" % (after,)
    assert after["stageIDs"] == ["402"], "the stage holds just it: %r" % (after,)
    assert "401" in after["stripIDs"], \
        "the previous stage returns to the strip: %r" % (after,)
    assert sorted(after["stripIDs"]) == ["401", "local"], \
        "the strip keeps everyone but the new stage: %r" % (after,)

    count = await page.evaluate("() => window.__sfuNegotiationCount")
    assert count == 1, "swapping must not renegotiate, got %r" % (count,)
    print("ok clicking a strip tile swaps the stage", flush=True)


async def test_pinned_member_leaving_restores_the_grid(page, stack):
    """Assertion: when the pinned person leaves, the view falls back to a plain grid.

    Leaving a stage holder is the case that would otherwise strand an empty stage: the pin
    state outlives the tile, so the renderer has to notice the identity is gone.
    """
    await join_as(page, stack, USER_ID + "-leave")
    await seed_seats(page, ["501", "502"])
    await page.evaluate("() => window.__sfuTestClickTile('501')")
    pinned = await layout_view(page)
    assert pinned["stageIDs"] == ["501"], "precondition: 501 on the stage: %r" % (pinned,)

    # 整房快照里去掉 501，等价于那个人离开。
    # Drop 501 from the whole-room snapshot: equivalent to that person leaving.
    await seed_seats(page, ["502"])
    await page.wait_for_function(
        "() => window.__sfuTestView().pinned === null", timeout=5000)
    after = await layout_view(page)

    assert after["pinned"] is None, "a departed stage holder cannot stay pinned: %r" % (after,)
    assert after["gridHidden"] is False, "the grid comes back: %r" % (after,)
    assert after["stageViewHidden"] is True, "no empty stage is left: %r" % (after,)
    assert sorted(after["gridIDs"]) == ["502", "local"], \
        "the survivors are in the grid: %r" % (after,)
    print("ok a departed pinned member restores the grid", flush=True)


async def test_pin_survives_a_resize_without_collapsing(page, stack):
    """Assertion: neither the stage nor a grid tile collapses to zero height on resize.

    The height chain is the classic failure here: a flex/grid level with auto height makes
    every descendant's fraction resolve to zero. Asserting non-zero heights at two viewport
    sizes is the only way to catch it from outside.
    """
    await join_as(page, stack, USER_ID + "-resize")
    await seed_seats(page, ["601", "602"])

    for width, height in ((1280, 720), (640, 480)):
        await page.set_viewport_size({"width": width, "height": height})
        await page.wait_for_timeout(120)

        # 网格态
        # Unpinned.
        box = await page.evaluate("""() => {
          const el = document.querySelector('#grid .tile');
          const b = el.getBoundingClientRect();
          return {w: Math.round(b.width), h: Math.round(b.height)};
        }""")
        assert box["w"] > 0 and box["h"] > 0, \
            "a grid tile collapsed at %dx%d: %r" % (width, height, box)

        # pin 态
        # Pinned.
        await page.evaluate("() => window.__sfuTestClickTile('601')")
        await page.wait_for_timeout(120)
        pinned = await page.evaluate("""() => {
          const stage = document.querySelector('#stage .tile');
          const strip = document.querySelector('#strip .tile');
          const s = stage.getBoundingClientRect();
          const t = strip ? strip.getBoundingClientRect() : null;
          return {stage: {w: Math.round(s.width), h: Math.round(s.height)},
                  strip: t ? {w: Math.round(t.width), h: Math.round(t.height)} : null};
        }""")
        assert pinned["stage"]["w"] > 0 and pinned["stage"]["h"] > 0, \
            "the stage collapsed at %dx%d: %r" % (width, height, pinned)
        if pinned["strip"]:
            assert pinned["strip"]["w"] > 0 and pinned["strip"]["h"] > 0, \
                "a strip tile collapsed at %dx%d: %r" % (width, height, pinned)

        await page.evaluate("() => window.__sfuTestClickTile('601')")
        print("ok no collapse at %dx%d" % (width, height), flush=True)


async def test_pinning_keeps_the_same_element_and_stream(page, stack):
    """Assertion: pinning moves the tile, it does not rebuild it.

    Rebuilding would drop the attached MediaStream and the playback position, so a pinned
    participant would go black until the next ontrack — which never comes for an already
    negotiated transceiver. Marking the element and the stream before pinning, then checking
    both survive, is the only way to see the difference from outside; every other pin
    assertion passes on a rebuilt element too (measured).
    """
    await join_as(page, stack, USER_ID + "-move")
    await seed_seats(page, ["701", "702"])

    # 给窗格挂一条可识别的流并打上元素标记。
    # Attach a recognisable stream to the tile and mark the element.
    await page.evaluate("""() => {
      const el = document.querySelector('.tile[data-seat-id="701"]');
      el.dataset.testMarker = 'original';
      el.querySelector('video').srcObject = new MediaStream();  // 空流，只验同一性
      el.querySelector('video').dataset.testMarker = 'original-video';
    }""")

    await page.evaluate("() => window.__sfuTestClickTile('701')")
    survived = await page.evaluate("""() => {
      const el = document.querySelector('#stage .tile[data-seat-id="701"]');
      if (!el) return { error: 'the pinned tile is not on the stage' };
      const video = el.querySelector('video');
      return {
        tileMarker: el.dataset.testMarker || null,
        videoMarker: video ? (video.dataset.testMarker || null) : null,
        hasStream: !!(video && video.srcObject),
      };
    }""")

    assert survived.get("error") is None, "test setup failed: %r" % (survived,)
    assert survived["tileMarker"] == "original", \
        "the pinned tile must be the same element, got %r" % (survived,)
    assert survived["videoMarker"] == "original-video", \
        "the video element must not be rebuilt, got %r" % (survived,)
    assert survived["hasStream"] is True, \
        "the attached stream must survive pinning, got %r" % (survived,)
    print("ok pinning moves the tile and keeps its stream", flush=True)


async def chat_state(page):
    """The chat panel as the page currently presents it."""
    return await page.evaluate("() => window.__sfuTestChat()")


async def test_chat_panel_starts_closed_and_opens_on_click(page, stack):
    """Assertion: the panel is closed by default, the button opens it, closing collapses it.

    Also asserts the title carries the room name and no unread prefix at admission, which is
    the baseline the unread assertions depend on.
    """
    await join_as(page, stack, USER_ID + "-chat")
    state = await chat_state(page)

    assert state["open"] == "closed", "the panel must start closed: %r" % (state,)
    assert state["panelOpen"] is False, "no .open class at start: %r" % (state,)
    assert state["dotHidden"] is True, "no dot at start: %r" % (state,)
    assert state["title"] == "e2e-room - 会议", \
        "the title carries the room and no prefix: %r" % (state,)

    await page.click("#btn-chat")
    opened = await chat_state(page)
    assert opened["open"] == "open", "clicking the button opens it: %r" % (opened,)
    assert opened["panelOpen"] is True, "the .open class is applied: %r" % (opened,)

    # 再点一次收起（票面：再点或关闭按钮收起）
    # Clicking again collapses it (the ticket: toggling or the close button).
    await page.click("#btn-chat")
    closed = await chat_state(page)
    assert closed["open"] == "closed", "clicking again collapses it: %r" % (closed,)

    # 关闭按钮那条路径
    # The close-button path.
    await page.click("#btn-chat")
    await page.click("#btn-chat-close")
    viaButton = await chat_state(page)
    assert viaButton["open"] == "closed", \
        "the close button collapses it too: %r" % (viaButton,)
    print("ok the chat panel starts closed and toggles on click", flush=True)


async def test_message_while_closed_sets_dot_and_title_prefix(page, stack):
    """Assertion: a message arriving with the panel closed shows the dot and the title prefix,
    with no count."""
    await join_as(page, stack, USER_ID + "-dot")
    await page.evaluate(
        "() => window.__sfuTestReceiveChat({kind:'chat', from:'alice', text:'ping'})")
    state = await chat_state(page)

    assert state["unread"] is True, "a message on a closed panel is unread: %r" % (state,)
    assert state["dotHidden"] is False, "the dot must appear: %r" % (state,)
    assert state["title"] == "● e2e-room - 会议", \
        "the title gains the prefix: %r" % (state,)
    assert "1" not in state["title"], "the prefix carries no count: %r" % (state,)
    assert state["open"] == "closed", "receiving must not open the panel: %r" % (state,)

    # 再来两条也只给一个点、一个前缀，不带数字。
    # Two more still yield one dot and one prefix, with no number.
    await page.evaluate(
        "() => window.__sfuTestReceiveChat({kind:'chat', from:'alice', text:'ping again'})")
    await page.evaluate(
        "() => window.__sfuTestReceiveChat({kind:'chat', from:'bob', text:'third'})")
    three = await chat_state(page)
    assert three["title"] == "● e2e-room - 会议", \
        "three unread still show no count: %r" % (three,)
    assert len(three["messages"]) == 3, "every message is listed: %r" % (three,)
    print("ok a message on a closed panel sets the dot and prefix", flush=True)


async def test_opening_the_panel_clears_the_dot_and_prefix(page, stack):
    """Assertion: opening a focused panel clears both at once."""
    await join_as(page, stack, USER_ID + "-clear")
    await page.evaluate(
        "() => window.__sfuTestReceiveChat({kind:'chat', from:'alice', text:'hi'})")
    before = await chat_state(page)
    assert before["unread"] is True, "precondition: unread: %r" % (before,)

    await page.click("#btn-chat")
    after = await chat_state(page)

    assert after["unread"] is False, "opening clears unread: %r" % (after,)
    assert after["dotHidden"] is True, "the dot goes away: %r" % (after,)
    assert after["title"] == "e2e-room - 会议", "the prefix goes away: %r" % (after,)
    print("ok opening the panel clears the dot and prefix", flush=True)


async def test_message_text_and_sender_are_rendered(page, stack):
    """Assertion: the text and the server-supplied sender both appear, verbatim."""
    await join_as(page, stack, USER_ID + "-text")

    # 带换行与特殊字符的文本必须原样显示，不能被当 HTML 解析。
    # Text with newlines and special characters must appear verbatim, never parsed as HTML.
    await page.evaluate("""() => window.__sfuTestReceiveChat({
      kind: 'chat', from: 'bob', text: 'a\\nb <script>x</script> & done'
    })""")
    await page.click("#btn-chat")
    state = await chat_state(page)

    assert len(state["messages"]) == 1, "exactly one message: %r" % (state,)
    message = state["messages"][0]
    assert message["who"] == "bob", "the sender comes from the envelope: %r" % (message,)
    assert message["text"] == "a\nb <script>x</script> & done", \
        "the text must be verbatim and not parsed as HTML: %r" % (message,)
    assert message["self"] is False, "a received message is not self: %r" % (message,)
    print("ok the message text and sender are rendered verbatim", flush=True)


async def test_an_open_panel_on_a_blurred_window_still_counts_as_unread(page, stack):
    """Assertion: an open panel does not make a message read while the window is unfocused."""
    await join_as(page, stack, USER_ID + "-blur")
    await page.click("#btn-chat")
    await page.evaluate("() => window.__sfuTestSetFocus(false)")

    await page.evaluate(
        "() => window.__sfuTestReceiveChat({kind:'chat', from:'alice', text:'while away'})")
    state = await chat_state(page)

    assert state["open"] == "open", "the panel is still open: %r" % (state,)
    assert state["unread"] is True, \
        "an open but unfocused panel must not swallow the message: %r" % (state,)
    assert state["dotHidden"] is False, "the dot appears: %r" % (state,)
    assert state["title"] == "● e2e-room - 会议", "the prefix appears: %r" % (state,)

    # 切回前台就清掉（票面第 10 条）
    # Coming back to the foreground clears both (ticket item 10).
    await page.evaluate("() => window.__sfuTestSetFocus(true)")
    after = await chat_state(page)
    assert after["unread"] is False, "regaining focus clears it: %r" % (after,)
    assert after["dotHidden"] is True, "the dot goes away: %r" % (after,)
    assert after["title"] == "e2e-room - 会议", "the prefix goes away: %r" % (after,)
    print("ok an open but blurred panel still counts as unread", flush=True)


async def test_blank_message_is_not_sent(page, stack):
    """Assertion: blank input sends nothing and adds no bubble."""
    await join_as(page, stack, USER_ID + "-blank")
    await page.click("#btn-chat")

    for text in ("", "   ", "\n\t"):
        await page.fill("#chat-input", text)
        await page.click("#btn-chat-send")
    state = await chat_state(page)

    assert state["messages"] == [], "blank input must add nothing: %r" % (state,)
    print("ok a blank message is not sent", flush=True)


async def test_the_send_button_explains_an_unready_channel(page, stack):
    """Assertion: with the data channel not open, sending says so instead of dropping silently.

    The channel is still 'connecting' here because ICE cannot complete in the sandbox (see
    section 9 of the design doc) — which makes this the natural environment for the check.
    """
    await join_as(page, stack, USER_ID + "-unready")
    await page.click("#btn-chat")
    await page.fill("#chat-input", "does this go anywhere")

    state = await chat_state(page)
    # 前置：通道确实还没打开，否则这条断言测的不是它。
    # Precondition: the channel really is not open, or this asserts something else.
    assert state["channelState"] != "open", \
        "precondition: the channel is not open yet, got %r" % (state,)

    await page.click("#btn-chat-send")
    toast = await page.evaluate("""() => {
      const t = document.querySelector('#meeting-toast');
      return t && !t.hidden ? t.textContent : '';
    }""")
    after = await chat_state(page)

    assert "未发送" in toast, "the failure must be visible, got %r" % (toast,)
    assert after["messages"] == [], "nothing is listed as sent: %r" % (after,)
    assert await page.input_value("#chat-input") == "does this go anywhere", \
        "the text must survive so the user can retry"
    print("ok an unready channel is reported rather than dropping silently", flush=True)


async def test_a_malformed_frame_is_dropped_without_breaking_the_ui(page, stack):
    """Assertion: bad frames are discarded and light no dot.

    A dropped frame must not mark unread, or the user opens the panel to find nothing.
    """
    await join_as(page, stack, USER_ID + "-bad")
    baseline = await chat_state(page)

    frames = [
        "not json",
        "{}",
        '{"kind":"state","from":"a","audio_muted":true,"video_muted":false}',
        '{"kind":"chat","from":"a"}',
        '{"kind":"chat","from":"a","text":""}',
        '{"kind":"chat","text":"no sender"}',
    ]
    for frame in frames:
        await page.evaluate("f => window.__sfuTestReceiveChat(f)", frame)

    # 超长消息单独一条：票面要求它被丢弃且界面不崩。
    # The oversized one separately: the ticket requires it dropped without breaking the UI.
    huge = "x" * 5000
    await page.evaluate("t => window.__sfuTestReceiveChat({kind:'chat', from:'a', text:t})", huge)

    after = await chat_state(page)
    assert after["messages"] == [], "every bad frame must be dropped: %r" % (after,)
    assert after["unread"] == baseline["unread"], \
        "a dropped frame must not light the dot: %r" % (after,)
    assert after["title"] == baseline["title"], \
        "a dropped frame must not touch the title: %r" % (after,)
    print("ok malformed and oversized frames are dropped without breaking the UI", flush=True)


async def test_enter_sends_and_shift_enter_breaks_the_line(page, stack):
    """Assertion: Enter sends, Shift+Enter inserts a newline instead of sending."""
    await join_as(page, stack, USER_ID + "-enter")
    await page.click("#btn-chat")
    await page.fill("#chat-input", "")
    await page.focus("#chat-input")

    await page.keyboard.type("line1")
    await page.keyboard.down("Shift")
    await page.keyboard.press("Enter")
    await page.keyboard.up("Shift")
    await page.keyboard.type("line2")

    # Shift+Enter 必须留在输入框里，而不是发出去。
    # Shift+Enter must stay in the box rather than send.
    assert await page.input_value("#chat-input") == "line1\nline2", \
        "Shift+Enter must insert a newline, got %r" % (await page.input_value("#chat-input"),)
    assert (await chat_state(page))["messages"] == [], \
        "Shift+Enter must not send"

    # 单按 Enter 发送。通道没开，所以结果是一个提示而不是气泡；输入框清空与否取决于
    # 通道状态，所以这里只断言「没有变成两行」这个反向特征消失。
    # A plain Enter sends. The channel is not open, so the result is a notice rather than a
    # bubble; whether the box clears depends on the channel state, so this only asserts the
    # newline case no longer happens.
    await page.keyboard.press("Enter")
    toast = await page.evaluate("""() => {
      const t = document.querySelector('#meeting-toast');
      return t && !t.hidden ? t.textContent : '';
    }""")
    assert "未发送" in toast, "a plain Enter must attempt a send, got %r" % (toast,)
    print("ok Enter sends and Shift+Enter breaks the line", flush=True)


async def run(media_binary, signaling_binary, headless):
    from playwright.async_api import async_playwright

    work = Path(tempfile.mkdtemp(prefix="sfu-web-"))
    failures = []
    try:
        with Stack(media_binary, signaling_binary, work) as stack:
            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("SFU_CHROME") or None,
                    args=CHROME_ARGS)
                try:
                    # Each entry takes (page, stack) or (page, stack, context, browser).
                    # The multi-browser ones need their own second context, so they get
                    # the browser handle; keeping one signature for both would force
                    # every single-page test to accept arguments it never uses.
                    for test in (
                        test_wrong_password_stays_on_join_screen,
                        test_correct_password_enters_with_one_local_preview,
                        test_no_media_permission_still_joins,
                        test_second_joiner_appears_on_first,
                        test_departure_removes_tile,
                        test_repeated_seat_update_is_idempotent,
                        test_resolution_flip_toggles_placeholder,
                        test_resolved_without_video_keeps_placeholder,
                        test_mute_does_not_renegotiate,
                        test_camera_off_shows_placeholder,
                        test_tier_switch_delivers_the_tier,
                        test_failed_tier_switch_keeps_the_old_tier,
                        test_tier_options_are_pruned_by_capability,
                        test_listen_only_hides_media_controls,
                        test_grid_columns_follow_the_occupancy_rule,
                        test_clicking_a_grid_tile_pins_it,
                        test_clicking_the_stage_unpins,
                        test_clicking_a_strip_tile_swaps_the_stage,
                        test_pinned_member_leaving_restores_the_grid,
                        test_pin_survives_a_resize_without_collapsing,
                        test_pinning_keeps_the_same_element_and_stream,
                        test_chat_panel_starts_closed_and_opens_on_click,
                        test_message_while_closed_sets_dot_and_title_prefix,
                        test_opening_the_panel_clears_the_dot_and_prefix,
                        test_message_text_and_sender_are_rendered,
                        test_an_open_panel_on_a_blurred_window_still_counts_as_unread,
                        test_blank_message_is_not_sent,
                        test_the_send_button_explains_an_unready_channel,
                        test_a_malformed_frame_is_dropped_without_breaking_the_ui,
                        test_enter_sends_and_shift_enter_breaks_the_line,
                    ):
                        context = await browser.new_context()
                        page = await context.new_page()
                        try:
                            if test.__code__.co_argcount == 4:
                                await test(page, stack, context, browser)
                            else:
                                await test(page, stack)
                        except Exception as exc:  # noqa: BLE001 - report every failure
                            failures.append((test.__name__, exc))
                            shot = work / ("%s.png" % test.__name__)
                            try:
                                await page.screenshot(path=str(shot))
                                print("screenshot: %s" % shot, flush=True)
                            except Exception:
                                pass
                        finally:
                            try:
                                await context.close()
                            except Exception:
                                pass
                finally:
                    await browser.close()
            if failures:
                stack.dump_logs()
    finally:
        if not failures:
            shutil.rmtree(work, ignore_errors=True)
        else:
            print("artifacts kept in %s" % work, flush=True)

    if failures:
        for name, exc in failures:
            print("FAIL %s: %s" % (name, exc), flush=True)
        return 1
    print("all browser seam assertions passed", flush=True)
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--media-server", required=True, help="MediaServer binary")
    parser.add_argument("--signaling", required=True, help="signaling service binary")
    parser.add_argument("--headful", action="store_true", help="show the browser")
    args = parser.parse_args()

    import asyncio
    sys.exit(asyncio.run(run(args.media_server, args.signaling, not args.headful)))


if __name__ == "__main__":
    main()
