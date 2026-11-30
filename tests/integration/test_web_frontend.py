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

    # A vacant Seat fires ontrack too. Its tile must stay hidden, or a single-person
    # room shows two black rectangles. Measured: without the mute gate both appeared.
    visible_remote = await page.eval_on_selector_all(
        "#grid .tile[data-mid]:not([data-mid='local']):not([hidden])", "els => els.length")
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
                    for test in (
                        test_wrong_password_stays_on_join_screen,
                        test_correct_password_enters_with_one_local_preview,
                        test_no_media_permission_still_joins,
                    ):
                        context = await browser.new_context()
                        page = await context.new_page()
                        try:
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
                            await context.close()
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
