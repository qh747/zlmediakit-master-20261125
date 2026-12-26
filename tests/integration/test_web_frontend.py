#!/usr/bin/env python3
"""Browser seam test for the webroom conference front end (docs/webroom/guides/testing.md).

Drives www/webroom/index.html in a real Chromium with fake camera and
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
import asyncio
import json
import math
import os
from pathlib import Path
import re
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
ROOM_PASSWORD = "e2epass"
WRONG_PASSWORD = "wrongpass"

# 主题的强调色 `--accent`（css/style.css），浏览器把这串十六进制读成 rgb() 三元组。
# The theme accent (`--accent` in css/style.css), which the browser reads as an rgb() triple.
ACCENT_RGB = "rgb(91, 157, 255)"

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


def settle_startup_hook_retry():
    # 媒体面比信令服务先起，它的 on_server_started 钩子在信令 HTTP 还没
    # 监听时投递失败，约三秒后重试。重试落在用例中途会清掉全部房间、断开
    # 所有连接（基线提交同样复现）；落在房间表为空时无害。开测前等过这
    # 一轮重试，把它留给一张空表。
    # The media plane boots before the Signaling Service, so its
    # on_server_started hook is refused while the signaling HTTP listener
    # is not up yet and retries about three seconds later. A retry that
    # lands mid-case wipes every Room and drops every connection (the
    # base commit reproduces it too); landing on an empty registry it is
    # harmless. Wait past that retry before the first case, leaving it
    # an empty table to clear.
    time.sleep(4)


MEDIA_CONFIG = """[api]
apiDebug=1
secret=e2e
[http]
port={http_port}
sslport=0
# 满员用例的实测值（chromium 159，沙箱无 ICE 候选）是 ~57.4KB（58778 字节），默认 40960 直接拒收
# （Http body size is too huge），九个 offer 全灭、bind/seat_update 全无。
# 断言本来就是按 128KB 余量设计的（offer*2 < 131072），这里把余量真正配上。
# The full-room offer measures ~57.4KB (58778 bytes, chromium 159, no ICE candidates in the sandbox),
# and the default 40960 rejects it outright ("Http body size is too huge"):
# all nine offers die, no bind, no seat_update. The assert was already designed around
# 128KB headroom (offer*2 < 131072); this is where that headroom gets configured.
maxReqSize=131072
[hook]
enable=1
timeoutSec=10
on_room_join={hook}/hook/on_room_join
on_stream_changed={hook}/hook/on_stream_changed
on_server_started={hook}/hook/on_server_started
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
# tcpPort 也要给。媒体面默认的 8000 是硬编码在 config.ini 里的，只改 port 不改它，
# 于是那个 TCP 监听仍然占着 8000：机器上只要有别的东西占了它，媒体面就会
# 「Listen on :: 8000 failed」然后整个退出，而失败落在用例看不见的地方（入会拿到
# connection refused）。
# tcpPort needs one too. The media plane's default 8000 is hardcoded in config.ini, so
# changing only port leaves that TCP listener on 8000: anything else holding it makes the
# media plane fail with "Listen on :: 8000 failed" and exit, and the failure lands where
# the test cannot see it (the join comes back as connection refused).
tcpPort={rtc_tcp_port}
# externIP 必须显式给。不给时媒体面从本机网卡推导候选地址，在回环环境下会得出
# 1.0.0.127 这类无效地址（实测，见 tests/integration/test_web_frontend.py 的注释），
# 浏览器连不上，ICE 永远停在 new，页面表现为「入会成功但没有任何画面」。
# externIP must be set explicitly. Without it the media plane derives the candidate
# from a local interface and, on loopback, produces an invalid address such as
# 1.0.0.127 (measured). The browser cannot reach it, ICE stays in "new", and the page
# shows "joined successfully but nothing arrives".
externIP=127.0.0.1
# SRT 的默认端口是 9000。不改它的话，机器上只要有别的东西占了 9000，媒体面就会
# 「Listen on :: 9000 failed」然后整个退出，而失败发生在测试看不到的地方：入会请求
# 得到的是 connection refused。
# SRT's default port is 9000. Left alone, anything else on the machine holding 9000 makes
# the media plane fail with "Listen on :: 9000 failed" and exit, and the failure lands
# where the test cannot see it: the join request comes back as connection refused.
[srt]
port={srt_port}
[rtp_proxy]
port={rtp_proxy_port}
"""

# 信令服务的配置。信令服务只从 ini 读配置（ADR-0006），所以这里写的是 ini 而不是
# 命令行参数。相对路径按可执行文件所在目录解析，所以这里全给绝对路径。
# The Signaling Service's configuration. It reads an ini file only (ADR-0006), so this is
# an ini and not a row of command-line flags. Relative paths resolve against the
# executable's directory, so everything here is absolute.
SIGNALING_CONFIG = """[http]
addr={addr}
ssl_addr=
ssl_pem=

[signaling]
www={www}
max_peers={max_peers}
room_password={room_password}
read_timeout_sec=75

[media]
url={media_url}
secret=e2e

[log]
level=1
dir={log_dir}
max_day=7
max_count=100
max_file_size=256
"""


class Stack:
    """A real MediaServer plus a real Signaling Service, wired together."""

    def __init__(self, media_binary, signaling_binary, work, max_peers=MAX_PEERS, enable_mp4=False):
        self.work = work
        # 满员测试要 9 个座位，而普通用例只需 2 个。做成参数而不是另一个 Stack 子类：
        # 两者除这一个数之外完全相同，重复一份启动逻辑只会让以后改配置漏掉一处。
        # The full-room test needs nine Seats while the ordinary cases need two. A parameter
        # rather than a Stack subclass: the two differ only in this number, and duplicating the
        # startup logic would mean a future config change misses one copy.
        self.max_peers = max_peers
        # 录 Share 的浏览器用例要让真实媒体面收 MP4；录制落盘放到本栈自己的目录，
        # 并把该目录同时写进 downloadRoot，绝不写进二进制旁边的工作区。
        # The browser case that records a Share enables MP4 on the real media plane;
        # recordings land in this stack's own directory, which is also added to
        # downloadRoot, never into the workspace beside the binary.
        self.enable_mp4 = enable_mp4
        self.media_port = free_port()
        self.rtsp_port = free_port()
        self.rtmp_port = free_port()
        self.rtc_port = free_port()
        self.rtc_tcp_port = free_port()
        self.srt_port = free_port()
        self.rtp_proxy_port = free_port()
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
            rtc_tcp_port=self.rtc_tcp_port,
            srt_port=self.srt_port,
            rtp_proxy_port=self.rtp_proxy_port,
            hook=self.hook_base,
        )
        if self.enable_mp4:
            record_root = (self.work / "record-root").resolve()
            record_root.mkdir(parents=True, exist_ok=True)
            cfg = cfg.replace("enable_mp4=0", "enable_mp4=1\nmp4_save_path=%s" % record_root)
            cfg = cfg.replace(
                "[api]\napiDebug=1\nsecret=e2e\n",
                "[api]\napiDebug=1\nsecret=e2e\ndownloadRoot=%s\n" % record_root)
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
        # 信令服务只从 ini 读配置（ADR-0006），启动参数只剩 -c。所以这里写一份
        # sigConf.ini，而不是往命令行上塞一串 flag——那条路已经没有了。
        # The Signaling Service reads its configuration from an ini file only (ADR-0006) and
        # its only flag is -c. So this writes a sigConf.ini rather than passing a row of
        # flags: that path no longer exists.
        signal_cfg = self.work / "sigConf.ini"
        signal_cfg.write_text(SIGNALING_CONFIG.format(
            addr="127.0.0.1:%d" % self.signal_port,
            media_url="http://127.0.0.1:%d" % self.media_port,
            max_peers=str(self.max_peers),
            # Not the join token. The ini key must not gate; the Room password
            # is the token the creating Member sends.
            room_password="not-the-token",
            www=str(ROOT / "www" / "webroom"),
            log_dir=str(self.work / "log" / "signaling"),
        ))
        self.signaling = subprocess.Popen(
            [self.signaling_binary, "-c", str(signal_cfg)],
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


async def test_wrong_password_stays_on_join_screen(page, stack, context, _browser):
    """Assertion 1: a wrong password stops on the join screen with the matching text.

    The point is that it does *not* enter the meeting screen. A rejection that
    swapped screens and then bounced back would still be a bug the user sees as a
    flicker, so the meeting screen is asserted hidden, not merely left.

    A wrong token only exists once someone has created the Room. The holder stays
    in the meeting so this attempt is a join, not a create with a different password.
    """
    holder = await context.new_page()
    await holder.goto(stack.page_url)
    await holder.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(holder, ROOM_ID, USER_ID + "-hold", ROOM_PASSWORD)
    await holder.click("#join-submit")
    await holder.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)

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


async def test_invite_link_prefills_random_user(page, stack):
    """打开只带 room 和 token 的邀请链接时，用户名称是一条可改的随机 userId，且不自动入会。

    Opening an invite that carries only room and token fills 用户名称 with an
    editable random userId and does not join by itself.
    """
    await page.goto(stack.page_url + "?room=e2e-inv&token=invite1")
    await page.wait_for_selector("#join-screen:not([hidden])")
    filled = await page.evaluate("""() => ({
      room: document.querySelector('#join-room').value,
      user: document.querySelector('#join-user').value,
      token: document.querySelector('#join-token').value,
      meetingHidden: document.querySelector('#meeting-screen').hidden,
    })""")
    assert filled["room"] == "e2e-inv", filled
    assert filled["token"] == "invite1", filled
    assert filled["meetingHidden"] is True, filled
    assert re.fullmatch(r"[a-z]{3}-\d{4}", filled["user"]), filled
    print("ok invite link prefills a random user id", flush=True)


async def test_host_record_hooks(page, stack):
    """The host-record hooks are part of the browser seam.

    Password eye, one-click invite, and the Host-muted tip are observable
    through __webroomTestJoinForm, __webroomTestInvite, and __webroomTestHostMute.
    """
    await page.context.grant_permissions(["clipboard-read", "clipboard-write"])
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")

    form = await page.evaluate("() => window.__webroomTestJoinForm()")
    assert form["tokenType"] == "password", form
    assert form["tokenPlaceholder"] == "字母或数字", form
    assert form["tokenShown"] is False, form
    assert form["inviteOnJoin"] is False, form
    assert form["submitText"] == "加入会议", form

    await page.click("#join-token-eye")
    shown = await page.evaluate("() => window.__webroomTestJoinForm()")
    assert shown["tokenShown"] is True, shown
    assert shown["tokenType"] == "text", shown

    room = "e2e-hooks"
    user = "e2e-hooks"
    token = "hookpass1"
    await fill_join_form(page, room, user, token)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_selector(".host-badge", timeout=30000)
    badges = await page.eval_on_selector_all(
        ".host-badge", "els => els.map(e => e.textContent)")
    assert badges and all(text == "主持" for text in badges), badges

    await page.click("#btn-invite")
    await page.wait_for_function(
        "() => { const h = window.__webroomTestInvite(); return !!(h && h.url && h.toast); }",
        timeout=5000)
    invite = await page.evaluate("() => window.__webroomTestInvite()")
    assert invite["popover"] is False, invite
    assert ("room=" + room) in invite["url"], invite
    assert token in invite["url"], invite
    assert "user=" not in invite["url"], invite
    assert "邀请链接已复制" in invite["toast"], invite

    await page.evaluate("() => window.__webroomTestDisconnect()")
    probe = await page.evaluate(
        "() => window.__webroomTestHostMute({action:'apply', audio:true, video:false})")
    assert probe["tipVisible"] is True, probe
    assert probe["tipText"].startswith("Host 已禁止你的麦克风"), probe
    assert "主持人" not in probe["tipText"], probe
    assert probe["hostMutedAudio"] is True, probe
    assert probe["invitePopover"] is False, probe

    dismissed = await page.evaluate("() => window.__webroomTestHostMute({action:'dismiss'})")
    assert dismissed["tipVisible"] is False, dismissed
    assert dismissed["tipText"] == "", dismissed
    print("ok host-record hooks", flush=True)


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
    await page.wait_for_selector(".tile[data-mid='local'] video", timeout=30000)

    local_tiles = await page.eval_on_selector_all(
        ".tile[data-mid='local']", "els => els.length")
    assert local_tiles == 1, "expected exactly one local preview, got %d" % local_tiles

    local_videos = await page.eval_on_selector_all(
        ".tile[data-mid='local'] video", "els => els.length")
    assert local_videos == 1, "expected exactly one local video element, got %d" % local_videos

    # A muted local preview is not optional: an unmuted one feeds the microphone back
    # into the speakers, which is the single most common way this page becomes
    # unusable.
    muted = await page.evaluate(
        "() => document.querySelector(\".tile[data-mid='local'] video\").muted")
    assert muted is True, "the local preview must be muted"

    # The room and user names in the top bar prove join_accept was applied, not just
    # that the screen was unhidden.
    room_shown = await page.text_content("#meeting-room-name")
    assert room_shown == ROOM_ID, "expected room %r, got %r" % (ROOM_ID, room_shown)

    # Exactly one negotiation for the whole meeting. This is the constraint the whole
    # design rests on: if the page ever renegotiates, a Seat swap stops being a
    # srcObject change and starts being a renegotiation, which the media plane cannot
    # do mid-conference.
    count = await page.evaluate("() => window.__webroomNegotiationCount")
    assert count == 1, "expected exactly 1 negotiation, got %r" % count

    # 浏览器产出的 offer 必须按顺序带上 Layout 的所有 mid（Uplink、远端 Seat、
    # Share Slot），再加一条 application m-line。服务端会 lint 这份 offer，所以
    # 在这里断言的是创建处的契约，而不是被拒绝处的表现。
    # The offer the browser produced must carry the Layout's mids in order
    # (Uplink, remote Seat, Share Slot) plus one application m-line. The server
    # lints this, so asserting it here names the contract at the place it is
    # created rather than at the place it is rejected.
    info = await page.evaluate("() => window.__webroomTrackInfo")
    assert info["offerMids"] == ["0", "1", "2", "3", "4", "5"], \
        "unexpected Layout mids: %r" % (info["offerMids"],)

    # A vacant Seat must not produce a tile at all. Seat tiles are keyed by seat_id,
    # never by mid, so this selector also asserts the key change.
    # A vacant Seat fires ontrack too; without the seat_update gate it produced tiles.
    visible_remote = await page.eval_on_selector_all(
        ".tile[data-seat-id]", "els => els.length")
    assert visible_remote == 0, \
        "a vacant Seat must not show a tile, %d did" % visible_remote

    print("ok joined with exactly one muted local preview and one negotiation", flush=True)


async def test_no_media_permission_still_joins(page, stack):
    """The listen-only branch: with capture blocked the join must still complete.

    The ticket requires that a denied camera or microphone still admits the Member
    and says so, rather than failing the join. The page says so in the notice above
    the tiles.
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
    await page.wait_for_function(
        """() => {
          const toast = document.querySelector('#meeting-toast');
          const text = document.querySelector('#meeting-toast-text');
          return toast && !toast.hidden && text &&
            (text.textContent.indexOf('只听') !== -1 || text.textContent.indexOf('不可用') !== -1);
        }""",
        timeout=10000)
    notice = await page.text_content("#meeting-toast-text")
    assert "只听" in notice or "不可用" in notice, \
        "expected a listen-only notice, got %r" % notice
    assert await page.query_selector("#meeting-fallback") is None, \
        "the top bar must not keep a listen-only badge"
    print("ok joined in listen-only mode with %r" % notice.strip(), flush=True)


async def test_error_frame_before_negotiation_returns_to_join_screen(page, stack):
    """协商被拒（error 帧）必须把人带回入会屏，并写出原因。

    触发走真实链路：把发出去的 offer 换成没有 m 行的 SDP，信令服务的 lint 会回一帧
    BAD_LAYOUT 的 error 且连接保持打开——这正是生产里「已入会但未协商完成」收到
    error 的形状（offer 被拒、媒体面入会失败都只回这一帧）。唯一伪造的是 SDP 本身，
    它代表「服务端不收这次协商」。

    An error frame answering the offer must return the user to the join screen
    with the reason. The trigger is real end to end: the outgoing offer is
    replaced with an SDP that has no m-lines, and the signaling service's lint
    answers one BAD_LAYOUT error frame while the socket stays open — exactly
    the production shape of "admitted but not yet negotiated, an error
    arrives" (a rejected offer and a failed media-plane join both answer with
    this one frame). The only fabrication is the SDP itself, standing in for
    "the server refuses this negotiation".
    """
    room = "e2e-err-esc"
    user = USER_ID + "-esc"
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")

    # 补丁只改 offer 这一帧；join、ping、leave 原样发出。原始 send 留下来以便复原，
    # 复原后的那次重新入会必须真的成功——「按钮复位、可以再试」要钉到底。
    # The patch rewrites only the offer frame; join, ping and leave pass through
    # untouched. The original send is kept so the corruption can be undone, and
    # the rejoin after undoing it must succeed for real — "the button resets
    # and a retry works" gets pinned end to end.
    await page.evaluate("""() => {
      const original = WebSocket.prototype.send;
      WebSocket.prototype.send = function (data) {
        try {
          const frame = JSON.parse(data);
          if (frame && frame.method === 'offer') {
            frame.sdp = 'v=0\\r\\n';
            data = JSON.stringify(frame);
          }
        } catch (err) { /* 不是 JSON 就原样发 */
          /* Not JSON: it goes out unchanged. */ }
        return original.call(this, data);
      };
      window.__webroomRestoreSend = () => { WebSocket.prototype.send = original; };
    }""")
    await fill_join_form(page, room, user, ROOM_PASSWORD)
    await page.click("#join-submit")

    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    # error 帧回来后必须回入会屏，而不是停在「正在进入会议…」遮罩后面只剩一条 5 秒的
    # toast。等待从会议屏可见之后才开始，否则「入会屏本来就可见」会让等待立即通过。
    # After the error frame the page must come back to the join screen, not stay
    # behind the "entering…" overlay with only a 5-second toast. The wait starts
    # only after the meeting screen is up, or "the join screen is already
    # visible" would satisfy it immediately.
    await page.wait_for_selector("#join-screen:not([hidden])", timeout=20000)

    status = await page.text_content("#join-status")
    assert "连接参数不正确" in status, \
        "expected the lint rejection on the status line, got %r" % status
    assert await page.is_hidden("#meeting-screen"), \
        "an offer-rejected join must not keep the meeting screen up"
    assert await page.is_visible("#join-screen"), \
        "an offer-rejected join must land back on the join screen"

    # 复位指按钮重新听表单的，而不是停在提交时的忙碌态。离开路径清掉口令（与手动
    # 点顶栏离开一致），所以此刻按钮因口令为空而禁用；补上口令它必须立刻可点，
    # 这就是「改完就能再试」。
    # "Reset" means the button listens to the form again rather than staying in
    # the submit-busy state. The departure path clears the token (same as the
    # top-bar leave button), so at this moment the button is disabled because
    # the token is empty; refilling it must make the button clickable at once —
    # that is "fix the input and retry".
    state = await page.evaluate("""() => ({
      room: document.querySelector('#join-room').value,
      token: document.querySelector('#join-token').value,
      submit: document.querySelector('#join-submit').disabled,
    })""")
    assert state["room"] == room and state["token"] == "", \
        "the departure path keeps the room name and clears the token: %r" % state
    assert state["submit"] is True, \
        "with the token empty the button sits at its revalidate state: %r" % state
    await page.fill("#join-token", ROOM_PASSWORD)
    enabled = await page.evaluate(
        "() => !document.querySelector('#join-submit').disabled")
    assert enabled, "refilling the token must re-enable the join button"

    await page.evaluate("() => window.__webroomRestoreSend()")
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    # 计数是整页累计的：被拒的那次 offer 也加过一，所以重试成功后停在 2。恰好多一
    # 次也顺带证明重试没有偷偷多协商。
    # The counter is per page: the rejected offer already added one, so a
    # successful retry lands on 2. Exactly one more also proves the retry did
    # not quietly renegotiate twice.
    await page.wait_for_function("() => window.__webroomNegotiationCount === 2", timeout=30000)
    print("ok an offer-rejected error frame returns to the join screen and a retry joins",
          flush=True)


async def test_error_frame_before_admission_returns_to_join_screen(page, stack):
    """还没入会时收到 error 退回入会屏：会话复位、原因写进状态行、按钮随表单复位。

    这个处境在真实服务上造不出来——入会前的失败回的是 join_reject，不是 error。
    所以把 getUserMedia 换成永不 settle 的承诺，让 startMeeting 停在翻转
    joined 之前，再按服务端写出 error 帧的原样形状经页面测试钩子喂一帧。这帧若
    只写状态行，人就被留在会议屏上、按钮停在灰的，谁都退不出去；所以要断言它
    走的是和「协商期失败」同一条退会路径。

    An error before admission returns to the join screen: the session is reset, the
    reason lands on the status line, and the button resets with the form. This state
    cannot be produced against the real service — a pre-admission failure answers
    join_reject, never error — so getUserMedia is swapped for a promise that never
    settles, startMeeting parks before it flips joined, and one frame in the exact
    shape the server writes is fed through the page's test hook. If that frame only
    wrote the status line, the user would be stranded on the meeting screen with the
    button stuck grey and no way out, so the test pins that it takes the same
    departure path as a negotiation-time failure.
    """
    await page.add_init_script(
        "navigator.mediaDevices.getUserMedia = () => new Promise(() => {});")
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, "e2e-err-stuck", USER_ID + "-stuck", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)

    await page.wait_for_function("() => !!window.__webroomTestSignal", timeout=10000)
    await page.evaluate(
        "() => window.__webroomTestSignal({ method: 'error', code: 'AUTH_FAILED', reason: '' })")

    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      status: document.querySelector('#join-status').textContent,
      toast: (() => { const t = document.querySelector('#meeting-toast');
                     return t && !t.hidden ? t.textContent : ''; })(),
      room: document.querySelector('#join-room').value,
      token: document.querySelector('#join-token').value,
      submit: document.querySelector('#join-submit').disabled,
    })""")
    assert state["status"] == "房间口令不正确", \
        "a pre-admission error belongs on the status line: %r" % state
    assert state["meeting"] is False and state["join"] is True, \
        "a pre-admission error must land back on the join screen: %r" % state
    assert state["toast"] == "", "no toast on this path: %r" % state
    # 退会路径清口令、留房间名（与手动点顶栏离开一致），按钮回到 revalidate 的状态；
    # 补回口令它必须立刻可点，这就是「改完就能再试」。
    # The departure path clears the token and keeps the room name (same as the top-bar
    # leave button), so the button sits at its revalidate state; refilling the token
    # must make it clickable at once — that is "fix the input and retry".
    assert state["room"] == "e2e-err-stuck" and state["token"] == "", \
        "the departure path keeps the room name and clears the token: %r" % state
    assert state["submit"] is True, \
        "with the token empty the button sits at its revalidate state: %r" % state
    await page.fill("#join-token", ROOM_PASSWORD)
    assert await page.evaluate(
        "() => !document.querySelector('#join-submit').disabled"), \
        "refilling the token must re-enable the join button"
    print("ok a pre-admission error returns to the join screen", flush=True)


async def test_late_capture_after_the_join_screen_is_gone_does_not_throw(page, stack):
    """退会时取流还挂着，回来后不得抛空会话错误。

    getUserMedia 要等用户授权，可能拖很久。这期间 error 帧或断开都会退会、把 session
    置空；取流随后 resolve 时 startMeeting 不能继续往空 session 上写——那会把真正的
    失败原因盖成「协商失败：Cannot set properties of null」，而且流没人停。这里用一个
    可控的 getUserMedia：先挂住，退会之后再放行，断言页面仍停在入会屏且状态行是真实
    原因，没有被空会话异常顶掉。

    Capture waits on the user's permission and can take a long time. An error frame or a
    disconnect in that window leaves the meeting and nulls the session; when the capture
    then resolves, startMeeting must not keep writing to the empty session — that would
    replace the real reason with "negotiation failed: Cannot set properties of null" and
    leak the stream. A controllable getUserMedia parks the capture, releases it after the
    departure, and the test asserts the join screen still shows the real reason.
    """
    await page.add_init_script("""
      window.__webroomReleaseCapture = null;
      navigator.mediaDevices.getUserMedia = () => new Promise((resolve) => {
        window.__webroomReleaseCapture = resolve;
      });
    """)
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, "e2e-late-capture", USER_ID + "-late", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => !!window.__webroomReleaseCapture", timeout=10000)

    await page.wait_for_function("() => !!window.__webroomTestSignal", timeout=10000)
    await page.evaluate(
        "() => window.__webroomTestSignal({ method: 'error', code: 'AUTH_FAILED', reason: '' })")
    await page.wait_for_selector("#join-screen:not([hidden])", timeout=10000)

    # 现在才让取流完成：这时 session 已经为空。
    # Release the capture only now, when the session is already gone.
    await page.evaluate("() => window.__webroomReleaseCapture(null)")

    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      status: document.querySelector('#join-status').textContent,
      submit: document.querySelector('#join-submit').disabled,
    })""")
    assert state["meeting"] is False and state["join"] is True, \
        "a late capture must not move the screen: %r" % state
    assert state["status"] == "房间口令不正确", \
        "the real reason must survive the late capture: %r" % state
    assert state["submit"] is True, \
        "the button stays at its revalidate state: %r" % state
    print("ok a capture resolving after departure leaves the join screen intact",
          flush=True)


async def test_disconnect_during_capture_keeps_the_disconnect_reason(page, stack):
    """取流还挂着时套接字断开，退回入会屏，原因不被随后的取流结果盖掉。

    join_accept 一到会议屏就打开了，但本地轨还没挂上。这段要等用户授权，可能很久。
    断开必须立刻退回入会屏，文案是「与信令服务的连接已断开」。取流随后完成时不能再
    往下走，也不能把这句换成「协商失败」。

    A socket drop while capture is still pending returns to the join screen, and the
    reason survives the capture finishing. join_accept has already opened the meeting
    screen, but the local tracks are not attached yet, and the wait on permission can
    be long. The drop must return at once with "disconnected from the signaling
    service". When the capture then finishes it must not continue, and it must not
    replace that sentence with "negotiation failed".
    """
    await page.add_init_script("""
      window.__webroomReleaseCapture = null;
      navigator.mediaDevices.getUserMedia = () => new Promise((resolve) => {
        window.__webroomReleaseCapture = resolve;
      });
    """)
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, "e2e-drop-capture", USER_ID + "-dropcap", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => !!window.__webroomReleaseCapture", timeout=10000)
    await page.wait_for_function("() => !!window.__webroomTestDropSocket", timeout=10000)

    dropped = await page.evaluate("() => window.__webroomTestDropSocket()")
    assert dropped, "the socket must still be open when capture is pending"
    await page.wait_for_selector("#join-screen:not([hidden])", timeout=10000)
    await page.wait_for_function(
        """() => document.querySelector('#join-status').textContent
               === '与信令服务的连接已断开'""",
        timeout=10000)

    # 现在才让取流完成：session 已经为空，原因必须留在状态行上。
    # Release the capture only now, when the session is already gone. The reason stays.
    await page.evaluate("() => window.__webroomReleaseCapture(null)")
    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      status: document.querySelector('#join-status').textContent,
    })""")
    assert state["meeting"] is False and state["join"] is True, \
        "a late capture must not move the screen: %r" % state
    assert state["status"] == "与信令服务的连接已断开", \
        "the disconnect reason must survive the late capture: %r" % state
    print("ok a disconnect during capture keeps its reason", flush=True)


async def test_rejoin_during_capture_ignores_the_stale_capture(page, stack):
    """取流还挂着时断线再入会，旧取流兑现不得改写新会话，也不得发出 offer。

    第一次入会停在 getUserMedia。断开回到入会屏后再入会，第二次也停在取流。
    放行第一次取流时，全局 session 已经是第二次的对象。旧的取流回调若只判空，
    会把上一场的 pc 写进去并发出 offer。断言协商次数仍是 0、pc 仍空，且第二次
    取流还挂着时聊天入口已经禁用。

    A disconnect and a new join while capture is pending must ignore the stale
    capture. The first join parks in getUserMedia. After the drop, a second join
    parks there too. Releasing the first capture finds the global session already
    replaced. A null check alone would write the previous pc onto it and send an
    offer. The negotiation count stays 0, the pc stays empty, and the chat entry
    is already disabled while the second capture is still pending.
    """
    await page.add_init_script("""
      window.__webroomCaptureResolvers = [];
      navigator.mediaDevices.getUserMedia = () => new Promise((resolve) => {
        window.__webroomCaptureResolvers.push(resolve);
      });
    """)
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, "e2e-rejoin-cap", USER_ID + "-rejoin", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => window.__webroomCaptureResolvers.length === 1", timeout=10000)
    await page.wait_for_function("() => !!window.__webroomTestDropSocket", timeout=10000)

    dropped = await page.evaluate("() => window.__webroomTestDropSocket()")
    assert dropped, "the socket must still be open when the first capture is pending"
    await page.wait_for_selector("#join-screen:not([hidden])", timeout=10000)
    await page.wait_for_function(
        """() => document.querySelector('#join-status').textContent
               === '与信令服务的连接已断开'""",
        timeout=10000)

    await page.fill("#join-token", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => window.__webroomCaptureResolvers.length === 2", timeout=10000)

    await page.evaluate("() => window.__webroomCaptureResolvers[0](null)")
    await page.wait_for_function(
        """() => window.__webroomNegotiationCount === 0 && !window.__webroomTestPc()
               && window.__webroomCaptureResolvers.length === 2""",
        timeout=3000)
    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      negs: window.__webroomNegotiationCount,
      hasPc: !!window.__webroomTestPc(),
    })""")
    assert state["meeting"] is True and state["join"] is False, \
        "the second join must stay on the meeting screen: %r" % state
    assert state["negs"] == 0 and state["hasPc"] is False, \
        "the stale capture must not negotiate or install a pc: %r" % state
    chat = await chat_state(page)
    assert chat["inputDisabled"] is True and chat["sendDisabled"] is True, \
        "chat must stay disabled while the second capture is still pending: %r" % (chat,)
    assert "通道" in chat["blockedNote"], \
        "the note must name the channel: %r" % (chat,)
    print("ok a stale capture after rejoin does not touch the new session", flush=True)


async def test_disconnect_during_offer_keeps_the_disconnect_reason(page, stack):
    """createOffer 还挂着时套接字断开，随后的拒绝不得把断线原因换成协商失败。

    本地轨已经挂上，offer 还没发出去。这时断开已经把人送回入会屏。放行 createOffer
    会撞上已经关掉的连接而拒绝；这个拒绝若再走一遍退会，状态行会变成「协商失败：…」。
    断言放行之后原因仍是断线那句。

    A socket drop while createOffer is still pending must keep the disconnect reason
    when that offer later rejects. The local tracks are attached and the offer has not
    been sent. The drop has already returned to the join screen. Releasing createOffer
    hits the closed connection and rejects; if that rejection left again, the status
    line would become "negotiation failed: …". After the release the reason is still
    the disconnect sentence.
    """
    await page.add_init_script("""
      window.__webroomOfferSettled = false;
      window.__webroomReleaseOffer = null;
      var origCreateOffer = RTCPeerConnection.prototype.createOffer;
      RTCPeerConnection.prototype.createOffer = function () {
        var pc = this;
        return new Promise(function (resolve, reject) {
          window.__webroomReleaseOffer = function () {
            window.__webroomReleaseOffer = null;
            var pending;
            try {
              pending = origCreateOffer.call(pc);
            } catch (err) {
              window.__webroomOfferSettled = true;
              reject(err);
              return;
            }
            pending.then(function (offer) {
              window.__webroomOfferSettled = true;
              resolve(offer);
            }, function (err) {
              window.__webroomOfferSettled = true;
              reject(err);
            });
          };
        });
      };
    """)
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, "e2e-drop-offer", USER_ID + "-dropoff", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => !!window.__webroomReleaseOffer", timeout=30000)
    await page.wait_for_function("() => !!window.__webroomTestDropSocket", timeout=10000)

    dropped = await page.evaluate("() => window.__webroomTestDropSocket()")
    assert dropped, "the socket must still be open while the offer is pending"
    await page.wait_for_function(
        """() => document.querySelector('#join-status').textContent
               === '与信令服务的连接已断开'""",
        timeout=10000)

    await page.evaluate("() => window.__webroomReleaseOffer()")
    await page.wait_for_function("() => window.__webroomOfferSettled === true", timeout=10000)
    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      status: document.querySelector('#join-status').textContent,
    })""")
    assert state["meeting"] is False and state["join"] is True, \
        "the offer rejection must not move the screen: %r" % state
    assert state["status"] == "与信令服务的连接已断开", \
        "the offer rejection must not replace the disconnect reason: %r" % state
    print("ok a disconnect during createOffer keeps its reason", flush=True)


async def test_silence_after_open_times_out_on_the_join_screen(page, stack):
    """套接字已经打开、页面却收不到 join_accept 时，入会表单在 10 秒后超时。

    真实服务会马上回 join_accept。这条用例在页面里丢掉入站帧，套接字保持打开，
    服务端读超时是 75 秒，不会先把连接关掉。闹钟必须在打开之后重新计时。只在
    onopen 里拆掉、不再武装的话，状态行会一直停在「正在连接…」，按钮也一直是灰的。

    A socket that is open while the page never receives join_accept times out on
    the join form after 10 seconds. The real service answers join_accept at once,
    so this case drops inbound frames in the page and leaves the socket open. The
    server's read timeout is 75 seconds, so it does not close first. The timer has
    to start over once the socket opens. Clearing it in onopen and not re-arming
    leaves the status line on "connecting…" and the button grey.
    """
    await page.add_init_script("""
      var Orig = WebSocket;
      function Wrapped(url, protocols) {
        var ws = protocols === undefined ? new Orig(url) : new Orig(url, protocols);
        Object.defineProperty(ws, 'onmessage', {
          configurable: true,
          set: function () {},
          get: function () { return null; }
        });
        return ws;
      }
      Wrapped.CONNECTING = Orig.CONNECTING;
      Wrapped.OPEN = Orig.OPEN;
      Wrapped.CLOSING = Orig.CLOSING;
      Wrapped.CLOSED = Orig.CLOSED;
      window.WebSocket = Wrapped;
    """)
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, "e2e-open-silence", USER_ID + "-sil", ROOM_PASSWORD)
    await page.click("#join-submit")

    # 打开通常远快于 1 秒。这一拍还在「正在连接…」，说明没在打开的瞬间就超时，
    # 也说明 join_accept 没有把人送进会议画面。
    # Open is usually much faster than one second. Still on "connecting…" means the
    # timeout did not fire at the instant of open, and join_accept did not enter.
    await page.wait_for_timeout(1000)
    early = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      status: document.querySelector('#join-status').textContent,
      submit: document.querySelector('#join-submit').disabled,
    })""")
    assert early["meeting"] is False and early["join"] is True, \
        "silence after open must stay on the join form: %r" % early
    assert early["status"] == "正在连接…", \
        "the wait must still be in progress at one second: %r" % early
    assert early["submit"] is True, \
        "the button stays disabled while the second phase runs: %r" % early

    await page.wait_for_function(
        """() => document.querySelector('#join-status').textContent
               === '连接信令服务超时，请确认服务已启动后重试'""",
        timeout=15000)
    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      status: document.querySelector('#join-status').textContent,
      submit: document.querySelector('#join-submit').disabled,
    })""")
    assert state["meeting"] is False and state["join"] is True, \
        "the timeout must leave the meeting screen hidden: %r" % state
    assert state["status"] == "连接信令服务超时，请确认服务已启动后重试", \
        "the timeout must say the connect sentence: %r" % state
    assert state["submit"] is False, \
        "the join button must be clickable again: %r" % state
    print("ok silence after the socket opens times out on the join form", flush=True)


async def join_as(page, stack, user_id, room_id=ROOM_ID):
    """Navigate, fill, and submit. Returns once the meeting is fully negotiated.

    The meeting screen unhides as soon as join_accept arrives, before startMeeting has
    finished: capture and the offer happen after it. So waiting on the screen alone
    returns while the Layout may still be unset, and an assertion that reads Layout
    state races the capture. That is what produced a null seat id in an earlier
    revision of these tests.
    """
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, room_id, user_id, ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    # The offer is the last thing startMeeting does before waiting for the answer, so
    # the negotiation counter is the readiness signal that does not depend on media
    # flowing.
    await page.wait_for_function("() => window.__webroomNegotiationCount === 1", timeout=30000)


async def await_first_layout(page):
    """Wait until the first seat_update has been rendered.

    join_as returns when the offer is out, which is before the answer and the
    media-plane bind, so the first real seat_update lands tens of milliseconds
    later. Reading layout state before it lands sees the entering overlay —
    measured to lose every run on a slow loopback (WSL2) and to race even where
    it is fast. The negotiation counter is deliberately NOT this signal: it is
    the "does not depend on media flowing" signal.
    """
    await page.wait_for_function(
        "() => window.__webroomTestView() && window.__webroomTestView().gridHidden === false",
        timeout=10000)


async def await_view_rendered(page):
    """Wait until either the grid or the stage view is on screen.

    await_first_layout waits for gridHidden false, which only the solo and 3+ grids
    have: two Members use the PiP stage with gridHidden true, and a pinned share also
    puts the stage up. Multi-browser cases wait on this instead.
    """
    await page.wait_for_function(
        """() => {
          const v = window.__webroomTestView();
          return v && (v.gridHidden === false || v.stageViewHidden === false);
        }""",
        timeout=10000)


async def install_fake_display(page, mode="ok", with_audio=True, animate=False,
                               reported_width=0, reported_height=0):
    """Replace getDisplayMedia with a controllable canvas capture stream.

    mode is "ok", "cancel" (NotAllowedError), "abort" (AbortError) or "audio-fail"
    (the audio request fails; a video-only request succeeds). The test can switch
    window.__fakeDisplay.mode later and inspect calls, the returned stream and its
    video track (to simulate the browser's stop bar ending the track).

    animate makes the canvas repaint a few times a second. A static canvas
    produces no frames, so a real media plane never registers the Share Source
    and share_resolved stays false; the recording case needs moving frames.

    reported_width/reported_height override the track's getSettings() dimensions
    when non-zero, simulating a large display whose actual capture size is bigger
    than a capped tier, so the relative fallback can be observed.
    """
    await page.add_init_script("""
      (() => {
        const MODE = __MODE__;
        const WITH_AUDIO = __WITH_AUDIO__;
        const ANIMATE = __ANIMATE__;
        const REPORTED_WIDTH = __REPORTED_WIDTH__;
        const REPORTED_HEIGHT = __REPORTED_HEIGHT__;
        window.__fakeDisplay = {
          mode: MODE,
          withAudio: WITH_AUDIO,
          animate: ANIMATE,
          reportedWidth: REPORTED_WIDTH,
          reportedHeight: REPORTED_HEIGHT,
          calls: [],
          applyConstraintsCalls: [],
          lastStream: null,
          videoTrack: null,
          audioTrack: null
        };
        navigator.mediaDevices.getDisplayMedia = function (constraints) {
          window.__fakeDisplay.calls.push(JSON.parse(JSON.stringify(constraints || {})));
          const mode = window.__fakeDisplay.mode;
          if (mode === 'cancel') {
            return Promise.reject(new DOMException('cancel', 'NotAllowedError'));
          }
          if (mode === 'abort') {
            return Promise.reject(new DOMException('abort', 'AbortError'));
          }
          if (mode === 'audio-fail' && constraints && constraints.audio) {
            return Promise.reject(new DOMException('audio unsupported', 'NotSupportedError'));
          }
          const canvas = document.createElement('canvas');
          canvas.width = 320;
          canvas.height = 180;
          const ctx = canvas.getContext('2d');
          ctx.fillStyle = '#234';
          ctx.fillRect(0, 0, 320, 180);
          let timer = null;
          if (window.__fakeDisplay.animate) {
            let n = 0;
            timer = setInterval(function () {
              ctx.fillStyle = (n % 2) ? '#234' : '#432';
              ctx.fillRect(0, 0, 320, 180);
              ctx.fillStyle = '#fff';
              ctx.fillText('frame ' + (++n), 10 + (n % 50), 50);
            }, 100);
          }
          const stream = canvas.captureStream(10);
          const videoTrack = stream.getVideoTracks()[0];
          if (window.__fakeDisplay.reportedWidth > 0 && window.__fakeDisplay.reportedHeight > 0) {
            const origGetSettings = videoTrack.getSettings.bind(videoTrack);
            videoTrack.getSettings = function () {
              return Object.assign({}, origGetSettings(), {
                width: window.__fakeDisplay.reportedWidth,
                height: window.__fakeDisplay.reportedHeight,
              });
            };
          }
          videoTrack.applyConstraints = function (constraints) {
            window.__fakeDisplay.applyConstraintsCalls.push(
              JSON.parse(JSON.stringify(constraints || {})));
            return Promise.resolve();
          };
          if (timer) {
            const origStop = videoTrack.stop.bind(videoTrack);
            videoTrack.stop = function () {
              clearInterval(timer);
              timer = null;
              origStop();
            };
          }
          const allowAudio = window.__fakeDisplay.withAudio && mode !== 'audio-fail';
          if (allowAudio) {
            try {
              const AC = window.AudioContext || window.webkitAudioContext;
              const ac = new AC();
              const dest = ac.createMediaStreamDestination();
              const osc = ac.createOscillator();
              osc.connect(dest);
              osc.start();
              stream.addTrack(dest.stream.getAudioTracks()[0]);
              window.__fakeDisplay.audioTrack = stream.getAudioTracks()[0];
            } catch (err) { /* audio is optional for the share tests */ }
          }
          window.__fakeDisplay.lastStream = stream;
          window.__fakeDisplay.videoTrack = videoTrack;
          return Promise.resolve(stream);
        };
      })();
    """.replace("__MODE__", json.dumps(mode))
       .replace("__WITH_AUDIO__", "true" if with_audio else "false")
       .replace("__ANIMATE__", "true" if animate else "false")
       .replace("__REPORTED_WIDTH__", str(reported_width))
       .replace("__REPORTED_HEIGHT__", str(reported_height)))


async def install_fake_fullscreen(page):
    """装一套可控的假 Fullscreen API，记录请求与退出，并模拟 DOM 移除导致退出全屏。

    假接口同时提供标准与 WebKit 前缀两组表面，按 window.__fakeFullscreen.mode 切换
    成功、同步抛错、Promise 拒绝或旧式异步 fullscreenerror。全屏元素被移出文档或重新
    挂载时会像浏览器一样退出并派发 fullscreenchange；页面代码必须按可用的前缀工作。

    Install a controllable fake Fullscreen API and record requests/exits.

    The fake keeps both the standard and WebKit-prefixed surfaces so the test can switch
    between them: requestFullscreen/exitFullscreen/fullscreenElement and their webkit*
    counterparts resolve, throw, reject or fire an async fullscreenerror according to
    window.__fakeFullscreen.mode. Removing or re-appending the fullscreen element exits
    fullscreen like a real browser does; the page's production code must use whichever
    prefix is available.
    """
    await page.add_init_script("""
      (() => {
        const fake = {
          requests: [],
          exits: [],
          domExits: [],
          mode: 'ok',
          enabled: true,
          el: null,
          vendorEl: null,
        };
        window.__fakeFullscreen = fake;
        Object.defineProperty(document, 'fullscreenElement', {
          configurable: true,
          get: () => fake.el,
        });
        Object.defineProperty(document, 'webkitFullscreenElement', {
          configurable: true,
          get: () => fake.vendorEl,
        });
        Object.defineProperty(document, 'fullscreenEnabled', {
          configurable: true,
          get: () => fake.enabled,
        });
        function leaveFullscreenForDom() {
          if (fake.el) {
            fake.el = null;
            fake.domExits.push({ vendor: false });
            document.dispatchEvent(new Event('fullscreenchange'));
          }
          if (fake.vendorEl) {
            fake.vendorEl = null;
            fake.domExits.push({ vendor: true });
            document.dispatchEvent(new Event('webkitfullscreenchange'));
          }
        }
        const nativeAppendChild = Node.prototype.appendChild;
        Node.prototype.appendChild = function (child) {
          if ((fake.el && child === fake.el) ||
              (fake.vendorEl && child === fake.vendorEl)) {
            leaveFullscreenForDom();
          }
          return nativeAppendChild.call(this, child);
        };
        const observer = new MutationObserver(() => {
          if ((fake.el && !fake.el.isConnected) ||
              (fake.vendorEl && !fake.vendorEl.isConnected)) {
            leaveFullscreenForDom();
          }
        });
        observer.observe(document, { childList: true, subtree: true });
        function requestFullscreen() {
          fake.requests.push({ element: this, vendor: false });
          if (fake.mode === 'throw') throw new DOMException('denied', 'TypeError');
          if (fake.mode === 'reject') {
            return Promise.reject(new DOMException('denied', 'NotAllowedError'));
          }
          if (fake.mode === 'error-event') {
            setTimeout(() => document.dispatchEvent(new Event('fullscreenerror')), 0);
            return undefined;
          }
          fake.el = this;
          document.dispatchEvent(new Event('fullscreenchange'));
          return Promise.resolve();
        }
        function exitFullscreen() {
          fake.exits.push({ vendor: false });
          fake.el = null;
          document.dispatchEvent(new Event('fullscreenchange'));
          return Promise.resolve();
        }
        function webkitRequestFullscreen() {
          fake.requests.push({ element: this, vendor: true });
          if (fake.mode === 'throw') throw new DOMException('denied', 'TypeError');
          if (fake.mode === 'reject') {
            return Promise.reject(new DOMException('denied', 'NotAllowedError'));
          }
          if (fake.mode === 'error-event') {
            setTimeout(() => document.dispatchEvent(new Event('webkitfullscreenerror')), 0);
            return undefined;
          }
          fake.vendorEl = this;
          document.dispatchEvent(new Event('webkitfullscreenchange'));
          return undefined;
        }
        function webkitExitFullscreen() {
          fake.exits.push({ vendor: true });
          fake.vendorEl = null;
          document.dispatchEvent(new Event('webkitfullscreenchange'));
          return undefined;
        }
        fake.api = { requestFullscreen, exitFullscreen, webkitRequestFullscreen, webkitExitFullscreen };
        Element.prototype.requestFullscreen = requestFullscreen;
        document.exitFullscreen = exitFullscreen;
        Element.prototype.webkitRequestFullscreen = webkitRequestFullscreen;
        document.webkitExitFullscreen = webkitExitFullscreen;
      })();
    """)


async def show_remote_share(page, owner="alice", seat_id="101",
                           video_width=320, video_height=180):
    """把一路远端共享推到主舞台，并挂上可播放的视频轨。

    先断开真实信令，后续快照不能覆盖注入的共享者；再喂真实 seat_update 形状与真实的
    Share Slot 视频 mid。共享置为已就绪，视频可见而能接收手势；video_width/video_height
    决定假画面的固有尺寸，默认 16:9。

    Drive a remote Share onto the stage with a playing video track.

    Disconnects the real signaling first so later snapshots cannot overwrite the injected
    owner, then feeds the real seat_update shape and the real Share Slot video mid. The
    share is resolved so the picture is visible and its video element can receive gestures.
    video_width/video_height choose the fake picture's intrinsic size, 16:9 by default.
    """
    arg = {"owner": owner, "seatID": seat_id}
    await page.evaluate("() => { window.__webroomTestDisconnect(); }")
    await page.evaluate(
        """arg => window.__webroomTestSeatUpdate({
          seats: [{ seat_id: arg.seatID, user_id: arg.owner, resolved: true }],
          host_user_id: arg.owner,
          share_user_id: arg.owner,
          share_resolved: false,
        })""", arg)
    await page.wait_for_function(
        "() => !!document.querySelector('.tile[data-mid=\"share\"]')", timeout=5000)
    await page.evaluate("""arg => {
      const mids = window.__webroomTestLayout().layout.mids.filter(m => m.kind === 'share');
      const videoMid = (mids.find(m => m.type === 'video') || {}).mid;
      const canvas = document.createElement('canvas');
      canvas.width = arg.width; canvas.height = arg.height;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#246'; ctx.fillRect(0, 0, canvas.width, canvas.height);
      window.__shareTestStream = canvas.captureStream(5);
      window.__webroomTestRemoteStream(videoMid, window.__shareTestStream);
    }""", {"width": video_width, "height": video_height})
    await page.evaluate(
        """arg => window.__webroomTestSeatUpdate({
          seats: [{ seat_id: arg.seatID, user_id: arg.owner, resolved: true }],
          host_user_id: arg.owner,
          share_user_id: arg.owner,
          share_resolved: true,
        })""", arg)
    await page.wait_for_function(
        """() => {
          const tile = document.querySelector('.tile[data-mid="share"]');
          const view = window.__webroomTestView();
          return tile && !tile.querySelector('video').hidden &&
            view.stageIDs.length === 1 && view.stageIDs[0] === 'share';
        }""", timeout=5000)


async def pick_share_fullscreen_mode(page, mode):
    """在共享悬浮层点「全屏」按钮打开两选项菜单并选一种模式。

    菜单第一项是网页全屏（mode='page'），第二项是真全屏（mode='browser'）。

    Open the two-option fullscreen menu from the share overlay button and pick a mode:
    'page' picks the first item (网页全屏), 'browser' picks the second (全屏).
    """
    assert mode in ("page", "browser"), mode
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => !document.getElementById('menu-pop').hidden", timeout=3000)
    index = 1 if mode == "page" else 2
    await page.click("#menu-pop .menu-opt:nth-child(%d)" % index)


SHARE_TRANSFORM_READER_JS = """() => {
  window.__readShareTransform = function () {
    const tile = document.querySelector('.tile[data-mid="share"]');
    const video = tile.querySelector('video');
    const transform = getComputedStyle(video).transform;
    let scale = 1, tx = 0, ty = 0;
    const match = transform && transform.match(/^matrix\\(([^)]+)\\)$/);
    if (match) {
      const parts = match[1].split(',').map(Number);
      scale = parts[0]; tx = parts[4]; ty = parts[5];
    }
    const rect = tile.getBoundingClientRect();
    const share = window.__webroomTestShare();
    const view = window.__webroomTestView();
    return {
      raw: transform, scale, tx, ty,
      zoomScale: share.zoomScale, zoomX: share.zoomX, zoomY: share.zoomY,
      transition: getComputedStyle(video).transitionDuration,
      left: rect.left, top: rect.top, width: rect.width, height: rect.height,
      pinned: view.pinned, stageIDs: view.stageIDs, stripIDs: view.stripIDs,
    };
  };
  window.__readShareBounds = function () {
    const tile = document.querySelector('.tile[data-mid="share"]');
    const video = tile.querySelector('video');
    const t = window.__readShareTransform();
    const rect = tile.getBoundingClientRect();
    const w = video.clientWidth || rect.width || 0;
    const h = video.clientHeight || rect.height || 0;
    const vw = video.videoWidth || 0;
    const vh = video.videoHeight || 0;
    let contentWidth = w, contentHeight = h;
    if (vw > 0 && vh > 0 && w > 0 && h > 0) {
      const videoAspect = vw / vh;
      const boxAspect = w / h;
      if (videoAspect > boxAspect) {
        contentWidth = w;
        contentHeight = w / videoAspect;
      } else {
        contentHeight = h;
        contentWidth = h * videoAspect;
      }
    }
    const scale = t.zoomScale || 1;
    return {
      width: w, height: h, contentWidth, contentHeight, scale,
      maxX: Math.max(0, (scale * contentWidth - w) / 2),
      maxY: Math.max(0, (scale * contentHeight - h) / 2),
      transform: t,
    };
  };
}"""


async def install_share_transform_reader(page):
    """安装共享画面 transform 与边界读取钩子，供多个浏览器用例共用。

    Installs the shared transform and pan-bound reader used by several browser cases.
    """
    await page.evaluate(SHARE_TRANSFORM_READER_JS)


SHARE_TOUCH_HELPERS_JS = """() => {
  window.__shareTouch = function (type, points, changed, selector) {
    const target = document.querySelector(selector || '.tile[data-mid="share"] video');
    function makeTouch(p) {
      return new Touch({
        identifier: p.id, target: target,
        clientX: p.x, clientY: p.y, pageX: p.x, pageY: p.y,
        radiusX: 4, radiusY: 4, force: 1,
      });
    }
    const touches = points.map(makeTouch);
    const changedTouches = (changed || points).map(makeTouch);
    target.dispatchEvent(new TouchEvent(type, {
      touches, targetTouches: touches, changedTouches, bubbles: true, cancelable: true,
    }));
  };
  window.__shareDoubleTap = function (x, y, selector) {
    const point = [{ id: 41, x: x, y: y }];
    window.__shareTouch('touchstart', point, point, selector);
    window.__shareTouch('touchend', [], point, selector);
    window.__shareTouch('touchstart', point, point, selector);
    window.__shareTouch('touchend', [], point, selector);
  };
  window.__shareRealTap = function (x, y, opts) {
    opts = opts || {};
    const selector = opts.selector || '.tile[data-mid="share"] video';
    const target = document.querySelector(selector);
    const pid = opts.pointerId || 61;
    const pointerBase = {
      bubbles: true, cancelable: true, clientX: x, clientY: y, button: 0,
      pointerId: pid, pointerType: 'touch', isPrimary: true,
    };
    target.dispatchEvent(new PointerEvent('pointerdown', pointerBase));
    window.__shareTouch('touchstart', [{ id: pid, x: x, y: y }],
      [{ id: pid, x: x, y: y }], selector);
    target.dispatchEvent(new PointerEvent('pointerup', pointerBase));
    window.__shareTouch('touchend', [], [{ id: pid, x: x, y: y }], selector);
    target.dispatchEvent(new MouseEvent('click', {
      bubbles: true, cancelable: true, clientX: x, clientY: y, detail: 1,
    }));
  };
  window.__shareRealDoubleTap = function (x, y, opts) {
    opts = opts || {};
    window.__shareRealTap(x, y, opts);
    window.__shareRealTap(x, y, opts);
    const selector = opts.selector || '.tile[data-mid="share"] video';
    const target = document.querySelector(selector);
    target.dispatchEvent(new MouseEvent('dblclick', {
      bubbles: true, cancelable: true, clientX: x, clientY: y, detail: 2,
    }));
  };
}"""


async def install_share_touch_helpers(page):
    """安装合成触摸与真实事件顺序辅助钩子，供触屏用例派发手势。

    Installs the synthetic touch and real-event-order helpers used by the touch cases.
    """
    await page.evaluate(SHARE_TOUCH_HELPERS_JS)


async def record_peer_connections(page):
    """Record every RTCPeerConnection so a test can inspect config and drive ICE state."""
    await page.add_init_script("""
      (() => {
        const Native = window.RTCPeerConnection;
        window.__fakePcs = [];
        function Wrapped(config) {
          const pc = new Native(config);
          window.__fakePcs.push({ pc: pc, config: config || {} });
          return pc;
        }
        Wrapped.prototype = Native.prototype;
        window.RTCPeerConnection = Wrapped;
      })();
    """)


async def capture_signaling_ws(page):
    """Keep the page's signaling WebSocket on window.__webroomTestWs before load.

    The Host-stop case needs to send one raw protocol frame over a real member
    connection (a non-Host asking to stop a share, and a Host asking to stop a
    non-sharer) without adding a production hook that writes arbitrary frames.
    """
    await page.add_init_script("""
      (() => {
        const Native = window.WebSocket;
        function Wrapped(url, protocols) {
          const ws = protocols === undefined ? new Native(url) : new Native(url, protocols);
          window.__webroomTestWs = ws;
          return ws;
        }
        Wrapped.prototype = Native.prototype;
        Wrapped.CONNECTING = Native.CONNECTING;
        Wrapped.OPEN = Native.OPEN;
        Wrapped.CLOSING = Native.CLOSING;
        Wrapped.CLOSED = Native.CLOSED;
        window.WebSocket = Wrapped;
      })();
    """)


async def join_without_media(page, stack, user_id, room_id=ROOM_ID):
    """Join with no camera and no microphone, so nothing is on the uplink.

    The page must be told before it loads: captureLocalMedia runs during startMeeting, so
    overriding getUserMedia after navigation is too late. An init script is the only hook
    that runs first.

    Both devices must fail for this path to trigger. Denying just video makes
    captureLocalMedia fall back to audio-only, which is a different case (chat works there,
    since one RTP stream exists). Rejecting everything is what leaves media.stream null and
    the uplink silent.

    The rejection reason has to look like a real denial — NotFoundError, which is what a
    machine with no devices reports — because the fallback chain catches every error and
    retries with narrower constraints, and a generic Error would still end in the same place
    but would not be what a user without hardware sees.
    """
    await page.add_init_script("""
      navigator.mediaDevices.getUserMedia = function () {
        return Promise.reject(new DOMException('no devices', 'NotFoundError'));
      };
    """)
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, room_id, user_id, ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => window.__webroomNegotiationCount === 1", timeout=30000)


async def seat_tiles(page):
    """The remote tiles currently shown, as {seat_id: {name, has_picture}}.

    has_picture is whether a video element is visible, which is the page's own answer
    to "am I showing a picture or a placeholder" — asserting a computed style instead
    would test the CSS rather than the decision.

    The lookup is document-wide, not scoped to #grid: with exactly two people the layout
    is one big window plus one corner window, so the remote tile is not in the grid at
    all. "Where the tile sits" is asserted separately, through __webroomTestView()'s
    gridIDs / stageIDs / stripIDs.
    """
    return await page.evaluate("""() => {
      const out = {};
      document.querySelectorAll('.tile[data-seat-id]').forEach(t => {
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
            "() => document.querySelectorAll('.tile[data-seat-id]').length === 1",
            timeout=20000)

        tiles = await seat_tiles(page)
        assert len(tiles) == 1, "expected 1 remote tile, got %r" % (tiles,)
        seat = list(tiles.values())[0]
        assert seat["name"] == USER_ID + "-b", \
            "expected the newcomer's name, got %r" % (seat["name"],)

        # 窗格存在还不够，它得被摆在某个容器里。存在性按文档范围查（两个人时窗格不在
        # 网格里），位置由视图钩子说。
        # Existence is not enough: the tile has to be laid out somewhere. Existence is
        # looked up document-wide (with two people the tile is not in the grid); where it
        # sits is what the view hook reports.
        view = await layout_view(page)
        placed = set(view["gridIDs"]) | set(view["stageIDs"]) | set(view["stripIDs"])
        assert placed, "the newcomer must be laid out somewhere: %r" % (view,)
        assert len(placed) == 2, \
            "the newcomer and the local preview must both be on screen: %r" % (view,)

        # A placeholder rather than a black box while the source has not registered or
        # no video has arrived. Either the hint says so or the placeholder is visible.
        assert seat["has_placeholder"] or seat["hint"] == "接入中", \
            "a member with no picture yet must show a placeholder, got %r" % (seat,)

        print("ok second joiner appears on the first with a placeholder", flush=True)

        # And symmetrically: the newcomer sees the first member.
        await other.wait_for_function(
            "() => document.querySelectorAll('.tile[data-seat-id]').length === 1",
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
        "() => document.querySelectorAll('.tile[data-seat-id]').length === 1",
        timeout=20000)

    # Close the second browser's context: the WebSocket dies without a leave frame,
    # which exercises the same cleanup path a crashed tab does.
    await other_ctx.close()

    await page.wait_for_function(
        "() => document.querySelectorAll('.tile[data-seat-id]').length === 0",
        timeout=20000)
    tiles = await seat_tiles(page)
    assert tiles == {}, "expected no remote tiles after departure, got %r" % (tiles,)
    print("ok departure removes the tile", flush=True)


async def test_error_frame_after_negotiation_keeps_the_meeting(page, stack, context, browser):
    """协商完成后的 error 是会中失败：toast 提示，不退会。

    走真实触发：Host 给只听成员点录制，信令服务回一帧 RECORDING_GATE 的 error。
    断言 toast 有对应文案、会议屏还在、入会屏的状态行没被写、协商次数没涨。
    独立房间名保证本用例的第一人是 Host，不依赖共享房间在上一用例后的清理时序。

    An error once negotiation is done is an in-meeting failure: a toast, not an
    eviction. Real trigger: the Host records a listen-only member and the
    signaling service answers a RECORDING_GATE error frame. The toast must carry
    the text, the meeting screen must stay, the join screen's status line must
    stay untouched, and the negotiation count must not grow. A private room
    name makes this test's first joiner the Host, independent of how fast the
    shared room was cleaned up after the previous test.
    """
    room = "e2e-err-ng"
    await join_as(page, stack, USER_ID + "-ng1", room)

    other_ctx = await browser.new_context()
    try:
        other = await other_ctx.new_page()
        await join_without_media(other, stack, USER_ID + "-ng2", room)

        await page.wait_for_function(
            "() => document.querySelectorAll('.tile[data-seat-id]').length === 1",
            timeout=20000)

        clicked = await page.evaluate("""(name) => {
          const tile = [...document.querySelectorAll('.tile[data-seat-id]')].find(
            el => (el.querySelector('.tile-name') || {}).textContent === name);
          if (!tile) return { ok: false };
          const rail = tile.querySelector('.tile-rail');
          if (rail) rail.hidden = false;
          const btn = tile.querySelector('.tile-record');
          btn.click();
          return { ok: true, userId: btn.dataset.userId };
        }""", USER_ID + "-ng2")
        assert clicked.get("ok"), "failed to click 录制 on the listen-only member"
        assert clicked["userId"] == USER_ID + "-ng2", clicked

        await page.wait_for_function(
            "() => { const t = document.querySelector('#meeting-toast');"
            "    return !!(t && !t.hidden && t.textContent.includes('对方尚未就绪')); }",
            timeout=10000)

        state = await page.evaluate("""() => ({
          meeting: !document.querySelector('#meeting-screen').hidden,
          join: !document.querySelector('#join-screen').hidden,
          status: document.querySelector('#join-status').textContent,
          negotiations: window.__webroomNegotiationCount,
        })""")
        assert state["meeting"] is True, \
            "a negotiated error must not evict anyone: %r" % state
        assert state["join"] is False, \
            "the join screen must stay hidden: %r" % state
        # 状态行可以留着入会时的旧文案，但会中的 error 文案绝不能写到那里：
        # 入会屏是藏着的，写了没人看得见，还顶掉了真正的 toast。
        # The status line may still carry the stale text from the join submit,
        # but the in-meeting error text must never land there: the join screen
        # is hidden, so writing there hides the reason instead of showing it.
        assert "对方尚未就绪" not in state["status"], \
            "an in-meeting error must not write the hidden join screen: %r" % state
        assert state["negotiations"] == 1, \
            "an in-meeting error must not renegotiate: %r" % state
        print("ok a negotiated error stays a toast inside the meeting", flush=True)
    finally:
        await other_ctx.close()


async def test_transfer_entry_disabled_while_recording(page, stack, context, browser):
    """录制进行中 Host 的转让入口变灰但仍可点，点击只说明原因，停录后恢复。

    拒绝本身由 Go 测试钉在服务端；只有浏览器能展示的是 Host 这一侧：房间有录制
    时转让按钮变灰，点一下弹出「结束录制后才允许转主持」且 Host 不变，停录的帧
    一到就恢复。录制标记在被录成员的窗格上，文案是「录制中」。录制状态经页面钩子
    按服务端真实帧形状注入，一条状态断言不必真写一份 MP4。独立房间名保证本用例
    的第一人是 Host，不依赖共享房间在上一用例后的清理时序。

    The refusal itself is pinned server-side by the Go suite; what only the
    browser can show is the Host's side of it: the transfer entry goes grey
    while the room has a recording, a click shows the refusal without changing
    Host, and the stop frame restores it. The recording mark sits on the
    recorded member's tile and reads 「录制中」. The recording state is fed
    through the page hook in the server's own frame shape, so a state assertion
    does not have to write a real MP4. A private room name makes this test's
    first joiner the Host, independent of how fast the shared room was cleaned
    up after the previous test.
    """
    room = "e2e-xfer"
    host = USER_ID + "-xfer1"
    member = USER_ID + "-xfer2"
    await join_as(page, stack, host, room)

    other_ctx = await browser.new_context()
    try:
        other = await other_ctx.new_page()
        await join_as(other, stack, member, room)

        await page.wait_for_function(
            "() => window.__webroomTestView() && window.__webroomTestView().transferTargets.length === 1",
            timeout=20000)
        before = await layout_view(page)
        assert before["transferTargets"] == [member], \
            "the Host's only transfer target is the member: %r" % (before,)
        assert before["transferControls"][0]["disabled"] is False, \
            "with no recording the transfer entry must be usable: %r" % (before,)
        assert before["transferControls"][0]["blocked"] is False, before

        # 点击断言只看本地对伪造录制态的反应，先断开 Host 的 WebSocket，
        # 免得迟到的真实 seat_update 把录制状态清掉。
        # The click assertion only observes the local reaction to the fabricated
        # recording state; disconnect the Host's WebSocket first so a late real
        # seat_update cannot clear it.
        await page.evaluate("() => window.__webroomTestDisconnect()")

        # 录 member 的整帧快照按服务端形状注入；标记出现在他的窗格上。
        # The whole snapshot naming the member as recorded is injected in the
        # server's shape; the mark appears on that member's tile.
        await page.evaluate("""(m) => {
          const seatID = window.__webroomTestFirstDownlinkSeat();
          window.__webroomTestSeatUpdate({
            seats: [{seat_id: seatID, user_id: m, stream: m, resolved: true}],
            recording_user_id: m,
          });
        }""", member)
        during = await layout_view(page)
        assert during["recordingUserID"] == member, during
        assert during["recordingCapsule"] == "录制中", during
        assert during["recordingTile"] == member, during

        # 同一帧灌进被录成员的页面：他不是 Host，窗格上不出现录制标记。
        # The same frame fed to the recorded member's page: they are not the
        # Host, so no recording mark is painted on a tile.
        await other.evaluate("""(m) => {
          window.__webroomTestSeatUpdate({
            seats: [],
            recording_user_id: m,
          });
        }""", member)
        recorded = await layout_view(other)
        assert recorded["recordingCapsule"] == "", recorded
        assert recorded["recordingTile"] == "", recorded
        assert during["transferControls"][0]["disabled"] is False, \
            "the transfer entry must stay clickable while recording: %r" % (during,)
        assert during["transferControls"][0]["blocked"] is True, \
            "while a recording is active the transfer entry must go grey: %r" % (during,)
        host_before = during["hostUserID"]
        await page.evaluate("""() => {
          const button = document.querySelector('.tile-rail:not([hidden]) .tile-transfer');
          button.click();
        }""")
        clicked = await page.evaluate("""() => {
          const text = document.querySelector('#meeting-toast-text');
          const toast = document.querySelector('#meeting-toast');
          return {
            hidden: !toast || toast.hidden,
            text: text ? text.textContent : '',
            hostUserID: window.__webroomTestView().hostUserID,
          };
        }""")
        assert clicked["hidden"] is False, clicked
        assert clicked["text"] == "结束录制后才允许转主持", clicked
        assert clicked["hostUserID"] == host_before, clicked
        await page.click("#meeting-toast-close")
        closed = await page.evaluate("""() => {
          const toast = document.querySelector('#meeting-toast');
          return toast ? toast.hidden : null;
        }""")
        assert closed is True, "the close button must dismiss the notice"

        # 停录的帧省略 recording_user_id；转让入口恢复。
        # The stop frame omits recording_user_id; the transfer entry restores.
        await page.evaluate("""(m) => {
          const seatID = window.__webroomTestFirstDownlinkSeat();
          window.__webroomTestSeatUpdate({
            seats: [{seat_id: seatID, user_id: m, stream: m, resolved: true}],
          });
        }""", member)
        after = await layout_view(page)
        assert after["recordingUserID"] == "", after
        assert after["recordingCapsule"] == "", after
        assert after["transferControls"][0]["disabled"] is False, \
            "after the stop the transfer entry must come back: %r" % (after,)
        assert after["transferControls"][0]["blocked"] is False, after
        print("ok transfer entry goes grey while recording, explains a click, and restores after stop", flush=True)
    finally:
        await other_ctx.close()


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
      window.__webroomTestSeatUpdate(seats);
      const first = document.querySelectorAll('.tile[data-seat-id]').length;
      window.__webroomTestSeatUpdate(seats);
      const second = document.querySelectorAll('.tile[data-seat-id]').length;
      /* 同一份快照重放两次之后，占位与名字不应变化。 */
      const name = document.querySelector('.tile[data-seat-id] .tile-name');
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
    await page.evaluate("() => { if (window.__webroomTestDisconnect) window.__webroomTestDisconnect(); }")

    result = await page.evaluate("""async () => {
      /* 座位号不能写死：Locale 里只有「除本人外」的座位，本人那一号不存在。写死 1 时
         若本人正好坐 1 号，bySeat 里就没有这一项，断言会静默退化成对空窗格的检查
         （第一版正是如此）。从 Layout 取一个真实存在的下行座位。
         The seat number must not be hard-coded: a Layout only carries Seats other than
         the recipient's own, so "1" is absent whenever the recipient holds Seat 1. With
         a hard-coded 1 the bySeat entry is missing and the assertion silently degrades
         into checking an empty tile (the first version did exactly that). Take a real
         downlink Seat from the Layout. */
      const seatID = window.__webroomTestFirstDownlinkSeat();
      if (seatID === null) return { error: 'no downlink seat in Layout' };
      const tile = () => document.querySelector('.tile[data-seat-id="' + seatID + '"]');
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
      window.__webroomTestSeatUpdate([{seat_id: seatID, user_id: 'dave', stream: 'dave', resolved: true}]);
      if (!await waitTile()) return { error: 'tile never appeared for seat ' + seatID };
      /* 不能假设此刻还没有流：ontrack 在入会协商时就已触发，空座位的下行 m-line 同样
         会给出 track，所以窗格可能已经有画面。本节只观察「有流时的两种 resolved」，
         「没流时的占位」由下面的 unresolved 分支覆盖。
         Do not assume there is no stream yet: ontrack fires during join negotiation for
         every downlink m-line, vacant or not, so the tile may already have a picture.
         This section observes both resolved states with a stream present; the
         no-stream placeholder is covered by the unresolved branch below. */
      const mid = window.__webroomTestSeatVideoMid(seatID);      /* 用 canvas 造一条一定有 video track 的流。不能指望 getUserMedia：无摄像头的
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
      window.__webroomTestRemoteStream(mid, cam);
      await new Promise(r => setTimeout(r, 300));

      const afterResolved = {
        video_hidden: tile().querySelector('video').hidden,
        placeholder_hidden: tile().querySelector('.tile-placeholder').hidden,
        hint: tile().querySelector('.tile-hint').textContent,
      };

      window.__webroomTestSeatUpdate([{seat_id: seatID, user_id: 'dave', stream: 'dave', resolved: false}]);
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

    # 53fb7074 的拍板：有轨时画面显隐只看 srcObject，不看 resolved——入会/换源的缝上
    # resolved 会短暂翻假，此时藏画就是用户看到的「闪一下 → 黑屏 → 再出画」。所以
    # unresolved 翻转**不得**拽走正在播的画面；「没轨时的占位」由
    # test_resolved_without_video_keeps_placeholder 覆盖。
    # The 53fb7074 call: with a track attached, visibility follows srcObject alone, not
    # resolved — resolved briefly flips false on the join/re-source seam, and hiding the
    # picture there is the flash -> black -> picture the user sees. An unresolved flip
    # must therefore NOT yank a playing picture; the no-track placeholder is covered by
    # test_resolved_without_video_keeps_placeholder.
    assert result["afterUnresolved"]["video_hidden"] is False, \
        "an unresolved flip must not yank a playing picture, got %r" % (result,)
    assert result["afterUnresolved"]["placeholder_hidden"] is True, \
        "the placeholder stays hidden while the picture plays, got %r" % (result,)
    assert result["afterUnresolved"]["hint"] == "", \
        "the hint stays empty while the picture plays, got %r" % (result,)

    print("ok a resolution flip keeps a playing picture on the seam", flush=True)


async def test_resolved_without_video_keeps_placeholder(page, stack):
    """Assertion: a resolved Seat whose stream has no video track keeps the placeholder
    and says it is waiting, rather than showing an empty element.

    This is the state a member sits in between "the media plane registered my source"
    and "my first video frame arrived", and also the state of a member publishing audio
    only. Rendering a black rectangle here is the failure mode ticket 05 names.
    """
    await join_as(page, stack, USER_ID + "-g")
    await page.evaluate("() => window.__webroomTestDisconnect()")

    result = await page.evaluate("""async () => {
      const seatID = window.__webroomTestFirstDownlinkSeat();
      if (seatID === null) return { error: 'no downlink seat in Layout' };
      const tile = () => document.querySelector('.tile[data-seat-id="' + seatID + '"]');

      window.__webroomTestSeatUpdate([{seat_id: seatID, user_id: 'erin', stream: 'erin', resolved: true}]);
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
      window.__webroomTestRemoteStream(window.__webroomTestSeatVideoMid(seatID), dest.stream);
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


async def test_video_muted_keeps_placeholder_with_track(page, stack):
    """Assertion: a resolved Seat with a live video track still shows the placeholder
    when that occupant reports video_muted.

    Host-muted keeps a black (or live) track on the wire so the last frame does not
    freeze under the hood; the Tile must hide that track and show the avatar.
    """
    await join_as(page, stack, USER_ID + "-vm")
    await page.evaluate("() => window.__webroomTestDisconnect()")

    result = await page.evaluate("""async () => {
      const seatID = window.__webroomTestFirstDownlinkSeat();
      if (seatID === null) return { error: 'no downlink seat in Layout' };
      const tile = () => document.querySelector('.tile[data-seat-id="' + seatID + '"]');

      window.__webroomTestSeatUpdate([{seat_id: seatID, user_id: 'vera', stream: 'vera', resolved: true}]);
      for (let i = 0; i < 100 && !tile(); i++) await new Promise(r => setTimeout(r, 20));
      if (!tile()) return { error: 'tile never appeared' };

      const canvas = document.createElement('canvas');
      canvas.width = 64; canvas.height = 48;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#3a7'; ctx.fillRect(0, 0, 64, 48);
      window.__webroomTestRemoteStream(window.__webroomTestSeatVideoMid(seatID), canvas.captureStream(5));
      await new Promise(r => setTimeout(r, 300));

      const before = {
        video_hidden: tile().querySelector('video').hidden,
        placeholder_hidden: tile().querySelector('.tile-placeholder').hidden,
      };

      window.__webroomTestReceiveState({
        kind: 'state', from: 'vera', audio_muted: false, video_muted: true,
      });
      await new Promise(r => setTimeout(r, 50));

      const afterMuted = {
        video_hidden: tile().querySelector('video').hidden,
        placeholder_hidden: tile().querySelector('.tile-placeholder').hidden,
        hint: tile().querySelector('.tile-hint').textContent,
        rail: (tile().querySelector('.tile-mute-video') || {}).getAttribute('aria-label'),
      };

      window.__webroomTestReceiveState({
        kind: 'state', from: 'vera', audio_muted: false, video_muted: false,
      });
      await new Promise(r => setTimeout(r, 50));

      const afterUnmuted = {
        video_hidden: tile().querySelector('video').hidden,
        placeholder_hidden: tile().querySelector('.tile-placeholder').hidden,
        rail: (tile().querySelector('.tile-mute-video') || {}).getAttribute('aria-label'),
      };

      return { seatID, before, afterMuted, afterUnmuted };
    }""")

    assert result.get("error") is None, "test setup failed: %r" % (result,)
    assert result["before"]["video_hidden"] is False, \
        "a live track must show before mute: %r" % (result,)
    assert result["before"]["placeholder_hidden"] is True, \
        "placeholder must hide before mute: %r" % (result,)
    assert result["afterMuted"]["video_hidden"] is True, \
        "video_muted must hide the picture even with a track: %r" % (result,)
    assert result["afterMuted"]["placeholder_hidden"] is False, \
        "video_muted must show the placeholder: %r" % (result,)
    assert result["afterMuted"]["hint"] != "等待画面", \
        "camera-off must not read as waiting for a picture: %r" % (result,)
    assert result["afterMuted"]["rail"] == "恢复摄", \
        "rail label must flip to restore when off: %r" % (result,)
    assert result["afterUnmuted"]["video_hidden"] is False, \
        "clearing video_muted must show the picture again: %r" % (result,)
    assert result["afterUnmuted"]["placeholder_hidden"] is True, \
        "clearing video_muted must hide the placeholder: %r" % (result,)
    assert result["afterUnmuted"]["rail"] == "禁摄", \
        "rail label must flip back to forbid when on: %r" % (result,)
    print("ok video_muted keeps the placeholder while a track is attached", flush=True)


async def test_media_rail_icons_follow_mute_state(page, stack):
    """Assertion: mute/camera rail icons follow state (slash when off), not the
    click-preview action glyph."""
    await join_as(page, stack, USER_ID + "-ri")
    await page.evaluate("() => window.__webroomTestDisconnect()")

    result = await page.evaluate("""async () => {
      const seatID = window.__webroomTestFirstDownlinkSeat();
      if (seatID === null) return { error: 'no downlink seat in Layout' };
      const tile = () => document.querySelector('.tile[data-seat-id="' + seatID + '"]');
      window.__webroomTestSeatUpdate([{seat_id: seatID, user_id: 'rita', stream: 'rita', resolved: true}]);
      for (let i = 0; i < 100 && !tile(); i++) await new Promise(r => setTimeout(r, 20));
      if (!tile()) return { error: 'tile never appeared' };

      /* micOff uses "m2 2 20 20"; camOff uses "M2 2l20 20". Both are the slash. */
      const slash = (btn) => !!(btn && /m2 2 20 20|M2 2l20 20/i.test(btn.innerHTML));
      const audio = () => tile().querySelector('.tile-mute-audio');
      const video = () => tile().querySelector('.tile-mute-video');

      const onState = {
        audioSlash: slash(audio()),
        videoSlash: slash(video()),
        audioLabel: audio().getAttribute('aria-label'),
        videoLabel: video().getAttribute('aria-label'),
      };

      window.__webroomTestReceiveState({
        kind: 'state', from: 'rita', audio_muted: true, video_muted: true,
      });
      const offState = {
        audioSlash: slash(audio()),
        videoSlash: slash(video()),
        audioLabel: audio().getAttribute('aria-label'),
        videoLabel: video().getAttribute('aria-label'),
      };
      return { onState, offState };
    }""")

    assert result.get("error") is None, "test setup failed: %r" % (result,)
    assert result["onState"]["audioSlash"] is False, \
        "open mic must not show a slash: %r" % (result,)
    assert result["onState"]["videoSlash"] is False, \
        "open camera must not show a slash: %r" % (result,)
    assert result["onState"]["audioLabel"] == "禁麦", result
    assert result["onState"]["videoLabel"] == "禁摄", result
    assert result["offState"]["audioSlash"] is True, \
        "muted mic must show a slash: %r" % (result,)
    assert result["offState"]["videoSlash"] is True, \
        "muted camera must show a slash: %r" % (result,)
    assert result["offState"]["audioLabel"] == "恢复麦", result
    assert result["offState"]["videoLabel"] == "恢复摄", result
    print("ok media rail icons follow mute state", flush=True)


async def test_host_mute_camera_does_not_blank_other_tiles(page, stack, context, browser):
    """Assertion: Host-muting one Member's camera must not blacken another Member's Tile.

    BUNDLE often shares event.streams[0] across mids. Binding that bag and taking
    getVideoTracks()[0] makes every Tile play the first video track; when that
    Member is Host-muted to a 160x90 black canvas, siblings go black too while the
    sidebar still says their camera is on.
    """
    room_user = USER_ID + "-iso"
    await join_as(page, stack, room_user + "1")

    ctx2 = await browser.new_context()
    ctx3 = await browser.new_context()
    try:
        p2 = await ctx2.new_page()
        p3 = await ctx3.new_page()
        await join_as(p2, stack, room_user + "2")
        await join_as(p3, stack, room_user + "3")

        name2 = room_user + "2"
        name3 = room_user + "3"
        for _ in range(50):
            names = await page.evaluate(
                """() => [...document.querySelectorAll('.tile[data-seat-id] .tile-name')]
                   .map(n => n.textContent)""")
            if name2 in names and name3 in names:
                break
            await asyncio.sleep(0.2)
        else:
            raise AssertionError("remotes never appeared on the Host")

        async def tile_probe():
            return await page.evaluate("""(names) => {
              const [n2, n3] = names;
              const read = (name) => {
                const t = [...document.querySelectorAll('.tile[data-seat-id]')].find(
                  el => (el.querySelector('.tile-name') || {}).textContent === name);
                if (!t) return null;
                const v = t.querySelector('video');
                const ph = t.querySelector('.tile-placeholder');
                const cam = t.querySelector('.tile-mute-video');
                const tr = v && v.srcObject && v.srcObject.getVideoTracks
                  ? v.srcObject.getVideoTracks()[0] : null;
                let luma = null;
                if (v && !v.hidden && v.videoWidth) {
                  try {
                    const c = document.createElement('canvas');
                    c.width = 16; c.height = 16;
                    const g = c.getContext('2d');
                    g.drawImage(v, 0, 0, 16, 16);
                    const d = g.getImageData(0, 0, 16, 16).data;
                    let s = 0;
                    for (let i = 0; i < d.length; i += 4) s += d[i] + d[i + 1] + d[i + 2];
                    luma = s / (16 * 16 * 3);
                  } catch (err) { luma = null; }
                }
                return {
                  has_picture: !!(v && !v.hidden),
                  ph_hidden: !!(ph && ph.hidden),
                  cam: cam ? cam.getAttribute('aria-label') : null,
                  trackId: tr ? tr.id : null,
                  wh: v ? [v.videoWidth, v.videoHeight] : null,
                  luma: luma,
                };
              };
              const people = window.__webroomTestSidebar ? window.__webroomTestSidebar() : null;
              return { t2: read(n2), t3: read(n3), people };
            }""", [name2, name3])

        before = None
        for _ in range(40):
            before = await tile_probe()
            if (before["t2"] and before["t2"]["has_picture"] and
                    before["t3"] and before["t3"]["has_picture"] and
                    before["t2"]["trackId"] and before["t3"]["trackId"]):
                break
            await asyncio.sleep(0.25)
        assert before and before["t2"]["has_picture"] and before["t3"]["has_picture"], \
            "both remotes need a picture before mute: %r" % (before,)
        assert before["t2"]["trackId"] != before["t3"]["trackId"], \
            "each Seat Tile must already own a distinct video track: %r" % (before,)

        clicked = await page.evaluate("""(name) => {
          const tile = [...document.querySelectorAll('.tile[data-seat-id]')].find(
            el => (el.querySelector('.tile-name') || {}).textContent === name);
          if (!tile) return { ok: false };
          const rail = tile.querySelector('.tile-rail');
          if (rail) rail.hidden = false;
          const btn = tile.querySelector('.tile-mute-video');
          btn.click();
          return { ok: true, userId: btn.dataset.userId };
        }""", name2)
        assert clicked.get("ok"), "failed to click 禁摄 on %s" % name2

        after = None
        for _ in range(40):
            after = await tile_probe()
            if after["t2"] and (not after["t2"]["has_picture"] or after["t2"]["cam"] == "恢复摄"):
                break
            await asyncio.sleep(0.25)
        await asyncio.sleep(0.5)
        after = await tile_probe()

        assert after["t2"]["cam"] == "恢复摄" or not after["t2"]["has_picture"], \
            "user2 must show camera-off UI: %r" % (after,)
        rows = (after.get("people") or {}).get("rows") or []
        row2 = next((r for r in rows if r.get("name") == name2), None)
        row3 = next((r for r in rows if r.get("name") == name3), None)
        assert row2 and row2.get("cameraOff") is True, \
            "sidebar must mark user2 camera off: %r" % (after.get("people"),)
        assert row3 and row3.get("cameraOff") is False, \
            "sidebar must keep user3 camera on: %r" % (after.get("people"),)

        assert after["t3"]["has_picture"] is True, \
            "user3 Tile must keep a visible picture: %r" % (after,)
        assert after["t3"]["cam"] == "禁摄", \
            "user3 rail must stay 禁摄: %r" % (after,)
        # Black canvas from Host-mute is 160x90 with near-zero luma. A live fake
        # camera stays larger / brighter.
        wh = after["t3"]["wh"] or [0, 0]
        luma = after["t3"]["luma"]
        blanked = (wh[0] <= 160 and wh[1] <= 90 and (luma is None or luma < 5))
        assert not blanked, \
            "user3 must not show the Host-mute black canvas: %r" % (after,)
        assert after["t3"]["trackId"] != after["t2"]["trackId"], \
            "user3 must not share user2's video track after mute: %r" % (after,)

        print("ok host-mute camera on one Member leaves the other Tile live", flush=True)
    finally:
        await ctx2.close()
        await ctx3.close()


async def media_state(page):
    """The media controls as the page currently presents them."""
    return await page.evaluate("""() => {
      const sel = document.querySelector('#select-tier');
      const field = sel.closest('.meeting-field');
      const local = document.querySelector('.tile[data-mid="local"]');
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
        local_cam_badge: (() => {
          const el = local && local.querySelector('.tile-badge.cam-off .badge-text');
          return el ? el.textContent : '';
        })(),
        track_settings: track ? track.getSettings() : null,
        toast: (() => { const t = document.querySelector('#meeting-toast');
                        return t && !t.hidden ? t.textContent : ''; })(),
        negotiations: window.__webroomNegotiationCount,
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
      const v = document.querySelector('.tile[data-mid="local"] video');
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
        "() => document.querySelector('.tile[data-mid=\"local\"] video').hidden === true",
        timeout=15000)
    off = await media_state(page)

    assert off["local_video_hidden"] is True, \
        "camera off must hide the video element, got %r" % (off,)
    assert off["local_hint"] == "", \
        "camera off must not use the centred hint, got %r" % (off,)
    assert off["local_cam_badge"] == "摄像头关", \
        "camera off must use the same badge row as mute, got %r" % (off,)
    assert off["cam_text"] == "摄像头关", "expected the off label, got %r" % (off,)
    assert off["negotiations"] == 1, \
        "turning the camera off must not renegotiate, got %r" % (off,)

    # The placeholder carries the initials, which is what makes the tile identifiable
    # without a picture.
    placeholder = await page.evaluate("""() => {
      const p = document.querySelector('.tile[data-mid="local"] .tile-placeholder');
      return { hidden: p.hidden, text: p.textContent };
    }""")
    assert placeholder["hidden"] is False, "the avatar must be visible: %r" % (placeholder,)
    assert placeholder["text"] != "", "the avatar must carry initials: %r" % (placeholder,)

    # 麦和摄像头同时关着时，两枚胶囊在名字右侧并排，静音在前。
    # With both off, the two badges sit in one row to the right of the name, mute first.
    await page.click("#btn-mic")
    await page.wait_for_function(
        "() => document.querySelector('#btn-mic').getAttribute('aria-pressed') === 'true'",
        timeout=5000)
    both = await page.evaluate("""() => [...document.querySelectorAll(
      '.tile[data-mid="local"] .tile-meta .tile-badge .badge-text')].map(el => el.textContent)""")
    assert both == ["已静音", "摄像头关"], both
    await page.click("#btn-mic")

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
      const s = window.__webroomTestMediaState();
      return { camOn: s.camOn, videoTrack: s.videoTrack };
    }""")
    assert tracks_off["camOn"] is False, "camera must be off: %r" % (tracks_off,)
    assert tracks_off["videoTrack"] in (None, "ended"), \
        "camera off must stop (not just disable) the video track, got %r" % (tracks_off,)

    await page.click("#btn-cam")
    await page.wait_for_function(
        "() => document.querySelector('.tile[data-mid=\"local\"] video').hidden === false",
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
                 const v = document.querySelector('.tile[data-mid="local"] video');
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
      const v = document.querySelector('.tile[data-mid="local"] video');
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
      window.__webroomTestOriginalGetUserMedia = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
      navigator.mediaDevices.getUserMedia = function (constraints) {
        const wants1080 = constraints && constraints.video &&
                          constraints.video.height && constraints.video.height.ideal >= 1080;
        if (wants1080) {
          return Promise.reject(new DOMException('in use', 'NotReadableError'));
        }
        return window.__webroomTestOriginalGetUserMedia(constraints);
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
             const v = document.querySelector('.tile[data-mid="local"] video');
             const tr = v && v.srcObject ? v.srcObject.getVideoTracks()[0] : null;
             if (!tr || tr.readyState !== 'live') return false;
             const s = tr.getSettings();
             return !!(s && s.height);
           }""",
        timeout=20000)
    state = await media_state(page)

    assert "占用" in state["toast"], \
        "the failure must name the reason, got %r" % (state["toast"],)
    assert "已保留原分辨率" in state["toast"], \
        "a successful rollback must keep the old-resolution claim, got %r" % (state["toast"],)
    assert "摄像头已关闭" not in state["toast"], \
        "a successful rollback must not say the camera is off, got %r" % (state["toast"],)
    assert state["tier"] == "720", \
        "a failed switch must keep the old tier in the select, got %r" % (state,)
    assert state["track_settings"]["height"] == 720, \
        "a failed switch must keep the old stream, got %r" % (state,)
    assert state["negotiations"] == 1, \
        "a failed switch must not renegotiate, got %r" % (state,)
    print("ok failed tier switch keeps the old tier and explains why", flush=True)


async def test_failed_tier_rollback_turns_the_camera_off(page, stack):
    """Assertion: a switch whose rollback also fails turns the camera off and says so.

    The success path claims the old resolution was kept. Both acquisitions fail here,
    so that claim must be gone, the toast must say the camera is off, and the preview
    must actually be off.
    """
    await join_as(page, stack, USER_ID + "-tierdead")

    # 入会时摄像头已经取到。从这里起每次 getUserMedia 都失败，包括回滚时按原档位的那一次重取。
    # Join has already acquired a camera. From here every getUserMedia fails, including
    # the rollback's re-acquire at the previous tier.
    await page.evaluate("""() => {
      navigator.mediaDevices.getUserMedia = function () {
        return Promise.reject(new DOMException('in use', 'NotReadableError'));
      };
    }""")

    await page.select_option("#select-tier", "1080")
    await page.wait_for_function(
        """() => {
             const t = document.querySelector('#meeting-toast');
             const text = t && !t.hidden ? t.textContent : '';
             return text.indexOf('摄像头已关闭') !== -1
                 && document.querySelector('#btn-cam .meeting-btn-text').textContent === '摄像头关';
           }""",
        timeout=20000)
    state = await media_state(page)
    track = await page.evaluate("""() => {
      const v = document.querySelector('.tile[data-mid="local"] video');
      const tr = v && v.srcObject ? v.srcObject.getVideoTracks()[0] : null;
      return tr ? tr.readyState : 'none';
    }""")

    assert "摄像头已关闭" in state["toast"], \
        "a failed rollback must say the camera is off, got %r" % (state["toast"],)
    assert "已保留原分辨率" not in state["toast"], \
        "a failed rollback must drop the kept-resolution claim, got %r" % (state["toast"],)
    assert state["cam_text"] == "摄像头关", \
        "a failed rollback must label the camera off, got %r" % (state,)
    assert state["local_cam_badge"] == "摄像头关", \
        "a failed rollback must badge the local tile, got %r" % (state,)
    assert state["local_video_hidden"] is True, \
        "a failed rollback must hide the preview, got %r" % (state,)
    assert track != "live", \
        "a failed rollback must not leave a live video track, got %r" % (track,)
    assert state["negotiations"] == 1, \
        "a failed rollback must not renegotiate, got %r" % (state,)
    print("ok a failed tier rollback turns the camera off and says so", flush=True)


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


async def test_tier_stack_without_720_starts_at_480(page, stack):
    """断言：能力栈是 {480,1080}（恰好缺 720）时，初始档落在 480p，不是栈顶。

    真实页面里这样的栈造不出来：裁剪只读 height.max 一个数、按档位升序各比一次，
    单调的比法永远留不住「有 1080 却没有 720」。所以这是给初始档位函数喂一个
    合同输入——两档、含 480 兜底、默认档不在——断言它落 480。造栈的办法是让
    max 每次比较读到不同的值（见下），裁剪与初始选择都走真实代码。

    An assertion that a {480,1080} capability stack — 720 exactly missing —
    starts at 480p instead of the top. The real page can never prune to this
    stack: pruning reads one height.max and compares it once per tier in
    ascending order, a monotonic comparison that cannot keep 1080 while
    dropping 720. So this feeds the initial-tier pick a contract input — two
    tiers, the 480 fallback present, the default absent — and asserts 480
    wins. The stack is built by making max read a different value per
    comparison (below); pruning and the initial pick both run the real code.
    """
    await page.add_init_script("""
      (() => {
        /* height.max 必须是带 valueOf 的对象，不能是真数：真数对三档单调，裁不出
           「留 1080、去 720」的栈。三次比较依次读到 1100（480 过）、500（720 不过）、
           1100（1080 过）；filter 按升序逐档比，读值次序是确定的。取流不受影响。
           height.max has to be an object with valueOf, never a plain number:
           a plain number compares monotonically and cannot keep 1080 while
           dropping 720. The three comparisons read 1100 (480 passes), 500
           (720 fails), 1100 (1080 passes); filter visits the tiers in
           ascending order, so the sequence is deterministic. Acquisition is
           untouched. */
        const original = MediaStreamTrack.prototype.getCapabilities;
        Object.defineProperty(MediaStreamTrack.prototype, 'getCapabilities', {
          configurable: true, writable: true,
          value: function () {
            const caps = original.call(this);
            if (this.kind === 'video' && caps && caps.height) {
              const probes = [1100, 500, 1100];
              caps.height = { max: { valueOf() { return probes.length ? probes.shift() : 0; } } };
            }
            return caps;
          }
        });
      })();
    """)
    await join_as(page, stack, USER_ID + "-pair")
    state = await media_state(page)

    assert state["tiers"] == ["480", "1080"], \
        "the {480,1080} capability stack must offer exactly those two tiers: %r" % (state,)
    assert state["tier"] == "480", \
        "two tiers with 720 missing must start at 480p, not at the top: %r" % (state,)
    print("ok a {480,1080} stack starts at 480p", flush=True)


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
    await page.wait_for_function(
        """() => {
          const d = window.__webroomTestDevices();
          return d && d.micHidden === true && d.camHidden === true;
        }""",
        timeout=10000)
    print("ok listen-only hides the tier control and the device pickers", flush=True)


async def layout_view(page):
    """The view shape the renderer currently has."""
    return await page.evaluate("() => window.__webroomTestView()")


def grid_column_count(columns_css):
    """Parse the N out of `repeat(N, minmax(0px, …))` the renderer writes.

    Tracks are capped at the computed tile width in pixels (letterbox-safe). Assert the
    column *count*, not the old unbounded `1fr` string.
    """
    match = re.match(r"repeat\((\d+),\s*minmax\(0px,", columns_css or "")
    assert match, "expected repeat(N, minmax(0px, …)), got %r" % (columns_css,)
    return int(match.group(1))


async def seed_seats(page, seat_ids):
    """Fabricate occupied Seats through the real seat_update path.

    The grid geometry and pinning are pure client logic; what matters here is that the
    renderer builds one tile per occupied Seat. Fabricating the snapshot is the only way to
    reach 5+ tiles, since a real room would need that many browsers.

    The WebSocket is detached first: the server keeps pushing its own seat_update, and a
    push landing between the fabricate and the assertion silently restores the real (nearly
    empty) room. Measured — without this the pin assertions failed one round-trip later.
    """
    await page.evaluate("() => { if (window.__webroomTestDisconnect) window.__webroomTestDisconnect(); }")
    seats = [{"seat_id": sid, "user_id": "u" + sid, "resolved": False} for sid in seat_ids]
    await page.evaluate("s => window.__webroomTestSeatUpdate(s)", seats)
    await page.wait_for_function(
        "n => document.querySelectorAll('.tile[data-seat-id]').length >= n",
        arg=len(seat_ids), timeout=5000)


async def test_grid_columns_follow_the_container(page, stack):
    """Assertion: the grid's column count follows the container size, not a fixed table.

    Measured from the inline grid-template-columns the renderer writes, because that is what
    actually decides the layout — asserting the pure function alone would only re-test what
    the unit suite already covers.

    The expected counts below are the ones the container-driven rule produces at the default
    1280x720 viewport, where the sidebar starts collapsed and the tile area is 1256x558 (the
    dock still takes its bottom strip). The second half of the case is the point of ticket 11:
    the same head count in a smaller area gives a different column count.
    """
    await join_as(page, stack, USER_ID + "-grid")

    # 本地预览本身算一个可见窗格，所以远端座位数取「目标人数 - 1」。
    # The local preview is itself a visible tile, so take (target - 1) remote Seats.
    cases = [
        (1, 1),  # only the local preview
        (3, 3),
        (4, 3),
        (6, 3),
        (9, 4),
    ]

    for total, expected_columns in cases:
        remote = ["%d" % (100 + i) for i in range(total - 1)]
        # 座位表是整房快照，重放会覆盖上一轮，所以每轮直接给全量。
        # The snapshot is whole-room, so replaying replaces the previous round.
        await seed_seats(page, remote)
        view = await layout_view(page)
        assert len(view["order"]) == total, \
            "%d people should yield %d tiles, got %r" % (total, total, view)
        assert grid_column_count(view["columns"]) == expected_columns, \
            "%d people need %d columns at 1280x720, got %r" % (total, expected_columns, view["columns"])
        assert view["gridHidden"] is False, "unpinned means the plain grid: %r" % (view,)
        assert view["stageViewHidden"] is True, \
            "unpinned must not show a strip, got %r" % (view,)
        print("ok %d people use %d columns" % (total, expected_columns), flush=True)

    # 正好两个人时布局是「一个大窗 + 一个角落小窗」，网格根本不出现，所以没有列数可看。
    # 断言这一点，而不是去读一个不存在的网格几何。
    # With exactly two people the layout is one big window plus one corner window; the grid
    # is not on screen at all and has no column count to read. Assert that instead of
    # reading a grid geometry that is not there.
    await seed_seats(page, ["150"])
    two = await layout_view(page)
    assert two["gridHidden"] is True, "two people use the PiP view: %r" % (two,)
    assert two["stageViewHidden"] is False, "the PiP view is on screen: %r" % (two,)

    # 同一串人数，换一个更矮的容器，列数就得跟着变：磁贴区的高度装不下三行了。
    # The same head count in a shorter area must give a different column count: the tile
    # area is too short for three rows.
    await seed_seats(page, ["%d" % (100 + i) for i in range(8)])
    await page.set_viewport_size({"width": 1280, "height": 480})
    await page.wait_for_timeout(150)
    view = await layout_view(page)
    assert grid_column_count(view["columns"]) == 5, \
        "9 people in a 480px-tall window need 5 columns, got %r" % (view["columns"],)

    # 算出来的几何要真的放得下：窗格区不能出现纵向滚动条。
    # The computed geometry has to actually fit: the tile area must not scroll.
    fits = await page.evaluate(
        """() => {
          const g = document.getElementById('grid');
          return {scroll: g.scrollHeight, client: g.clientHeight};
        }""")
    assert fits["scroll"] <= fits["client"] + 1, \
        "the tile area must not scroll: %r" % (fits,)
    print("ok the column count follows the container", flush=True)


async def test_solo_hides_name_and_letterboxes(page, stack):
    """Alone: hide the name pill (keep mute badge); short/wide viewport must not scroll."""
    await join_as(page, stack, USER_ID + "-solo-ui")
    await await_first_layout(page)

    alone = await page.evaluate("""() => {
      const name = document.querySelector('.tile[data-mid="local"] .tile-name');
      return { hidden: name ? name.hidden : null, text: name ? name.textContent : null };
    }""")
    assert alone["hidden"] is True, "solo room hides the name pill: %r" % (alone,)
    assert alone["text"] and "本地预览" in alone["text"], \
        "the pill still carries the local label when shown later: %r" % (alone,)

    await page.click("#btn-mic")
    await page.wait_for_function(
        "() => document.querySelector('#btn-mic').getAttribute('aria-pressed') === 'true'",
        timeout=5000)
    muted = await page.evaluate("""() => {
      const badge = document.querySelector('.tile[data-mid="local"] .tile-badge.muted');
      const name = document.querySelector('.tile[data-mid="local"] .tile-name');
      return {
        badgeVisible: !!(badge && !badge.hidden),
        badgeText: badge ? badge.textContent : null,
        nameHidden: name ? name.hidden : null,
      };
    }""")
    assert muted["badgeVisible"] is True, "mute badge stays visible when alone: %r" % (muted,)
    assert muted["badgeText"] == "已静音", "expected 已静音, got %r" % (muted,)
    assert muted["nameHidden"] is True, "name stays hidden while muted alone: %r" % (muted,)

    # 宽而矮：一人 letterbox，窗格区不能滚。
    await page.set_viewport_size({"width": 1600, "height": 500})
    await page.wait_for_timeout(150)
    fits = await page.evaluate("""() => {
      const g = document.getElementById('grid');
      return {scroll: g.scrollHeight, client: g.clientHeight, columns: g.style.gridTemplateColumns};
    }""")
    assert fits["scroll"] <= fits["client"] + 1, \
        "solo letterbox must not scroll: %r" % (fits,)
    assert grid_column_count(fits["columns"]) == 1, \
        "solo grid is one column: %r" % (fits,)

    # 第三人进网格后名字回来（两人是 PiP，不算网格里的对照）。
    await seed_seats(page, ["201", "202"])
    named = await page.evaluate("""() => {
      return Array.from(document.querySelectorAll('.tile .tile-name')).map(n => ({
        hidden: n.hidden, text: n.textContent,
      }));
    }""")
    assert len(named) >= 2, "expected name pills once others join: %r" % (named,)
    assert all(not n["hidden"] for n in named), \
        "names show once more than one tile is visible: %r" % (named,)
    print("ok solo hides name, keeps mute badge, and letterboxes", flush=True)


async def test_solo_click_never_switches(page, stack):
    """Alone: the switch is hidden and clicking the tile changes nothing (ticket 06)."""
    await join_as(page, stack, USER_ID + "-solo-noswitch")
    await await_first_layout(page)

    before = await layout_view(page)
    assert before["pinned"] is None, "precondition: solo starts unpinned: %r" % (before,)
    assert before["gridHidden"] is False, "precondition: solo starts on the grid: %r" % (before,)

    seg = await page.evaluate(
        "() => document.querySelector('.view-seg') ? document.querySelector('.view-seg').hidden : null")
    assert seg is True, "the grid/speaker switch is hidden while alone: %r" % (seg,)

    # 单人点自己的窗格：布局必须纹丝不动，连 pin 的内部状态都不该写。
    # Clicking your own tile while alone: nothing may move, not even the hidden pin.
    clicked = await page.evaluate("() => window.__webroomTestClickTile('local')")
    assert clicked is True, "the local tile must exist to be clicked"
    after = await layout_view(page)

    assert after["pinned"] is None, "a solo click must not pin: %r" % (after,)
    assert after["gridHidden"] is False, "a solo click must not leave the grid: %r" % (after,)
    assert after["stageViewHidden"] is True, "a solo click must not raise the stage: %r" % (after,)
    assert after["stripIDs"] == [], "a solo click must not create a strip: %r" % (after,)

    # 第三人进网格后按钮组回来：单人禁的是「没有第二种排法」这个状态，不是控件本身。
    # The third visible tile brings the switch back: what solo blocks is "nothing to
    # switch", not the control itself.
    await seed_seats(page, ["501", "502"])
    seg_after = await page.evaluate(
        "() => document.querySelector('.view-seg') ? document.querySelector('.view-seg').hidden : null")
    assert seg_after is False, "the switch returns once three tiles are visible: %r" % (seg_after,)
    print("ok a solo click never switches the view", flush=True)


async def test_sidebar_starts_collapsed_with_tab_aligned_to_tile_top(page, stack):
    """Assertion: on admission the right column is collapsed and only its top-right tab shows.

    The tab's top edge must line up with the tile area's top edge. Opening the column shows
    its own collapse button and shrinks the tile area; collapsing returns to the tab and
    gives the tile area its width back.
    """
    await join_as(page, stack, USER_ID + "-side-default")
    await await_first_layout(page)

    closed = await page.evaluate("""() => {
      const sidebar = document.getElementById('sidebar');
      const handle = document.getElementById('btn-sidebar-open');
      const close = document.getElementById('btn-sidebar-close');
      const grid = document.getElementById('grid');
      const tile = grid.querySelector('.tile');
      const stage = document.querySelector('.meeting-stage');
      const hr = handle.getBoundingClientRect();
      const tr = tile.getBoundingClientRect();
      const gr = grid.getBoundingClientRect();
      const sr = stage.getBoundingClientRect();
      return {
        sidebarDisplay: getComputedStyle(sidebar).display,
        collapsed: sidebar.classList.contains('collapsed'),
        handleHidden: handle.hidden,
        handleDisplay: getComputedStyle(handle).display,
        handleTop: Math.round(hr.top),
        tileTop: Math.round(tr.top),
        gridTop: Math.round(gr.top),
        handleRight: Math.round(hr.right),
        stageRight: Math.round(sr.right),
        dotHidden: document.getElementById('sidebar-handle-dot').hidden,
        closeDisplay: getComputedStyle(close).display,
        gridWidth: Math.round(gr.width),
        columns: grid.style.gridTemplateColumns,
      };
    }""")
    assert closed["collapsed"] is True and closed["sidebarDisplay"] == "none", closed
    assert closed["handleHidden"] is False and closed["handleDisplay"] != "none", closed
    assert closed["handleTop"] == closed["tileTop"], \
        "the opening tab must align with the visible tiles' top edge: %r" % (closed,)
    assert closed["handleRight"] == closed["stageRight"], closed
    assert closed["dotHidden"] is True, closed
    assert closed["closeDisplay"] == "grid", closed

    # 悬浮收起标签时底色必须是不透明深色：标签浮在视频画面上，半透明底色会让底下的画面透
    # 出来（回归：曾误用半透明的 --btn-hover）。
    # Hovering the collapsed tab must keep an opaque dark background: the tab floats over
    # the video picture, and a translucent background would let the picture show through
    # (regression: it once reused the translucent --btn-hover).
    await page.hover("#btn-sidebar-open")
    hover = await page.evaluate("""() => {
      const handle = document.getElementById('btn-sidebar-open');
      return { background: getComputedStyle(handle).backgroundColor };
    }""")
    assert hover["background"] == "rgb(26, 33, 48)", \
        "the collapsed tab's hover background must stay opaque: %r" % (hover,)

    # 网格在容器里垂直居中时，窗格顶边低于网格容器顶边；标签仍对齐实际窗格顶边。
    # When the grid centers vertically inside its container the tiles start below the grid
    # container; the tab still follows the actual tile top.
    await seed_seats(page, ["801", "802"])
    centered = await page.evaluate("""() => {
      const handle = document.getElementById('btn-sidebar-open');
      const tile = document.querySelector('#grid .tile:not([hidden])');
      const grid = document.getElementById('grid');
      return {
        handleTop: Math.round(handle.getBoundingClientRect().top),
        tileTop: Math.round(tile.getBoundingClientRect().top),
        gridTop: Math.round(grid.getBoundingClientRect().top),
      };
    }""")
    assert centered["tileTop"] > centered["gridTop"], \
        "precondition: the three-tile row is vertically centered with slack: %r" % (centered,)
    assert centered["handleTop"] == centered["tileTop"], \
        "the tab must follow the centered tiles' top edge: %r" % (centered,)

    await page.click("#btn-sidebar-open")
    await page.wait_for_function(
        "() => !document.getElementById('sidebar').classList.contains('collapsed')")
    opened = await page.evaluate("""() => {
      const sidebar = document.getElementById('sidebar');
      const grid = document.getElementById('grid');
      const handle = document.getElementById('btn-sidebar-open');
      return {
        display: getComputedStyle(sidebar).display,
        handleHidden: handle.hidden,
        gridWidth: Math.round(grid.getBoundingClientRect().width),
        closeDisplay: getComputedStyle(document.getElementById('btn-sidebar-close')).display,
      };
    }""")
    assert opened["display"] != "none", opened
    assert opened["handleHidden"] is True, opened
    assert opened["closeDisplay"] == "grid", opened
    assert opened["gridWidth"] < closed["gridWidth"], \
        "opening the docked column must take width from the tiles: %r vs %r" % (opened, closed)

    await page.click("#btn-sidebar-close")
    await page.wait_for_function(
        "() => document.getElementById('sidebar').classList.contains('collapsed')")
    restored = await page.evaluate("""() => {
      const handle = document.getElementById('btn-sidebar-open');
      const grid = document.getElementById('grid');
      return {
        sidebarDisplay: getComputedStyle(document.getElementById('sidebar')).display,
        handleHidden: handle.hidden,
        handleDisplay: getComputedStyle(handle).display,
        gridWidth: Math.round(grid.getBoundingClientRect().width),
      };
    }""")
    assert restored["sidebarDisplay"] == "none", restored
    assert restored["handleHidden"] is False and restored["handleDisplay"] != "none", restored
    assert restored["gridWidth"] == closed["gridWidth"], restored

    # 在聊天页签上收起侧栏：选中态退回参会者，页签回复默认，焦点回到打开标签。
    # Collapsing while on chat resets the selected pane to participants and returns focus
    # to the opening tab.
    await open_sidebar(page)
    await page.click("#tab-chat")
    assert (await chat_state(page))["tab"] == "chat"
    await page.click("#btn-sidebar-close")
    await page.wait_for_function(
        "() => document.getElementById('sidebar').classList.contains('collapsed')")
    reset = await page.evaluate("""() => ({
      chat: window.__webroomTestChat(),
      focused: document.activeElement ? document.activeElement.id : '',
      handleHidden: document.getElementById('btn-sidebar-open').hidden,
    })""")
    assert reset["chat"]["tab"] == "people" and reset["chat"]["panelOpen"] is False, reset
    assert reset["focused"] == "btn-sidebar-open" and reset["handleHidden"] is False, reset
    print("ok sidebar starts collapsed with a top-aligned tab", flush=True)


async def test_participant_sharing_badge_sits_before_name_like_host(page, stack):
    """Assertion: a participant row orders badges before the name, Host then sharing."""
    user = USER_ID + "-order"
    await join_as(page, stack, user, room_id=ROOM_ID + "-badge-order")
    await await_first_layout(page)
    await page.evaluate("() => { window.__webroomTestDisconnect(); }")
    await page.evaluate("""u => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: 'alice',
      share_resolved: false,
    })""", user)
    await page.wait_for_function(
        "() => !!document.querySelector('.people-row[data-id=\"101\"] .people-share-badge')",
        timeout=5000)

    host_and_share = await page.evaluate("""() => {
      const row = document.querySelector('.people-row[data-id="101"]');
      return Array.from(row.querySelector('.people-ident').children).map(el => ({
        className: el.className,
        text: el.textContent,
      }));
    }""")
    assert host_and_share == [
        {"className": "host-badge", "text": "主持"},
        {"className": "people-share-badge", "text": "共享中"},
        {"className": "people-name", "text": "alice"},
    ], host_and_share

    # 非 Host 的共享者同样把共享中放在名字前。
    # A non-Host sharer also carries the sharing badge before the name.
    await page.evaluate("""u => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: u,
      share_user_id: 'alice',
      share_resolved: false,
    })""", user)
    await page.wait_for_function(
        "() => !document.querySelector('.people-row[data-id=\"101\"] .host-badge')")
    share_only = await page.evaluate("""() => {
      const row = document.querySelector('.people-row[data-id="101"]');
      return Array.from(row.querySelector('.people-ident').children).map(el => ({
        className: el.className,
        text: el.textContent,
      }));
    }""")
    assert share_only == [
        {"className": "people-share-badge", "text": "共享中"},
        {"className": "people-name", "text": "alice"},
    ], share_only
    print("ok sharing badge sits before the name", flush=True)


async def test_the_sidebar_lists_the_members(page, stack):
    """Assertion: the column on the right lists the Members, with their mute state.

    The list is read-only, so what it has to show is the name, the mute state and a marker
    for the local one. A Host badge follows the snapshot and is not invented for a Seat
    this page fabricated. With no Share active, neither the 「共享中」 badge nor the
    「屏幕共享」 block appears.
    """
    await join_as(page, stack, USER_ID + "-sidebar")
    await seed_seats(page, ["801", "802"])

    state = await page.evaluate("() => window.__webroomTestSidebar()")
    assert state["tab"] == "people", "the participants pane is selected at first: %r" % (state,)
    assert state["narrow"] is False, "a wide window keeps the column docked when open: %r" % (state,)
    assert state["drawerOpen"] is False, "the column starts collapsed: %r" % (state,)
    assert state["collapsed"] is True, "the column starts collapsed on admission: %r" % (state,)
    no_block = await page.evaluate(
        "() => document.getElementById('share-panel') === null && "
        "document.getElementById('share-overlay') === null && "
        "document.querySelector('#pane-people > :first-child').id === 'people-list'")
    assert no_block is True, "the participants pane holds only the read-only list"

    names = [row["name"] for row in state["rows"]]
    assert len(names) == 3, \
        "three Members (the local one plus two Seats) must be listed: %r" % (state,)
    assert names[0] == USER_ID + "-sidebar", "the local one comes first: %r" % (state,)
    assert state["rows"][0]["self"] is True, "the local one is marked: %r" % (state,)

    # 另一个人被标成 Host 之后，那一行到最前，自己退到第二行，其余人的先后不变。
    # Once someone else is named Host, that row moves first and you drop to
    # second. Everyone else keeps their order.
    await page.evaluate("""() => {
      const seats = [...document.querySelectorAll('.tile[data-seat-id]')].map(el => ({
        seat_id: el.dataset.seatId,
        user_id: (el.querySelector('.tile-name') || {}).textContent || '',
        resolved: false,
      }));
      window.__webroomTestSeatUpdate({ seats: seats, host_user_id: seats[0].user_id });
    }""")
    hosted = await page.evaluate("() => window.__webroomTestSidebar()")
    hosted_names = [row["name"] for row in hosted["rows"]]
    assert hosted_names[0] == "u801", "the Host row is first: %r" % (hosted,)
    assert hosted["rows"][0]["host"] is True, hosted
    assert hosted_names[1] == USER_ID + "-sidebar", \
        "you stay second: %r" % (hosted,)
    assert hosted_names[2] == "u802", "the other person keeps their place: %r" % (hosted,)
    assert state["rows"][0]["muted"] is False, "the local mic is on: %r" % (state,)
    assert "u801" in names and "u802" in names, \
        "both remote Members are listed: %r" % (state,)

    # 主持徽标只属于快照点名的 Host。这里的远端座位是页面自己塞进去的，没有 host_user_id，
    # 不能带徽标。没有共享时，名单行也不该出现「共享中」。
    # The Host badge belongs only to the Host named by the snapshot. The remote Seats
    # here were fabricated by the page and carry no host_user_id, so they get no badge.
    # With no share active, no row carries the 「共享中」 badge either.
    for row in state["rows"]:
        assert "共享中" not in row["text"], "no sharing badge without a share: %r" % (state,)
        assert "cameraOff" in row, "each row reports the camera: %r" % (state,)
        if row["id"] != "local":
            assert not row.get("host"), "a fabricated Seat is not Host: %r" % (state,)
            assert "主持" not in row["text"], "a fabricated Seat has no Host badge: %r" % (state,)

    # 网络质量也在列表里。流还没到时档位是「未知」，不是「差」——所以断言的是「有一档」，
    # 不是某一档。
    # The connection quality is on the list too. Before the stream arrives the level is
    # "unknown", not "poor", so the assertion is "there is a level", not a particular one.
    for row in state["rows"][1:]:
        assert row["quality"] is not None, \
            "every remote Member carries a quality level: %r" % (state,)

    # 点名单里的一行不能切换主舞台。先展开默认收起的侧栏，行才可点。
    # Clicking a row of the list must not change the stage. Expand the collapsed column
    # first so the row is clickable.
    await open_sidebar(page)
    before = await layout_view(page)
    await page.click(".people-row:nth-child(2)")
    after = await layout_view(page)
    assert after["pinned"] == before["pinned"], \
        "a click on the list must not pin anybody: %r" % (after,)
    print("ok the sidebar lists the members and does not steal clicks", flush=True)


async def test_the_layout_switch_follows_the_pin(page, stack):
    """Assertion: the grid/speaker switch shows the pin, and driving it drives the pin.

    The switch is not a second source of truth: what it shows is derived from who is
    pinned, and pressing it changes that one state.
    """
    await join_as(page, stack, USER_ID + "-layout")
    await seed_seats(page, ["901", "902"])

    grid_state = await page.evaluate(
        """() => ({
          grid: document.getElementById('btn-view-grid').getAttribute('aria-pressed'),
          focus: document.getElementById('btn-view-focus').getAttribute('aria-pressed'),
          pinned: window.__webroomTestView().pinned,
        })""")
    assert grid_state["grid"] == "true" and grid_state["focus"] == "false", \
        "unpinned means the grid: %r" % (grid_state,)
    assert grid_state["pinned"] is None, "nothing is pinned yet: %r" % (grid_state,)

    await page.click("#btn-view-focus")
    speaker_state = await page.evaluate(
        """() => ({
          grid: document.getElementById('btn-view-grid').getAttribute('aria-pressed'),
          focus: document.getElementById('btn-view-focus').getAttribute('aria-pressed'),
          view: window.__webroomTestView(),
        })""")
    assert speaker_state["focus"] == "true" and speaker_state["grid"] == "false", \
        "the switch moves to the speaker view: %r" % (speaker_state,)
    assert speaker_state["view"]["stageViewHidden"] is False, \
        "the speaker view is on screen: %r" % (speaker_state["view"],)
    assert len(speaker_state["view"]["stageIDs"]) == 1, \
        "the speaker view holds one big window: %r" % (speaker_state["view"],)

    await page.click("#btn-view-grid")
    back_state = await page.evaluate(
        """() => ({
          grid: document.getElementById('btn-view-grid').getAttribute('aria-pressed'),
          view: window.__webroomTestView(),
        })""")
    assert back_state["grid"] == "true", "the switch moves back to the grid: %r" % (back_state,)
    assert back_state["view"]["gridHidden"] is False, \
        "the plain grid is back: %r" % (back_state["view"],)
    print("ok the layout switch follows the pin", flush=True)


async def test_a_narrow_window_turns_the_column_into_a_drawer(page, stack):
    """Assertion: below 900px the column becomes a drawer and the tile area takes the
    full width back."""
    await join_as(page, stack, USER_ID + "-narrow")
    await seed_seats(page, ["801", "802"])

    await page.set_viewport_size({"width": 800, "height": 720})
    await page.wait_for_timeout(200)

    state = await page.evaluate("() => window.__webroomTestSidebar()")
    assert state["narrow"] is True, "800px is narrow: %r" % (state,)
    assert state["drawerOpen"] is False, "the drawer starts closed: %r" % (state,)

    # 抽屉关着的时候，磁贴区拿回全宽：磁贴区的宽度就是视口减去舞台的内边距，
    # 侧栏那 320px 不再从里面扣。
    # With the drawer closed the tile area has the full width back: its width is the
    # viewport minus the stage padding, with the 320px column no longer taken out of it.
    wide = await page.evaluate(
        """() => Math.round(document.getElementById('grid').getBoundingClientRect().width)""")
    assert wide == 800 - 24, "the tile area takes the full width with the drawer closed: %r" % (wide,)

    handle = await page.evaluate("""() => {
      const h = document.getElementById('btn-sidebar-open');
      const r = h ? h.getBoundingClientRect() : null;
      const cs = h ? getComputedStyle(h) : null;
      return {
        present: !!h,
        visible: !!(h && !h.hidden && r && r.width > 0 && r.height > 0 &&
          cs.display !== 'none' && cs.visibility !== 'hidden'),
      };
    }""")
    assert handle["present"] is True and handle["visible"] is True, \
        "the narrow edge handle opens the drawer: %r" % (handle,)

    await page.click("#btn-sidebar-open")
    await page.wait_for_timeout(150)
    opened = await page.evaluate("""() => ({
      state: window.__webroomTestSidebar(),
      handleHidden: document.getElementById('btn-sidebar-open').hidden,
    })""")
    assert opened["state"]["drawerOpen"] is True, "the drawer opens: %r" % (opened,)
    assert opened["handleHidden"] is True, "the handle hides while open: %r" % (opened,)

    await page.click("#btn-sidebar-close")
    await page.wait_for_timeout(150)
    closed = await page.evaluate("""() => ({
      state: window.__webroomTestSidebar(),
      handleHidden: document.getElementById('btn-sidebar-open').hidden,
      focused: document.activeElement ? document.activeElement.id : '',
    })""")
    assert closed["state"]["drawerOpen"] is False, "the drawer closes: %r" % (closed,)
    assert closed["handleHidden"] is False, "the handle returns when closed: %r" % (closed,)
    assert closed["focused"] == "btn-sidebar-open", closed
    # 底栏不再有聊天/参会者按钮。
    dock = await page.evaluate("""() => ({
      people: !!document.getElementById('btn-people'),
      chat: !!document.getElementById('btn-chat'),
      dockButtons: Array.from(document.querySelectorAll('.meeting-dock .meeting-btn'))
        .map(b => b.id),
    })""")
    assert dock["people"] is False and dock["chat"] is False, dock
    assert dock["dockButtons"] == [
        "btn-mic", "btn-cam", "btn-share", "btn-mic-device", "btn-cam-device", "btn-tier",
    ], dock
    print("ok a narrow window turns the column into a drawer with an edge handle", flush=True)


async def test_clicking_a_grid_tile_pins_it(page, stack):
    """Assertion: clicking a grid tile puts it on the stage and the rest in the strip."""
    await join_as(page, stack, USER_ID + "-pin")
    await seed_seats(page, ["201", "202"])
    before = await layout_view(page)
    assert before["pinned"] is None, "nothing is pinned at start: %r" % (before,)

    # 入会那一下会发一帧 offer，所以这里比的是「点之前」与「点之后」的差，不是绝对值。
    # Joining sends one offer frame, so what matters is the difference across the click,
    # not the absolute count.
    frames_before = await page.evaluate("() => window.__webroomTestWsSent()")

    clicked = await page.evaluate("() => window.__webroomTestClickTile('201')")
    assert clicked is True, "the tile must exist to be clicked"
    after = await layout_view(page)

    assert after["pinned"] == "201", "the clicked tile becomes pinned: %r" % (after,)
    assert after["stageIDs"] == ["201"], "the stage holds just it: %r" % (after,)
    assert sorted(after["stripIDs"]) == ["202", "local"], \
        "everyone else goes to the strip: %r" % (after,)
    assert after["gridHidden"] is True, "pinned hides the grid: %r" % (after,)
    assert after["stageViewHidden"] is False, "pinned shows the stage view: %r" % (after,)
    count = await page.evaluate("() => window.__webroomNegotiationCount")
    assert count == 1, "pinning must not renegotiate, got %r" % (count,)

    # pin 是纯本地状态：不发任何报文。光看协商次数不够——pin 完全可能走一条不碰 SDP 的
    # 报文，所以这里数协议帧。
    # The pin is local state and sends no message. A steady negotiation count is not
    # enough: a pin could travel in a frame that never touches the SDP, so the frames are
    # counted here.
    frames_after = await page.evaluate("() => window.__webroomTestWsSent()")
    assert frames_after == frames_before, \
        "pinning must not send a frame, got %r before and %r after" % (frames_before, frames_after)
    print("ok clicking a grid tile pins it", flush=True)


async def test_clicking_the_stage_unpins(page, stack):
    """Assertion: clicking the stage returns to the plain grid."""
    await join_as(page, stack, USER_ID + "-unpin")
    await seed_seats(page, ["301", "302"])
    await page.evaluate("() => window.__webroomTestClickTile('301')")
    pinned = await layout_view(page)
    assert pinned["stageIDs"] == ["301"], "precondition: pinned on 301: %r" % (pinned,)

    await page.evaluate("() => window.__webroomTestClickTile('301')")
    after = await layout_view(page)

    assert after["pinned"] is None, "clicking the stage unpins: %r" % (after,)
    assert after["gridHidden"] is False, "the plain grid is back: %r" % (after,)
    assert after["stageViewHidden"] is True, "the stage view is gone: %r" % (after,)
    assert sorted(after["gridIDs"]) == ["301", "302", "local"], \
        "everyone is back in the grid: %r" % (after,)
    assert after["stripIDs"] == [], "no strip when unpinned: %r" % (after,)

    count = await page.evaluate("() => window.__webroomNegotiationCount")
    assert count == 1, "unpinning must not renegotiate, got %r" % (count,)
    print("ok clicking the stage unpins back to the grid", flush=True)


async def test_clicking_a_strip_tile_swaps_the_stage(page, stack):
    """Assertion: clicking a strip tile swaps the stage; the old stage returns to the strip."""
    await join_as(page, stack, USER_ID + "-swap")
    await seed_seats(page, ["401", "402"])
    await page.evaluate("() => window.__webroomTestClickTile('401')")
    first = await layout_view(page)
    assert first["stageIDs"] == ["401"], "precondition: 401 on the stage: %r" % (first,)

    await page.evaluate("() => window.__webroomTestClickTile('402')")
    after = await layout_view(page)

    assert after["pinned"] == "402", "the strip tile takes the stage: %r" % (after,)
    assert after["stageIDs"] == ["402"], "the stage holds just it: %r" % (after,)
    assert "401" in after["stripIDs"], \
        "the previous stage returns to the strip: %r" % (after,)
    assert sorted(after["stripIDs"]) == ["401", "local"], \
        "the strip keeps everyone but the new stage: %r" % (after,)

    count = await page.evaluate("() => window.__webroomNegotiationCount")
    assert count == 1, "swapping must not renegotiate, got %r" % (count,)
    print("ok clicking a strip tile swaps the stage", flush=True)


async def test_pinned_member_leaving_restores_the_grid(page, stack):
    """Assertion: when the pinned person leaves, the view falls back to a plain grid.

    Leaving a stage holder is the case that would otherwise strand an empty stage: the pin
    state outlives the tile, so the renderer has to notice the identity is gone.

    Three remote Seats, so that one leaving still leaves three people in the room: with
    exactly two the layout is the PiP view, not the grid, and there would be no grid to
    come back to.
    """
    await join_as(page, stack, USER_ID + "-leave")
    await seed_seats(page, ["501", "502", "503"])
    await page.evaluate("() => window.__webroomTestClickTile('501')")
    pinned = await layout_view(page)
    assert pinned["stageIDs"] == ["501"], "precondition: 501 on the stage: %r" % (pinned,)

    # 整房快照里去掉 501，等价于那个人离开。
    # Drop 501 from the whole-room snapshot: equivalent to that person leaving.
    await seed_seats(page, ["502", "503"])
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === null", timeout=5000)
    after = await layout_view(page)

    assert after["pinned"] is None, "a departed stage holder cannot stay pinned: %r" % (after,)
    assert after["gridHidden"] is False, "the grid comes back: %r" % (after,)
    assert after["stageViewHidden"] is True, "no empty stage is left: %r" % (after,)
    assert sorted(after["gridIDs"]) == ["502", "503", "local"], \
        "the survivors are in the grid: %r" % (after,)
    print("ok a departed pinned member restores the grid", flush=True)


async def test_a_departured_pin_leaves_no_stale_state(page, stack):
    """Assertion: when the pinned person leaves, the pin state goes with them.

    The two-person case is where this bites: the layout falls back to the PiP view, and that
    fallback deliberately does not store its own choice in pinned. So the only thing that can
    clear the departed identity is the renderer noticing it is gone. Without that, pinned
    keeps naming somebody who has left the room.
    """
    await join_as(page, stack, USER_ID + "-stale")
    await seed_seats(page, ["601", "602"])
    await page.evaluate("() => window.__webroomTestClickTile('601')")
    pinned = await layout_view(page)
    assert pinned["pinned"] == "601", "precondition: 601 is pinned: %r" % (pinned,)

    # 601 走了，房间里剩下两个人。
    # 601 left; two people remain.
    await seed_seats(page, ["602"])
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === null", timeout=5000)
    after = await layout_view(page)
    assert after["pinned"] is None, \
        "a departed pinned member cannot stay in the pin state: %r" % (after,)
    print("ok a departed pinned member leaves no stale pin state", flush=True)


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
          const el = document.querySelector('.tile');
          const b = el.getBoundingClientRect();
          return {w: Math.round(b.width), h: Math.round(b.height)};
        }""")
        assert box["w"] > 0 and box["h"] > 0, \
            "a grid tile collapsed at %dx%d: %r" % (width, height, box)

        # pin 态
        # Pinned.
        await page.evaluate("() => window.__webroomTestClickTile('601')")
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

        await page.evaluate("() => window.__webroomTestClickTile('601')")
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

    await page.evaluate("() => window.__webroomTestClickTile('701')")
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


async def test_stage_tile_shrinks_to_the_picture_and_survives_resize(page, stack):
    """钉住一位成员后，大窗盒子按画面自身的宽高比收缩、水平垂直居中，窗口 resize 后仍成立。

    远端座位挂上 720×1280 的竖屏画面流后钉住：1280×720 的视口下大窗盒子是 246×438，
    与画面 videoWidth/videoHeight 的偏差不超过 1px，左右留白相等、上下留白相等，右上角
    侧栏标签的顶边跟着大窗顶边。窗口缩到 960×600 后比例仍成立（178×318）。再钉住本地
    预览（1280×720 假摄像头），大窗回到 16:9（565×318）。

    After pinning a member whose seat carries a 720x1280 portrait stream, the
    big-window box is 246x438 at a 1280x720 viewport — within 1px of the
    picture's videoWidth/videoHeight, centred with equal side gaps and equal
    top/bottom gaps, and the collapsed-column tab's top edge follows the box's
    top edge. A 960x600 resize keeps the ratio (178x318). Pinning the local
    preview (the 1280x720 fake camera) gives the 16:9 box (565x318).
    """
    user = USER_ID + "-fit"
    await join_as(page, stack, user, room_id=ROOM_ID + "-fit")
    await await_first_layout(page)
    seat = await page.evaluate("() => window.__webroomTestFirstDownlinkSeat()")

    # 真实下行座位才有 video mid，才能挂上画面流；再伪造一个座位凑够 3 人出大窗加底条。
    # Only the real downlink seat has a video mid to attach a stream to; one
    # fabricated seat brings the head count to three for the stage plus strip.
    await page.evaluate("""(seat) => {
      window.__webroomTestDisconnect();
      window.__webroomTestSeatUpdate([
        { seat_id: seat, user_id: 'phone', resolved: true },
        { seat_id: '901', user_id: 'other', resolved: false },
      ]);
    }""", seat)
    await page.wait_for_function(
        "() => document.querySelectorAll('.tile[data-seat-id]').length >= 2", timeout=5000)
    await page.evaluate("""(seat) => {
      const canvas = document.createElement('canvas');
      canvas.width = 720; canvas.height = 1280;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#3a7'; ctx.fillRect(0, 0, 720, 1280);
      window.__webroomTestRemoteStream(window.__webroomTestSeatVideoMid(seat),
        canvas.captureStream(5));
    }""", seat)
    await page.wait_for_function("""(seat) => {
      const v = document.querySelector('.tile[data-seat-id="' + seat + '"] video');
      return !!(v && v.videoWidth === 720 && v.videoHeight === 1280);
    }""", arg=seat, timeout=5000)

    assert await page.evaluate("s => window.__webroomTestClickTile(s)", seat) is True
    await page.wait_for_function(
        "s => window.__webroomTestView().stageIDs[0] === s", arg=seat, timeout=5000)

    fit = await page.evaluate("""() => {
      const stageEl = document.getElementById('stage');
      const tile = document.querySelector('#stage .tile:not(.pip-float)');
      const s = stageEl.getBoundingClientRect();
      const t = tile.getBoundingClientRect();
      const handle = document.getElementById('btn-sidebar-open').getBoundingClientRect();
      const v = tile.querySelector('video');
      return {
        w: t.width, h: t.height,
        leftGap: t.left - s.left, rightGap: s.right - t.right,
        topGap: t.top - s.top, bottomGap: s.bottom - t.bottom,
        handleTop: handle.top, tileTop: t.top,
        videoW: v ? v.videoWidth : 0, videoH: v ? v.videoHeight : 0,
      };
    }""")
    assert fit["videoW"] == 720 and fit["videoH"] == 1280, fit
    assert abs(fit["w"] - fit["h"] * fit["videoW"] / fit["videoH"]) <= 1, fit
    assert abs(fit["w"] - 246) <= 1 and abs(fit["h"] - 438) <= 1, fit
    assert abs(fit["leftGap"] - fit["rightGap"]) <= 1, fit
    assert abs(fit["topGap"] - fit["bottomGap"]) <= 1, fit
    assert abs(fit["handleTop"] - fit["tileTop"]) <= 1, fit

    # 窗口 resize 后重排按新可用区域收缩，比例仍与画面一致。
    # After a window resize the relayout shrinks into the new area and the ratio
    # still matches the picture.
    await page.set_viewport_size({"width": 960, "height": 600})
    await page.wait_for_function("""() => {
      const t = document.querySelector('#stage .tile:not(.pip-float)').getBoundingClientRect();
      return Math.abs(t.width - 178) <= 1 && Math.abs(t.height - 318) <= 1;
    }""", timeout=5000)
    small = await page.evaluate("""() => {
      const tile = document.querySelector('#stage .tile:not(.pip-float)');
      const t = tile.getBoundingClientRect();
      const v = tile.querySelector('video');
      return { w: t.width, h: t.height, videoW: v.videoWidth, videoH: v.videoHeight };
    }""")
    assert small["videoW"] == 720 and small["videoH"] == 1280, small
    assert abs(small["w"] - small["h"] * small["videoW"] / small["videoH"]) <= 1, small

    # 换钉本地预览：1280×720 的假摄像头是 16:9 源，大窗回到 16:9 盒子。
    # Pin the local preview instead: the 1280x720 fake camera is a 16:9 source,
    # so the big window goes back to a 16:9 box.
    await page.wait_for_function(
        """() => {
          const v = document.querySelector('.tile[data-mid="local"] video');
          return !!(v && v.videoWidth === 1280 && v.videoHeight === 720);
        }""", timeout=5000)
    assert await page.evaluate("() => window.__webroomTestClickTile('local')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === 'local'", timeout=5000)
    local_fit = await page.evaluate("""() => {
      const tile = document.querySelector('#stage .tile:not(.pip-float)');
      const t = tile.getBoundingClientRect();
      const v = tile.querySelector('video');
      return { w: t.width, h: t.height, videoW: v.videoWidth, videoH: v.videoHeight };
    }""")
    assert local_fit["videoW"] == 1280 and local_fit["videoH"] == 720, local_fit
    assert abs(local_fit["w"] - local_fit["h"] * local_fit["videoW"] / local_fit["videoH"]) <= 1, \
        local_fit
    assert abs(local_fit["w"] - 565) <= 1 and abs(local_fit["h"] - 318) <= 1, local_fit
    print("ok the stage tile shrinks to the picture and survives a resize", flush=True)


async def test_pip_corner_anchors_to_the_picture(page, stack):
    """两人房角落小窗的默认位贴大窗画面的右下角，放不下时退回舞台角，拖过之后记忆压过默认位。

    对方座位挂上 canvas 流造的画面：第一帧之前先贴 16:9 占位盒；16:9（1280×720）下
    小窗右、下缘距画面边缘各 16px（±1px）且完全落在画面上，离舞台角还很远。换成竖屏
    720×1280 后画面盒收窄到装不下小窗，小窗退回舞台右下角——右、下缘距舞台各 16px，
    且身上没有内联定位（两种状态不叠加，CSS 的舞台角停靠原样生效）。真实鼠标把小窗
    拖离舞台角后，喂同一份座位快照走一次真实重排：小窗按记忆的比例停在拖过的位置，
    不再用默认位。

    The two-person corner pip's default spot hugs the big picture's bottom-right,
    falls back to the stage corner when the picture cannot hold it, and a dragged
    position always beats the default. The peer's seat carries a canvas-stream
    picture: before the first frame the pip anchors to the 16:9 placeholder box;
    at 16:9 (1280x720) the pip's right and bottom edges sit 16px (+/-1px) from the
    picture's edges and the pip lies fully on the picture, far from the stage
    corner. A portrait 720x1280 picture narrows the box below the fit threshold
    and the pip returns to the stage's bottom-right corner — 16px from the stage's
    edges with no inline positioning left on it (the two states never stack; the
    CSS stage-corner dock applies as is). After a real-mouse drag off the corner,
    one seat-snapshot relayout puts the pip back where it was dragged: the
    remembered position wins over the default.
    """
    user = USER_ID + "-pip"
    await join_as(page, stack, user, room_id=ROOM_ID + "-pip")
    await await_view_rendered(page)
    seat = await page.evaluate("() => window.__webroomTestFirstDownlinkSeat()")

    # 断开信令并伪造对方：真实下行座位才有 video mid，canvas 画面才有落点。
    # Disconnect the socket and fabricate the peer: only a real downlink seat
    # has a video mid for the canvas picture to land on.
    await page.evaluate("""(seat) => {
      window.__webroomTestDisconnect();
      window.__webroomTestSeatUpdate([
        { seat_id: seat, user_id: 'dave', resolved: true },
      ]);
    }""", seat)
    # stageIDs 出现两格说明两人 pip 视图已经排完（重排是同步的，量几何不会量到半途）。
    # Two entries in stageIDs mean the two-person pip view has finished laying
    # out (the relayout is synchronous, so geometry is never measured mid-way).
    await page.wait_for_function("""(s) => {
      const v = window.__webroomTestView();
      return !!(v && v.stageIDs.length === 2 && v.stageIDs[0] === s &&
        document.querySelectorAll('#stage .tile.pip-float').length === 1);
    }""", arg=seat, timeout=5000)

    measure = """() => {
      const stageEl = document.getElementById('stage');
      const big = document.querySelector('#stage .tile:not(.pip-float)');
      const pip = document.querySelector('#stage .tile.pip-float');
      const s = stageEl.getBoundingClientRect();
      const b = big.getBoundingClientRect();
      const p = pip.getBoundingClientRect();
      return {
        bigW: b.width, bigH: b.height,
        pictureRight: b.right - p.right, pictureBottom: b.bottom - p.bottom,
        stageRight: s.right - p.right, stageBottom: s.bottom - p.bottom,
        onPicture: p.left >= b.left - 0.5 && p.top >= b.top - 0.5 &&
                    p.right <= b.right + 0.5 && p.bottom <= b.bottom + 0.5,
        pipLeft: pip.style.left, pipTop: pip.style.top,
        pipRight: pip.style.right, pipBottom: pip.style.bottom,
        left: p.left - s.left, top: p.top - s.top,
      };
    }"""

    # 第一帧之前画面未知，大窗按 16:9 占位盒摆（两人房舞台 1256×558 下是 992×558），
    # 小窗放得下就贴占位盒。
    # Before the first frame the picture is unknown, so the big window lays out
    # its 16:9 placeholder box (992x558 on the 1256x558 two-person stage) and
    # the pip anchors to that box when it fits.
    placeholder = await page.evaluate(measure)
    assert abs(placeholder["bigW"] - 992) <= 1 and abs(placeholder["bigH"] - 558) <= 1, \
        placeholder
    assert abs(placeholder["pictureRight"] - 16) <= 1, placeholder
    assert abs(placeholder["pictureBottom"] - 16) <= 1, placeholder

    # 16:9 画面：小窗贴画面右下角，右、下各内缩 16px，整个小窗落在画面上、离舞台角
    # 还有一百多像素——默认位跟着画面走，不是跟着舞台走。
    # A 16:9 picture: the pip hugs the picture's bottom-right corner inset 16px
    # on the right and the bottom, sits fully on the picture, and stays a hundred
    # plus pixels off the stage corner — the default follows the picture, not
    # the stage.
    await page.evaluate("""(seat) => {
      const canvas = document.createElement('canvas');
      canvas.width = 1280; canvas.height = 720;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#3a7'; ctx.fillRect(0, 0, 1280, 720);
      window.__webroomTestRemoteStream(window.__webroomTestSeatVideoMid(seat),
        canvas.captureStream(5));
    }""", seat)
    await page.wait_for_function("""(seat) => {
      const v = document.querySelector('.tile[data-seat-id="' + seat + '"] video');
      return !!(v && v.videoWidth === 1280 && v.videoHeight === 720);
    }""", arg=seat, timeout=5000)

    anchored = await page.evaluate(measure)
    assert abs(anchored["pictureRight"] - 16) <= 1, anchored
    assert abs(anchored["pictureBottom"] - 16) <= 1, anchored
    assert anchored["onPicture"], anchored
    # 16:9 画面盒与舞台同高（两者下缘重合），区分贴画面与贴舞台的是横向：小窗离
    # 舞台右缘还有一百多像素。
    # The 16:9 box is as tall as the stage (their bottom edges meet), so the
    # horizontal side is what tells the picture anchor from the stage corner:
    # the pip stays a hundred plus pixels off the stage's right edge.
    assert anchored["stageRight"] > 100, anchored
    # 贴画面态写内联 left/top、把 right/bottom 置 auto（与拖动路径同一套）。
    # The anchored state writes inline left/top and pushes right/bottom to
    # auto (the same pair the drag path writes).
    assert anchored["pipLeft"] != "" and anchored["pipRight"] == "auto", anchored
    assert anchored["pipBottom"] == "auto", anchored

    # 竖屏画面：画面盒收窄到装不下小窗加两侧 16px 边距，退回舞台右下角。
    # A portrait picture: the box narrows below the pip-plus-inset threshold,
    # and the pip returns to the stage's bottom-right corner.
    await page.evaluate("""(seat) => {
      const canvas = document.createElement('canvas');
      canvas.width = 720; canvas.height = 1280;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#a37'; ctx.fillRect(0, 0, 720, 1280);
      window.__webroomTestRemoteStream(window.__webroomTestSeatVideoMid(seat),
        canvas.captureStream(5));
    }""", seat)
    await page.wait_for_function("""(seat) => {
      const v = document.querySelector('.tile[data-seat-id="' + seat + '"] video');
      return !!(v && v.videoWidth === 720 && v.videoHeight === 1280);
    }""", arg=seat, timeout=5000)

    cornered = await page.evaluate(measure)
    assert cornered["bigW"] < 332, cornered
    assert abs(cornered["stageRight"] - 16) <= 1, cornered
    assert abs(cornered["stageBottom"] - 16) <= 1, cornered
    # 退回态不写内联定位：两种状态不叠加，CSS 的舞台角停靠原样生效。
    # The fallback writes no inline positioning: the two states never stack and
    # the CSS stage-corner dock applies as is.
    assert cornered["pipLeft"] == "" and cornered["pipTop"] == "", cornered
    assert cornered["pipRight"] == "" and cornered["pipBottom"] == "", cornered

    # 真实鼠标把小窗拖离舞台角（角上小窗在 1256×558 的舞台左 940、上 373，拖到
    # 760×223），走真实的 pointer 拖动路径。
    # Drag the pip off the stage corner with the real mouse (the cornered pip
    # sits at left 940 / top 373 on the 1256x558 stage and lands at 760x223),
    # through the real pointer drag path.
    start = await page.evaluate("""() => {
      const pip = document.querySelector('#stage .tile.pip-float');
      const p = pip.getBoundingClientRect();
      return { x: p.left + 24, y: p.top + 24 };
    }""")
    await page.mouse.move(start["x"], start["y"])
    await page.mouse.down()
    await page.mouse.move(start["x"] - 180, start["y"] - 150, steps=10)
    await page.mouse.up()
    await page.wait_for_timeout(120)
    dragged = await page.evaluate(measure)
    assert abs(dragged["left"] - 760) <= 2, dragged
    assert abs(dragged["top"] - 223) <= 2, dragged

    # 喂同一份座位快照走一次真实重排：默认位不再生效，小窗按记忆的比例回到拖过的
    # 位置，既不在贴画面的位置、也不在舞台角。
    # Feed the same seat snapshot through one real relayout: the default no
    # longer applies, and the pip returns to the dragged spot by remembered
    # proportion — neither the picture anchor nor the stage corner.
    await page.evaluate("""(seat) => {
      window.__webroomTestSeatUpdate([
        { seat_id: seat, user_id: 'dave', resolved: true },
      ]);
    }""", seat)
    await page.wait_for_timeout(120)
    remembered = await page.evaluate(measure)
    assert abs(remembered["left"] - dragged["left"]) <= 1, remembered
    assert abs(remembered["top"] - dragged["top"]) <= 1, remembered
    assert remembered["stageRight"] > 100, remembered
    print("ok the corner pip anchors to the picture and a drag wins", flush=True)


async def test_portrait_picture_shows_whole_in_grid_and_strip(page, stack):
    """竖屏画面在窗格里完整显示：网格里如此，窗格搬进底条后仍然如此；横屏画面照旧填满窗格。

    假摄像头是横屏的，竖屏流用 720×1280 的 canvas 画出来，注入给唯一那个真实座位当
    下行画面；伪造的第二个座位只为凑够三个可见窗格，钉它上大窗就把竖屏那格挤进底条，
    画面流本身不动。

    A portrait picture is shown whole in its tile, in the grid and again in the strip
    after the tile moves, while landscape tiles keep filling theirs. The fake camera is
    landscape, so the portrait stream is drawn on a 720x1280 canvas and injected as the
    downlink for the one real Seat; the fabricated second Seat only exists so three
    tiles are visible, and pinning it is what sends the portrait tile to the strip
    without touching its stream.
    """
    await join_as(page, stack, USER_ID + "-portrait")

    # 这个用例只测渲染，不测信令：断开 WebSocket 之后服务端不会再推真实的 seat_update
    # 把伪造的座位表覆盖掉（与占位翻转那条用例同一个理由）。
    # Rendering only, not signaling: closing the WebSocket stops the server from pushing
    # real seat_updates over the fabricated table (the same reason as the
    # placeholder-flip case).
    await page.evaluate("() => { if (window.__webroomTestDisconnect) window.__webroomTestDisconnect(); }")

    setup = await page.evaluate("""async () => {
      /* 座位号不能写死：Layout 里只有「除本人外」的座位。从 Layout 取一个真实存在的
         下行座位，它才有 video mid，注入的流才挂得上窗格。
         The seat number must not be hard-coded: a Layout only carries Seats other than
         the recipient's own. Take a real downlink Seat from the Layout — only it has a
         video mid, so only its tile can take the injected stream. */
      const seatID = window.__webroomTestFirstDownlinkSeat();
      if (seatID === null) return { error: 'no downlink seat in Layout' };
      window.__portraitSeat = seatID;
      /* 伪造的第三格只为凑够 3 个可见窗格：点它上大窗后，竖屏那格才进得了底条。
         伪造座位没有 mid，挂不上流，一直停在占位。
         The fabricated third tile only exists to make three visible tiles: pinning it
         is what sends the portrait tile to the strip. A fabricated seat has no mid, so
         it stays on its placeholder. */
      window.__webroomTestSeatUpdate([
        { seat_id: seatID, user_id: 'phone', resolved: true },
        { seat_id: '901', user_id: 'other', resolved: false },
      ]);
      for (let i = 0; i < 100; i++) {
        if (document.querySelectorAll('.tile[data-seat-id]').length >= 2) break;
        await new Promise(r => setTimeout(r, 20));
      }
      if (document.querySelectorAll('.tile[data-seat-id]').length < 2) {
        return { error: 'tiles never appeared for the fabricated table' };
      }
      return { seatID: seatID };
    }""")
    assert setup.get("error") is None, "test setup failed: %r" % (setup,)

    # 第一帧之前不判定：还没有画面时窗格不带竖屏标记，object-fit 仍是 cover。
    # No verdict before the first frame: with no picture yet the tile carries no
    # portrait mark and object-fit stays cover.
    before = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-seat-id="' + window.__portraitSeat + '"]');
      const video = tile ? tile.querySelector('video') : null;
      return {
        marked: !!(tile && tile.classList.contains('portrait')),
        fit: video ? getComputedStyle(video).objectFit : null,
      };
    }""")
    assert before["marked"] is False and before["fit"] == "cover", \
        "before the first frame the tile must keep cover, got %r" % (before,)

    # 720×1280 的 canvas 流当作该座位的下行画面。静止画布也送得出首帧。
    # A 720x1280 canvas stream stands in for that Seat's downlink picture. A static
    # canvas still delivers its first frame.
    mid = await page.evaluate("""() => {
      const mid = window.__webroomTestSeatVideoMid(window.__portraitSeat);
      if (mid === null) return null;
      const canvas = document.createElement('canvas');
      canvas.width = 720; canvas.height = 1280;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#3a7'; ctx.fillRect(0, 0, 720, 1280);
      window.__webroomTestRemoteStream(mid, canvas.captureStream(5));
      return mid;
    }""")
    assert mid is not None, "the Layout must map seat %r to a video mid" % (setup["seatID"],)

    # 等画面尺寸就位并且窗格打上竖屏标记——不依赖具体事件，只看可观察状态。
    # Wait for the picture size and the portrait mark, observing state rather than
    # any particular event.
    await page.wait_for_function("""() => {
      const tile = document.querySelector('.tile[data-seat-id="' + window.__portraitSeat + '"]');
      const video = tile ? tile.querySelector('video') : null;
      return !!(tile && video && video.videoWidth === 720 && video.videoHeight === 1280
        && tile.classList.contains('portrait'));
    }""", timeout=5000)

    # 网格里：竖屏画面 contain 完整显示，留边是窗格自己的底色；横屏的本地预览仍 cover。
    # In the grid: the portrait picture shows whole with contain and letterbox bars on
    # the tile's own colour; the landscape local preview keeps cover.
    grid = await page.evaluate("""() => {
      const portrait = document.querySelector('.tile[data-seat-id="' + window.__portraitSeat + '"] video');
      const local = document.querySelector('.tile[data-mid="local"] video');
      return {
        portraitFit: getComputedStyle(portrait).objectFit,
        portraitBackground: getComputedStyle(portrait).backgroundColor,
        localFit: getComputedStyle(local).objectFit,
      };
    }""")
    assert grid["portraitFit"] == "contain", \
        "a portrait tile in the grid must use contain, got %r" % (grid,)
    assert grid["portraitBackground"] == "rgb(23, 28, 38)", \
        "the letterbox must sit on the tile's own dark background #171c26, got %r" % (grid,)
    assert grid["localFit"] == "cover", \
        "the landscape local preview must keep cover, got %r" % (grid,)

    # 点伪造的第三格上大窗：竖屏窗格搬进底条，同一条规则不变。
    # Pin the fabricated third tile: the portrait tile moves into the strip and the one
    # rule must not change.
    await page.evaluate("() => window.__webroomTestClickTile('901')")
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === '901'", timeout=5000)
    strip = await page.evaluate("""() => {
      const tile = document.querySelector('#strip .tile[data-seat-id="' + window.__portraitSeat + '"]');
      const local = document.querySelector('#strip .tile[data-mid="local"]');
      return {
        inStrip: !!tile,
        portraitFit: tile ? getComputedStyle(tile.querySelector('video')).objectFit : null,
        localFit: local ? getComputedStyle(local.querySelector('video')).objectFit : null,
      };
    }""")
    assert strip["inStrip"] is True, \
        "the portrait tile must have moved to the strip, got %r" % (strip,)
    assert strip["portraitFit"] == "contain", \
        "a portrait tile in the strip must keep contain, got %r" % (strip,)
    assert strip["localFit"] == "cover", \
        "the landscape local preview must keep cover in the strip, got %r" % (strip,)

    # 再点大窗取消 pin 回网格，规则仍不变。
    # Click the stage tile again to unpin back to the grid; the rule still holds.
    await page.evaluate("() => window.__webroomTestClickTile('901')")
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === null", timeout=5000)
    back = await page.evaluate(
        "() => getComputedStyle(document.querySelector("
        "'.tile[data-seat-id=\"' + window.__portraitSeat + '\"] video')).objectFit")
    assert back == "contain", \
        "back in the grid the portrait tile must still use contain, got %r" % (back,)

    print("ok portrait pictures show whole in the grid and the strip", flush=True)


async def chat_state(page):
    """The chat panel as the page currently presents it."""
    return await page.evaluate("() => window.__webroomTestChat()")


async def open_sidebar(page):
    """Expand the collapsed right column through its top-right tab."""
    await page.evaluate("""() => {
      const handle = document.getElementById('btn-sidebar-open');
      if (handle && !handle.hidden) handle.click();
    }""")
    await page.wait_for_function(
        "() => !document.getElementById('sidebar').classList.contains('collapsed')",
        timeout=5000)


async def test_chat_panel_starts_closed_and_opens_on_click(page, stack):
    """Assertion: the panel is closed by default, the sidebar tab opens it and returns.

    Also asserts the title carries the room name and no unread prefix at admission, which is
    the baseline the unread assertions depend on.
    """
    await join_as(page, stack, USER_ID + "-chat")
    state = await chat_state(page)

    assert state["tab"] == "people", "the participants pane must be selected at start: %r" % (state,)
    assert state["panelOpen"] is False, "the chat pane must be hidden at start: %r" % (state,)
    assert state["tabDotHidden"] is True, "no dot on the chat tab at start: %r" % (state,)
    assert state["title"] == "e2e-room - 会议", \
        "the title carries the room and no prefix: %r" % (state,)

    await open_sidebar(page)
    await page.click("#tab-chat")
    opened = await chat_state(page)
    assert opened["tab"] == "chat", "clicking the tab switches to the chat pane: %r" % (opened,)
    assert opened["panelOpen"] is True, "the chat pane becomes visible: %r" % (opened,)

    await page.click("#tab-people")
    closed = await chat_state(page)
    assert closed["tab"] == "people", "the people tab goes back to the participants pane: %r" % (closed,)

    print("ok the chat panel starts closed and opens from the sidebar tab", flush=True)


async def test_message_while_closed_sets_dot_and_title_prefix(page, stack):
    """Assertion: a message arriving with the panel closed shows the dot and the title prefix,
    with no count."""
    await join_as(page, stack, USER_ID + "-dot")
    await page.evaluate(
        "() => window.__webroomTestReceiveChat({kind:'chat', from:'alice', text:'ping'})")
    state = await chat_state(page)

    assert state["unread"] is True, "a message on a closed panel is unread: %r" % (state,)
    assert state["tabDotHidden"] is False, \
        "the chat tab must carry the dot: %r" % (state,)
    assert state["handleDotHidden"] is False, \
        "the collapsed column's top-right tab must carry the unread dot: %r" % (state,)
    assert state["title"] == "● e2e-room - 会议", \
        "the title gains the prefix: %r" % (state,)
    assert "1" not in state["title"], "the prefix carries no count: %r" % (state,)
    assert state["tab"] == "people", "receiving must not switch the pane: %r" % (state,)

    # 再来两条也只给一个点、一个前缀，不带数字。
    # Two more still yield one dot and one prefix, with no number.
    await page.evaluate(
        "() => window.__webroomTestReceiveChat({kind:'chat', from:'alice', text:'ping again'})")
    await page.evaluate(
        "() => window.__webroomTestReceiveChat({kind:'chat', from:'bob', text:'third'})")
    three = await chat_state(page)
    assert three["title"] == "● e2e-room - 会议", \
        "three unread still show no count: %r" % (three,)
    assert len(three["messages"]) == 3, "every message is listed: %r" % (three,)
    print("ok a message on a closed panel sets the dot and prefix", flush=True)


async def test_opening_the_panel_clears_the_dot_and_prefix(page, stack):
    """Assertion: opening a focused panel clears both at once."""
    await join_as(page, stack, USER_ID + "-clear")
    await page.evaluate(
        "() => window.__webroomTestReceiveChat({kind:'chat', from:'alice', text:'hi'})")
    before = await chat_state(page)
    assert before["unread"] is True, "precondition: unread: %r" % (before,)
    assert before["handleDotHidden"] is False, \
        "precondition: the collapsed tab shows the unread dot: %r" % (before,)

    await open_sidebar(page)
    await page.click("#tab-chat")
    after = await chat_state(page)

    assert after["unread"] is False, "opening clears unread: %r" % (after,)
    assert after["tabDotHidden"] is True, "the tab dot goes away: %r" % (after,)
    assert after["handleDotHidden"] is True, "the collapsed tab dot goes away: %r" % (after,)
    assert after["title"] == "e2e-room - 会议", "the prefix goes away: %r" % (after,)
    print("ok opening the panel clears the dot and prefix", flush=True)


async def test_message_text_and_sender_are_rendered(page, stack):
    """Assertion: the text and the server-supplied sender both appear, verbatim."""
    await join_as(page, stack, USER_ID + "-text")

    # 带换行与特殊字符的文本必须原样显示，不能被当 HTML 解析。
    # Text with newlines and special characters must appear verbatim, never parsed as HTML.
    await page.evaluate("""() => window.__webroomTestReceiveChat({
      kind: 'chat', from: 'bob', text: 'a\\nb <script>x</script> & done'
    })""")
    await open_sidebar(page)
    await page.click("#tab-chat")
    state = await chat_state(page)

    assert len(state["messages"]) == 1, "exactly one message: %r" % (state,)
    message = state["messages"][0]
    assert message["who"] == "bob", "the sender comes from the envelope: %r" % (message,)
    assert message["text"] == "a\nb <script>x</script> & done", \
        "the text must be verbatim and not parsed as HTML: %r" % (message,)
    assert message["self"] is False, "a received message is not self: %r" % (message,)
    print("ok the message text and sender are rendered verbatim", flush=True)


async def test_a_chat_url_is_clickable_and_copies(page, stack):
    """Assertion: a URL inside a message paints one link, and the click copies with a
    toast instead of navigating.

    The copy rides the same clipboard helpers the invite link uses, so the permission is
    granted the way that case does; the toast text is the asserted outcome, matching the
    invite case's reliability bar. javascript: must paint no link at all: click-to-copy
    serves http and https only, and an element that looks like a link but leads nowhere is
    exactly what the review flagged.
    """
    await page.context.grant_permissions(["clipboard-read", "clipboard-write"])
    await join_as(page, stack, USER_ID + "-url")

    # 中文紧贴链接两头：切段的边界规则在 DOM 上也钉一道，不能只在 node 单测里成立。
    # Chinese glued to both ends of the URL: the split's boundary rules are pinned on the
    # DOM too, not only in the node unit tests.
    await page.evaluate("""() => window.__webroomTestReceiveChat({
      kind: 'chat', from: 'bob',
      text: '看这个 https://example.com/meet?a=1 好的'
    })""")
    # 其他 scheme 一律按文本：javascript: 不得画出链接元素。
    # Any other scheme stays text: javascript: must paint no link element.
    await page.evaluate("""() => window.__webroomTestReceiveChat({
      kind: 'chat', from: 'bob', text: 'javascript:alert(1) 不是链接'
    })""")
    await open_sidebar(page)
    await page.click("#tab-chat")

    state = await chat_state(page)
    assert len(state["messages"]) == 2, "exactly the two injected messages: %r" % (state,)
    message = state["messages"][0]
    assert message["text"] == "看这个 https://example.com/meet?a=1 好的", \
        "the visible text must stay verbatim: %r" % (message,)
    assert message["links"] == [
        {"text": "https://example.com/meet?a=1", "href": "https://example.com/meet?a=1",
         "className": "chat-link", "color": ACCENT_RGB}], \
        "one link segment whose href is the raw URL, carrying the theme accent colour: %r" % (message,)
    assert state["messages"][1]["links"] == [], \
        "javascript: must not paint a link: %r" % (state["messages"][1],)

    # 点击是复制不是导航。toast 在剪贴板的 Promise 落定之后才出现，等它而不是睡它；
    # 文案用 evaluate 读回来断言——wait_for_function 在 async API 里回的是句柄不是值。
    # The click copies rather than navigates. The toast appears after the clipboard
    # Promise settles, so wait for it rather than sleeping; its text is read back with
    # evaluate because wait_for_function in the async API returns a handle, not a value.
    await page.click(".chat-msg-body a")
    await page.wait_for_function(
        """() => {
      const t = document.querySelector('#meeting-toast');
      return !!(t && !t.hidden);
    }""", timeout=5000)
    toast = await page.evaluate("""() => {
      const t = document.querySelector('#meeting-toast');
      return t ? t.textContent : '';
    }""")
    assert "链接已复制，请在浏览器打开" in toast, \
        "the click must copy and say where to open it: %r" % (toast,)
    still_meeting = await page.evaluate(
        "() => document.getElementById('meeting-screen').hidden === false")
    assert still_meeting is True, "clicking the link must not navigate away"
    print("ok a chat URL is clickable and copies with a toast", flush=True)


async def test_an_open_panel_on_a_blurred_window_still_counts_as_unread(page, stack):
    """Assertion: an open panel does not make a message read while the window is unfocused."""
    await join_as(page, stack, USER_ID + "-blur")
    await open_sidebar(page)
    await page.click("#tab-chat")
    await page.evaluate("() => window.__webroomTestSetFocus(false)")

    await page.evaluate(
        "() => window.__webroomTestReceiveChat({kind:'chat', from:'alice', text:'while away'})")
    state = await chat_state(page)

    assert state["tab"] == "chat", "the chat pane is still showing: %r" % (state,)
    assert state["unread"] is True, \
        "an open but unfocused panel must not swallow the message: %r" % (state,)
    assert state["tabDotHidden"] is False, "the tab dot appears: %r" % (state,)
    assert state["title"] == "● e2e-room - 会议", "the prefix appears: %r" % (state,)

    # 切回前台就清掉（票面第 10 条）
    # Coming back to the foreground clears both (ticket item 10).
    await page.evaluate("() => window.__webroomTestSetFocus(true)")
    after = await chat_state(page)
    assert after["unread"] is False, "regaining focus clears it: %r" % (after,)
    assert after["tabDotHidden"] is True, "the tab dot goes away: %r" % (after,)
    assert after["title"] == "e2e-room - 会议", "the prefix goes away: %r" % (after,)
    print("ok an open but blurred panel still counts as unread", flush=True)


async def test_a_member_with_no_media_cannot_send_chat(page, stack):
    """Assertion: with nothing on the uplink, the composer is disabled and says why.

    This is the "listen-only" failure mode: captureLocalMedia's fallback chain ends with
    media.stream null, both uplink transceivers carry no track, no RTP packet is ever sent, the
    server-side ring is never created, and every chat message is dropped server-side with only a
    log line. The user would see everyone else's messages and have their own vanish.

    The assertion is about the visible state, because that is what the fix is: the box is
    disabled and a note states the reason. Asserting the note's wording as a substring keeps it
    from breaking on punctuation while still proving the reason reached the user.
    """
    await join_without_media(page, stack, USER_ID + "-nomedia")
    await open_sidebar(page)
    await page.click("#tab-chat")
    state = await chat_state(page)

    assert state is not None, "the meeting must still start without media"
    assert state["inputDisabled"] is True, \
        "a member with no media must not be offered a chat box that cannot deliver: %r" % (state,)
    assert state["sendDisabled"] is True, \
        "the send button must be disabled too: %r" % (state,)
    assert "无法发送" in state["blockedNote"], \
        "the reason must be visible, not just a disabled control: %r" % (state,)
    assert "接收" in state["blockedNote"], \
        "the note must say receiving still works, or it reads as 'this meeting is broken': %r" \
        % (state,)

    # 发送路径本身也要拦住。Playwright 拒绝点击 disabled 元素，这本身就是"点不动"的证明；
    # 再强行启用输入框并触发点击，验证 sendChat 自己的守卫也没漏。
    # The send path is guarded too. Playwright refuses to click a disabled element, which is
    # itself proof the control cannot be operated; forcing the box enabled and clicking again
    # verifies sendChat's own guard has no hole.
    try:
        await page.click("#btn-chat-send", timeout=2000)
        clicked = True
    except Exception:
        clicked = False
    assert clicked is False, "the send button must not be clickable while nothing publishes"

    await page.evaluate("""() => {
      const box = document.getElementById('chat-input');
      box.disabled = false;
      box.value = 'sneaking one through';
      const send = document.getElementById('btn-chat-send');
      send.disabled = false;
    }""")
    await page.click("#btn-chat-send")
    after = await chat_state(page)
    assert after["messages"] == [], \
        "a message that cannot be delivered must not appear as sent: %r" % (after,)
    print("ok a member with no media is told chat cannot be sent", flush=True)


async def test_a_member_with_media_keeps_the_chat_box_enabled(page, stack):
    """Assertion: the ordinary case is not caught by the new guard.

    A guard that disables the composer for everyone would pass the test above and break the
    conference. This checks the enabled state on the fake-camera path the other cases use.
    """
    await join_as(page, stack, USER_ID + "-hasmedia")
    await open_sidebar(page)
    await page.click("#tab-chat")

    # 生产里通道一两秒内就开；沙箱连不上 ICE，用钩子把通道摆到已开，这条用例测的才是
    # 「有媒体的普通成员入口可用」而不是「通道没开」。
    # In production the channel opens within a second or two; the sandbox cannot complete
    # ICE, so the hook places it open, and this case tests "an ordinary member with media
    # can chat" rather than "the channel is not open".
    await page.evaluate("() => window.__webroomTestSetChatChannelOpen(true)")
    state = await chat_state(page)

    assert state["inputDisabled"] is False, \
        "a member publishing media must keep the chat box enabled: %r" % (state,)
    assert state["sendDisabled"] is False, \
        "the send button must stay enabled: %r" % (state,)
    assert state["blockedNote"] == "", \
        "no warning may appear when chat works: %r" % (state,)
    print("ok a member with media keeps the chat box enabled", flush=True)


async def test_blank_message_is_not_sent(page, stack):
    """Assertion: blank input sends nothing and adds no bubble."""
    await join_as(page, stack, USER_ID + "-blank")
    await open_sidebar(page)
    await page.click("#tab-chat")

    # 沙箱里 ICE 连不完，通道停在 connecting，入口按门控是禁用的；先把通道摆到已开，
    # 这条用例测的才是「空白不发送」而不是「禁用」。
    # ICE cannot complete in the sandbox, so the channel stays connecting and the gated
    # entry is disabled; put the channel into open first, so this case tests "blank sends
    # nothing" rather than "disabled".
    await page.evaluate("() => window.__webroomTestSetChatChannelOpen(true)")

    for text in ("", "   ", "\n\t"):
        await page.fill("#chat-input", text)
        await page.click("#btn-chat-send")
    state = await chat_state(page)

    assert state["messages"] == [], "blank input must add nothing: %r" % (state,)
    print("ok a blank message is not sent", flush=True)


async def test_the_chat_entry_follows_the_data_channel_state(page, stack):
    """Assertion: the composer is disabled while the channel is not open, recovers when it
    opens, and disables again when it closes or errors.

    The sandbox cannot complete ICE, so the channel never opens on its own; the test hook
    drives the same function the onopen/onclose/onerror handlers call to place the state
    machine on either side. The send-time toast stays as the race fallback and is pinned by
    test_the_send_button_explains_an_unready_channel.
    """
    await join_as(page, stack, USER_ID + "-gated")
    await open_sidebar(page)
    await page.click("#tab-chat")

    before = await chat_state(page)
    # 前置：沙箱里通道确实停在握手阶段，从未到过 open。
    # Precondition: in the sandbox the channel stays handshaking and never reaches open.
    assert before["channelState"] != "open", \
        "precondition: the channel is not open yet, got %r" % (before,)
    assert before["inputDisabled"] is True, \
        "the composer must be disabled while the channel is not open: %r" % (before,)
    assert before["sendDisabled"] is True, \
        "the send button must be disabled too: %r" % (before,)
    assert "通道" in before["blockedNote"], \
        "the note must name the channel as the reason: %r" % (before,)
    assert "禁用" in before["blockedNote"], \
        "the note must say the entry is disabled, not turned off: %r" % (before,)

    # 通道打开：入口恢复，提示清空。
    # The channel opens: the entry recovers and the note clears.
    await page.evaluate("() => window.__webroomTestSetChatChannelOpen(true)")
    opened = await chat_state(page)
    assert opened["inputDisabled"] is False, \
        "an open channel must re-enable the composer: %r" % (opened,)
    assert opened["sendDisabled"] is False, \
        "an open channel must re-enable the send button: %r" % (opened,)
    assert opened["blockedNote"] == "", \
        "no warning may stay once the channel is open: %r" % (opened,)

    # 通道关闭或出错：复禁，原因同样写明。onclose 与 onerror 共用同一条置关路径。
    # The channel closes or errors: disabled again with the reason shown. onclose and
    # onerror share the one path that marks it closed.
    await page.evaluate("() => window.__webroomTestSetChatChannelOpen(false)")
    closed = await chat_state(page)
    assert closed["inputDisabled"] is True, \
        "a closed channel must disable the composer again: %r" % (closed,)
    assert closed["sendDisabled"] is True, \
        "the send button disables with it: %r" % (closed,)
    assert "通道" in closed["blockedNote"], \
        "the note must name the channel again: %r" % (closed,)
    print("ok the chat entry follows the data channel state", flush=True)


async def test_the_send_button_explains_an_unready_channel(page, stack):
    """Assertion: a send that slips past the entry state still says so instead of dropping
    silently.

    The composer gating covers the steady state; this pins the send-time fallback for the
    race it cannot close — the entry read "channel open", and the channel died before the
    click. The transport really stays 'connecting' here because ICE cannot complete in the
    sandbox, so the hook opens the flag while the channel itself never opens: exactly that
    race, on the real send path.
    """
    await join_as(page, stack, USER_ID + "-unready")
    await open_sidebar(page)
    await page.click("#tab-chat")

    # 通道摆到「已开」让入口可用；真实通道仍停在 connecting，点发送的瞬间守卫必须自己
    # 拦下并给 toast——这正是门控关不掉的那段空档。
    # The channel is flipped "open" so the entry is usable; the real transport still sits
    # in connecting, so the send-time guard must catch the click itself and toast — exactly
    # the gap the gating cannot close.
    await page.evaluate("() => window.__webroomTestSetChatChannelOpen(true)")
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
        await page.evaluate("f => window.__webroomTestReceiveChat(f)", frame)

    # 超长消息单独一条：票面要求它被丢弃且界面不崩。
    # The oversized one separately: the ticket requires it dropped without breaking the UI.
    huge = "x" * 5000
    await page.evaluate("t => window.__webroomTestReceiveChat({kind:'chat', from:'a', text:t})", huge)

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
    await open_sidebar(page)
    await page.click("#tab-chat")

    # 同 test_blank_message_is_not_sent：通道摆到已开，输入框才是可编辑的。
    # As in test_blank_message_is_not_sent: the channel goes open first, or the box is not
    # editable at all.
    await page.evaluate("() => window.__webroomTestSetChatChannelOpen(true)")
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


async def test_a_muted_participant_is_not_highlighted(page, stack):
    """Assertion: a muted participant is never outlined, even while their stream is loud.

    This is the ticket's own seam item. The filter lives in client.js, so the state machine's
    unit tests cannot cover it: they prove the machine rejects a muted level, not that the page
    passes the mute table in.

    The mute fact arrives as a `state` report over the data channel, which is the only path
    it takes in production, so it is injected in that frame shape rather than set directly.
    """
    await join_as(page, stack, USER_ID + "-speech")
    seat = await page.evaluate("() => window.__webroomTestFirstDownlinkSeat()")
    assert seat is not None, "precondition: a downlink Seat exists"

    await page.evaluate(
        """s => window.__webroomTestSeatUpdate([{seat_id: s, user_id: 'bob', resolved: true}])""",
        seat)

    # 断开信令：服务器随时可能推一份「那个座位其实是空的」的快照，把 occupants 里的 bob
    # 抹掉，于是静音表查不到这个人，断言就随机失败（实测 1/2 概率）。state 帧走的是
    # datachannel 的函数路径而不是 WebSocket，所以断开不影响下面这条要验的东西。
    # Disconnect signalling: the server may push a snapshot saying "that Seat is empty" at any
    # moment, wiping bob from occupants, so the mute table cannot find the person and the
    # assertion fails at random (measured: 1 in 2). State frames take the data channel's function
    # path rather than the WebSocket, so disconnecting does not affect what is under test.
    await page.evaluate("() => { if (window.__webroomTestDisconnect) window.__webroomTestDisconnect(); }")
    await asyncio.sleep(0.2)

    # 先确认没静音时高亮是成立的，否则「静音后不高亮」可能只是因为高亮本来就不work。
    # First confirm the highlight works when unmuted, or "not highlighted when muted" could just
    # mean the highlight never works.
    unmuted = await page.evaluate(
        """s => window.__webroomTestFeedSpeechFiltered([{id: s, rms: 0.5}], 1000)""", seat)
    assert unmuted["speaking"] == [seat], \
        "precondition: a loud unmuted participant is highlighted: %r" % (unmuted,)

    # 收到 bob 的静音自报（生产路径：datachannel 的 state 帧）。
    # Receive bob's mute report (the production path: a state frame on the data channel).
    await page.evaluate(
        """() => window.__webroomTestReceiveState(
          {kind:'state', from:'bob', audio_muted:true, video_muted:false})""")
    assert await page.evaluate("() => window.__webroomTestMutedUser('bob')") is True, \
        "the state report must land in the mute table"

    # 同一份响度再喂一次，这次必须不高亮。
    # Feed the same loudness again; this time it must not highlight.
    muted = await page.evaluate(
        """s => window.__webroomTestFeedSpeechFiltered([{id: s, rms: 0.5}], 2000)""", seat)
    assert muted["speaking"] == [], \
        "a muted participant must not be highlighted: %r" % (muted,)

    classes = await page.evaluate("""s => {
      const el = document.querySelector('.tile[data-seat-id="' + s + '"]');
      return el ? el.className : null;
    }""", seat)
    assert "is-speaking" not in classes, \
        "the outline class must be gone: %r" % (classes,)
    print("ok a muted participant is not highlighted", flush=True)


async def test_the_quality_dot_is_unknown_before_the_stream(page, stack):
    """Assertion: a fresh tile reads unknown, not poor.

    "Unknown" and "poor" look alike in a naive implementation that defaults to the worst level,
    and the difference matters: poor accuses the other side of a problem before any packet has
    been counted.
    """
    await join_as(page, stack, USER_ID + "-quality")
    seat = await page.evaluate("() => window.__webroomTestFirstDownlinkSeat()")
    await page.evaluate(
        """s => window.__webroomTestSeatUpdate([{seat_id: s, user_id: 'bob', resolved: false}])""",
        seat)
    # 同 test_a_muted_participant_is_not_highlighted：先断开信令，免得服务器快照把注入的
    # 座位抹掉。
    # As in test_a_muted_participant_is_not_highlighted: disconnect first so a server snapshot
    # cannot wipe the injected Seat.
    await page.evaluate("() => { if (window.__webroomTestDisconnect) window.__webroomTestDisconnect(); }")
    await asyncio.sleep(0.2)

    dots = await page.evaluate("() => window.__webroomTestQuality()")
    dot = dots[str(seat)]

    assert "unknown" in dot["className"], \
        "a fresh tile must read unknown: %r" % (dot,)
    assert "poor" not in dot["className"], \
        "unknown must not borrow poor: %r" % (dot,)
    assert dot["label"] == "连接未知", \
        "an unknown dot is labelled as unknown: %r" % (dot,)

    # 三档各自落到正确的类名与文案：文案不共用「差」。
    # The three levels reach their own class names and labels; the wording does not share "poor".
    expect = {"good": "连接良好", "fair": "连接一般", "poor": "连接较差"}
    for level, label in expect.items():
        await page.evaluate("a => window.__webroomTestPaintQuality(a[0], a[1])", [seat, level])
        painted = (await page.evaluate("() => window.__webroomTestQuality()"))[str(seat)]
        assert level in painted["className"], \
            "%s must reach its class: %r" % (level, painted,)
        assert painted["label"] == label, \
            "%s must carry its own label: %r" % (level, painted,)
    print("ok the quality dot is unknown before the stream", flush=True)


async def test_each_tile_has_a_hidden_playable_audio_element(page, stack):
    """Assertion: audio lives in a hidden element of its own, and the video element carries no
    audio.

    Hiding the audio element must not stop the sound (hidden affects rendering, not audio), and
    the analyser must hang off the same stream without echoing.

    The audio track is injected explicitly rather than waited for: whether a real onttrack
    arrives before this assertion reads the DOM is a race (measured — one run had the stream,
    the next did not), and an assertion that depends on that race passes for the wrong reason.
    Injecting the stream is exactly what __webroomTestRemoteStream exists for, and what is under
    test is the attach decision, not where the packets come from.
    """
    await join_as(page, stack, USER_ID + "-audio")
    seat = await page.evaluate("() => window.__webroomTestFirstDownlinkSeat()")
    await page.evaluate(
        """s => window.__webroomTestSeatUpdate([{seat_id: s, user_id: 'bob', resolved: true}])""",
        seat)
    # 同上：先断开信令，保持注入的座位不被服务器快照覆盖。
    # Same as above: disconnect so a server snapshot cannot overwrite the injected Seat.
    await page.evaluate("() => { if (window.__webroomTestDisconnect) window.__webroomTestDisconnect(); }")
    await asyncio.sleep(0.2)

    # 造一条同时含视频轨与音频轨的流，挂到该座位的 video mid 上。生产路径已按 mid
    # 只存 event.track；测试钩子仍可注入多轨袋，attach 只取其中的视频轨。
    # Build a stream carrying both a video and an audio track and attach it to the Seat's video
    # mid. Production stores only event.track per mid; the test hook may still inject a
    # multi-track bag, and attach takes the video track from it.
    injected = await page.evaluate("""s => {
      const mid = window.__webroomTestSeatVideoMid(s);
      if (!mid) return null;
      const canvas = document.createElement('canvas');
      canvas.width = 16; canvas.height = 16;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#123456';
      ctx.fillRect(0, 0, 16, 16);
      const videoStream = canvas.captureStream(5);
      const audioCtx = new (window.AudioContext || window.webkitAudioContext)();
      const osc = audioCtx.createOscillator();
      const dest = audioCtx.createMediaStreamDestination();
      osc.connect(dest);
      osc.start();
      const stream = new MediaStream([
        ...videoStream.getVideoTracks(),
        ...dest.stream.getAudioTracks(),
      ]);
      window.__webroomTestRemoteStream(mid, stream);
      return { mid: mid, video: videoStream.getVideoTracks().length,
               audio: dest.stream.getAudioTracks().length };
    }""", seat)
    assert injected and injected["video"] == 1 and injected["audio"] == 1, \
        "precondition: the injected stream carries one of each: %r" % (injected,)

    shape = await page.evaluate("""s => {
      const tile = document.querySelector('.tile[data-seat-id="' + s + '"]');
      if (!tile) return null;
      const audio = tile.querySelector('audio');
      const video = tile.querySelector('video');
      return {
        hasAudio: !!audio,
        audioHidden: audio ? audio.hidden : null,
        audioControls: audio ? audio.controls : null,
        videoTracks: video && video.srcObject && video.srcObject.getVideoTracks
          ? video.srcObject.getVideoTracks().length : 0,
        /* 这一项就是回声的来源：video 元素若也挂了音频轨，声音会播两遍。 */
        videoAudioTracks: video && video.srcObject && video.srcObject.getAudioTracks
          ? video.srcObject.getAudioTracks().length : 0,
      };
    }""", seat)

    assert shape["hasAudio"] is True, "each tile needs an audio element: %r" % (shape,)
    assert shape["audioHidden"] is True, "the audio element is hidden: %r" % (shape,)
    assert shape["audioControls"] is False, \
        "the audio element must show no controls: %r" % (shape,)
    assert shape["videoTracks"] >= 1, \
        "the picture must still be attached: %r" % (shape,)
    assert shape["videoAudioTracks"] == 0, \
        "the video element must carry no audio, or the sound plays twice: %r" % (shape,)
    print("ok each tile has a hidden playable audio element", flush=True)


async def test_device_switching_does_not_renegotiate(page, stack):
    """Assertion: switching the microphone and camera keeps the negotiation count at 1.

    The ticket's seam item. A switch goes through replaceTrack, which produces no SDP; an
    implementation that recreated the peer connection would show up here as 2.
    """
    await join_as(page, stack, USER_ID + "-devswitch")
    before = await page.evaluate("() => window.__webroomNegotiationCount")
    assert before == 1, "precondition: one negotiation: %r" % (before,)

    devices_state = await page.evaluate("() => window.__webroomTestDevices()")
    # 至少要有两个麦克风选项（系统默认 + 一颗真实设备）才谈得上切换。
    # At least two microphone options (the default plus one real device) are needed to switch.
    assert len(devices_state["micOptions"]) >= 2, \
        "precondition: a microphone to switch to: %r" % (devices_state,)

    # 挑一个非空且不等于当前值的麦克风。
    # Choose a non-empty microphone that is not the current value.
    target = None
    for option in devices_state["micOptions"]:
        if option["value"] and option["value"] != devices_state["micValue"]:
            target = option["value"]
            break
    assert target, "precondition: another microphone exists: %r" % (devices_state,)

    await page.select_option("#select-mic", target)
    # 等切换落定：下拉被禁用过，恢复即可视为完成。
    # Wait for the switch to settle: the select is disabled during it, and re-enabled means done.
    await page.wait_for_function(
        "() => { const s = document.querySelector('#select-mic'); return s && !s.disabled; }",
        timeout=30000)

    after = await page.evaluate("() => window.__webroomNegotiationCount")
    assert after == 1, \
        "switching a device must not renegotiate, got %r" % (after,)
    print("ok device switching does not renegotiate", flush=True)


async def test_failed_mic_switch_stops_the_new_device_and_says_so(page, stack):
    """Assertion: a failed mic switch stops the freshly acquired stream and toasts.

    The audio sender's replaceTrack is made to reject with no message, so the toast
    must fall back to the fixed text; the device this switch just opened must be
    stopped or its indicator stays lit — the silent leak this pins. The failure
    path must not renegotiate either.
    """
    await join_as(page, stack, USER_ID + "-micfail")
    before = await page.evaluate("() => window.__webroomNegotiationCount")
    assert before == 1, "precondition: one negotiation: %r" % (before,)

    devices_state = await page.evaluate("() => window.__webroomTestDevices()")
    # 与上一条用例同一个前提：至少两颗麦克风（默认 + 一颗真实设备）才谈得上切换。
    # Same precondition as the case above: at least two microphones.
    assert len(devices_state["micOptions"]) >= 2, \
        "precondition: a microphone to switch to: %r" % (devices_state,)
    target = None
    for option in devices_state["micOptions"]:
        if option["value"] and option["value"] != devices_state["micValue"]:
            target = option["value"]
            break
    assert target, "precondition: another microphone exists: %r" % (devices_state,)

    # 音频 sender 的 replaceTrack 拒绝且不带 message，toast 只能落到固定兜底文案上；
    # getUserMedia 包一层只为抓住这次切换新开的那条流——它有没有被停掉正是要断言的
    # 泄漏点，页面上没有别的入口能读到它。
    # The audio sender's replaceTrack rejects with no message so the toast can only
    # land on the fixed fallback text; getUserMedia is wrapped only to capture the
    # stream this switch just opened — whether it gets stopped is exactly the leak
    # to assert, and no other page hook exposes it.
    await page.evaluate("""() => {
      const pc = window.__webroomTestPc();
      const audio = pc.getSenders().find(s => s.track && s.track.kind === 'audio');
      if (!audio) throw new Error('no audio sender on the pc');
      audio.replaceTrack = function () {
        return Promise.reject(new DOMException('', 'InvalidStateError'));
      };
      const orig = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
      window.__micFailStreams = [];
      navigator.mediaDevices.getUserMedia = function (constraints) {
        return orig(constraints).then(s => { window.__micFailStreams.push(s); return s; });
      };
    }""")

    await page.select_option("#select-mic", target)

    # 失败也必须有提示：兜底文案出现即视为切换已按失败路径走完。
    # A failure must still say so: the fallback text means the switch has settled
    # through the failure path.
    await page.wait_for_function(
        """() => {
          const t = document.querySelector('#meeting-toast');
          return t && !t.hidden && t.textContent.indexOf('切换麦克风失败：替换轨道失败') >= 0;
        }""",
        timeout=10000)

    # 下拉必须解禁：一次失败不能把设备选择永久卡死。
    # The dropdown must be re-enabled: one failure must not leave the control stuck.
    await page.wait_for_function(
        "() => { const s = document.querySelector('#select-mic'); return s && !s.disabled; }",
        timeout=10000)

    states = await page.evaluate(
        "() => (window.__micFailStreams || []).map(s => s.getAudioTracks().map(t => t.readyState))")
    assert states and states[0] and states[0][0] == "ended", \
        "the freshly acquired microphone must be stopped after the failed switch, " \
        "got %r" % (states,)

    after = await page.evaluate("() => window.__webroomNegotiationCount")
    assert after == 1, \
        "a failed switch must not renegotiate, got %r" % (after,)
    print("ok a failed mic switch stops the new device and says so", flush=True)


async def test_the_device_fallback_is_visible_and_reaches_the_dropdown(page, stack):
    """Assertion: a remembered device that vanished falls back to the default and says so.

    The decision is unit-tested; what this covers is that it reaches the UI — the dropdown
    shows the default and the notice is on screen.
    """
    await join_as(page, stack, USER_ID + "-fallback")

    # 先记下一颗不存在的设备，再让界面按它刷新：这正是「上次选的设备被拔掉了」。
    # Remember a device that does not exist and let the UI refresh against it: exactly "the device
    # picked last time was unplugged".
    await page.evaluate("""() => {
      window.localStorage.setItem('webroom.devices',
        JSON.stringify({ audio: 'ghost-mic-id', video: null }));
    }""")
    await page.evaluate("() => window.__webroomTestRefreshDevices()")
    await page.wait_for_function(
        """() => {
          const t = document.querySelector('#meeting-toast');
          return t && !t.hidden && t.textContent.indexOf('麦克风') >= 0;
        }""",
        timeout=10000)

    devices_state = await page.evaluate("() => window.__webroomTestDevices()")
    assert devices_state["micValue"] == "", \
        "the dropdown must move to the system default: %r" % (devices_state,)

    # 记忆也要更新，否则下次入会仍旧指着那颗不存在的设备并再提示一遍。
    # The memory must update too, or the next join points at the vanished device again and
    # repeats the notice.
    remembered = await page.evaluate(
        "() => JSON.parse(window.localStorage.getItem('webroom.devices') || '{}').audio")
    assert remembered in (None, ""), \
        "the stale memory must be cleared: %r" % (remembered,)
    print("ok the device fallback is visible and reaches the dropdown", flush=True)


async def full_room_case(media_binary, signaling_binary, headless):
    """The 9-seat full-room check, in its own Stack because it needs max_peers 9.

    九个浏览器上下文各自协商 21 条 m-line 的 offer，是唯一会压到请求体上限的
    用例：满员 offer 约 57KB，超过默认的 40960。运行在共享 Stack 里会让所有
    其他用例都面对九个 Seat。

    Nine browser contexts that all negotiate a 21-m-line offer is the one case that stresses the
    request-body limit: a full-room offer is roughly 57KB against the 40960 default. Running it
    in the shared Stack would give every other case nine Seats to reason about.

    A separate function rather than an entry in run()'s list because the Stack differs, not just
    the page. Both are called from run() so a single invocation still covers everything.

    Every browser is joined sequentially, not concurrently: nine simultaneous getUserMedia calls
    on one machine starve each other and produce timeouts that look like layout bugs. What the
    ticket requires is that all nine can be in the room together, which a sequential join still
    establishes.
    """
    from playwright.async_api import async_playwright

    total = 9
    work = Path(tempfile.mkdtemp(prefix="webroom-full-"))
    failures = []
    try:
        with Stack(media_binary, signaling_binary, work, max_peers=total) as stack:
            settle_startup_hook_retry()
            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("webroom_CHROME") or None,
                    args=CHROME_ARGS)
                contexts = []
                try:
                    for index in range(total):
                        context = await browser.new_context()
                        contexts.append(context)
                        page = await context.new_page()
                        await join_as(page, stack, "%s-f%d" % (USER_ID, index + 1))

                    # 每个人都要看到其余 8 路加自己的本地窗格。
                    # Everyone must see the other eight plus their own local tile.
                    #
                    # 先等窗格数稳定到 8：最后一个入会者的 seat_update 到达其他人是异步的，
                    # 立刻断言会读到 7（实测）。等的是服务端快照传播，不是渲染。
                    # Wait for the tile count to settle at 8 first: the last joiner's seat_update
                    # reaches the others asynchronously, and asserting at once reads 7 (measured).
                    # What is awaited is snapshot propagation, not rendering.
                    for index, context in enumerate(contexts):
                        page = context.pages[0]
                        await page.wait_for_function(
                            """() => document.querySelectorAll('.tile[data-seat-id]').length === 8""",
                            timeout=30000)
                        counts = await page.evaluate("""() => ({
                          remote: document.querySelectorAll('.tile[data-seat-id]').length,
                          local: document.querySelectorAll('.tile[data-mid="local"]').length,
                          negs: window.__webroomNegotiationCount,
                          columns: window.__webroomTestView().columns,
                          rows: window.__webroomTestView().rows,
                        })""")
                        who = index + 1
                        assert counts["remote"] == total - 1, \
                            "browser %d must show 8 remote tiles, got %r" % (who, counts)
                        assert counts["local"] == 1, \
                            "browser %d must have one local tile, got %r" % (who, counts)
                        assert counts["negs"] == 1, \
                            "browser %d must negotiate once, got %r" % (who, counts)
                        # 9 人 4 列 3 行（默认侧栏收起，窗格区全宽）。列轨是算出来的像素
                        # 封顶（letterbox 安全），行高是 auto 以保住 16:9。只断言列/行数，
                        # 不钉死像素值。
                        # Nine people: four columns by three rows (the sidebar starts
                        # collapsed, so the tile area is full width). Column tracks are
                        # capped at the computed tile width (letterbox-safe); row height
                        # stays auto for 16:9. Assert counts, not pixel literals.
                        assert grid_column_count(counts["columns"]) == 4, \
                            "browser %d must be 4 columns, got %r" % (who, counts)
                        assert counts["rows"] == "repeat(3, auto)", \
                            "browser %d must be 3 rows, got %r" % (who, counts)

                    # 窗格不能塌陷：9 个都得有真实高度，否则是「9 个窗格全 0 高」这种
                    # 只在满员时才出现的退化。
                    # No collapsing: all nine must have real height, or the degeneration is "nine
                    # tiles all zero height", which only appears at full occupancy.
                    heights = await contexts[0].pages[0].evaluate("""() => {
                      return Array.from(document.querySelectorAll('.tile'))
                        .map(t => Math.round(t.getBoundingClientRect().height));
                    }""")
                    assert len(heights) == total, \
                        "nine tiles must be laid out, got %r" % (heights,)
                    assert all(h > 0 for h in heights), \
                        "no tile may collapse to zero height at full occupancy: %r" % (heights,)

                    # 满员下聊天仍可用，且不串台。
                    #
                    # 真实的隔离由服务端的中继做，而它走 datachannel；沙箱里 datachannel 停在
                    # connecting（ICE 建不起来，见 docs/webroom/guides/testing.md 浏览器套件），广播这条路走不通。
                    # 所以这里给每个浏览器注入**不同**的一条，验的是「各自只看到自己那条、
                    # 署名取自信封、没有别人的内容漏进来」。串台的表现正是某人的窗格里出现
                    # 了别人的文本。
                    #
                    # Chat still works at full occupancy without crossing wires.
                    #
                    # The real isolation is the server relay's job, and it runs over the data
                    # channel; in the sandbox the channel sits at connecting (ICE cannot complete,
                    # see docs/webroom/guides/testing.md browser suite), so a broadcast cannot be exercised. Each
                    # browser is therefore injected a **different** message, which verifies "each
                    # sees only its own, the sender comes from the envelope, and nobody else's text
                    # leaks in". A crossed wire is precisely another person's text appearing in
                    # your tile.
                    for index, context in enumerate(contexts):
                        page = context.pages[0]
                        await page.evaluate("""i => window.__webroomTestReceiveChat(
                          {kind:'chat', from:'sender-' + i, text:'whisper to ' + i})""", index + 1)

                    for index, context in enumerate(contexts):
                        page = context.pages[0]
                        state = await page.evaluate("() => window.__webroomTestChat()")
                        who = index + 1
                        assert len(state["messages"]) == 1, \
                            "browser %d must hold exactly its own message, got %r" % (who, state)
                        mine = state["messages"][0]
                        assert mine["text"] == "whisper to %d" % who, \
                            "browser %d must see only its own text, got %r" % (who, mine)
                        assert mine["who"] == "sender-%d" % who, \
                            "browser %d must see the envelope's sender, got %r" % (who, mine)
                        assert mine["self"] is False, \
                            "a relayed message is not self: %r" % (mine,)

                    # 一人离开：其余人掉一个窗格，协商次数不变。
                    # One leaves: the others lose one tile and the count does not move.
                    await contexts[0].close()
                    contexts.pop(0)
                    for index, context in enumerate(contexts):
                        page = context.pages[0]
                        await page.wait_for_function(
                            """() => document.querySelectorAll('.tile[data-seat-id]').length === 7""",
                            timeout=30000)
                        counts = await page.evaluate("""() => ({
                          tiles: document.querySelectorAll('.tile[data-seat-id]').length,
                          negs: window.__webroomNegotiationCount,
                        })""")
                        assert counts["tiles"] == total - 2, \
                            "browser %d must drop to 7 remote tiles, got %r" % (index + 2, counts)
                        assert counts["negs"] == 1, \
                            "a departure must not renegotiate, got %r" % (counts,)

                    # 补位：新来的人能入会，其余人回到 8 个窗格，仍不重协商。
                    # A late joiner: they can join, the others return to eight tiles, still no
                    # renegotiation.
                    filler_context = await browser.new_context()
                    contexts.append(filler_context)
                    filler = await filler_context.new_page()
                    await join_as(filler, stack, "%s-filler" % USER_ID)

                    for index, context in enumerate(contexts[:-1]):
                        page = context.pages[0]
                        await page.wait_for_function(
                            """() => document.querySelectorAll('.tile[data-seat-id]').length === 8""",
                            timeout=30000)
                        negs = await page.evaluate("() => window.__webroomNegotiationCount")
                        assert negs == 1, \
                            "a replacement must not renegotiate, got %r" % (negs,)

                    filler_counts = await filler.evaluate("""() => ({
                      tiles: document.querySelectorAll('.tile[data-seat-id]').length,
                      negs: window.__webroomNegotiationCount,
                    })""")
                    assert filler_counts["tiles"] == total - 1, \
                        "the replacement must see 8 remote tiles, got %r" % (filler_counts,)
                    assert filler_counts["negs"] == 1, \
                        "the replacement must negotiate once, got %r" % (filler_counts,)

                    # 记录 offer 大小。票面要求一个实测数字，作为以后再调 [http] maxReqSize 的
                    # 依据；这里顺带把构成也打印出来，因为沙箱里 ICE 收集不到候选，字节数比
                    # 真机小，"这个数为什么不是 48KB"必须能在日志里回答。
                    # Record the offer size. The ticket asks for one measured figure as the basis
                    # for a later [http] maxReqSize change; the make-up is printed too, because
                    # ICE gathers no candidates in the sandbox and the byte count is smaller than
                    # on a real machine: "why is this not 48KB" has to be answerable from the log.
                    offer = await filler.evaluate("""() => {
                      const pc = window.__webroomTestPc();
                      const sdp = pc && pc.localDescription ? pc.localDescription.sdp : '';
                      return {
                        bytes: window.__webroomTestOfferBytes(),
                        mlines: (sdp.match(/^m=/gm) || []).length,
                        candidates: (sdp.match(/^a=candidate:/gm) || []).length,
                        gathering: pc ? pc.iceGatheringState : null,
                      };
                    }""")
                    print("offer bytes: %r (9 seats; %r m-lines, %r candidates gathered)"
                          % (offer["bytes"], offer["mlines"], offer["candidates"]), flush=True)
                    assert offer["mlines"] == 2 * total + 2 + 1, \
                        "a full room's offer must carry two m-lines per Seat, one Share Slot " \
                        "pair, and one data channel, got %r" % (offer,)
                    # 请求体上限必须显著大于实测值。40960 的余量只剩几 KB，而真机的 ICE 候选
                    # 与更多 codec 参数会把 SDP 推高，没有余量就等于下次满员才崩。
                    # The body cap must be well above the measured size. 40960 leaves only a few
                    # KB, and real ICE candidates plus more codec parameters push the SDP higher:
                    # no headroom means it breaks the next time the room fills.
                    assert offer["bytes"] * 2 < 131072, \
                        "131072 must leave at least 2x headroom over a full-room offer, got %r" \
                        % (offer,)
                finally:
                    for context in contexts:
                        try:
                            await context.close()
                        except Exception:
                            pass
                    await browser.close()
            if failures:
                stack.dump_logs()
    except Exception as exc:  # noqa: BLE001 - report every failure
        failures.append(("full_room", exc))
        shot = work / "full_room.png"
        try:
            await browser.screenshot(path=str(shot))
            print("screenshot: %s" % shot, flush=True)
        except Exception:
            pass
    finally:
        if not failures:
            shutil.rmtree(work, ignore_errors=True)
        else:
            print("artifacts kept in %s" % work, flush=True)

    for name, exc in failures:
        print("FAIL %s: %s" % (name, exc), flush=True)
    return 1 if failures else 0



async def test_dock_and_top_buttons_have_hover_tooltips(page, stack):
    """Every dock and top-right control carries a native title hint; stateful controls
    flip the wording with their state."""
    await join_as(page, stack, USER_ID + "-tips")

    def read_titles():
        return page.evaluate("""() => {
          const ids = ['btn-mic', 'btn-cam', 'btn-share', 'btn-mic-device',
            'btn-cam-device', 'btn-tier', 'meeting-duration', 'btn-invite', 'btn-view-grid',
            'btn-view-focus', 'btn-labels', 'btn-leave'];
          const out = {};
          ids.forEach(id => {
            const el = document.getElementById(id);
            out[id] = el ? el.title : null;
          });
          return out;
        }""")

    titles = await read_titles()
    assert titles == {
        "btn-mic": "关闭麦克风",
        "btn-cam": "关闭摄像头",
        "btn-share": "共享屏幕",
        "btn-mic-device": "选择麦克风",
        "btn-cam-device": "选择摄像头",
        "btn-tier": "分辨率",
        "meeting-duration": "已加入时长",
        "btn-invite": "复制邀请链接",
        "btn-view-grid": "切换到网格视图",
        "btn-view-focus": "切换到演讲视图",
        "btn-labels": "隐藏按钮文字",
        "btn-leave": "离开会议",
    }, titles
    assert await page.evaluate("() => !document.getElementById('btn-people') && "
                               "!document.getElementById('btn-chat')") is True

    await page.click("#btn-mic")
    assert (await read_titles())["btn-mic"] == "打开麦克风"
    await page.click("#btn-mic")
    assert (await read_titles())["btn-mic"] == "关闭麦克风"

    await page.click("#btn-cam")
    await page.wait_for_function(
        "() => document.getElementById('btn-cam').title === '打开摄像头'", timeout=5000)
    await page.click("#btn-cam")
    await page.wait_for_function(
        "() => document.getElementById('btn-cam').title === '关闭摄像头'", timeout=5000)

    await page.click("#btn-labels")
    labels_off = await read_titles()
    assert labels_off["btn-labels"] == "显示按钮文字", labels_off
    assert labels_off["btn-share"] == "共享屏幕", labels_off
    await page.click("#btn-labels")
    assert (await read_titles())["btn-labels"] == "隐藏按钮文字"
    print("ok dock and top-right buttons carry hover titles", flush=True)


async def test_joined_duration_pill_ticks_and_resets(page, stack):
    """The joined-duration pill is the first control in the top-right action group, left
    of the view switch and the invite button. It reads hh:mm from whole minutes, ticks on
    its own once a minute boundary passes, its time text ignores the labels toggle, and a
    rejoin in the same page starts it over at 00:00."""
    await join_as(page, stack, USER_ID + "-duration", room_id=ROOM_ID + "-duration")
    await await_first_layout(page)

    top = await page.evaluate("""() => {
      const kids = Array.from(document.querySelector('.meeting-top-actions').children);
      const pill = document.getElementById('meeting-duration');
      return {
        order: kids.map(el => el.id || el.className),
        title: pill ? pill.title : null,
        aria: pill ? pill.getAttribute('aria-label') : null,
        text: document.getElementById('meeting-duration-text').textContent,
        visible: !!(pill && pill.getClientRects().length),
      };
    }""")
    assert top["order"] == [
        "meeting-duration", "view-seg", "btn-invite", "btn-labels", "btn-leave"], top
    assert top["title"] == "已加入时长" and top["aria"] == "已加入时长", top
    assert top["text"] == "00:00", top
    assert top["visible"] is True, top

    async def read_after(ms):
        return await page.evaluate("(ms) => window.__webroomTestElapsed(ms)", ms)

    assert await read_after(61_000) == "00:01"
    assert await read_after(90 * 60_000) == "01:30"
    assert await read_after(25 * 3600_000 + 30 * 60_000) == "25:30"

    # 文字开关收起按钮文字，但时间不是标签：仍然完整显示。
    # The labels toggle collapses button text but not the time: the time is data.
    await page.click("#btn-labels")
    labels_off = await page.evaluate("""() => {
      const text = document.getElementById('meeting-duration-text');
      const pill = document.getElementById('meeting-duration');
      const cs = getComputedStyle(text);
      return { text: text.textContent.trim(), display: cs.display,
               visibility: cs.visibility, width: pill.getBoundingClientRect().width };
    }""")
    assert labels_off["text"] == "25:30", labels_off
    assert labels_off["display"] != "none" and labels_off["visibility"] != "hidden", labels_off
    assert labels_off["width"] > 36, labels_off
    await page.click("#btn-labels")

    # 假经过时间设到 59 秒（仍显示 00:00），不碰页面等真正的 1 秒间隔自己走到
    # 00:01：证明走时不是只在接缝里同步重画。
    # Set the fake elapsed time to 59 seconds (still 00:00) and let the real one-second
    # interval move it to 00:01 by itself: ticking is not only the seam's synchronous
    # repaint.
    assert await read_after(59_000) == "00:00"
    await page.wait_for_function(
        "() => document.getElementById('meeting-duration-text').textContent === '00:01'",
        timeout=5000)

    # 离开后在同一个页面重新入会，计时从头开始。
    # Leaving and joining again in the same page starts the clock over.
    await page.click("#btn-leave")
    await page.wait_for_selector("#join-screen:not([hidden])", timeout=10000)
    await fill_join_form(page, ROOM_ID + "-duration", USER_ID + "-duration", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => window.__webroomNegotiationCount === 2", timeout=30000)
    assert await page.evaluate(
        "() => document.getElementById('meeting-duration-text').textContent") == "00:00"
    print("ok joined duration pill ticks and resets", flush=True)


async def test_share_button_icon_cancel_fallback_and_error_text(page, stack):
    """The share entry point: beacon icon, accessible name, silent cancel, audio
    downgrade and meeting-worded errors that never use the join-failure prefix."""
    console_warnings = []
    page.on("console", lambda msg: console_warnings.append(msg.text))
    await install_fake_display(page, mode="cancel", with_audio=True,
                               reported_width=3840, reported_height=2088)
    await record_peer_connections(page)
    await join_as(page, stack, USER_ID + "-sh-btn", room_id=ROOM_ID + "-share-btn")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    shape = await page.evaluate("""() => {
      const cam = document.getElementById('btn-cam');
      const share = document.getElementById('btn-share');
      const btn = share;
      return {
        afterCam: !!(cam && share && cam.nextElementSibling === share),
        text: btn ? btn.textContent.trim() : null,
        aria: btn ? btn.getAttribute('aria-label') : null,
        title: btn ? btn.title : null,
        pressed: btn ? btn.getAttribute('aria-pressed') : null,
        paths: btn ? Array.from(btn.querySelectorAll('svg path')).map(p => p.getAttribute('d')) : [],
      };
    }""")
    assert shape["afterCam"] is True, "#btn-share must follow #btn-cam in the dock: %r" % (shape,)
    assert shape["text"] == "共享屏幕", shape
    assert shape["aria"] == "共享屏幕" and shape["title"] == "共享屏幕", shape
    assert shape["pressed"] == "false", shape
    assert shape["paths"] == [
        "M3 16.5V6a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-5",
        "M3 20.5h.01",
        "M3 17.5a3.5 3.5 0 0 1 3.5 3.5",
        "M3 14a7 7 0 0 1 7 7",
    ], "the share icon paths must match the prototype: %r" % (shape,)

    # 关掉按钮文字后图标按钮仍有无障碍名称，文字本身被藏起来。
    # With labels off the icon-only button keeps its accessible name while the text hides.
    await page.click("#btn-labels")
    labelled = await page.evaluate("""() => {
      const btn = document.getElementById('btn-share');
      const text = btn.querySelector('.meeting-btn-text');
      return {
        labels: document.documentElement.getAttribute('data-labels'),
        display: text ? getComputedStyle(text).display : null,
        aria: btn.getAttribute('aria-label'),
        title: btn.title,
      };
    }""")
    assert labelled["labels"] == "off", labelled
    assert labelled["display"] == "none", labelled
    assert labelled["aria"] == "共享屏幕" and labelled["title"] == "共享屏幕", labelled
    await page.click("#btn-labels")

    # NotAllowedError 取消：静默返回，不改会议、不弹提示。
    # Cancelled with NotAllowedError: silent, meeting unchanged, no toast.
    await page.click("#btn-share")
    await page.wait_for_timeout(300)
    cancelled = await page.evaluate("""() => ({
      calls: window.__fakeDisplay.calls,
      toast: document.getElementById('meeting-toast-text').textContent,
      meetingVisible: !document.getElementById('meeting-screen').hidden,
      tile: !!document.querySelector('.tile[data-mid="share"]'),
      btnText: document.getElementById('btn-share').textContent.trim(),
      count: window.__webroomNegotiationCount,
      share: window.__webroomTestShare(),
    })""")
    assert len(cancelled["calls"]) == 1, cancelled
    first = cancelled["calls"][0]
    expected_video = {
        "frameRate": {"ideal": 15, "max": 15},
    }
    assert first.get("video") == expected_video, first
    assert first.get("audio") is True, first
    assert first.get("selfBrowserSurface") == "exclude", first
    assert first.get("surfaceSwitching") == "include", first
    assert first.get("systemAudio") == "include", first
    assert cancelled["toast"] == "", cancelled
    assert cancelled["meetingVisible"] is True, cancelled
    assert cancelled["tile"] is False, cancelled
    assert cancelled["btnText"] == "共享屏幕", cancelled
    assert cancelled["count"] == 1, cancelled
    assert cancelled["share"]["owner"] == "" and cancelled["share"]["hasTile"] is False, cancelled

    # AbortError 同样静默。
    # AbortError is silent too.
    await page.evaluate("() => { window.__fakeDisplay.mode = 'abort'; }")
    await page.click("#btn-share")
    await page.wait_for_timeout(250)
    aborted = await page.evaluate("""() => ({
      calls: window.__fakeDisplay.calls.length,
      toast: document.getElementById('meeting-toast-text').textContent,
      share: window.__webroomTestShare(),
    })""")
    assert aborted["calls"] == 2, aborted
    assert aborted["toast"] == "", aborted
    assert aborted["share"]["owner"] == "" and aborted["share"]["hasTile"] is False, aborted

    # 浏览器拒绝带声音请求时降级纯画面：纯视频也能共享。
    # When the audio request is refused the video-only retry succeeds.
    await page.evaluate("() => { window.__fakeDisplay.mode = 'audio-fail'; }")
    await page.click("#btn-share")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s && s.localActive && s.hasTile && s.pendingTxn === '';
        }""",
        timeout=10000)
    fallback = await page.evaluate("""() => {
      const sharePc = window.__fakePcs[1] ? window.__fakePcs[1].pc : null;
      const sender = sharePc ? sharePc.getSenders()[0] : null;
      return {
        calls: window.__fakeDisplay.calls,
        applyCalls: window.__fakeDisplay.applyConstraintsCalls,
        contentHint: window.__fakeDisplay.videoTrack
          ? window.__fakeDisplay.videoTrack.contentHint : null,
        senderParams: sender ? sender.getParameters() : null,
        share: window.__webroomTestShare(),
      };
    }""")
    assert len(fallback["calls"]) == 4, fallback
    assert fallback["calls"][2].get("audio") is True, fallback
    assert fallback["calls"][3].get("audio") is False, fallback
    assert fallback["calls"][2].get("video") == expected_video, fallback
    assert fallback["calls"][3].get("video") == expected_video, fallback
    assert fallback["calls"][3].get("selfBrowserSurface") == "exclude", fallback
    assert fallback["contentHint"] == "detail", fallback
    assert fallback["applyCalls"] == [{"frameRate": {"min": 5, "max": 15}}], fallback
    params = fallback["senderParams"]
    assert params["degradationPreference"] == "maintain-resolution", params
    assert params["encodings"][0]["maxBitrate"] == 2500000, params
    assert params["encodings"][0]["maxFramerate"] == 15, params
    assert params["encodings"][0].get("scaleResolutionDownTo") == {
        "maxWidth": 1920, "maxHeight": 1080
    }, "the absolute 1080p cap must not depend on early getSettings(): %r" % (params,)
    assert abs(params["encodings"][0]["scaleResolutionDownBy"] - 2.0) < 1e-6, \
        "older browsers without scaleResolutionDownTo keep the relative fallback: %r" % (params,)
    assert fallback["share"]["localActive"] is True, fallback
    assert fallback["share"]["owner"] == USER_ID + "-sh-btn", fallback
    assert not any("capture exceeds" in text for text in console_warnings), \
        "a 4K capture must not trigger the removed 1080p warning: %r" % (console_warnings,)

    # 底部按钮停止，恢复默认状态。
    # The dock button stops the share and restores the default state.
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]')", timeout=5000)
    stopped = await page.evaluate("""() => ({
      btnText: document.getElementById('btn-share').textContent.trim(),
      btnLive: document.getElementById('btn-share').classList.contains('live'),
      meetingVisible: !document.getElementById('meeting-screen').hidden,
      count: window.__webroomNegotiationCount,
    })""")
    assert stopped == {"btnText": "共享屏幕", "btnLive": False,
                       "meetingVisible": True, "count": 1}, stopped

    # 共享相关错误用会议里的话说明，不落到「入会失败：」默认前缀。
    # Share-related errors speak in meeting words and never fall to the join-failed prefix.
    for code, expected in [
        ("SHARE_BUSY", "已经有人在共享"),
        ("NOT_SHARING", "对方没有在共享"),
        ("INVALID_ARGUMENT", "请求不合法，请检查填写内容"),
        ("BAD_LAYOUT", "连接参数不正确"),
        ("BAD_DIRECTION", "连接参数不正确"),
        ("ZLM_ERROR", "视频服务出错，请稍后重试"),
    ]:
        await page.evaluate(
            "code => window.__webroomTestSignal({method:'error', code: code, reason:'', transaction_id:'inject-x'})",
            code)
        toast = await page.evaluate("() => document.getElementById('meeting-toast-text').textContent")
        assert toast == expected, (code, toast, expected)
        assert not toast.startswith("入会失败："), (code, toast)
        still_here = await page.evaluate("() => !document.getElementById('meeting-screen').hidden")
        assert still_here is True, code
    print("ok share button icon, cancel, audio fallback and error wording", flush=True)


async def test_share_local_preview_badges_and_track_ended(page, stack):
    """Local preview: immediate, muted, unmirrored, contain; live stop-square button;
    share badge on tile and roster; ended track stops the share and restores the view."""
    await install_fake_display(page, mode="ok", with_audio=True)
    await record_peer_connections(page)
    user = USER_ID + "-sh-local"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-local")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.videoHidden === false; }",
        timeout=10000)

    state = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const video = tile.querySelector('video');
      const audio = document.querySelector('audio[data-share-audio]');
      const btn = document.getElementById('btn-share');
      const icon = btn.querySelector('svg');
      const view = window.__webroomTestView();
      const badge = document.querySelector('.tile[data-mid="local"] .tile-badge.sharing');
      const peopleBadge = document.querySelector('.people-share-badge');
      return {
        videoHidden: video.hidden,
        videoMuted: video.muted,
        videoTracks: video.srcObject ? video.srcObject.getVideoTracks().length : 0,
        videoAudioTracks: video.srcObject && video.srcObject.getAudioTracks
          ? video.srcObject.getAudioTracks().length : 0,
        mirrored: tile.classList.contains('mirrored'),
        transform: getComputedStyle(video).transform,
        objectFit: getComputedStyle(video).objectFit,
        label: tile.querySelector('.share-label').textContent,
        hintHidden: tile.querySelector('.tile-hint').hidden,
        controls: tile.querySelectorAll('button, input, select').length,
        overlay: window.__webroomTestShare().overlay,
        audioExists: !!audio,
        audioHidden: audio ? audio.hidden : null,
        audioHasStream: !!(audio && audio.srcObject),
        btnText: btn.textContent.trim(),
        btnLive: btn.classList.contains('live'),
        btnAria: btn.getAttribute('aria-label'),
        btnTitle: btn.title,
        stopRect: !!btn.querySelector('svg rect'),
        stopIcon: (() => {
          const svg = btn.querySelector('svg');
          const rect = svg ? svg.querySelector('rect') : null;
          return {
            width: svg ? svg.getAttribute('width') : null,
            height: svg ? svg.getAttribute('height') : null,
            rect: rect ? {
              x: rect.getAttribute('x'), y: rect.getAttribute('y'),
              width: rect.getAttribute('width'), height: rect.getAttribute('height'),
              rx: rect.getAttribute('rx'),
            } : null,
          };
        })(),
        iconColor: icon ? getComputedStyle(icon).color : '',
        badge: badge ? badge.textContent : '',
        peopleBadge: peopleBadge ? peopleBadge.textContent : '',
        stageIDs: view.stageIDs,
        stripIDs: view.stripIDs,
        viewSegHidden: document.querySelector('.view-seg').hidden,
        inTiles: window.__webroomTestShare().inTiles,
        pcs: window.__fakePcs.map(x => x.config.iceServers || []),
        calls: window.__fakeDisplay.calls,
        count: window.__webroomNegotiationCount,
      };
    }""")
    assert state["videoHidden"] is False, state
    assert state["videoMuted"] is True, state
    assert state["videoTracks"] >= 1 and state["videoAudioTracks"] == 0, state
    assert state["mirrored"] is False and state["transform"] == "none", state
    assert state["objectFit"] == "contain", state
    assert state["label"] == "你的屏幕", state
    assert state["hintHidden"] is True, state
    # 停/录/静音/分辨率/全屏五个按钮，加画质菜单与全屏菜单的隐藏 select。
    # Five buttons (stop, record, mute, resolution, fullscreen) plus the hidden
    # selects of the quality menu and the fullscreen menu.
    assert state["controls"] == 7, state
    assert state["overlay"]["hidden"] is False, state
    assert state["overlay"]["opacity"] == "0", state
    assert state["overlay"]["stopHidden"] is False and state["overlay"]["recordHidden"] is False, state
    assert state["overlay"]["fullscreenHidden"] is False and \
        state["overlay"]["fullscreenText"] == "全屏", state
    assert state["audioExists"] is True and state["audioHidden"] is True, state
    assert state["audioHasStream"] is False, "the sharer must not hear their own capture: %r" % (state,)
    assert state["btnText"] == "停止共享", state
    assert state["btnLive"] is True, state
    assert state["btnAria"] == "停止共享" and state["btnTitle"] == "停止共享", state
    assert state["stopRect"] is True, "sharing must reuse the stop square: %r" % (state,)
    assert state["stopIcon"] == {
        "width": "16",
        "height": "16",
        "rect": {"x": "6", "y": "6", "width": "12", "height": "12", "rx": "2.5"},
    }, "the dock stop icon must be a 16px rounded square larger than the rail icon: %r" % (state,)
    assert state["iconColor"] == "rgb(47, 158, 95)", state
    assert state["badge"] == "共享中" and state["peopleBadge"] == "共享中", state
    assert state["stageIDs"] == ["share"], state
    assert "local" in state["stripIDs"], state
    assert state["viewSegHidden"] is False, "share keeps the view switch usable solo: %r" % (state,)
    assert state["inTiles"] is False, "the share tile must not live in session.tiles: %r" % (state,)
    assert len(state["pcs"]) == 2, state
    assert state["pcs"][1] == state["pcs"][0], "share PC must reuse join ice_servers: %r" % (state,)
    assert len(state["calls"]) == 1 and state["calls"][0].get("audio") is True, state
    assert state["count"] == 1, state

    # 浏览器停止条/关闭被共享窗口：视频轨 ended 触发自动停止与清理。
    # The browser stop bar or closing the shared surface ends the video track: auto stop
    # and cleanup, without leaving the meeting.
    await page.evaluate("""() => {
      const track = window.__fakeDisplay.videoTrack;
      const ev = new Event('ended');
      if (track) track.dispatchEvent(ev);
    }""")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestShare().owner === ''",
        timeout=5000)
    after = await page.evaluate("""() => {
      const btn = document.getElementById('btn-share');
      const view = window.__webroomTestView();
      return {
        btnText: btn.textContent.trim(),
        btnLive: btn.classList.contains('live'),
        paths: btn.querySelectorAll('svg path').length,
        stopRect: !!btn.querySelector('svg rect'),
        badge: !!document.querySelector('.tile-badge.sharing'),
        peopleBadge: !!document.querySelector('.people-share-badge'),
        audio: !!document.querySelector('audio[data-share-audio]'),
        gridHidden: view.gridHidden,
        stageViewHidden: view.stageViewHidden,
        viewSegHidden: document.querySelector('.view-seg').hidden,
        meetingVisible: !document.getElementById('meeting-screen').hidden,
        count: window.__webroomNegotiationCount,
        share: window.__webroomTestShare(),
      };
    }""")
    assert after["btnText"] == "共享屏幕" and after["btnLive"] is False, after
    assert after["paths"] == 4 and after["stopRect"] is False, after
    assert after["badge"] is False and after["peopleBadge"] is False, after
    assert after["audio"] is False, after
    assert after["gridHidden"] is False and after["stageViewHidden"] is True, after
    assert after["viewSegHidden"] is True, after
    assert after["meetingVisible"] is True and after["count"] == 1, after
    assert after["share"]["localActive"] is False and after["share"]["hasStream"] is False, after
    print("ok share local preview, badges, live button and track-ended stop", flush=True)


async def test_share_placeholder_view_and_badges_via_snapshot(page, stack):
    """Viewer-side share rendering through the real seat_update shape: placeholder
    '正在接入共享…', label, view rules, badges and hidden share audio element."""
    await join_as(page, stack, USER_ID + "-sh-view", room_id=ROOM_ID + "-share-view")
    await await_first_layout(page)
    pre = await page.evaluate("""() => ({
      panel: document.getElementById('share-panel'),
      overlay: document.getElementById('share-overlay'),
      paneKids: Array.from(document.getElementById('pane-people').children).map(el => el.id),
    })""")
    assert pre == {"panel": None, "overlay": None, "paneKids": ["people-list"]}, pre
    await page.evaluate("() => { window.__webroomTestDisconnect(); }")
    mids = await page.evaluate("""() => {
      const mids = window.__webroomTestLayout().layout.mids.filter(m => m.kind === 'share');
      return {
        video: (mids.find(m => m.type === 'video') || {}).mid,
        audio: (mids.find(m => m.type === 'audio') || {}).mid,
      };
    }""")
    assert mids["video"] is not None and mids["audio"] is not None, mids
    seats = [{"seat_id": "101", "user_id": "sharer-x", "resolved": True}]
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-x', share_resolved: false})",
        seats)
    await page.wait_for_function(
        "() => !!document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestView().stageIDs.includes('share')",
        timeout=5000)

    before = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const audio = document.querySelector('audio[data-share-audio]');
      const tileBadge = document.querySelector('.tile[data-seat-id="101"] .tile-badge.sharing');
      const rowBadge = Array.from(document.querySelectorAll('.people-row'))
        .find(r => r.dataset.id === '101');
      const view = window.__webroomTestView();
      return {
        label: tile.querySelector('.share-label').textContent,
        hint: tile.querySelector('.tile-hint').textContent,
        hintHidden: tile.querySelector('.tile-hint').hidden,
        videoHidden: tile.querySelector('video').hidden,
        controls: tile.querySelectorAll('button, input, select').length,
        audioExists: !!audio,
        audioHidden: audio ? audio.hidden : null,
        audioStream: !!(audio && audio.srcObject),
        tileBadge: tileBadge ? tileBadge.textContent : '',
        rowText: rowBadge ? rowBadge.textContent : '',
        pinned: view.pinned,
        stageIDs: view.stageIDs,
        stripIDs: view.stripIDs,
        gridHidden: view.gridHidden,
        stageViewHidden: view.stageViewHidden,
        viewSegHidden: document.querySelector('.view-seg').hidden,
        inTiles: window.__webroomTestShare().inTiles,
        overlay: window.__webroomTestShare().overlay,
        overlayInTile: !!document.querySelector('.tile[data-mid="share"] #share-overlay'),
        tileButtonCount: tile.querySelectorAll('button').length,
        visibleStopShare: Array.from(document.querySelectorAll('.tile[data-mid="share"] button'))
          .filter(b => {
            const label = (b.textContent || '') + ' ' + (b.getAttribute('aria-label') || '');
            if (label.indexOf('停止共享') === -1) return false;
            const cs = getComputedStyle(b);
            return !b.hidden && cs.display !== 'none' && cs.visibility !== 'hidden';
          }).length,
      };
    }""")
    assert before["label"] == "sharer-x的屏幕", before
    assert before["hint"] == "正在接入共享…" and before["hintHidden"] is False, before
    assert before["videoHidden"] is True, before
    # 停/录/静音/分辨率/全屏五个按钮；静音与分辨率对非共享者 hidden 但仍在清单里。
    # Five buttons (stop, record, mute, resolution, fullscreen); mute and
    # resolution stay hidden for a viewer but remain in the inventory.
    assert before["tileButtonCount"] == 5, before
    assert before["overlayInTile"] is True, before
    assert before["overlay"]["hidden"] is False, before
    assert before["overlay"]["opacity"] == "0" and before["overlay"]["pointerEvents"] == "none", before
    assert before["overlay"]["stopHidden"] is False, before
    assert before["overlay"]["stopText"] == "停止共享", before
    assert before["overlay"]["recordHidden"] is False, before
    assert before["overlay"]["recordText"] == "录制共享", before
    assert before["overlay"]["fullscreenHidden"] is False, before
    assert before["overlay"]["fullscreenText"] == "全屏", before
    assert before["audioExists"] is True and before["audioHidden"] is True, before
    assert before["tileBadge"] == "共享中", before
    assert "共享中" in before["rowText"], before
    assert before["pinned"] == "share", before
    assert before["stageIDs"] == ["share"], before
    assert "local" in before["stripIDs"] and "101" in before["stripIDs"], before
    assert before["gridHidden"] is True and before["stageViewHidden"] is False, before
    assert before["viewSegHidden"] is False, before
    assert before["inTiles"] is False, before
    assert before["visibleStopShare"] == 1, \
        "the Host's hover overlay carries the stop-other-share button: %r" % (before,)

    # 注入远端共享视频与音频流，源就绪后画面出现、声音挂到隐藏 audio 元素。
    # Inject remote share video and audio, then mark the source ready: the picture shows
    # and the hidden audio element carries the sound.
    await page.evaluate("""mids => {
      const canvas = document.createElement('canvas');
      canvas.width = 64; canvas.height = 36;
      canvas.getContext('2d').fillRect(0, 0, 64, 36);
      const vstream = canvas.captureStream(5);
      const ac = new (window.AudioContext || window.webkitAudioContext)();
      const dest = ac.createMediaStreamDestination();
      const osc = ac.createOscillator();
      osc.connect(dest); osc.start();
      window.__shareStreams = { video: vstream, audio: dest.stream };
      window.__webroomTestRemoteStream(mids.video, vstream);
      window.__webroomTestRemoteStream(mids.audio, dest.stream);
    }""", mids)
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-x', share_resolved: true})",
        seats)
    await page.wait_for_function(
        "() => { const t = document.querySelector('.tile[data-mid=\"share\"]'); return t && !t.querySelector('video').hidden; }",
        timeout=5000)
    ready = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const audio = document.querySelector('audio[data-share-audio]');
      return {
        label: tile.querySelector('.share-label').textContent,
        hintHidden: tile.querySelector('.tile-hint').hidden,
        videoTracks: tile.querySelector('video').srcObject
          ? tile.querySelector('video').srcObject.getVideoTracks().length : 0,
        audioStream: !!(audio && audio.srcObject),
        audioTracks: audio && audio.srcObject ? audio.srcObject.getAudioTracks().length : 0,
        videoAudioTracks: tile.querySelector('video').srcObject
          ? tile.querySelector('video').srcObject.getAudioTracks().length : 0,
        overlay: window.__webroomTestShare().overlay,
      };
    }""")
    assert ready["label"] == "sharer-x的屏幕", ready
    assert ready["hintHidden"] is True, ready
    assert ready["videoTracks"] >= 1 and ready["videoAudioTracks"] == 0, ready
    assert ready["audioStream"] is True and ready["audioTracks"] >= 1, ready
    assert ready["overlay"]["hidden"] is False and ready["overlay"]["recordText"] == "录制共享", ready
    # Host 悬浮在共享画面上时看到「停止共享」与「录制共享」。
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.mouse.move(5, 5)

    # 点底部条里的人是换上大窗，隐藏 audio 节点不随视图摘掉且仍连着同一条共享声音；
    # 点底部条那一格 Share 或顶栏「演讲」回到 Share，网格里 Share 与其他人等大。
    # Clicking a strip member pins them while the hidden audio node stays attached and keeps
    # the same share sound stream; clicking the strip's Share tile or 演讲 returns to Share,
    # and the grid makes Share an equal tile.
    await page.evaluate(
        "() => { window.__shareAudioNode = document.querySelector('audio[data-share-audio]'); }")
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function("() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    pinned_member = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      const audio = document.querySelector('audio[data-share-audio]');
      return {
        pinned: v.pinned,
        stageIDs: v.stageIDs,
        stripIDs: v.stripIDs,
        audioSameNode: audio === window.__shareAudioNode,
        audioConnected: !!(audio && audio.isConnected),
        audioHidden: !!(audio && audio.hidden),
        audioHasStream: !!(audio && audio.srcObject),
        audioTracks: audio && audio.srcObject ? audio.srcObject.getAudioTracks().length : 0,
        audioPaused: audio ? audio.paused : null,
        pipCount: document.querySelectorAll('.tile.pip-float').length,
      };
    }""")
    assert pinned_member["pinned"] == "101", pinned_member
    assert pinned_member["stageIDs"] == ["101"], pinned_member
    assert "share" in pinned_member["stripIDs"], pinned_member
    assert pinned_member["audioSameNode"] is True, pinned_member
    assert pinned_member["audioConnected"] is True and pinned_member["audioHidden"] is True, pinned_member
    assert pinned_member["audioHasStream"] is True, pinned_member
    assert pinned_member["audioTracks"] >= 1, pinned_member
    assert pinned_member["audioPaused"] is False, pinned_member
    assert pinned_member["pipCount"] == 0, pinned_member

    assert await page.evaluate("() => window.__webroomTestClickTile('share')") is True
    await page.wait_for_function("() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'", timeout=5000)

    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function("() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    await page.evaluate(
        "() => { const t = document.querySelector('.tile[data-seat-id=\"101\"]'); if (t) t.classList.add('is-speaking'); }")
    await page.click("#btn-view-focus")
    await page.wait_for_function("() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'", timeout=5000)
    focus_state = await page.evaluate("() => window.__webroomTestView()")
    assert focus_state["pinned"] == "share", focus_state

    await page.click("#btn-view-grid")
    await page.wait_for_function("() => window.__webroomTestView().gridHidden === false", timeout=5000)
    grid = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      const shareTile = document.querySelector('.tile[data-mid="share"]');
      const memberTile = document.querySelector('.tile[data-seat-id="101"]');
      const sr = shareTile.getBoundingClientRect();
      const mr = memberTile.getBoundingClientRect();
      return {
        gridIDs: v.gridIDs,
        pinned: v.pinned,
        shareWidth: sr.width,
        shareHeight: sr.height,
        memberWidth: mr.width,
        memberHeight: mr.height,
        shareRatio: sr.height > 0 ? sr.width / sr.height : 0,
        shareObjectFit: getComputedStyle(shareTile.querySelector('video')).objectFit,
        segHidden: document.querySelector('.view-seg').hidden,
      };
    }""")
    assert set(grid["gridIDs"]) == {"local", "share", "101"}, grid
    assert grid["pinned"] is None, grid
    assert abs(grid["shareWidth"] - grid["memberWidth"]) <= 1.0, grid
    assert abs(grid["shareHeight"] - grid["memberHeight"]) <= 1.0, grid
    assert abs(grid["shareRatio"] - (16 / 9)) < 0.05, grid
    assert grid["shareObjectFit"] == "contain", grid
    assert grid["segHidden"] is False, grid
    assert await page.evaluate("() => window.__webroomTestClickTile('share')") is True
    await page.wait_for_function("() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'", timeout=5000)

    # 共享结束且当时钉着人：清掉 pinned，回到两人无共享的 PiP 视图；徽标与节点都被清理。
    # Ending the share while a Member is pinned clears the pin and returns to the two-person
    # PiP view; badges and nodes are removed.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function("() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: '', share_resolved: false})",
        seats)
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && !document.querySelector('audio[data-share-audio]')",
        timeout=5000)
    ended = await page.evaluate("""() => {
      const view = window.__webroomTestView();
      return {
        pinned: view.pinned,
        stageIDs: view.stageIDs,
        gridHidden: view.gridHidden,
        stageViewHidden: view.stageViewHidden,
        viewSegHidden: document.querySelector('.view-seg').hidden,
        tileBadge: !!document.querySelector('.tile-badge.sharing'),
        rowBadge: !!document.querySelector('.people-share-badge'),
        owner: window.__webroomTestShare().owner,
        overlay: document.getElementById('share-overlay'),
        panel: document.getElementById('share-panel'),
      };
    }""")
    assert ended["pinned"] is None, ended
    assert set(ended["stageIDs"]) == {"local", "101"}, ended
    assert ended["gridHidden"] is True and ended["stageViewHidden"] is False, ended
    assert ended["viewSegHidden"] is True, ended
    assert ended["tileBadge"] is False and ended["rowBadge"] is False, ended
    assert ended["owner"] == "", ended
    assert ended["overlay"] is None and ended["panel"] is None, ended
    print("ok share placeholder, viewer view rules, badges and hidden audio", flush=True)


async def test_share_view_pin_lifecycle_and_departure(page, stack):
    """Share view rules through real seat_update snapshots: starting a share or switching
    sharers clears the old pin, same-sharer snapshots keep the watched Member, a departed
    pinned Member falls back to Share, and ending the share clears the pin without restoring
    the pre-share one (three people return to the grid)."""
    await join_as(page, stack, USER_ID + "-sh-pin", room_id=ROOM_ID + "-share-pin")
    await await_first_layout(page)
    await page.evaluate("() => { window.__webroomTestDisconnect(); }")
    seats = [
        {"seat_id": "101", "user_id": "alice-pin", "resolved": True},
        {"seat_id": "102", "user_id": "bob-pin", "resolved": True},
    ]
    await page.evaluate("s => window.__webroomTestSeatUpdate({seats: s})", seats)
    await page.wait_for_function(
        "() => document.querySelectorAll('.tile[data-seat-id]').length === 2",
        timeout=5000)
    await page.wait_for_function(
        "() => window.__webroomTestView().gridHidden === false", timeout=5000)

    # 共享开始前先钉住 101；共享开始后清掉它，大窗是 Share。
    # Pin 101 before the share starts; starting the share clears it and puts Share on stage.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === '101'", timeout=5000)
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-pin', share_resolved: true})",
        seats)
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === 'share' && window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'",
        timeout=5000)
    started = await page.evaluate("() => window.__webroomTestView()")
    assert started["pinned"] == "share", started
    assert started["stageIDs"] == ["share"], started
    assert set(started["stripIDs"]) == {"local", "101", "102"}, started
    assert started["gridHidden"] is True, started

    # 同一共享者的快照不动正在看的人；换一位共享者清掉旧 Pin，大窗变成新 Share。
    # A snapshot from the same sharer keeps the watched Member; a new sharer clears the old
    # pin and puts the new Share on stage.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === '101'",
        timeout=5000)
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-pin', share_resolved: false})",
        seats)
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === '101' && window.__webroomTestView().stageIDs[0] === '101'",
        timeout=5000)
    same = await page.evaluate("() => window.__webroomTestView()")
    assert "share" in same["stripIDs"], same

    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-two', share_resolved: true})",
        seats)
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === 'share' && window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'",
        timeout=5000)
    switched = await page.evaluate("""() => ({
      view: window.__webroomTestView(),
      label: document.querySelector('.tile[data-mid="share"] .share-label').textContent,
    })""")
    assert switched["label"] == "sharer-two的屏幕", switched
    assert switched["view"]["pinned"] == "share", switched
    assert switched["view"]["stageIDs"] == ["share"], switched
    assert set(switched["view"]["stripIDs"]) == {"local", "101", "102"}, switched

    # 被钉的人离开：共享者没换，但没有 Pinned Member 了，大窗回到 Share。
    # The pinned Member leaves: the sharer did not change, but there is no pinned Member
    # left, so the stage returns to Share.
    assert await page.evaluate("() => window.__webroomTestClickTile('102')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === '102'",
        timeout=5000)
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-two', share_resolved: true})",
        [seats[0]])
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === 'share' && window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'",
        timeout=5000)
    departed = await page.evaluate("() => window.__webroomTestView()")
    assert departed["stageIDs"] == ["share"], departed
    assert set(departed["stripIDs"]) == {"local", "101"}, departed

    # 共享结束且当时钉着人：清掉 Pin，三人及以上回到网格，不恢复共享前的 Pin。
    # Ending the share while a Member is pinned clears the pin: three people return to the
    # grid, and the pre-share pin is not restored.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === '101'",
        timeout=5000)
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: '', share_resolved: false})",
        seats)
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestView().gridHidden === false",
        timeout=5000)
    ended = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      return {
        pinned: v.pinned,
        gridHidden: v.gridHidden,
        stageViewHidden: v.stageViewHidden,
        gridIDs: v.gridIDs,
        segHidden: document.querySelector('.view-seg').hidden,
      };
    }""")
    assert ended["pinned"] is None, ended
    assert ended["gridHidden"] is False and ended["stageViewHidden"] is True, ended
    assert set(ended["gridIDs"]) == {"local", "101", "102"}, ended
    assert ended["segHidden"] is False, ended
    print("ok share view pin lifecycle, sharer switch and departure fallback", flush=True)


async def test_share_solo_view_switch_and_equal_grid(page, stack):
    """A solo sharer can toggle grid / speaker: two visible tiles still use the stage plus
    strip (no two-person pip), the view switch stays usable, and the grid makes the Share
    an equal 16:9 tile that clicking returns to the Share stage."""
    await install_fake_display(page, mode="ok", with_audio=True)
    await join_as(page, stack, USER_ID + "-sh-solo", room_id=ROOM_ID + "-share-solo")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.videoHidden === false; }",
        timeout=10000)
    await page.wait_for_function(
        "() => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === 'share'; }",
        timeout=5000)
    started = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      return {
        pinned: v.pinned,
        stageIDs: v.stageIDs,
        stripIDs: v.stripIDs,
        gridHidden: v.gridHidden,
        stageViewHidden: v.stageViewHidden,
        pipCount: document.querySelectorAll('.tile.pip-float').length,
        stripHidden: document.getElementById('strip').hidden,
        segHidden: document.querySelector('.view-seg').hidden,
        gridText: document.getElementById('btn-view-grid').textContent.trim(),
        focusText: document.getElementById('btn-view-focus').textContent.trim(),
        focusPressed: document.getElementById('btn-view-focus').getAttribute('aria-pressed'),
        gridPressed: document.getElementById('btn-view-grid').getAttribute('aria-pressed'),
      };
    }""")
    assert started["pinned"] == "share", started
    assert started["stageIDs"] == ["share"], started
    assert started["stripIDs"] == ["local"], started
    assert started["gridHidden"] is True and started["stageViewHidden"] is False, started
    assert started["pipCount"] == 0, started
    assert started["stripHidden"] is False, started
    assert started["segHidden"] is False, "solo + share keeps the view switch usable: %r" % (started,)
    assert started["gridText"] == "网格" and started["focusText"] == "演讲", started
    assert started["focusPressed"] == "true" and started["gridPressed"] == "false", started

    await page.click("#btn-view-grid")
    await page.wait_for_function(
        "() => window.__webroomTestView().gridHidden === false", timeout=5000)
    grid = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      const shareTile = document.querySelector('.tile[data-mid="share"]');
      const localTile = document.querySelector('.tile[data-mid="local"]');
      const sr = shareTile.getBoundingClientRect();
      const lr = localTile.getBoundingClientRect();
      return {
        pinned: v.pinned,
        gridIDs: v.gridIDs,
        gridHidden: v.gridHidden,
        stageViewHidden: v.stageViewHidden,
        segHidden: document.querySelector('.view-seg').hidden,
        gridPressed: document.getElementById('btn-view-grid').getAttribute('aria-pressed'),
        focusPressed: document.getElementById('btn-view-focus').getAttribute('aria-pressed'),
        shareWidth: sr.width,
        shareHeight: sr.height,
        localWidth: lr.width,
        localHeight: lr.height,
        shareRatio: sr.height > 0 ? sr.width / sr.height : 0,
        shareObjectFit: getComputedStyle(shareTile.querySelector('video')).objectFit,
        pipCount: document.querySelectorAll('.tile.pip-float').length,
      };
    }""")
    assert grid["pinned"] is None, grid
    assert set(grid["gridIDs"]) == {"local", "share"}, grid
    assert grid["gridHidden"] is False and grid["stageViewHidden"] is True, grid
    assert grid["segHidden"] is False, grid
    assert grid["gridPressed"] == "true" and grid["focusPressed"] == "false", grid
    assert grid["pipCount"] == 0, grid
    assert abs(grid["shareWidth"] - grid["localWidth"]) <= 1.0, grid
    assert abs(grid["shareHeight"] - grid["localHeight"]) <= 1.0, grid
    assert abs(grid["shareRatio"] - (16 / 9)) < 0.05, grid
    assert grid["shareObjectFit"] == "contain", grid

    # 网格里点 Share 格回到 Share 大窗（solo + 两格也不能走两人交换分支）。
    # Clicking the Share grid tile returns to the Share stage; two visible tiles must not
    # take the two-person swap branch.
    assert await page.evaluate("() => window.__webroomTestClickTile('share')") is True
    await page.wait_for_function(
        "() => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === 'share'; }",
        timeout=5000)
    back = await page.evaluate("() => window.__webroomTestView()")
    assert back["pinned"] == "share" and back["stripIDs"] == ["local"], back

    # 网格里点本地点自己上大窗，Share 进底条；「演讲」回到 Share。
    # In the grid, clicking the local tile stages it and sends Share to the strip; 演讲
    # returns to Share.
    await page.click("#btn-view-grid")
    await page.wait_for_function(
        "() => window.__webroomTestView().gridHidden === false", timeout=5000)
    assert await page.evaluate("() => window.__webroomTestClickTile('local')") is True
    await page.wait_for_function(
        "() => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === 'local'; }",
        timeout=5000)
    local_stage = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      return {
        pinned: v.pinned,
        stageIDs: v.stageIDs,
        stripIDs: v.stripIDs,
        segHidden: document.querySelector('.view-seg').hidden,
        pipCount: document.querySelectorAll('.tile.pip-float').length,
      };
    }""")
    assert local_stage["pinned"] == "local", local_stage
    assert local_stage["stageIDs"] == ["local"], local_stage
    assert local_stage["stripIDs"] == ["share"], local_stage
    assert local_stage["segHidden"] is False and local_stage["pipCount"] == 0, local_stage

    await page.click("#btn-view-focus")
    await page.wait_for_function(
        "() => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === 'share'; }",
        timeout=5000)
    focus_back = await page.evaluate("() => window.__webroomTestView()")
    assert focus_back["pinned"] == "share" and focus_back["stripIDs"] == ["local"], focus_back

    # 停止共享：回到单人格子，切换按钮重新藏起来。
    # Stopping the share returns to the solo tile and hides the view switch again.
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestShare().owner === ''",
        timeout=5000)
    ended = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      return {
        pinned: v.pinned,
        order: v.order,
        gridHidden: v.gridHidden,
        stageViewHidden: v.stageViewHidden,
        segHidden: document.querySelector('.view-seg').hidden,
        pipCount: document.querySelectorAll('.tile.pip-float').length,
      };
    }""")
    assert ended["pinned"] is None and ended["order"] == ["local"], ended
    assert ended["gridHidden"] is False and ended["stageViewHidden"] is True, ended
    assert ended["segHidden"] is True, ended
    assert ended["pipCount"] == 0, ended
    print("ok solo share view switch and equal grid tile", flush=True)


async def test_share_ice_disconnect_and_button_stop(page, stack):
    """Share PC ICE failure stops only the share and toasts 「共享中断」; the dock button
    stops cleanly too, leaving the meeting and negotiation count untouched."""
    await install_fake_display(page, mode="ok", with_audio=True)
    await record_peer_connections(page)
    await join_as(page, stack, USER_ID + "-sh-ice", room_id=ROOM_ID + "-share-ice")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasPc; }",
        timeout=10000)
    assert await page.evaluate("() => window.__fakePcs.length") == 2
    await page.evaluate("""() => {
      const pc = window.__fakePcs[1].pc;
      Object.defineProperty(pc, 'iceConnectionState', { configurable: true, get: () => 'failed' });
      if (typeof pc.oniceconnectionstatechange === 'function') pc.oniceconnectionstatechange();
    }""")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]')", timeout=5000)
    interrupted = await page.evaluate("""() => ({
      toast: document.getElementById('meeting-toast-text').textContent,
      meetingVisible: !document.getElementById('meeting-screen').hidden,
      btnText: document.getElementById('btn-share').textContent.trim(),
      btnLive: document.getElementById('btn-share').classList.contains('live'),
      count: window.__webroomNegotiationCount,
      view: window.__webroomTestView(),
      share: window.__webroomTestShare(),
    })""")
    assert interrupted["toast"] == "共享中断", interrupted
    assert interrupted["meetingVisible"] is True, interrupted
    assert interrupted["btnText"] == "共享屏幕" and interrupted["btnLive"] is False, interrupted
    assert interrupted["count"] == 1, interrupted
    assert interrupted["view"]["gridHidden"] is False and interrupted["view"]["stageViewHidden"] is True, interrupted
    assert interrupted["share"]["owner"] == "" and interrupted["share"]["hasPc"] is False, interrupted

    # 再次开始后用底栏按钮停止，仍留在会议里。
    # Start again and stop with the dock button, still in the meeting.
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => window.__webroomTestShare() && window.__webroomTestShare().localActive && window.__webroomTestShare().hasTile",
        timeout=10000)
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestShare().owner === ''",
        timeout=5000)
    stopped = await page.evaluate("""() => ({
      btnText: document.getElementById('btn-share').textContent.trim(),
      meetingVisible: !document.getElementById('meeting-screen').hidden,
      count: window.__webroomNegotiationCount,
      view: window.__webroomTestShare(),
    })""")
    assert stopped["btnText"] == "共享屏幕" and stopped["meetingVisible"] is True, stopped
    assert stopped["count"] == 1, stopped
    assert stopped["view"]["localActive"] is False and stopped["view"]["hasPc"] is False, stopped
    print("ok share ICE failure toasts 共享中断 and button stop restores", flush=True)


async def test_share_connect_timeout_ends_only_this_share(page, stack):
    """A share PC whose ICE never connects after share_answer times out: only this share
    ends, the meeting stays, the meeting negotiation count stays 1, and a new share can
    start afterwards."""
    await install_fake_display(page, mode="ok", with_audio=True)
    await page.add_init_script("""
      (() => {
        const Native = window.RTCPeerConnection;
        let created = 0;
        function Wrapped(config) {
          const pc = new Native(config);
          created += 1;
          /* 第二连接开始卡在非 connected 状态，模拟 answer 已回但 ICE/DTLS 一直没连上。 */
          /* Starting with the second connection, pin state to a non-connected value to
             simulate share_answer delivered while ICE/DTLS never connects. */
          if (created >= 2) {
            Object.defineProperty(pc, 'iceConnectionState', {
              configurable: true,
              get: () => 'checking',
            });
            Object.defineProperty(pc, 'connectionState', {
              configurable: true,
              get: () => 'connecting',
            });
          }
          return pc;
        }
        Wrapped.prototype = Native.prototype;
        window.RTCPeerConnection = Wrapped;
      })();
    """)
    user = USER_ID + "-sh-timeout"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-timeout")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    await page.click("#btn-share")
    await page.wait_for_function(
        """u => {
          const s = window.__webroomTestShare();
          return s && s.localActive && s.hasPc && s.hasTile &&
            s.serverUserID === u && s.pendingTxn === '';
        }""", arg=user, timeout=10000)

    # answer 已回且应用完，但共享连接没到 connected：10 秒后只结束这一路共享。
    # The answer arrived and applied, but the share connection never reached connected:
    # after 10 seconds only this share ends.
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          const t = document.getElementById('meeting-toast-text');
          return s && !s.localActive && s.owner === '' && !s.hasPc && !s.hasTile &&
            !document.querySelector('.tile[data-mid="share"]') &&
            t && t.textContent === '共享连接超时';
        }""", timeout=15000)
    timed_out = await page.evaluate("""() => ({
      toast: document.getElementById('meeting-toast-text').textContent,
      meetingVisible: !document.getElementById('meeting-screen').hidden,
      joinHidden: document.getElementById('join-screen').hidden,
      btnText: document.getElementById('btn-share').textContent.trim(),
      btnLive: document.getElementById('btn-share').classList.contains('live'),
      count: window.__webroomNegotiationCount,
      share: window.__webroomTestShare(),
      captureState: window.__fakeDisplay.videoTrack
        ? window.__fakeDisplay.videoTrack.readyState : null,
      media: window.__webroomTestMediaState(),
    })""")
    assert timed_out["toast"] == "共享连接超时", timed_out
    assert timed_out["meetingVisible"] is True and timed_out["joinHidden"] is True, timed_out
    assert timed_out["btnText"] == "共享屏幕" and timed_out["btnLive"] is False, timed_out
    assert timed_out["count"] == 1, timed_out
    assert timed_out["share"]["localActive"] is False and timed_out["share"]["hasPc"] is False, timed_out
    assert timed_out["captureState"] == "ended", timed_out
    assert timed_out["media"]["videoTrack"] == "live",         "the meeting camera must keep running after the share times out: %r" % (timed_out,)

    # 仍在会议里，可以再次发起共享；随后用底栏按钮结束。
    # Still in the meeting: a new share can start, then stop from the dock.
    await page.click("#btn-share")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s && s.localActive && s.hasPc && s.hasTile;
        }""", timeout=10000)
    await page.click("#btn-share")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s && !s.localActive && s.owner === '' && !s.hasPc &&
            !document.querySelector('.tile[data-mid="share"]');
        }""", timeout=5000)
    final = await page.evaluate("""() => ({
      meetingVisible: !document.getElementById('meeting-screen').hidden,
      count: window.__webroomNegotiationCount,
    })""")
    assert final == {"meetingVisible": True, "count": 1}, final
    print("ok share connect timeout ends only the share and allows sharing again", flush=True)


async def test_share_survives_own_mic_camera_toggle(page, stack, context, browser):
    """共享者自己关/开麦克风和摄像头时 Share 保持：共享 PC、捕获流、大窗与观看端
    的共享远端视频和声音都不中断，主连接不重新协商。

    While the sharer toggles their own microphone and camera, the Share keeps
    running: the share PC, capture stream, big window, and the viewer's remote
    share video and audio all stay intact, and the meeting never renegotiates.
    """
    room = ROOM_ID + "-share-toggle"
    sharer = USER_ID + "-sh-toggle-a"
    viewer = USER_ID + "-sh-toggle-b"
    await install_fake_display(page, mode="ok", with_audio=True, animate=True)
    await record_peer_connections(page)
    await join_as(page, stack, sharer, room_id=room)
    await await_view_rendered(page)

    viewer_ctx = await browser.new_context()
    try:
        viewer_page = await viewer_ctx.new_page()
        await install_fake_display(viewer_page, mode="ok", with_audio=True)
        await join_as(viewer_page, stack, viewer, room_id=room)
        await await_view_rendered(viewer_page)
        await page.wait_for_timeout(150)

        await page.click("#btn-share")
        await page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.localActive && s.hasPc && s.hasTile &&
                s.serverUserID === u && s.pendingTxn === '';
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.owner === u && s.hasTile;
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            "() => { const s = window.__webroomTestShare(); return s && s.resolved === true; }",
            timeout=15000)

        # 观看端注入确定性的共享远端视频与声音，并记住节点与流，之后断言原样保持。
        # Inject deterministic remote share video and audio on the viewer and
        # remember nodes and streams so later assertions can check they stay intact.
        await viewer_page.evaluate("""() => {
          const mids = window.__webroomTestLayout().layout.mids.filter(m => m.kind === 'share');
          const videoMid = (mids.find(m => m.type === 'video') || {}).mid;
          const audioMid = (mids.find(m => m.type === 'audio') || {}).mid;
          const canvas = document.createElement('canvas');
          canvas.width = 160; canvas.height = 90;
          const ctx = canvas.getContext('2d');
          ctx.fillStyle = '#246';
          ctx.fillRect(0, 0, 160, 90);
          const vstream = canvas.captureStream(5);
          const ac = new (window.AudioContext || window.webkitAudioContext)();
          const dest = ac.createMediaStreamDestination();
          const osc = ac.createOscillator();
          osc.connect(dest);
          osc.start();
          window.__reviewShareMedia = { video: vstream, audio: dest.stream };
          window.__webroomTestRemoteStream(videoMid, vstream);
          window.__webroomTestRemoteStream(audioMid, dest.stream);
        }""")
        await viewer_page.wait_for_function(
            """() => {
              const tile = document.querySelector('.tile[data-mid="share"]');
              const audio = document.querySelector('audio[data-share-audio]');
              return tile && !tile.querySelector('video').hidden &&
                audio && audio.srcObject;
            }""", timeout=5000)
        await page.evaluate("""() => {
          window.__reviewShareSnapshot = {
            pc: window.__fakePcs[1].pc,
            stream: window.__fakeDisplay.lastStream,
            videoTrack: window.__fakeDisplay.videoTrack,
            audioTrack: window.__fakeDisplay.audioTrack,
            tile: document.querySelector('.tile[data-mid="share"]'),
            videoNode: document.querySelector('.tile[data-mid="share"] video'),
          };
        }""")
        await viewer_page.evaluate("""() => {
          const tile = document.querySelector('.tile[data-mid="share"]');
          const video = tile.querySelector('video');
          const audio = document.querySelector('audio[data-share-audio]');
          window.__reviewViewerSnapshot = {
            tile: tile,
            videoNode: video,
            audioNode: audio,
            videoStream: video.srcObject,
            audioStream: audio.srcObject,
            videoTrack: video.srcObject.getVideoTracks()[0],
            audioTrack: audio.srcObject.getAudioTracks()[0],
          };
        }""")

        async def assert_share_intact(label):
            for pg, role in ((page, "sharer"), (viewer_page, "viewer")):
                if role == "sharer":
                    state = await pg.evaluate("""() => {
                      const s = window.__webroomTestShare();
                      const v = window.__webroomTestView();
                      const snap = window.__reviewShareSnapshot;
                      const tile = document.querySelector('.tile[data-mid="share"]');
                      return {
                        localActive: s.localActive, hasPc: s.hasPc, hasTile: s.hasTile,
                        owner: s.owner, tileLabel: s.tileLabel, videoHidden: s.videoHidden,
                        stageIDs: v.stageIDs, pinned: v.pinned,
                        count: window.__webroomNegotiationCount,
                        samePc: snap.pc === window.__fakePcs[1].pc,
                        pcClosed: snap.pc.signalingState === 'closed',
                        sameStream: snap.stream === window.__fakeDisplay.lastStream,
                        sameVideoTrack: snap.videoTrack === window.__fakeDisplay.videoTrack,
                        captureState: snap.videoTrack ? snap.videoTrack.readyState : null,
                        captureAudioState: snap.audioTrack ? snap.audioTrack.readyState : null,
                        sameTile: snap.tile === tile,
                        sameVideoNode: snap.videoNode === (tile && tile.querySelector('video')),
                        videoHasStream: !!(tile && tile.querySelector('video').srcObject),
                      };
                    }""")
                    assert state["localActive"] is True and state["hasPc"] is True, (label, state)
                    assert state["hasTile"] is True and state["owner"] == sharer, (label, state)
                    assert state["tileLabel"] == "你的屏幕" and state["videoHidden"] is False, (label, state)
                    assert state["stageIDs"] == ["share"] and state["pinned"] == "share", (label, state)
                    assert state["count"] == 1, (label, state)
                    assert state["samePc"] is True and state["pcClosed"] is False, (label, state)
                    assert state["sameStream"] is True and state["sameVideoTrack"] is True, (label, state)
                    assert state["captureState"] == "live", (label, state)
                    assert state["captureAudioState"] in (None, "live"), (label, state)
                    assert state["sameTile"] is True and state["sameVideoNode"] is True, (label, state)
                    assert state["videoHasStream"] is True, (label, state)
                else:
                    state = await pg.evaluate("""() => {
                      const s = window.__webroomTestShare();
                      const v = window.__webroomTestView();
                      const snap = window.__reviewViewerSnapshot;
                      const tile = document.querySelector('.tile[data-mid="share"]');
                      const video = tile && tile.querySelector('video');
                      const audio = document.querySelector('audio[data-share-audio]');
                      return {
                        owner: s.owner, resolved: s.resolved, hasTile: s.hasTile,
                        tileLabel: s.tileLabel, videoHidden: s.videoHidden,
                        stageIDs: v.stageIDs, pinned: v.pinned,
                        count: window.__webroomNegotiationCount,
                        sameTile: snap.tile === tile,
                        sameVideoNode: snap.videoNode === video,
                        sameAudioNode: snap.audioNode === audio,
                        sameVideoStream: !!video && video.srcObject === snap.videoStream,
                        sameAudioStream: !!audio && audio.srcObject === snap.audioStream,
                        videoTrackState: snap.videoTrack ? snap.videoTrack.readyState : null,
                        audioTrackState: snap.audioTrack ? snap.audioTrack.readyState : null,
                        audioHidden: audio ? audio.hidden : null,
                        audioMuted: audio ? audio.muted : null,
                      };
                    }""")
                    assert state["owner"] == sharer and state["resolved"] is True, (label, state)
                    assert state["hasTile"] is True and state["tileLabel"] == sharer + "的屏幕", (label, state)
                    assert state["videoHidden"] is False, (label, state)
                    assert state["stageIDs"] == ["share"] and state["pinned"] == "share", (label, state)
                    assert state["count"] == 1, (label, state)
                    assert state["sameTile"] is True and state["sameVideoNode"] is True, (label, state)
                    assert state["sameAudioNode"] is True, (label, state)
                    assert state["sameVideoStream"] is True and state["sameAudioStream"] is True, (label, state)
                    assert state["videoTrackState"] == "live" and state["audioTrackState"] == "live", (label, state)
                    assert state["audioHidden"] is True and state["audioMuted"] is False, (label, state)

        await assert_share_intact("before toggles")

        # 共享中自己关麦克风、关摄像头：会议轨变化，但共享捕获与共享连接原样保留。
        # Turn own mic and camera off while sharing: meeting tracks change, while
        # the share capture and share connection stay exactly as they were.
        await page.click("#btn-mic")
        await page.wait_for_function(
            "() => window.__webroomTestMediaState().micOn === false", timeout=5000)
        await page.click("#btn-cam")
        await page.wait_for_function(
            "() => { const m = window.__webroomTestMediaState(); return m.camOn === false && m.videoTrack !== 'live'; }",
            timeout=15000)
        off = await page.evaluate("""() => ({
          media: window.__webroomTestMediaState(),
          share: window.__webroomTestShare(),
          videoHidden: document.querySelector('.tile[data-mid="local"] video').hidden,
        })""")
        assert off["media"]["micOn"] is False and off["media"]["camOn"] is False, off
        assert off["media"]["audioTrack"] == "live", off
        assert off["videoHidden"] is True, off
        assert off["share"]["localActive"] is True and off["share"]["hasPc"] is True, off
        await assert_share_intact("both off")

        # 再打开麦克风和摄像头：Share 仍保持同一连接、同一捕获流与同一画面。
        # Turn the mic and camera back on: Share still keeps the same connection,
        # capture stream, and picture.
        await page.click("#btn-mic")
        await page.wait_for_function(
            "() => window.__webroomTestMediaState().micOn === true", timeout=5000)
        await page.click("#btn-cam")
        await page.wait_for_function(
            """() => {
              const m = window.__webroomTestMediaState();
              return m.camOn === true && document.querySelector('.tile[data-mid="local"] video').hidden === false;
            }""", timeout=20000)
        await assert_share_intact("toggled back on")
        print("ok share survives own mic and camera toggles", flush=True)
    finally:
        await viewer_ctx.close()


async def test_share_survives_camera_tier_switch(page, stack, context, browser):
    """共享中切换摄像头分辨率档位只影响摄像头轨：共享捕获流、共享 PC、观看端
    共享远端视频和声音以及画面都不变，主连接不重新协商。

    Switching the camera resolution tier while sharing changes only the camera
    track: the share capture stream, share PC, the viewer's remote share video
    and audio, and the picture all stay intact, and the meeting never renegotiates.
    """
    room = ROOM_ID + "-share-tier"
    sharer = USER_ID + "-sh-tier-a"
    viewer = USER_ID + "-sh-tier-b"
    await install_fake_display(page, mode="ok", with_audio=True, animate=True)
    await record_peer_connections(page)
    await join_as(page, stack, sharer, room_id=room)
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    viewer_ctx = await browser.new_context()
    try:
        viewer_page = await viewer_ctx.new_page()
        # 观看者只需要收共享，不占假摄像头设备，切档时升到 1080p 才有设备可用。
        # The viewer only watches the share and does not occupy the fake camera
        # device, leaving it free for the tier switch up to 1080p.
        await join_without_media(viewer_page, stack, viewer, room_id=room)
        await page.wait_for_timeout(150)

        await page.click("#btn-share")
        await page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.localActive && s.hasPc && s.hasTile &&
                s.serverUserID === u && s.pendingTxn === '';
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.owner === u && s.hasTile && s.resolved === true;
            }""", arg=sharer, timeout=15000)

        await viewer_page.evaluate("""() => {
          const mids = window.__webroomTestLayout().layout.mids.filter(m => m.kind === 'share');
          const videoMid = (mids.find(m => m.type === 'video') || {}).mid;
          const audioMid = (mids.find(m => m.type === 'audio') || {}).mid;
          const canvas = document.createElement('canvas');
          canvas.width = 160; canvas.height = 90;
          const ctx = canvas.getContext('2d');
          ctx.fillStyle = '#264';
          ctx.fillRect(0, 0, 160, 90);
          const vstream = canvas.captureStream(5);
          const ac = new (window.AudioContext || window.webkitAudioContext)();
          const dest = ac.createMediaStreamDestination();
          const osc = ac.createOscillator();
          osc.connect(dest);
          osc.start();
          window.__webroomTestRemoteStream(videoMid, vstream);
          window.__webroomTestRemoteStream(audioMid, dest.stream);
        }""")
        await viewer_page.wait_for_function(
            """() => {
              const tile = document.querySelector('.tile[data-mid="share"]');
              const audio = document.querySelector('audio[data-share-audio]');
              return tile && !tile.querySelector('video').hidden &&
                audio && audio.srcObject;
            }""", timeout=5000)

        await page.evaluate("""() => {
          window.__reviewShareSnapshot = {
            pc: window.__fakePcs[1].pc,
            stream: window.__fakeDisplay.lastStream,
            videoTrack: window.__fakeDisplay.videoTrack,
            audioTrack: window.__fakeDisplay.audioTrack,
            tile: document.querySelector('.tile[data-mid="share"]'),
            videoNode: document.querySelector('.tile[data-mid="share"] video'),
          };
        }""")
        await viewer_page.evaluate("""() => {
          const tile = document.querySelector('.tile[data-mid="share"]');
          const video = tile.querySelector('video');
          const audio = document.querySelector('audio[data-share-audio]');
          window.__reviewViewerSnapshot = {
            tile: tile,
            videoNode: video,
            audioNode: audio,
            videoStream: video.srcObject,
            audioStream: audio.srcObject,
            videoTrack: video.srcObject.getVideoTracks()[0],
            audioTrack: audio.srcObject.getAudioTracks()[0],
          };
        }""")
        devices_before = await page.evaluate("() => window.__webroomTestDevices()")

        async def assert_share_intact(label):
            sharer_state = await page.evaluate("""() => {
              const s = window.__webroomTestShare();
              const v = window.__webroomTestView();
              const m = window.__webroomTestMediaState();
              const snap = window.__reviewShareSnapshot;
              const tile = document.querySelector('.tile[data-mid="share"]');
              return {
                localActive: s.localActive, hasPc: s.hasPc, hasTile: s.hasTile,
                owner: s.owner, tileLabel: s.tileLabel, videoHidden: s.videoHidden,
                stageIDs: v.stageIDs, pinned: v.pinned,
                count: window.__webroomNegotiationCount,
                tier: m.tier, camOn: m.camOn, mediaVideoState: m.videoTrack,
                settings: m.track_settings,
                samePc: snap.pc === window.__fakePcs[1].pc,
                pcClosed: snap.pc.signalingState === 'closed',
                sameStream: snap.stream === window.__fakeDisplay.lastStream,
                sameVideoTrack: snap.videoTrack === window.__fakeDisplay.videoTrack,
                sameAudioTrack: snap.audioTrack === window.__fakeDisplay.audioTrack,
                captureState: snap.videoTrack ? snap.videoTrack.readyState : null,
                captureAudioState: snap.audioTrack ? snap.audioTrack.readyState : null,
                sameTile: snap.tile === tile,
                sameVideoNode: snap.videoNode === (tile && tile.querySelector('video')),
                videoHasStream: !!(tile && tile.querySelector('video').srcObject),
              };
            }""")
            assert sharer_state["localActive"] is True and sharer_state["hasPc"] is True, (label, sharer_state)
            assert sharer_state["hasTile"] is True and sharer_state["owner"] == sharer, (label, sharer_state)
            assert sharer_state["tileLabel"] == "你的屏幕" and sharer_state["videoHidden"] is False, (label, sharer_state)
            assert sharer_state["stageIDs"] == ["share"] and sharer_state["pinned"] == "share", (label, sharer_state)
            assert sharer_state["count"] == 1, (label, sharer_state)
            assert sharer_state["samePc"] is True and sharer_state["pcClosed"] is False, (label, sharer_state)
            assert sharer_state["sameStream"] is True and sharer_state["sameVideoTrack"] is True, (label, sharer_state)
            assert sharer_state["sameAudioTrack"] is True, (label, sharer_state)
            assert sharer_state["captureState"] == "live", (label, sharer_state)
            assert sharer_state["captureAudioState"] in (None, "live"), (label, sharer_state)
            assert sharer_state["sameTile"] is True and sharer_state["sameVideoNode"] is True, (label, sharer_state)
            assert sharer_state["videoHasStream"] is True, (label, sharer_state)

            viewer_state = await viewer_page.evaluate("""() => {
              const s = window.__webroomTestShare();
              const v = window.__webroomTestView();
              const snap = window.__reviewViewerSnapshot;
              const tile = document.querySelector('.tile[data-mid="share"]');
              const video = tile && tile.querySelector('video');
              const audio = document.querySelector('audio[data-share-audio]');
              return {
                owner: s.owner, resolved: s.resolved, hasTile: s.hasTile,
                tileLabel: s.tileLabel, videoHidden: s.videoHidden,
                stageIDs: v.stageIDs, pinned: v.pinned,
                count: window.__webroomNegotiationCount,
                sameTile: snap.tile === tile,
                sameVideoNode: snap.videoNode === video,
                sameAudioNode: snap.audioNode === audio,
                sameVideoStream: !!video && video.srcObject === snap.videoStream,
                sameAudioStream: !!audio && audio.srcObject === snap.audioStream,
                videoTrackState: snap.videoTrack ? snap.videoTrack.readyState : null,
                audioTrackState: snap.audioTrack ? snap.audioTrack.readyState : null,
              };
            }""")
            assert viewer_state["owner"] == sharer and viewer_state["resolved"] is True, (label, viewer_state)
            assert viewer_state["hasTile"] is True and viewer_state["tileLabel"] == sharer + "的屏幕", (label, viewer_state)
            assert viewer_state["videoHidden"] is False, (label, viewer_state)
            assert viewer_state["stageIDs"] == ["share"] and viewer_state["pinned"] == "share", (label, viewer_state)
            assert viewer_state["count"] == 1, (label, viewer_state)
            assert viewer_state["sameTile"] is True and viewer_state["sameVideoNode"] is True, (label, viewer_state)
            assert viewer_state["sameAudioNode"] is True, (label, viewer_state)
            assert viewer_state["sameVideoStream"] is True and viewer_state["sameAudioStream"] is True, (label, viewer_state)
            assert viewer_state["videoTrackState"] == "live" and viewer_state["audioTrackState"] == "live", (label, viewer_state)

        for tier, min_edge in (("1080", 1080), ("480", 480)):
            await page.select_option("#select-tier", tier)
            await page.wait_for_function(
                """arg => {
                  const tier = arg[0];
                  const minEdge = arg[1];
                  const sel = document.querySelector('#select-tier');
                  if (!sel || sel.value !== tier || sel.disabled) return false;
                  const v = document.querySelector('.tile[data-mid="local"] video');
                  const tr = v && v.srcObject ? v.srcObject.getVideoTracks()[0] : null;
                  if (!tr || tr.readyState !== 'live') return false;
                  const s = tr.getSettings();
                  return s && Math.min(s.width, s.height) >= minEdge * 0.9;
                }""", arg=[tier, min_edge], timeout=25000)
            media = await page.evaluate("() => window.__webroomTestMediaState()")
            assert media["tier"] == tier, (tier, media)
            assert media["camOn"] is True and media["videoTrack"] == "live", (tier, media)
            assert await page.evaluate("() => window.__webroomNegotiationCount") == 1, tier
            await assert_share_intact("tier " + tier)
        devices_after = await page.evaluate("() => window.__webroomTestDevices()")
        assert devices_after == devices_before, (devices_before, devices_after)
        print("ok camera tier switch changes only the camera track while share stays intact", flush=True)
    finally:
        await viewer_ctx.close()


async def test_share_error_before_admission_stays_in_meeting(page, stack):
    """A share-transaction error that arrives before local admission only toasts; it must
    not read as a join failure or send the page back to the join screen."""
    await page.add_init_script(
        "navigator.mediaDevices.getUserMedia = () => new Promise(() => {});")
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, ROOM_ID + "-share-prejoin", USER_ID + "-sh-prejoin", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function("() => !!window.__webroomTestSignal", timeout=10000)
    await page.evaluate(
        "() => window.__webroomTestSignal({ method: 'error', code: 'INVALID_ARGUMENT', "
        "reason: 'share_start requires a joined, negotiated connection', "
        "transaction_id: 'share-start-1' })")
    await page.wait_for_function(
        "() => document.getElementById('meeting-toast-text').textContent === '共享请求无效，请重试'",
        timeout=5000)
    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      status: document.querySelector('#join-status').textContent,
      toast: document.getElementById('meeting-toast-text').textContent,
    })""")
    assert state["meeting"] is True and state["join"] is False, state
    assert state["toast"] == "共享请求无效，请重试", state
    assert "入会失败" not in state["toast"], state
    assert "请求不合法" not in state["status"], state
    print("ok a share error before admission stays in the meeting", flush=True)


async def test_share_start_unnegotiated_is_refused_without_leaving(page, stack):
    """A raw share_start sent while the meeting connection has not negotiated is refused
    by the server as INVALID_ARGUMENT; the client toasts meeting wording and stays put."""
    await page.add_init_script("""(() => {
      const original = WebSocket.prototype.send;
      WebSocket.prototype.send = function (data) {
        try {
          const frame = JSON.parse(data);
          if (frame && frame.method === 'offer') {
            window.__droppedOffer = true;
            return;
          }
        } catch (err) { /* 不是 JSON 就原样发 */ }
        return original.call(this, data);
      };
    })();""")
    await page.goto(stack.page_url)
    await page.wait_for_selector("#join-screen:not([hidden])")
    await fill_join_form(page, ROOM_ID + "-share-unneg", USER_ID + "-sh-unneg", ROOM_PASSWORD)
    await page.click("#join-submit")
    await page.wait_for_selector("#meeting-screen:not([hidden])", timeout=30000)
    await page.wait_for_function(
        "() => window.__droppedOffer === true && window.__webroomTestMediaState() && "
        "window.__webroomTestMediaState().videoTrack === 'live'",
        timeout=30000)
    sent = await page.evaluate(
        "() => window.__webroomTestSend({ method: 'share_start', "
        "transaction_id: 'share-start-777', sdp: 'v=0\\r\\n' })")
    assert sent is True, sent
    await page.wait_for_function(
        "() => document.getElementById('meeting-toast-text').textContent === '共享请求无效，请重试'",
        timeout=5000)
    state = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      toast: document.getElementById('meeting-toast-text').textContent,
      btnText: document.getElementById('btn-share').textContent.trim(),
      count: window.__webroomNegotiationCount,
      media: window.__webroomTestMediaState(),
      share: window.__webroomTestShare(),
    })""")
    assert state["meeting"] is True and state["join"] is False, state
    assert state["toast"] == "共享请求无效，请重试", state
    assert "入会失败" not in state["toast"], state
    assert state["btnText"] == "共享屏幕", state
    assert state["count"] == 1, state
    assert state["share"]["localActive"] is False and state["share"]["hasPc"] is False, state
    assert state["media"]["micOn"] is True and state["media"]["camOn"] is True, state
    assert state["media"]["audioTrack"] == "live" and state["media"]["videoTrack"] == "live", state
    print("ok unnegotiated share_start is refused without leaving the meeting", flush=True)


async def test_share_busy_for_other_txn_keeps_pending_start(page, stack):
    """其他事务的 SHARE_BUSY 只提示，不拆掉仍在本端等待应答的共享开始。

    绕过界面用其他事务号发 share_start 时，服务端槽位已被第一次尝试占住，重复请求
    收到 SHARE_BUSY；若这条拒绝被当成当前尝试的失败而本地清理，第一次尝试随后仍会在
    服务端提交并广播共享在途，留下服务端挂着一路、本端已拆的画面。正常界面生成的
    重复开始带 share-start- 前缀，更早就会落进只提示的分支；这里丢掉第一次 share_start
    让本端保持等待，再注入非 share-start- 前缀的其他事务号 SHARE_BUSY，断言本地捕获、
    共享 PC 与共享画面都原样保留。

    A SHARE_BUSY for another transaction only toasts and must not tear down the
    local start still waiting for its reply. When a bypassed share_start with
    another transaction id hits the slot the first attempt already claimed, it gets
    SHARE_BUSY; treating that refusal as the current attempt's failure clears the
    page locally while the first attempt still commits on the server and broadcasts
    an active share, leaving the server holding a share whose sender is gone. A
    normal UI duplicate carries the share-start- prefix and is already handled
    earlier as toast-only; this test drops the first share_start so the page stays
    pending, injects SHARE_BUSY with a non-share-start- transaction id, and asserts
    the local capture, share PC and share tile all survive.
    """
    await install_fake_display(page, mode="ok", with_audio=True)
    await page.add_init_script("""(() => {
      const nativeSend = WebSocket.prototype.send;
      window.__droppedShareStarts = 0;
      WebSocket.prototype.send = function (data) {
        try {
          const frame = JSON.parse(data);
          if (frame && frame.method === 'share_start') {
            window.__droppedShareStarts += 1;
            return;
          }
        } catch (err) { /* 不是 JSON 就原样发；not JSON: send unchanged */ }
        return nativeSend.call(this, data);
      };
    })();""")
    user = USER_ID + "-sh-busy-pending"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-busy-pending")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    await page.click("#btn-share")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s && s.localActive && s.hasPc && s.hasTile &&
            s.pendingTxn !== '' && window.__droppedShareStarts === 1;
        }""",
        timeout=10000)
    pending_before = await page.evaluate("() => window.__webroomTestShare().pendingTxn")
    assert pending_before, pending_before

    await page.evaluate(
        "() => window.__webroomTestSignal({ method: 'error', code: 'SHARE_BUSY', "
        "reason: 'another start owns the slot', transaction_id: 'raw-busy-other' })")
    await page.wait_for_function(
        "() => document.getElementById('meeting-toast-text').textContent === '已经有人在共享'",
        timeout=5000)

    state = await page.evaluate("""() => ({
      toast: document.getElementById('meeting-toast-text').textContent,
      meetingVisible: !document.getElementById('meeting-screen').hidden,
      joinHidden: document.getElementById('join-screen').hidden,
      count: window.__webroomNegotiationCount,
      btnText: document.getElementById('btn-share').textContent.trim(),
      btnLive: document.getElementById('btn-share').classList.contains('live'),
      share: window.__webroomTestShare(),
      captureState: window.__fakeDisplay.videoTrack
        ? window.__fakeDisplay.videoTrack.readyState : null,
      media: window.__webroomTestMediaState(),
    })""")
    assert state["toast"] == "已经有人在共享", state
    assert state["meetingVisible"] is True and state["joinHidden"] is True, state
    assert state["count"] == 1, state
    assert state["btnText"] == "停止共享" and state["btnLive"] is True, state
    assert state["share"]["localActive"] is True, state
    assert state["share"]["hasPc"] is True and state["share"]["hasTile"] is True, state
    assert state["share"]["pendingTxn"] == pending_before, state
    assert state["captureState"] == "live", state
    assert state["media"]["micOn"] is True and state["media"]["camOn"] is True, state
    assert state["media"]["audioTrack"] == "live" and state["media"]["videoTrack"] == "live", state
    print("ok SHARE_BUSY for another transaction keeps the pending share start", flush=True)


async def test_share_bad_offer_ends_only_this_attempt(page, stack):
    """A refused share offer (bad SDP -> BAD_LAYOUT) tears down only this attempt: the
    meeting, camera/mic and main negotiation stay, and a later start works."""
    await install_fake_display(page, mode="ok", with_audio=True)
    await record_peer_connections(page)
    await join_as(page, stack, USER_ID + "-sh-bad", room_id=ROOM_ID + "-share-bad")
    await await_first_layout(page)
    await page.wait_for_timeout(150)

    await page.evaluate("""() => {
      const original = WebSocket.prototype.send;
      WebSocket.prototype.send = function (data) {
        try {
          const frame = JSON.parse(data);
          if (frame && frame.method === 'share_start') {
            frame.sdp = 'v=0\\r\\n';
            data = JSON.stringify(frame);
          }
        } catch (err) { /* 不是 JSON 就原样发 */ }
        return original.call(this, data);
      };
      window.__webroomRestoreShareSend = () => { WebSocket.prototype.send = original; };
    }""")
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => document.getElementById('meeting-toast-text').textContent === '共享连接参数不正确' && "
        "!window.__webroomTestShare().localActive && !document.querySelector('.tile[data-mid=\"share\"]')",
        timeout=10000)
    failed = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      join: !document.querySelector('#join-screen').hidden,
      toast: document.getElementById('meeting-toast-text').textContent,
      btnText: document.getElementById('btn-share').textContent.trim(),
      count: window.__webroomNegotiationCount,
      pcs: window.__fakePcs.length,
      media: window.__webroomTestMediaState(),
      share: window.__webroomTestShare(),
    })""")
    assert failed["meeting"] is True and failed["join"] is False, failed
    assert failed["toast"] == "共享连接参数不正确", failed
    assert "入会失败" not in failed["toast"], failed
    assert failed["btnText"] == "共享屏幕", failed
    assert failed["count"] == 1 and failed["pcs"] == 2, failed
    assert failed["share"]["localActive"] is False and failed["share"]["hasPc"] is False, failed
    assert failed["media"]["micOn"] is True and failed["media"]["camOn"] is True, failed
    assert failed["media"]["audioTrack"] == "live" and failed["media"]["videoTrack"] == "live", failed

    # 复原发帧后再次开始可以正常协商成功，证明确实只结束了上一次尝试。
    # After restoring sends a retry negotiates successfully, proving only the
    # previous attempt ended.
    await page.evaluate("() => window.__webroomRestoreShareSend()")
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); "
        "return s && s.localActive && s.hasPc && s.hasTile && s.pendingTxn === ''; }",
        timeout=10000)
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestShare().owner === ''",
        timeout=5000)
    retried = await page.evaluate("""() => ({
      meeting: !document.querySelector('#meeting-screen').hidden,
      count: window.__webroomNegotiationCount,
      btnText: document.getElementById('btn-share').textContent.trim(),
    })""")
    assert retried["meeting"] is True and retried["count"] == 1 and retried["btnText"] == "共享屏幕", retried
    print("ok a bad share offer ends only this attempt and the meeting continues", flush=True)

async def test_share_fullscreen_requests_tile_and_falls_back_when_refused(page, stack):
    """「全屏」按钮先弹两选项菜单（网页全屏 / 全屏）；选「全屏」请求浏览器真全屏，拒绝或不可用时退回网页全屏。

    The fullscreen button opens a two-option menu (网页全屏 / 全屏); picking 全屏 requests
    real browser fullscreen on the share tile (with vendor-prefix fallbacks and capability
    guards), tracks button text/aria from the real fullscreen state, and falls back to
    page fullscreen when the browser refuses or the API is unavailable.
    """
    await install_fake_fullscreen(page)
    user = USER_ID + "-fs"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-fs")
    await await_first_layout(page)
    await show_remote_share(page, "alice")

    before = await page.evaluate("() => window.__webroomTestShare()")
    assert before["overlay"]["fullscreenText"] == "全屏", before
    assert before["overlay"]["fullscreenPressed"] == "false", before
    assert before["fullscreen"] is False, before

    # 点全屏按钮弹出两选项菜单「网页全屏 / 全屏」，不标当前项；选「全屏」发出真全屏
    # 请求并落在共享画面格子上，按钮文案与 aria 跟着真全屏切换。
    # Clicking the fullscreen button opens the two-option menu 网页全屏 / 全屏 with no
    # current item marked; picking 全屏 sends the real-fullscreen request to the share
    # tile, and button text/aria follow the real fullscreen state.
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-fullscreen")
    menu = await page.evaluate("""() => ({
      popHidden: document.getElementById('menu-pop').hidden,
      items: Array.from(document.querySelectorAll('#menu-pop .menu-opt')).map(
        b => ({ text: b.textContent, on: b.classList.contains('on') })),
      options: Array.from(document.querySelectorAll('#select-share-fullscreen option')).map(
        o => ({ value: o.value, text: o.textContent })),
    })""")
    assert menu["popHidden"] is False, menu
    assert menu["items"] == [
        {"text": "网页全屏", "on": False},
        {"text": "全屏", "on": False},
    ], menu
    assert menu["options"] == [
        {"value": "page", "text": "网页全屏"},
        {"value": "browser", "text": "全屏"},
    ], menu
    await page.click("#menu-pop .menu-opt:nth-child(2)")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return window.__fakeFullscreen.requests.length === 1 && s.fullscreen === true &&
            s.overlay.fullscreenText === '退出全屏' &&
            s.overlay.fullscreenAria === '退出全屏' &&
            s.overlay.fullscreenPressed === 'true';
        }""", timeout=5000)
    entered = await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      const s = window.__webroomTestShare();
      return {
        requestOnTile: f.requests[0].element ===
          document.querySelector('.tile[data-mid="share"]'),
        vendor: f.requests[0].vendor,
        fullscreen: s.fullscreen,
        zoom: s.zoom,
        classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
        label: s.overlay.fullscreenLabel,
      };
    }""")
    assert entered == {
        "requestOnTile": True, "vendor": False, "fullscreen": True, "zoom": False,
        "classOn": False, "label": "退出全屏",
    }, entered

    # 同一个按钮再点退出真全屏，文案与按下态回到初始。
    # Clicking the same button exits real fullscreen and restores text and pressed state.
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return window.__fakeFullscreen.exits.length === 1 && s.fullscreen === false &&
            s.zoom === false && s.overlay.fullscreenText === '全屏' &&
            s.overlay.fullscreenPressed === 'false';
        }""", timeout=5000)

    # 请求被拒：自动退回网页全屏，画面仍铺满舞台。
    # The request is refused: fall back to page fullscreen, still filling the stage.
    await page.evaluate("() => { window.__fakeFullscreen.mode = 'reject'; }")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return window.__fakeFullscreen.requests.length === 2 && s.zoom === true &&
            s.fullscreen === false && s.overlay.fullscreenText === '退出全屏' &&
            document.getElementById('meeting-screen').classList.contains('share-zoom');
        }""", timeout=5000)
    fallback = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      const s = window.__webroomTestShare();
      const tile = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return {
        stageIDs: v.stageIDs, pinned: v.pinned, zoom: v.shareZoom,
        shareZoom: s.zoom, fullscreen: s.fullscreen,
        button: s.overlay.fullscreenText, pressed: s.overlay.fullscreenPressed,
        topDisplay: getComputedStyle(document.querySelector('.meeting-top')).display,
        dockDisplay: getComputedStyle(document.querySelector('.meeting-dock')).display,
        fillsViewport: Math.abs(tile.width - window.innerWidth) <= 1 &&
          Math.abs(tile.height - window.innerHeight) <= 1,
      };
    }""")
    assert fallback == {
        "stageIDs": ["share"], "pinned": "share", "zoom": True, "shareZoom": True,
        "fullscreen": False, "button": "退出全屏", "pressed": "true",
        "topDisplay": "none", "dockDisplay": "none", "fillsViewport": True,
    }, fallback

    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s.zoom === false && s.overlay.fullscreenText === '全屏' &&
            !document.getElementById('meeting-screen').classList.contains('share-zoom');
        }""", timeout=5000)

    # 能力开关为 false：同样退回网页全屏，不调用 Fullscreen API。
    # The capability flag is false: same page-fullscreen fallback and no Fullscreen API call.
    await page.evaluate("() => { window.__fakeFullscreen.enabled = false; }")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return window.__fakeFullscreen.requests.length === 2 && s.zoom === true &&
            s.fullscreen === false;
        }""", timeout=5000)
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => window.__webroomTestShare().zoom === false", timeout=5000)

    # 只有厂商前缀接口时走 webkit 回退，退出也认前缀里的全屏元素。
    # With only the vendor-prefixed API present, the WebKit fallback is used and exit
    # reads the prefixed fullscreen element.
    await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      f.enabled = true;
      f.mode = 'ok';
      Element.prototype.requestFullscreen = undefined;
      document.exitFullscreen = undefined;
      f.el = null;
      f.vendorEl = null;
    }""")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return window.__fakeFullscreen.requests.length === 3 && s.fullscreen === true &&
            s.overlay.fullscreenText === '退出全屏' &&
            s.overlay.fullscreenPressed === 'true';
        }""", timeout=5000)
    vendor_entered = await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      return {
        vendor: f.requests[2].vendor,
        onTile: f.requests[2].element === document.querySelector('.tile[data-mid="share"]'),
        vendorElOnTile: f.vendorEl === document.querySelector('.tile[data-mid="share"]'),
        zoom: window.__webroomTestShare().zoom,
      };
    }""")
    assert vendor_entered == {
        "vendor": True, "onTile": True, "vendorElOnTile": True, "zoom": False,
    }, vendor_entered
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return window.__fakeFullscreen.exits.length === 2 && s.fullscreen === false &&
            s.overlay.fullscreenText === '全屏' && s.overlay.fullscreenPressed === 'false';
        }""", timeout=5000)
    vendor_exit = await page.evaluate("() => window.__fakeFullscreen.exits[1].vendor")
    assert vendor_exit is True, vendor_exit

    # 浏览器原生 Esc 退出真全屏时只派发 fullscreenchange：按钮随之复位，不误入网页全屏。
    # Native Esc exits real fullscreen with only a fullscreenchange event: the button resets
    # and page fullscreen stays untouched.
    await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      Element.prototype.requestFullscreen = f.api.requestFullscreen;
      document.exitFullscreen = f.api.exitFullscreen;
      f.el = null;
      f.vendorEl = null;
    }""")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        "() => window.__webroomTestShare().fullscreen === true", timeout=5000)
    await page.evaluate("""() => {
      window.__fakeFullscreen.el = null;
      document.dispatchEvent(new Event('fullscreenchange'));
    }""")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s.fullscreen === false && s.zoom === false &&
            s.overlay.fullscreenText === '全屏' && s.overlay.fullscreenPressed === 'false';
        }""", timeout=5000)
    print("ok fullscreen requests the share tile, handles prefixes and falls back to zoom",
          flush=True)


async def test_share_fullscreen_menu_offers_page_and_browser(page, stack):
    """「全屏」按钮弹两选项菜单：网页全屏铺满视口并隐藏顶栏底栏，Esc 退出；「全屏」照旧请求共享格真全屏；没有 Fullscreen API 时「全屏」退回网页全屏。

    The fullscreen button opens a two-option menu: page fullscreen fills the viewport with
    the top bar and dock hidden and exits on Esc; 全屏 still requests real fullscreen on
    the share tile; without any fullscreen API 全屏 falls back to page fullscreen.
    """
    await install_fake_fullscreen(page)
    user = USER_ID + "-fs-menu"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-fs-menu")
    await await_first_layout(page)
    await show_remote_share(page, "alice")

    idle = await page.evaluate("""() => {
      const btn = document.getElementById('share-overlay-fullscreen');
      return {
        text: btn.textContent.trim(),
        haspopup: btn.getAttribute('aria-haspopup'),
        requests: window.__fakeFullscreen.requests.length,
      };
    }""")
    assert idle == {"text": "全屏", "haspopup": "listbox", "requests": 0}, idle

    # 选「网页全屏」：共享格铺满视口，顶栏底栏隐藏，窗格区不再给它们留边距。
    # Pick 网页全屏: the share tile fills the viewport, the top bar and dock hide, and
    # the tile area stops reserving padding for them.
    await pick_share_fullscreen_mode(page, "page")
    await page.wait_for_function(
        "() => window.__webroomTestView().shareZoom === true", timeout=5000)
    page_state = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const tile = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      const btn = document.getElementById('share-overlay-fullscreen');
      return {
        zoom: s.zoom,
        fullscreen: s.fullscreen,
        classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
        topDisplay: getComputedStyle(document.querySelector('.meeting-top')).display,
        dockDisplay: getComputedStyle(document.querySelector('.meeting-dock')).display,
        stagePadding: getComputedStyle(document.querySelector('.meeting-stage')).padding,
        canvasPaddingBottom:
          getComputedStyle(document.querySelector('.meeting-canvas')).paddingBottom,
        width: tile.width,
        height: tile.height,
        viewportWidth: window.innerWidth,
        viewportHeight: window.innerHeight,
        text: s.overlay.fullscreenText,
        pressed: s.overlay.fullscreenPressed,
        haspopup: btn.getAttribute('aria-haspopup'),
        requests: window.__fakeFullscreen.requests.length,
      };
    }""")
    assert page_state["zoom"] is True and page_state["fullscreen"] is False, page_state
    assert page_state["classOn"] is True, page_state
    assert page_state["topDisplay"] == "none" and page_state["dockDisplay"] == "none", page_state
    assert page_state["stagePadding"] == "0px", page_state
    assert page_state["canvasPaddingBottom"] == "0px", page_state
    assert abs(page_state["width"] - page_state["viewportWidth"]) <= 1, page_state
    assert abs(page_state["height"] - page_state["viewportHeight"]) <= 1, page_state
    assert page_state["text"] == "退出全屏" and page_state["pressed"] == "true", page_state
    assert page_state["haspopup"] is None, page_state
    assert page_state["requests"] == 0, page_state

    # Esc 退出网页全屏，顶栏底栏恢复，按钮回到菜单入口。
    # Esc leaves page fullscreen, the top bar and dock come back, and the button becomes
    # a menu entry again.
    await page.keyboard.press("Escape")
    await page.wait_for_function(
        "() => window.__webroomTestView().shareZoom === false", timeout=5000)
    back = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const btn = document.getElementById('share-overlay-fullscreen');
      return {
        zoom: s.zoom,
        classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
        topDisplay: getComputedStyle(document.querySelector('.meeting-top')).display,
        dockDisplay: getComputedStyle(document.querySelector('.meeting-dock')).display,
        text: s.overlay.fullscreenText,
        haspopup: btn.getAttribute('aria-haspopup'),
      };
    }""")
    assert back["zoom"] is False and back["classOn"] is False, back
    assert back["topDisplay"] != "none" and back["dockDisplay"] != "none", back
    assert back["text"] == "全屏" and back["haspopup"] == "listbox", back

    # 选「全屏」：请求落在共享画面格子上，和从前一样；真全屏中再点同一按钮直接退出，
    # 不弹菜单。
    # Pick 全屏: the request lands on the share tile as before; clicking the same button
    # while in real fullscreen exits directly without opening the menu.
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return window.__fakeFullscreen.requests.length === 1 && s.fullscreen === true;
        }""", timeout=5000)
    entered = await page.evaluate("""() => ({
      onTile: window.__fakeFullscreen.requests[0].element ===
        document.querySelector('.tile[data-mid="share"]'),
      zoom: window.__webroomTestShare().zoom,
      text: window.__webroomTestShare().overlay.fullscreenText,
      haspopup: document.getElementById('share-overlay-fullscreen')
        .getAttribute('aria-haspopup'),
    })""")
    assert entered == {"onTile": True, "zoom": False, "text": "退出全屏", "haspopup": None}, \
        entered
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => window.__webroomTestShare().fullscreen === false", timeout=5000)
    left = await page.evaluate("""() => ({
      popHidden: document.getElementById('menu-pop').hidden,
      zoom: window.__webroomTestShare().zoom,
      text: window.__webroomTestShare().overlay.fullscreenText,
    })""")
    assert left == {"popHidden": True, "zoom": False, "text": "全屏"}, left

    # 没有任何 Fullscreen API 时选「全屏」：不报错、不请求，自动退回网页全屏。
    # With no Fullscreen API at all, picking 全屏 neither throws nor requests; it falls
    # back to page fullscreen.
    await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      Element.prototype.requestFullscreen = undefined;
      Element.prototype.webkitRequestFullscreen = undefined;
      Element.prototype.webkitRequestFullScreen = undefined;
      Element.prototype.mozRequestFullScreen = undefined;
      Element.prototype.msRequestFullscreen = undefined;
      document.exitFullscreen = undefined;
      document.webkitExitFullscreen = undefined;
      f.el = null;
      f.vendorEl = null;
    }""")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        "() => window.__webroomTestView().shareZoom === true", timeout=5000)
    fallback = await page.evaluate("""() => ({
      requests: window.__fakeFullscreen.requests.length,
      zoom: window.__webroomTestShare().zoom,
      classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
      topDisplay: getComputedStyle(document.querySelector('.meeting-top')).display,
      dockDisplay: getComputedStyle(document.querySelector('.meeting-dock')).display,
      fillsViewport: (() => {
        const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
        return Math.abs(r.width - window.innerWidth) <= 1 &&
          Math.abs(r.height - window.innerHeight) <= 1;
      })(),
    })""")
    assert fallback == {
        "requests": 1, "zoom": True, "classOn": True, "topDisplay": "none",
        "dockDisplay": "none", "fillsViewport": True,
    }, fallback
    await page.keyboard.press("Escape")
    await page.wait_for_function(
        "() => window.__webroomTestView().shareZoom === false", timeout=5000)
    print("ok fullscreen menu offers page fullscreen and real fullscreen", flush=True)


async def test_share_zoom_pan_persists_across_layout_and_resets(page, stack):
    """观看端共享画面双击/滚轮缩放、拖拽有界平移，换布局与放大保持，换人/结束复位。

    Viewer-side share zoom/pan: double-click zooms 4x at the click point and again resets;
    the wheel zooms continuously at the pointer between 1x and 8x; dragging pans within
    bounds and swallows the follow-up click; the transform survives layout switches,
    page fullscreen and real fullscreen; changing sharer, ending the share or starting a
    new one resets it.
    """
    await install_fake_fullscreen(page)
    user = USER_ID + "-zoom-pan"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-zoom-pan")
    await await_first_layout(page)
    await show_remote_share(page, "alice")
    await install_share_transform_reader(page)

    start = await page.evaluate("() => window.__readShareTransform()")
    assert start["raw"] == "none" and start["scale"] == 1, start
    assert start["zoomScale"] == 1 and start["zoomX"] == 0 and start["zoomY"] == 0, start

    # 大窗上单击 Share 不改 Pinned（不跳回网格），双击前画面稳定。
    # A single click on Share while it is on stage leaves the pin unchanged (no jump back
    # to the grid), keeping the picture steady before a double-click.
    assert await page.evaluate("() => window.__webroomTestClickTile('share')") is True
    await page.wait_for_timeout(60)
    single_click = await page.evaluate("() => window.__webroomTestView()")
    assert single_click["pinned"] == "share" and single_click["stageIDs"] == ["share"], \
        single_click
    width, height = start["width"], start["height"]
    click_x = start["left"] + width * 0.3
    click_y = start["top"] + height * 0.3

    # 双击在点击处放大 4 倍：把点击点当作锚点，偏移量与画面尺寸成正比；带平滑过渡。
    # Double-click zooms 4x anchored at the click point: translation scales with the
    # picture size and uses the smooth transition.
    await page.mouse.dblclick(click_x, click_y)
    await page.wait_for_function(
        """() => {
          const t = window.__readShareTransform();
          return Math.abs(t.scale - 4) < 0.01 &&
            Math.abs(t.tx - t.width * 0.6) < 3 &&
            Math.abs(t.ty - t.height * 0.6) < 3;
        }""", timeout=5000)
    zoomed = await page.evaluate("() => window.__readShareTransform()")
    assert zoomed["zoomScale"] == 4, zoomed
    assert zoomed["transition"] != "0s", "step zoom must ease: %r" % (zoomed,)
    assert zoomed["pinned"] == "share" and zoomed["stageIDs"] == ["share"], \
        "double-click on Share stage must not jump back to the grid: %r" % (zoomed,)

    # 再双击复位：回到 1 倍、无平移。
    # A second double-click resets: 1x with no translation.
    await page.mouse.dblclick(click_x, click_y)
    await page.wait_for_function(
        """() => {
          const t = window.__readShareTransform();
          return t.raw === 'none' && t.scale === 1 && t.tx === 0 && t.ty === 0 &&
            t.zoomScale === 1 && t.zoomX === 0 && t.zoomY === 0;
        }""", timeout=5000)

    # 滚轮以指针为中心连续缩放，1~8 倍夹紧；滚轮不做平滑过渡。
    # The wheel zooms continuously around the pointer, clamped to 1x..8x, without easing.
    center_x = start["left"] + width / 2
    center_y = start["top"] + height / 2
    await page.mouse.move(center_x, center_y)
    await page.mouse.wheel(0, -300)
    await page.wait_for_function(
        "() => { const t = window.__readShareTransform(); return t.scale > 1.01 && t.scale < 7.99; }",
        timeout=3000)
    wheeled = await page.evaluate("() => window.__readShareTransform()")
    assert abs(wheeled["zoomScale"] - wheeled["scale"]) < 0.01, wheeled
    assert abs(wheeled["tx"]) < 1 and abs(wheeled["ty"]) < 1, wheeled
    assert wheeled["transition"] == "0s", "wheel zoom must not ease: %r" % (wheeled,)
    await page.mouse.wheel(0, -100000)
    await page.wait_for_function(
        "() => Math.abs(window.__readShareTransform().scale - 8) < 0.01", timeout=3000)
    at_max = await page.evaluate("() => window.__readShareTransform()")
    assert abs(at_max["zoomScale"] - 8) < 0.01, at_max
    await page.mouse.wheel(0, 200000)
    await page.wait_for_function(
        "() => window.__readShareTransform().raw === 'none'", timeout=3000)

    # Firefox 行模式滚轮（deltaMode=1，每格 3 行）每行按 33px 归一：一格约等于像素
    # 模式 99px 的缩放量，而不是原始的 3px。
    # A Firefox line-mode wheel (deltaMode=1, 3 lines per notch) normalises each line to
    # 33px: one notch zooms like 99px in pixel mode instead of the raw 3px.
    line_wheeled = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const rect = tile.getBoundingClientRect();
      tile.dispatchEvent(new WheelEvent('wheel', {
        bubbles: true, cancelable: true, deltaY: -3, deltaMode: 1,
        clientX: rect.left + rect.width / 2,
        clientY: rect.top + rect.height / 2,
      }));
      const t = window.__readShareTransform();
      return { scale: t.scale, zoomScale: t.zoomScale, tx: t.tx, ty: t.ty };
    }""")
    expected_line_scale = math.exp(3 * 33 * 0.0015)
    assert abs(line_wheeled["scale"] - expected_line_scale) < 0.01, line_wheeled
    assert abs(line_wheeled["zoomScale"] - expected_line_scale) < 0.01, line_wheeled
    assert abs(line_wheeled["tx"]) < 1 and abs(line_wheeled["ty"]) < 1, line_wheeled
    await page.mouse.wheel(0, 200000)
    await page.wait_for_function(
        "() => window.__readShareTransform().raw === 'none'", timeout=3000)

    # 悬浮层上的滚轮与双击不触发缩放手势。
    # Wheel and double-click on the hover overlay do not trigger zoom gestures.
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    overlay_ignored = await page.evaluate("""() => {
      const overlay = document.getElementById('share-overlay');
      const rect = overlay.getBoundingClientRect();
      const x = rect.left + 5, y = rect.top + 5;
      overlay.dispatchEvent(new WheelEvent('wheel', {
        bubbles: true, cancelable: true, clientX: x, clientY: y, deltaY: -800,
      }));
      overlay.dispatchEvent(new MouseEvent('dblclick', {
        bubbles: true, cancelable: true, clientX: x, clientY: y,
      }));
      const t = window.__readShareTransform();
      return { raw: t.raw, scale: t.scale, zoomScale: t.zoomScale };
    }""")
    assert overlay_ignored == {"raw": "none", "scale": 1, "zoomScale": 1}, overlay_ignored

    # 以中心双击放大后，把某位 Member 钉上大窗：Share 进底条，缩放保持；底条里的
    # Share 格与普通小窗同尺寸。
    # Zoom at the centre, then pin a Member: Share moves to the strip with zoom kept, and
    # the strip's Share tile matches an ordinary small window in size.
    await page.mouse.dblclick(center_x, center_y)
    await page.wait_for_function(
        "() => Math.abs(window.__readShareTransform().scale - 4) < 0.01", timeout=5000)
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    moved = await page.evaluate("""() => {
      const t = window.__readShareTransform();
      const share = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      const local = document.querySelector('.tile[data-mid="local"]').getBoundingClientRect();
      return {
        scale: t.scale, tx: t.tx, ty: t.ty, zoomScale: t.zoomScale,
        pinned: t.pinned, stageIDs: t.stageIDs, stripIDs: t.stripIDs,
        shareWidth: share.width, localWidth: local.width,
      };
    }""")
    assert abs(moved["scale"] - 4) < 0.01 and moved["zoomScale"] == 4, moved
    assert moved["tx"] == 0 and moved["ty"] == 0, moved
    assert moved["pinned"] == "101" and moved["stageIDs"] == ["101"], moved
    assert "share" in moved["stripIDs"], moved
    assert abs(moved["shareWidth"] - moved["localWidth"]) <= 1.0, moved
    assert abs(moved["shareWidth"] - 200) <= 1.0, moved

    # 在底条里拖拽 Share：平移超过阈值、不带平滑过渡，而且随后的点击被吃掉，
    # Pinned 不被这次拖拽改成 Share。底条里的 Share 格只有 112px 高，居中的悬浮层
    # 盖住了正中心，所以从格子左侧 20% 处起拖。
    # Dragging Share in the strip pans past the threshold without easing, and the
    # follow-up click is swallowed so the drag does not change the pin to Share. The
    # strip's Share tile is only 112px tall and the centered hover overlay covers its
    # exact middle, so the drag starts 20% in from the left edge.
    tile_box = await page.evaluate("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return { left: r.left, top: r.top, width: r.width, height: r.height };
    }""")
    sx = tile_box["left"] + tile_box["width"] * 0.2
    sy = tile_box["top"] + tile_box["height"] / 2
    await page.mouse.move(sx, sy)
    await page.mouse.down()
    await page.mouse.move(sx + 60, sy + 30, steps=4)
    await page.mouse.up()
    await page.wait_for_timeout(80)
    dragged = await page.evaluate("() => window.__readShareTransform()")
    assert abs(dragged["scale"] - 4) < 0.01, dragged
    assert abs(dragged["tx"] - 60) <= 2 and abs(dragged["ty"] - 30) <= 2, dragged
    assert dragged["transition"] == "0s", "drag must not ease: %r" % (dragged,)
    assert dragged["pinned"] == "101" and dragged["stageIDs"] == ["101"], \
        "a drag past the threshold must swallow the following click: %r" % (dragged,)

    # 拖到最远仍有边界：按 object-fit: contain 实际画面算出的边界，画面内容不会离开可视区。
    # Dragging as far as possible stays bounded by the actual contained picture: the
    # picture content never leaves the visible area.
    await page.mouse.move(sx, sy)
    await page.mouse.down()
    await page.mouse.move(5, 5, steps=4)
    await page.mouse.up()
    await page.wait_for_timeout(80)
    bounded = await page.evaluate("() => window.__readShareTransform()")
    pan_bounds = await page.evaluate("() => window.__readShareBounds()")
    assert abs(bounded["tx"]) <= pan_bounds["maxX"] + 2, (bounded, pan_bounds)
    assert abs(bounded["ty"]) <= pan_bounds["maxY"] + 2, (bounded, pan_bounds)
    assert bounded["tx"] < -pan_bounds["maxX"] + 5 and bounded["ty"] < -pan_bounds["maxY"] + 5, \
        "dragging to the far corner should reach the pan bound: %r" % (bounded,)

    # 进出真全屏与网页全屏保持缩放平移。
    # Entering/leaving real fullscreen and page fullscreen keeps the zoom and pan.
    before_fullscreen = await page.evaluate("() => window.__readShareTransform()")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        "() => window.__webroomTestShare().fullscreen === true", timeout=5000)
    during_fullscreen = await page.evaluate("() => window.__readShareTransform()")
    assert during_fullscreen["raw"] == before_fullscreen["raw"], (before_fullscreen, during_fullscreen)
    assert during_fullscreen["zoomScale"] == 4, during_fullscreen
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => window.__webroomTestShare().fullscreen === false", timeout=5000)
    await page.evaluate("() => { window.__fakeFullscreen.mode = 'reject'; }")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        "() => window.__webroomTestShare().zoom === true", timeout=5000)
    during_page_zoom = await page.evaluate("() => window.__readShareTransform()")
    assert during_page_zoom["raw"] == before_fullscreen["raw"], (before_fullscreen, during_page_zoom)
    assert during_page_zoom["zoomScale"] == 4, during_page_zoom
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => window.__webroomTestShare().zoom === false", timeout=5000)
    after_zoom = await page.evaluate("() => window.__readShareTransform()")
    assert after_zoom["raw"] == before_fullscreen["raw"], (before_fullscreen, after_zoom)
    assert after_zoom["zoomScale"] == 4, after_zoom

    # 换共享者自动复位缩放；新共享从 1 倍开始。
    # Changing sharer resets zoom automatically; the new share starts at 1x.
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: 'bob',
      share_resolved: true,
    })""")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          const t = window.__readShareTransform();
          return s.owner === 'bob' && t.raw === 'none' && t.zoomScale === 1 &&
            t.zoomX === 0 && t.zoomY === 0 && t.stageIDs[0] === 'share';
        }""", timeout=5000)
    # Bob 的共享重新放大后结束，下一位共享者也是 1 倍开始。
    # Zoom Bob's share again, end it, and the next sharer also starts at 1x.
    bob_box = await page.evaluate("() => window.__readShareTransform()")
    await page.mouse.dblclick(
        bob_box["left"] + bob_box["width"] / 2,
        bob_box["top"] + bob_box["height"] / 2)
    await page.wait_for_function(
        "() => Math.abs(window.__readShareTransform().scale - 4) < 0.01", timeout=5000)
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: '',
      share_resolved: false,
    })""")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]')", timeout=5000)
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: 'carol',
      share_resolved: true,
    })""")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s && s.owner === 'carol' && s.hasTile &&
            s.zoomScale === 1 && s.zoomX === 0 && s.zoomY === 0;
        }""", timeout=5000)
    fresh = await page.evaluate("() => window.__readShareTransform()")
    assert fresh["raw"] == "none" and fresh["scale"] == 1, fresh
    print("ok share zoom/pan gestures, bounds, layout persistence and resets", flush=True)


async def test_share_touch_pinch_drag_and_double_tap(page, stack):
    """触屏手势与鼠标对齐：双指捏合缩放、中点跟随、单指拖动、双击 tap 放大/复位。

    Touch gestures align with the mouse: two-finger pinch scales by distance ratio and
    follows the midpoint, one-finger drag pans, and double tap zooms 4x at the tap or
    resets. Gestures starting on the overlay are ignored and a drag swallows the click.
    """
    user = USER_ID + "-touch"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-touch")
    await await_first_layout(page)
    await show_remote_share(page, "alice")
    await install_share_transform_reader(page)
    await install_share_touch_helpers(page)

    start = await page.evaluate("() => window.__readShareTransform()")
    cx = start["left"] + start["width"] / 2
    cy = start["top"] + start["height"] / 2

    # 双指捏合：距离 80 → 160，倍率到 2；中点不动则平移为 0。
    # Two-finger pinch: distance 80 -> 160 doubles the scale; a fixed midpoint keeps
    # translation at zero.
    await page.evaluate("""arg => {
      const p = [
        { id: 1, x: arg.cx - 40, y: arg.cy },
        { id: 2, x: arg.cx + 40, y: arg.cy },
      ];
      window.__shareTouch('touchstart', p, p);
    }""", {"cx": cx, "cy": cy})
    await page.evaluate("""arg => {
      const p = [
        { id: 1, x: arg.cx - 80, y: arg.cy },
        { id: 2, x: arg.cx + 80, y: arg.cy },
      ];
      window.__shareTouch('touchmove', p, p);
    }""", {"cx": cx, "cy": cy})
    pinched = await page.evaluate("() => window.__readShareTransform()")
    assert abs(pinched["scale"] - 2) < 0.01 and abs(pinched["tx"]) < 1, pinched
    assert abs(pinched["ty"]) < 1, pinched
    assert abs(pinched["zoomScale"] - 2) < 0.01, pinched
    assert pinched["transition"] == "0s", "pinch must not ease: %r" % (pinched,)

    # 两指中点往右移 30px：倍率不变，画面跟着中点平移 30px。
    # Moving both fingers 30px right keeps the distance and shifts the picture by 30px.
    await page.evaluate("""arg => {
      const p = [
        { id: 1, x: arg.cx - 50, y: arg.cy },
        { id: 2, x: arg.cx + 110, y: arg.cy },
      ];
      window.__shareTouch('touchmove', p, p);
    }""", {"cx": cx, "cy": cy})
    shifted = await page.evaluate("() => window.__readShareTransform()")
    assert abs(shifted["scale"] - 2) < 0.01, shifted
    assert abs(shifted["tx"] - 30) <= 1 and abs(shifted["ty"]) < 1, shifted

    # 双指抬起结束捏合；之后单指拖动继续平移。
    # Lift both fingers to end the pinch; a one-finger drag then keeps panning.
    await page.evaluate("""arg => {
      const p = [
        { id: 1, x: arg.cx - 50, y: arg.cy },
        { id: 2, x: arg.cx + 110, y: arg.cy },
      ];
      window.__shareTouch('touchend', [], p);
    }""", {"cx": cx, "cy": cy})
    await page.evaluate("""arg => {
      const p = [{ id: 3, x: arg.cx, y: arg.cy }];
      window.__shareTouch('touchstart', p, p);
      const moved = [{ id: 3, x: arg.cx + 30, y: arg.cy + 15 }];
      window.__shareTouch('touchmove', moved, moved);
      window.__shareTouch('touchend', [], moved);
    }""", {"cx": cx, "cy": cy})
    dragged = await page.evaluate("() => window.__readShareTransform()")
    assert abs(dragged["scale"] - 2) < 0.01, dragged
    assert abs(dragged["tx"] - 60) <= 1 and abs(dragged["ty"] - 15) <= 1, dragged

    # 钉住 Member 把 Share 送进底条，触屏缩放后续仍在；单指拖动后的合成点击
    # 被吃掉，Pinned 不被改回 Share。
    # Pin a Member to send Share to the strip; touch zoom carries over. The click following
    # a one-finger drag is swallowed and the pin stays on the Member.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    # 2 倍下 16:9 画面在 200×112 的底条里比格子宽，新横向边界约 (398-200)/2：进入
    # 底条后原平移 60px / 15px 仍在新边界内，保持不变。
    # At 2x the 16:9 picture is wider than the 200x112 strip box, so the new horizontal
    # bound is about (398-200)/2: the existing 60px / 15px pan stays inside it after
    # entering the strip.
    in_strip = await page.evaluate("() => window.__readShareTransform()")
    strip_bounds = await page.evaluate("() => window.__readShareBounds()")
    assert abs(in_strip["scale"] - 2) < 0.01, in_strip
    assert strip_bounds["maxX"] > 60 and strip_bounds["maxY"] > 15, strip_bounds
    assert abs(in_strip["tx"] - 60) <= 1 and abs(in_strip["ty"] - 15) <= 1, in_strip
    strip_box = await page.evaluate("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return { left: r.left, top: r.top, width: r.width, height: r.height };
    }""")
    tx0 = strip_box["left"] + strip_box["width"] / 2
    ty0 = strip_box["top"] + strip_box["height"] / 2
    await page.evaluate("""arg => {
      const start = [{ id: 5, x: arg.x, y: arg.y }];
      const moved = [{ id: 5, x: arg.x + 20, y: arg.y + 10 }];
      window.__shareTouch('touchstart', start, start);
      window.__shareTouch('touchmove', moved, moved);
      window.__shareTouch('touchend', [], moved);
      document.querySelector('.tile[data-mid="share"]').click();
    }""", {"x": tx0, "y": ty0})
    after_drag_click = await page.evaluate("() => window.__readShareTransform()")
    assert abs(after_drag_click["tx"] - 80) <= 1 and abs(after_drag_click["ty"] - 25) <= 1, \
        after_drag_click
    assert after_drag_click["pinned"] == "101" and after_drag_click["stageIDs"] == ["101"], \
        "touch drag must swallow the following click: %r" % (after_drag_click,)

    # 双击 tap：已放大时复位到 1 倍。
    # Double tap while zoomed resets to 1x.
    tap_x = strip_box["left"] + strip_box["width"] * 0.4
    tap_y = strip_box["top"] + strip_box["height"] * 0.4
    await page.evaluate("arg => window.__shareDoubleTap(arg.x, arg.y)",
                        {"x": tap_x, "y": tap_y})
    await page.wait_for_function(
        """() => {
          const t = window.__readShareTransform();
          return t.raw === 'none' && t.scale === 1 && t.zoomScale === 1;
        }""", timeout=5000)
    reset_by_tap = await page.evaluate("() => window.__readShareTransform()")
    assert reset_by_tap["raw"] == "none" and reset_by_tap["scale"] == 1, reset_by_tap
    assert reset_by_tap["zoomScale"] == 1, reset_by_tap
    assert reset_by_tap["transition"] != "0s", "double tap reset must ease: %r" % (reset_by_tap,)

    # 再双击 tap：在点击处放大 4 倍（点击点在左上四分之一，平移为正）。
    # Double tap again zooms 4x at the tap (top-left quarter means positive translation).
    await page.evaluate("arg => window.__shareDoubleTap(arg.x, arg.y)",
                        {"x": tap_x, "y": tap_y})
    await page.wait_for_function(
        """() => {
          const t = window.__readShareTransform();
          return Math.abs(t.scale - 4) < 0.01 && Math.abs(t.zoomScale - 4) < 0.01;
        }""", timeout=5000)
    zoom_by_tap = await page.evaluate("() => window.__readShareTransform()")
    assert abs(zoom_by_tap["scale"] - 4) < 0.01, zoom_by_tap
    assert zoom_by_tap["tx"] > 0 and zoom_by_tap["ty"] > 0, zoom_by_tap
    assert abs(zoom_by_tap["zoomScale"] - 4) < 0.01, zoom_by_tap

    # 悬浮层上的触摸捏合不触发缩放。
    # A touch pinch starting on the hover overlay does not trigger zoom.
    await page.evaluate("""() => {
      const point = document.getElementById('share-overlay');
      const r = point.getBoundingClientRect();
      const cx = r.left + r.width / 2, cy = r.top + r.height / 2;
      window.__shareTouch('touchstart', [
        { id: 11, x: cx - 10, y: cy }, { id: 12, x: cx + 10, y: cy },
      ], null, '#share-overlay');
      window.__shareTouch('touchmove', [
        { id: 11, x: cx - 80, y: cy }, { id: 12, x: cx + 80, y: cy },
      ], null, '#share-overlay');
      window.__shareTouch('touchend', [], null, '#share-overlay');
    }""")
    after_overlay = await page.evaluate("() => window.__readShareTransform()")
    assert abs(after_overlay["scale"] - 4) < 0.01 and \
        abs(after_overlay["tx"] - zoom_by_tap["tx"]) < 0.01, after_overlay
    print("ok touch pinch, drag, double tap and overlay rejection", flush=True)


async def test_share_fullscreen_relayout_and_error_event_fallback(page, stack):
    """旧接口异步 fullscreenerror 回退网页全屏；真全屏期间重排不把共享节点移出全屏。

    无 Promise 的标准与厂商前缀全屏请求靠 fullscreenerror 事件告知失败，同样退回网页
    全屏。真全屏期间 resize、seat_update 与重排保持共享格在位并挂载；假 Fullscreen API
    在节点被移出或重新挂载时会退出全屏，所以任何退出都会被这条用例抓住。

    Promise-less prefixed and standard fullscreen requests that fail with the fullscreenerror
    event fall back to page fullscreen. While real fullscreen is active, resize, seat_update
    and re-layout keep the share tile in place and mounted; the fake Fullscreen API exits
    when the fullscreen element is removed or re-appended, so an exit would be caught here.
    """
    await install_fake_fullscreen(page)
    user = USER_ID + "-share-fs-life"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-fs-life")
    await await_first_layout(page)
    await show_remote_share(page, "alice")

    # 只有厂商前缀接口、没有 Promise：异步派发 webkitfullscreenerror 也要退回网页全屏。
    # Vendor-prefixed request without a Promise: an async webkitfullscreenerror falls back
    # to page fullscreen too.
    await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      Element.prototype.requestFullscreen = undefined;
      document.exitFullscreen = undefined;
      f.mode = 'error-event';
      f.el = null;
      f.vendorEl = null;
    }""")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        """() => {
          const f = window.__fakeFullscreen;
          const s = window.__webroomTestShare();
          return f.requests.length === 1 && f.requests[0].vendor === true &&
            s.zoom === true && s.fullscreen === false &&
            s.overlay.fullscreenText === '退出全屏' &&
            s.overlay.fullscreenPressed === 'true' &&
            document.getElementById('meeting-screen').classList.contains('share-zoom') &&
            getComputedStyle(document.querySelector('.meeting-top')).display === 'none' &&
            getComputedStyle(document.querySelector('.meeting-dock')).display === 'none';
        }""", timeout=5000)

    # 同一按钮退出网页全屏，回到初始状态。
    # The same button leaves page fullscreen and returns to the initial state.
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          return s.zoom === false && s.overlay.fullscreenText === '全屏' &&
            !document.getElementById('meeting-screen').classList.contains('share-zoom');
        }""", timeout=5000)

    # 标准无 Promise 接口派发标准 fullscreenerror 同样回退。
    # A promise-less standard request dispatching the standard fullscreenerror also falls
    # back to page fullscreen.
    await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      Element.prototype.requestFullscreen = f.api.requestFullscreen;
      document.exitFullscreen = f.api.exitFullscreen;
      f.mode = 'error-event';
    }""")
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        """() => {
          const f = window.__fakeFullscreen;
          const s = window.__webroomTestShare();
          return f.requests.length === 2 && f.requests[1].vendor === false &&
            s.zoom === true && s.fullscreen === false &&
            s.overlay.fullscreenText === '退出全屏' &&
            getComputedStyle(document.querySelector('.meeting-top')).display === 'none' &&
            getComputedStyle(document.querySelector('.meeting-dock')).display === 'none';
        }""", timeout=5000)
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => window.__webroomTestShare().zoom === false", timeout=5000)

    # 恢复标准接口：进入真全屏后触发 resize、seat_update 与切 Pin 重排，节点不被搬动、
    # 不派发退出，按钮与布局状态保持同步。
    # Restore the standard API: after entering real fullscreen, resize, seat_update and a
    # pin relayout keep the node mounted and do not dispatch an exit; the button and layout
    # state stay in sync.
    await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      f.mode = 'ok';
      f.el = null;
      f.vendorEl = null;
    }""")
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [
        { seat_id: '101', user_id: 'alice', resolved: true },
        { seat_id: '102', user_id: 'bob', resolved: true },
      ],
      host_user_id: 'alice',
      share_user_id: 'alice',
      share_resolved: true,
    })""")
    await page.wait_for_function(
        "() => window.__webroomTestView().stripIDs.includes('102')", timeout=5000)
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        """() => {
          const f = window.__fakeFullscreen;
          const s = window.__webroomTestShare();
          return f.requests.length === 3 && s.fullscreen === true;
        }""", timeout=5000)

    await page.evaluate("() => window.dispatchEvent(new Event('resize'))")
    await page.wait_for_timeout(40)
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [
        { seat_id: '101', user_id: 'alice', resolved: true },
        { seat_id: '102', user_id: 'bob', resolved: true },
      ],
      host_user_id: 'alice',
      share_user_id: 'alice',
      share_resolved: true,
    })""")
    await page.wait_for_timeout(40)
    assert await page.evaluate("() => window.__webroomTestClickTile('102')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().pinned === '102'", timeout=5000)
    await page.wait_for_timeout(40)
    held = await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      const tile = document.querySelector('.tile[data-mid="share"]');
      const s = window.__webroomTestShare();
      const v = window.__webroomTestView();
      return {
        fullscreen: s.fullscreen,
        sameEl: f.el === tile,
        domExits: f.domExits.slice(),
        exits: f.exits.length,
        button: s.overlay.fullscreenText,
        pressed: s.overlay.fullscreenPressed,
        zoom: s.zoom,
        classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
        pinned: v.pinned,
        shareInDom: !!tile && tile.isConnected,
        stageHidden: v.stageViewHidden,
        gridHidden: v.gridHidden,
      };
    }""")
    assert held["fullscreen"] is True and held["sameEl"] is True, held
    assert held["domExits"] == [] and held["exits"] == 0, held
    assert held["button"] == "退出全屏" and held["pressed"] == "true", held
    assert held["zoom"] is False and held["classOn"] is False, held
    assert held["pinned"] == "102" and held["shareInDom"] is True, held
    assert held["stageHidden"] is False and held["gridHidden"] is True, held

    # 退出真全屏后按当前 Pin 恢复视图：102 留在大窗，Share 进底条。
    # Leaving real fullscreen restores the current pinned view: 102 stays on stage and
    # Share moves to the strip.
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        """() => {
          const f = window.__fakeFullscreen;
          const s = window.__webroomTestShare();
          const v = window.__webroomTestView();
          return s.fullscreen === false && f.exits.length === 1 &&
            v.pinned === '102' && v.stageIDs.length === 1 &&
            v.stageIDs[0] === '102' && v.stripIDs.includes('share');
        }""", timeout=5000)
    print("ok fullscreen survives relayout and falls back on async error events", flush=True)


async def test_share_zoom_bounds_follow_contain_picture_and_reclamp(page, stack):
    """平移边界按 object-fit: contain 后的实际画面尺寸算，布局与窗口尺寸变化后重钳。

    大窗已按画面自身比例收缩：竖屏共享的大窗盒子就是竖屏比例，contain 之后画面恰好
    填满盒子，4 倍的横向边界不再是 0。已有平移在共享缩进底条或窗口缩放时重新钳制；
    计算样式里的 transform 与状态一致，画面不会离开可视区。

    The big window already shrinks to the picture's own ratio: a portrait
    share's stage box is portrait itself, the contained picture fills the box,
    and the 4x horizontal bound is no longer zero. An existing pan is
    re-clamped when the share shrinks into the strip or the window resizes; the
    transform matrix agrees with the stored state and the picture never leaves
    the visible area.
    """
    user = USER_ID + "-share-bounds"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-bounds")
    await await_first_layout(page)
    await show_remote_share(page, "alice", video_width=180, video_height=320)
    await install_share_transform_reader(page)
    await page.wait_for_function(
        """() => {
          const video = document.querySelector('.tile[data-mid="share"] video');
          return !!(video && video.videoWidth === 180 && video.videoHeight === 320);
        }""", timeout=5000)

    start = await page.evaluate("() => window.__readShareTransform()")
    # 大窗收缩成画面自身比例：竖屏共享的盒子是 246×438，不再是有留白的宽盒子。
    # The big window shrinks to the picture's own ratio: a portrait share's box
    # is 246x438, no longer a wide box with letterboxing.
    assert abs(start["width"] - 246) <= 1 and abs(start["height"] - 438) <= 1, start
    cx = start["left"] + start["width"] / 2
    cy = start["top"] + start["height"] / 2
    await page.mouse.dblclick(cx, cy)
    await page.wait_for_function(
        "() => Math.abs(window.__readShareTransform().scale - 4) < 0.01", timeout=5000)
    stage_bounds = await page.evaluate("() => window.__readShareBounds()")
    # contain 之后画面恰好填满盒子的宽度，不再有 10px 以上的横向留白。
    # After contain the picture fills the box's width; there is no longer a
    # 10px-plus horizontal letterbox.
    assert stage_bounds["contentWidth"] >= stage_bounds["width"] - 1, stage_bounds

    # 拖到窗口角点：4 倍的横向边界约 ±366px，一次拖拽正好到达。
    # Drag to the window corner: the 4x horizontal bound is about ±366px, and
    # one drag reaches it.
    await page.mouse.move(cx, cy)
    await page.mouse.down()
    await page.mouse.move(2, 2, steps=4)
    await page.mouse.up()
    await page.wait_for_timeout(60)
    dragged = await page.evaluate("() => window.__readShareTransform()")
    assert abs(dragged["scale"] - 4) < 0.01, dragged
    assert abs(dragged["tx"] - dragged["zoomX"]) < 0.5, dragged
    assert abs(dragged["ty"] - dragged["zoomY"]) < 0.5, dragged
    assert abs(dragged["zoomX"]) <= stage_bounds["maxX"] + 1.5, (dragged, stage_bounds)
    assert abs(dragged["zoomY"]) <= stage_bounds["maxY"] + 1.5, (dragged, stage_bounds)
    assert abs(dragged["zoomX"] + stage_bounds["maxX"]) <= 3, (dragged, stage_bounds)

    # 换成 16:9 共享画面：盒子跟着收缩成 778×438；从右下角往左上拖到窗口角点，
    # 平移真实移动且停在新边界内（新边界约 ±1164px，一次拖拽走不完），随后缩进
    # 200×112 底条时旧平移量必须被重新钳进更小的边界，画面不会完全出可视区。
    # Switch to a 16:9 share picture: the box shrinks along to 778x438; drag from
    # the bottom-right corner to the window corner — the pan really moves and
    # stays inside the new (about ±1164px, more than one drag can cover) bounds —
    # then shrink into the 200x112 strip so the old pan is re-clamped to the
    # smaller bounds and the picture cannot leave the visible area.
    await page.evaluate("""() => {
      const mids = window.__webroomTestLayout().layout.mids.filter(m => m.kind === 'share');
      const videoMid = (mids.find(m => m.type === 'video') || {}).mid;
      const canvas = document.createElement('canvas');
      canvas.width = 320; canvas.height = 180;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = '#246'; ctx.fillRect(0, 0, 320, 180);
      window.__shareWideStream = canvas.captureStream(5);
      window.__webroomTestRemoteStream(videoMid, window.__shareWideStream);
    }""")
    await page.wait_for_function(
        """() => {
          const video = document.querySelector('.tile[data-mid="share"] video');
          return !!(video && video.videoWidth === 320 && video.videoHeight === 180);
        }""", timeout=5000)
    await page.wait_for_function("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return Math.abs(r.width - 778) <= 1 && Math.abs(r.height - 438) <= 1;
    }""", timeout=5000)
    wide_stage_box = await page.evaluate("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return { left: r.left, top: r.top, width: r.width, height: r.height };
    }""")
    await page.mouse.move(
        wide_stage_box["left"] + wide_stage_box["width"] - 10,
        wide_stage_box["top"] + wide_stage_box["height"] - 10)
    await page.mouse.down()
    await page.mouse.move(2, 2, steps=4)
    await page.mouse.up()
    await page.wait_for_timeout(60)
    wide_stage = await page.evaluate("() => window.__readShareBounds()")
    dragged_wide = await page.evaluate("() => window.__readShareTransform()")
    assert wide_stage["maxX"] > 100, wide_stage
    assert dragged_wide["zoomX"] < -100 and dragged_wide["zoomY"] < -100, \
        "the drag must actually pan the shrunk stage box: %r" % (dragged_wide,)
    assert abs(dragged_wide["zoomX"]) <= wide_stage["maxX"] + 1.5, (dragged_wide, wide_stage)
    assert abs(dragged_wide["zoomY"]) <= wide_stage["maxY"] + 1.5, (dragged_wide, wide_stage)

    # 把成员钉上大窗：Share 缩进 200×112 底条，旧平移量被重新钳进新边界。
    # Pin a member: Share shrinks into the 200x112 strip and the old pan is re-clamped to
    # the new bounds.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    await page.wait_for_function(
        """() => {
          const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
          return Math.abs(r.width - 200) <= 1 && Math.abs(r.height - 112) <= 1;
        }""", timeout=5000)
    strip_bounds = await page.evaluate("() => window.__readShareBounds()")
    shrunk = await page.evaluate("() => window.__readShareTransform()")
    assert abs(shrunk["scale"] - 4) < 0.01, shrunk
    assert strip_bounds["maxX"] < wide_stage["maxX"], (strip_bounds, wide_stage)
    assert abs(shrunk["zoomX"]) <= strip_bounds["maxX"] + 1.5, (shrunk, strip_bounds)
    assert abs(shrunk["zoomY"]) <= strip_bounds["maxY"] + 1.5, (shrunk, strip_bounds)
    assert abs(shrunk["tx"] - shrunk["zoomX"]) < 0.5, shrunk
    assert abs(shrunk["ty"] - shrunk["zoomY"]) < 0.5, shrunk

    # 回大窗、再拖到边界，然后缩小窗口：窗口尺寸变化也重新钳住旧平移量。
    # Back to the stage, drag to the bound, then shrink the window: a size change also
    # re-clamps the existing pan.
    assert await page.evaluate("() => window.__webroomTestClickTile('share')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === 'share'", timeout=5000)
    stage_box = await page.evaluate("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return { left: r.left, top: r.top, width: r.width, height: r.height };
    }""")
    await page.mouse.move(
        stage_box["left"] + stage_box["width"] - 10,
        stage_box["top"] + stage_box["height"] - 10)
    await page.mouse.down()
    await page.mouse.move(2, 2, steps=4)
    await page.mouse.up()
    await page.wait_for_timeout(60)
    before_resize = await page.evaluate("() => window.__readShareBounds()")
    await page.set_viewport_size({"width": 960, "height": 600})
    await page.wait_for_function(
        """w => {
          const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
          return r.width < w - 10;
        }""", arg=stage_box["width"], timeout=5000)
    await page.wait_for_timeout(60)
    after_bounds = await page.evaluate("() => window.__readShareBounds()")
    after_resize = await page.evaluate("() => window.__readShareTransform()")
    assert after_bounds["maxX"] < before_resize["maxX"], (after_bounds, before_resize)
    assert abs(after_resize["zoomX"]) <= after_bounds["maxX"] + 1.5, (after_resize, after_bounds)
    assert abs(after_resize["zoomY"]) <= after_bounds["maxY"] + 1.5, (after_resize, after_bounds)
    assert abs(after_resize["scale"] - 4) < 0.01, after_resize
    print("ok share zoom bounds follow the contained picture and reclamp on resize", flush=True)


async def test_share_touch_real_order_and_click_suppression(page, stack):
    """真实触屏事件顺序下双 tap 只切换一次；拖拽只吞紧随点击，不吞后续独立点击。

    真实 Chromium 触摸顺序会在 touch 事件前后夹 pointer 事件，并补发兼容 click/dblclick；
    双 tap 在点击处放大 4 倍、再双 tap 复位，不被兼容 dblclick 再翻一次，单 tap 仍走
    窗格点击规则。触屏拖动没有合成 click 时，随后的独立 tap 不会被残留标记吞掉，而
    拖拽后立刻的那次点击仍被吃掉。

    Real Chromium touch order interleaves pointer events with touch events and adds
    compatibility click/dblclick events. One double tap zooms 4x at the tap point and the
    next resets it without the compatibility dblclick toggling again; a single tap still
    follows the tile click rule. A touch drag that synthesizes no click does not swallow a
    later independent tap, while the click right after the drag is still swallowed.
    """
    user = USER_ID + "-share-touch-order"
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-touch-order")
    await await_first_layout(page)
    await show_remote_share(page, "alice")
    await install_share_transform_reader(page)
    await install_share_touch_helpers(page)

    start = await page.evaluate("() => window.__readShareTransform()")
    tap_x = start["left"] + start["width"] * 0.3
    tap_y = start["top"] + start["height"] * 0.3

    # 真实顺序双 tap（含 pointer 事件与兼容 click/dblclick）：只放大一次到 4 倍。
    # Real-order double tap (pointer + touch + compatibility click/dblclick): zooms once
    # to 4x at the tap point.
    await page.evaluate(
        "arg => window.__shareRealDoubleTap(arg.x, arg.y)",
        {"x": tap_x, "y": tap_y})
    await page.wait_for_function(
        """() => {
          const t = window.__readShareTransform();
          return Math.abs(t.zoomScale - 4) < 0.01 && Math.abs(t.scale - 4) < 0.01;
        }""", timeout=5000)
    await page.wait_for_timeout(40)
    zoomed = await page.evaluate("() => window.__readShareTransform()")
    assert abs(zoomed["scale"] - 4) < 0.01, zoomed
    assert abs(zoomed["zoomX"] - start["width"] * 0.6) < 3, (zoomed, start)
    assert abs(zoomed["zoomY"] - start["height"] * 0.6) < 3, (zoomed, start)
    assert zoomed["pinned"] == "share" and zoomed["stageIDs"] == ["share"], zoomed

    # 再一组真实顺序双 tap：复位到 1 倍，不被兼容 dblclick 再翻一次。
    # Another real-order double tap resets to 1x; the compatibility dblclick does not
    # flip it again.
    await page.evaluate(
        "arg => window.__shareRealDoubleTap(arg.x, arg.y)",
        {"x": tap_x, "y": tap_y})
    await page.wait_for_function(
        """() => {
          const t = window.__readShareTransform();
          return t.raw === 'none' && t.scale === 1 && t.zoomScale === 1 &&
            t.zoomX === 0 && t.zoomY === 0;
        }""", timeout=5000)
    await page.wait_for_timeout(40)
    reset = await page.evaluate("() => window.__readShareTransform()")
    assert reset["raw"] == "none" and reset["scale"] == 1, reset

    # 单 tap 仍走窗格点击规则：在底条里点 Share 提回大窗。
    # A single tap still follows the tile click rule: tapping Share in the strip
    # promotes it back to the stage.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    strip_box = await page.evaluate("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return { left: r.left, top: r.top, width: r.width, height: r.height };
    }""")
    strip_x = strip_box["left"] + strip_box["width"] * 0.3
    strip_y = strip_box["top"] + strip_box["height"] * 0.3
    await page.evaluate(
        "arg => window.__shareRealTap(arg.x, arg.y)",
        {"x": strip_x, "y": strip_y})
    await page.wait_for_function(
        """() => {
          const v = window.__webroomTestView();
          const t = window.__readShareTransform();
          return v.pinned === 'share' && v.stageIDs.length === 1 &&
            v.stageIDs[0] === 'share' && t.zoomScale === 1 && t.raw === 'none';
        }""", timeout=5000)

    # 把成员钉上大窗送 Share 进底条。合成触屏拖动（不派发 pointerup 与兼容 click，
    # 模拟 touchmove preventDefault 的真实结果）后立刻点击会被吃掉；等过一小段再单 tap
    # Share，不能被残留标记吞掉。
    # Pin a member to send Share to the strip. A synthetic touch drag (no pointerup and no
    # compatibility click, like a real preventDefault-ed touchmove) swallows the immediate
    # click; waiting a little and tapping Share again must work, not be swallowed by a
    # stale marker.
    assert await page.evaluate("() => window.__webroomTestClickTile('101')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs[0] === '101'", timeout=5000)
    strip_box = await page.evaluate("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return { left: r.left, top: r.top, width: r.width, height: r.height };
    }""")
    gx = strip_box["left"] + strip_box["width"] / 2
    gy = strip_box["top"] + strip_box["height"] / 2
    await page.evaluate("""arg => {
      const p0 = [{ id: 9, x: arg.x, y: arg.y }];
      const p1 = [{ id: 9, x: arg.x + 20, y: arg.y + 10 }];
      window.__shareTouch('touchstart', p0, p0);
      window.__shareTouch('touchmove', p1, p1);
      window.__shareTouch('touchend', [], p1);
      document.querySelector('.tile[data-mid="share"]').click();
    }""", {"x": gx, "y": gy})
    dragged = await page.evaluate("() => window.__readShareTransform()")
    assert dragged["pinned"] == "101" and dragged["stageIDs"] == ["101"], dragged
    await page.wait_for_timeout(120)
    await page.evaluate(
        "arg => window.__shareRealTap(arg.x, arg.y)",
        {"x": strip_x, "y": strip_y})
    await page.wait_for_function(
        """() => {
          const v = window.__webroomTestView();
          return v.pinned === 'share' && v.stageIDs.length === 1 &&
            v.stageIDs[0] === 'share';
        }""", timeout=5000)
    print("ok real touch order toggles once and drag swallows only the following click",
          flush=True)


async def test_share_page_fullscreen_toggle_layout_and_exit(page, stack):
    """网页全屏：共享画面铺满整个页面视口，隐藏顶栏、底栏、侧栏与底部小窗；同一按钮
    或 Esc 退出，共享结束/换人退出，退出后恢复之前的侧栏与 Pin。

    Page fullscreen: the share fills the whole page viewport with the top bar, dock,
    sidebar and strip hidden; the same button or Esc exits, share end/switch exits, and
    leaving restores the previous sidebar and pinned view."""
    # 这个用例专门钉网页全屏规则：把真全屏能力拿掉，从菜单选「网页全屏」铺满整个视口。
    # This case pins the page fullscreen rules: without any fullscreen API the menu's
    # 网页全屏 option fills the whole viewport.
    await page.add_init_script("""
      (() => {
        Element.prototype.requestFullscreen = undefined;
        Element.prototype.webkitRequestFullscreen = undefined;
        Element.prototype.webkitRequestFullScreen = undefined;
        Element.prototype.mozRequestFullScreen = undefined;
        Element.prototype.msRequestFullscreen = undefined;
      })();
    """)
    user = USER_ID + "-zoom"
    await join_as(page, stack, user, room_id=ROOM_ID + "-zoom")
    await await_first_layout(page)
    await page.evaluate("() => { window.__webroomTestDisconnect(); }")
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: 'alice',
      share_resolved: true,
    })""")
    await page.wait_for_function(
        "() => { const v = window.__webroomTestView(); return v && v.stageIDs.length === 1 && v.stageIDs[0] === 'share' && v.shareZoom === false; }",
        timeout=5000)

    # 普通观看者：悬浮层可见，只有放大按钮，没有停止/录制。
    viewer = await page.evaluate("() => window.__webroomTestShare()")
    assert viewer["overlay"]["hidden"] is False, viewer
    assert viewer["overlay"]["stopHidden"] is True, viewer
    assert viewer["overlay"]["recordHidden"] is True, viewer
    assert viewer["overlay"]["fullscreenHidden"] is False, viewer
    assert viewer["overlay"]["fullscreenText"] == "全屏", viewer
    assert viewer["overlay"]["fullscreenAria"] == "全屏", viewer
    assert viewer["overlay"]["fullscreenLabel"] == "全屏", viewer
    idle_haspopup = await page.evaluate(
        "() => document.getElementById('share-overlay-fullscreen').getAttribute('aria-haspopup')")
    assert idle_haspopup == "listbox", idle_haspopup

    # 先把本地窗格钉上，退出放大后要回到这个视图，而不是共享大窗。
    assert await page.evaluate("() => window.__webroomTestClickTile('local')") is True
    await page.wait_for_function(
        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'local'",
        timeout=5000)

    await pick_share_fullscreen_mode(page, "page")
    await page.wait_for_function(
        "() => window.__webroomTestView().shareZoom === true && window.__webroomTestView().stageIDs[0] === 'share'",
        timeout=5000)

    zoomed = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      const share = window.__webroomTestShare();
      const sidebar = document.getElementById('sidebar');
      const handle = document.getElementById('btn-sidebar-open');
      const top = document.querySelector('.meeting-top');
      const dock = document.querySelector('.meeting-dock');
      const strip = document.getElementById('strip');
      const tile = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return {
        view: v,
        classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
        sidebarDisplay: getComputedStyle(sidebar).display,
        handleDisplay: getComputedStyle(handle).display,
        topDisplay: getComputedStyle(top).display,
        dockDisplay: getComputedStyle(dock).display,
        stagePadding: getComputedStyle(document.querySelector('.meeting-stage')).padding,
        canvasPaddingBottom:
          getComputedStyle(document.querySelector('.meeting-canvas')).paddingBottom,
        tileWidth: tile.width,
        tileHeight: tile.height,
        viewportWidth: window.innerWidth,
        viewportHeight: window.innerHeight,
        toastDisplay: (function () {
          const toast = document.getElementById('meeting-toast');
          const wasHidden = toast.hidden;
          toast.hidden = false;
          const d = getComputedStyle(toast).display;
          toast.hidden = wasHidden;
          return d;
        })(),
        stripHidden: strip.hidden,
        zoom: share.zoom,
        buttonText: share.overlay.fullscreenText,
        buttonAria: share.overlay.fullscreenAria,
        buttonPressed: share.overlay.fullscreenPressed,
        buttonHaspopup:
          document.getElementById('share-overlay-fullscreen').getAttribute('aria-haspopup'),
        controls: document.querySelector('.tile[data-mid="share"]')
          .querySelectorAll('button, input, select').length,
      };
    }""")
    assert zoomed["view"]["stageIDs"] == ["share"], zoomed
    assert zoomed["view"]["pinned"] == "local", \
        "zoom must not overwrite the saved pin: %r" % (zoomed,)
    assert zoomed["view"]["shareZoom"] is True and zoomed["zoom"] is True, zoomed
    assert zoomed["view"]["gridHidden"] is True and zoomed["view"]["stageViewHidden"] is False, zoomed
    assert zoomed["classOn"] is True, zoomed
    assert zoomed["sidebarDisplay"] == "none" and zoomed["handleDisplay"] == "none", zoomed
    assert zoomed["stripHidden"] is True, zoomed
    assert zoomed["topDisplay"] == "none" and zoomed["dockDisplay"] == "none", zoomed
    assert zoomed["stagePadding"] == "0px" and zoomed["canvasPaddingBottom"] == "0px", zoomed
    assert abs(zoomed["tileWidth"] - zoomed["viewportWidth"]) <= 1, zoomed
    assert abs(zoomed["tileHeight"] - zoomed["viewportHeight"]) <= 1, zoomed
    assert zoomed["toastDisplay"] != "none", zoomed
    assert zoomed["buttonText"] == "退出全屏" and zoomed["buttonAria"] == "退出全屏", zoomed
    assert zoomed["buttonPressed"] == "true", zoomed
    assert zoomed["buttonHaspopup"] is None, zoomed
    # 停/录/静音/分辨率/全屏五个按钮，加画质菜单与全屏菜单的隐藏 select；观看者只见
    # 全屏，其余 hidden 但仍在清单里。
    # Five buttons (stop, record, mute, resolution, fullscreen) plus the hidden selects
    # of the quality menu and the fullscreen menu; a viewer sees only fullscreen, the
    # rest stay hidden but remain in the inventory.
    assert zoomed["controls"] == 7, zoomed

    # 放大期间点击窗格不改写保存的 Pin。
    # A tile click during zoom does not edit the saved pin.
    assert await page.evaluate("() => window.__webroomTestClickTile('share')") is True
    clicked_view = await page.evaluate("() => window.__webroomTestView()")
    assert clicked_view["pinned"] == "local" and clicked_view["stageIDs"] == ["share"], clicked_view

    # 同一按钮再点一次退出，并按原来的本地 Pin 恢复视图。
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => window.__webroomTestView().shareZoom === false && window.__webroomTestView().stageIDs[0] === 'local'",
        timeout=5000)
    restored = await page.evaluate("""() => {
      const v = window.__webroomTestView();
      const share = window.__webroomTestShare();
      const handle = document.getElementById('btn-sidebar-open');
      return {
        view: v,
        classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
        stripHidden: document.getElementById('strip').hidden,
        handleHidden: handle.hidden,
        handleDisplay: getComputedStyle(handle).display,
        topDisplay: getComputedStyle(document.querySelector('.meeting-top')).display,
        dockDisplay: getComputedStyle(document.querySelector('.meeting-dock')).display,
        buttonText: share.overlay.fullscreenText,
        buttonPressed: share.overlay.fullscreenPressed,
        buttonHaspopup:
          document.getElementById('share-overlay-fullscreen').getAttribute('aria-haspopup'),
      };
    }""")
    assert restored["view"]["pinned"] == "local", restored
    assert restored["view"]["stageIDs"] == ["local"], restored
    assert restored["view"]["shareZoom"] is False and restored["classOn"] is False, restored
    assert restored["stripHidden"] is False, restored
    assert restored["handleHidden"] is False and restored["handleDisplay"] != "none", restored
    assert restored["topDisplay"] != "none" and restored["dockDisplay"] != "none", restored
    assert restored["buttonText"] == "全屏" and restored["buttonPressed"] == "false", restored
    assert restored["buttonHaspopup"] == "listbox", restored

    # 展开的侧栏进入放大时一起隐藏；放大期间藏起来的聊天不能吞掉未读，Esc 退出后
    # 原样恢复展开与聊天页签。
    # An expanded sidebar hides during zoom; a chat hidden by zoom must not swallow
    # unread; Esc restores both the expanded column and the chat tab.
    await open_sidebar(page)
    await page.click("#tab-chat")
    assert (await chat_state(page))["tab"] == "chat"
    await pick_share_fullscreen_mode(page, "page")
    await page.wait_for_function("() => window.__webroomTestView().shareZoom === true")
    hidden = await page.evaluate(
        "() => getComputedStyle(document.getElementById('sidebar')).display")
    assert hidden == "none", hidden
    await page.evaluate(
        "() => window.__webroomTestReceiveChat({kind:'chat', from:'alice', text:'during zoom'})")
    during_zoom = await page.evaluate("""() => ({
      chat: window.__webroomTestChat(),
      sidebarDisplay: getComputedStyle(document.getElementById('sidebar')).display,
    })""")
    assert during_zoom["chat"]["tab"] == "people", during_zoom
    assert during_zoom["chat"]["unread"] is True, \
        "a hidden chat during zoom must keep unread: %r" % (during_zoom,)
    assert during_zoom["chat"]["title"].startswith("● "), during_zoom
    assert during_zoom["chat"]["tabDotHidden"] is False, during_zoom
    assert during_zoom["sidebarDisplay"] == "none", during_zoom
    await page.keyboard.press("Escape")
    await page.wait_for_function("() => window.__webroomTestView().shareZoom === false")
    expanded_back = await page.evaluate("""() => ({
      sidebarDisplay: getComputedStyle(document.getElementById('sidebar')).display,
      handleHidden: document.getElementById('btn-sidebar-open').hidden,
    })""")
    assert expanded_back["sidebarDisplay"] != "none", expanded_back
    assert expanded_back["handleHidden"] is True, expanded_back
    restored_chat = await chat_state(page)
    assert restored_chat["tab"] == "chat" and restored_chat["panelOpen"] is True, restored_chat
    await page.click("#btn-sidebar-close")
    await page.wait_for_function(
        "() => document.getElementById('sidebar').classList.contains('collapsed')")

    # 共享者换成别人时自动退出放大。
    await pick_share_fullscreen_mode(page, "page")
    await page.wait_for_function("() => window.__webroomTestView().shareZoom === true")
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: 'bob',
      share_resolved: true,
    })""")
    await page.wait_for_function(
        "() => window.__webroomTestShare().owner === 'bob' && window.__webroomTestView().shareZoom === false",
        timeout=5000)
    switched = await page.evaluate("""() => ({
      zoom: window.__webroomTestShare().zoom,
      classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
    })""")
    assert switched["zoom"] is False and switched["classOn"] is False, switched

    # 共享结束自动退出放大并清掉样式类。
    await pick_share_fullscreen_mode(page, "page")
    await page.wait_for_function("() => window.__webroomTestView().shareZoom === true")
    await page.evaluate("""u => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: '',
      share_resolved: false,
    })""", user)
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && !window.__webroomTestView().shareZoom",
        timeout=5000)
    ended = await page.evaluate("""() => ({
      zoom: window.__webroomTestShare() ? window.__webroomTestShare().zoom : null,
      classOn: document.getElementById('meeting-screen').classList.contains('share-zoom'),
      handleDisplay: getComputedStyle(document.getElementById('btn-sidebar-open')).display,
    })""")
    assert ended["zoom"] is False and ended["classOn"] is False, ended
    assert ended["handleDisplay"] != "none", ended
    print("ok page fullscreen fills the viewport, restores the view and exits on Esc/share end",
          flush=True)


async def test_share_fullscreen_fill_and_target_survive_the_stage_shrink(page, stack):
    """大窗收缩之后，网页全屏仍铺满视口，真全屏请求仍落在共享格上。

    共享大窗已按 16:9 画面收缩成 778×438（1280×720 视口）时进网页全屏：收缩尺寸不得
    被带进去，共享格铺满整个视口；退出后收缩恢复。真全屏的请求对象仍是共享格，退出后
    收缩同样恢复。

    With the share stage shrunk to the picture's ratio (778x438 at 1280x720),
    entering page fullscreen must not carry the shrink in: the share tile fills
    the whole viewport, and leaving restores the shrink. The true-fullscreen
    request still targets the share tile, and leaving restores the shrink too.
    """
    await install_fake_fullscreen(page)
    user = USER_ID + "-fs-fill"
    await join_as(page, stack, user, room_id=ROOM_ID + "-fs-fill")
    await await_first_layout(page)
    await show_remote_share(page, "alice", video_width=320, video_height=180)
    await page.wait_for_function(
        """() => {
          const v = document.querySelector('.tile[data-mid="share"] video');
          return !!(v && v.videoWidth === 320 && v.videoHeight === 180);
        }""", timeout=5000)

    # 大窗先按 16:9 画面收缩成 778×438，后续两种全屏都要在这个前提下量。
    # The stage first shrinks to the 16:9 picture into 778x438; both fullscreen
    # modes are measured against that starting point.
    await page.wait_for_function("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return Math.abs(r.width - 778) <= 1 && Math.abs(r.height - 438) <= 1;
    }""", timeout=5000)

    # 网页全屏：共享格铺满整个视口，收缩尺寸没有跟进来。
    # Page fullscreen: the share tile fills the whole viewport; the shrink did
    # not carry in.
    await pick_share_fullscreen_mode(page, "page")
    await page.wait_for_function(
        "() => window.__webroomTestView().shareZoom === true", timeout=5000)
    zoomed = await page.evaluate("""() => {
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return { w: r.width, h: r.height, vw: window.innerWidth, vh: window.innerHeight };
    }""")
    assert abs(zoomed["w"] - zoomed["vw"]) <= 1, zoomed
    assert abs(zoomed["h"] - zoomed["vh"]) <= 1, zoomed

    # 退出网页全屏：收缩尺寸恢复。
    # Leaving page fullscreen restores the shrink.
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function("""() => {
      const v = window.__webroomTestView();
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return v.shareZoom === false &&
        Math.abs(r.width - 778) <= 1 && Math.abs(r.height - 438) <= 1;
    }""", timeout=5000)

    # 真全屏：请求对象仍是共享格；退出后收缩恢复。
    # True fullscreen: the request still targets the share tile; leaving
    # restores the shrink.
    await pick_share_fullscreen_mode(page, "browser")
    await page.wait_for_function(
        "() => window.__webroomTestShare().fullscreen === true", timeout=5000)
    entered = await page.evaluate("""() => {
      const f = window.__fakeFullscreen;
      return {
        requestOnTile: f.requests.length === 1 &&
          f.requests[0].element === document.querySelector('.tile[data-mid="share"]'),
        vendor: f.requests[0].vendor,
      };
    }""")
    assert entered["requestOnTile"] is True, entered
    assert entered["vendor"] is False, entered
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function("""() => {
      const s = window.__webroomTestShare();
      const r = document.querySelector('.tile[data-mid="share"]').getBoundingClientRect();
      return s.fullscreen === false &&
        Math.abs(r.width - 778) <= 1 && Math.abs(r.height - 438) <= 1;
    }""", timeout=5000)
    print("ok fullscreen fill and target survive the stage shrink", flush=True)


async def test_share_overlay_self_host_hover_focus_and_stop(page, stack):
    """The share controls live inside the shared picture, shown on hover/focus.

    No block sits in the participants pane. The sharer/Host sees 停止共享 in a hover
    overlay over the share tile; the Host also sees 录制共享/停止录制 and 录制中; no
    duplicate who/status text is painted there. Clicking the overlay never pins the
    tile, and Enter on the focused stop button ends the share.
    """
    user = USER_ID + "-sh-panel"
    room = ROOM_ID + "-share-overlay"
    await install_fake_display(page, mode="ok", with_audio=True)
    await join_as(page, stack, user, room_id=room)
    await await_first_layout(page)

    before = await page.evaluate("""() => {
      const pane = document.getElementById('pane-people');
      return {
        panel: document.getElementById('share-panel'),
        overlay: document.getElementById('share-overlay'),
        paneKids: Array.from(pane.children).map(el => el.id),
        blockText: pane.textContent,
      };
    }""")
    assert before["panel"] is None and before["overlay"] is None, before
    assert before["paneKids"] == ["people-list"], before
    assert "屏幕共享" not in before["blockText"], before

    await page.click("#btn-share")
    await page.wait_for_function(
        """u => { const s = window.__webroomTestShare();
          return s && s.localActive && s.hasTile && s.serverUserID === u; }""",
        arg=user, timeout=10000)
    # 等共享开始真正发到服务端后再停掉推送，避免 send 竞态把刚开始的共享关掉。
    # Stop server pushes only after the start reached the server, so a send race cannot
    # tear down the share that just began.
    await page.evaluate("() => window.__webroomTestDisconnect()")
    seats = await page.evaluate("""() => [...document.querySelectorAll('.tile[data-seat-id]')].map(el => ({
      seat_id: el.dataset.seatId,
      user_id: (el.querySelector('.tile-name') || {}).textContent || '',
      resolved: true,
    }))""")
    await page.evaluate(
        """arg => window.__webroomTestSeatUpdate({
          seats: arg.seats, share_user_id: arg.user, share_resolved: false,
        })""",
        {"seats": seats, "user": user})

    connecting = await page.evaluate("""() => {
      const pane = document.getElementById('pane-people');
      const tile = document.querySelector('.tile[data-mid="share"]');
      const overlay = document.getElementById('share-overlay');
      const stop = document.getElementById('share-overlay-stop');
      const rec = document.getElementById('share-overlay-record');
      const s = window.__webroomTestShare();
      const ocs = getComputedStyle(overlay);
      const scs = getComputedStyle(stop);
      const rcs = getComputedStyle(rec);
      return {
        insidePane: pane.contains(overlay),
        insideTile: !!tile && tile.contains(overlay),
        overlayHidden: overlay.hidden,
        opacity: ocs.opacity,
        pointerEvents: ocs.pointerEvents,
        overlayStyle: {
          position: ocs.position,
          bottom: ocs.bottom,
          flexDirection: ocs.flexDirection,
          gap: ocs.gap,
          padding: ocs.padding,
          borderRadius: ocs.borderRadius,
          backgroundColor: ocs.backgroundColor,
        },
        buttonStyle: {
          stop: {
            height: scs.height,
            padding: scs.padding,
            borderRadius: scs.borderRadius,
            backgroundColor: scs.backgroundColor,
            color: scs.color,
            fontSize: scs.fontSize,
          },
          record: {
            height: rcs.height,
            padding: rcs.padding,
            borderRadius: rcs.borderRadius,
            backgroundColor: rcs.backgroundColor,
            color: rcs.color,
            fontSize: rcs.fontSize,
          },
        },
        overlayText: overlay.textContent,
        stopHidden: stop.hidden,
        stopText: stop.textContent.trim(),
        stopAria: stop.getAttribute('aria-label'),
        stopTitle: stop.title,
        stopRailText: !!stop.querySelector('.rail-text'),
        stopIconSize: {
          width: stop.querySelector('svg') ? stop.querySelector('svg').getAttribute('width') : null,
          height: stop.querySelector('svg') ? stop.querySelector('svg').getAttribute('height') : null,
        },
        recordHidden: rec.hidden,
        recordText: rec.textContent.trim(),
        recordRailText: !!rec.querySelector('.rail-text'),
        recordDisabled: rec.disabled,
        overlay: s.overlay,
      };
    }""")
    assert connecting["insidePane"] is False, connecting
    assert connecting["insideTile"] is True, connecting
    assert connecting["overlayHidden"] is False, connecting
    assert connecting["opacity"] == "0" and connecting["pointerEvents"] == "none", \
        "the overlay stays hidden until hover or focus: %r" % (connecting,)
    assert connecting["overlayStyle"] == {
        "position": "absolute",
        "bottom": "44px",
        "flexDirection": "row",
        "gap": "6px",
        "padding": "4px",
        "borderRadius": "999px",
        "backgroundColor": "rgba(18, 23, 34, 0.92)",
    }, "share overlay must reuse the camera hover rail pill: %r" % (connecting,)
    rail_button = {
        "height": "28px",
        "padding": "0px 10px",
        "borderRadius": "999px",
        "backgroundColor": "rgba(0, 0, 0, 0)",
        "color": "rgb(223, 230, 242)",
        "fontSize": "12px",
    }
    assert connecting["buttonStyle"]["stop"] == rail_button, connecting
    assert connecting["buttonStyle"]["record"] == rail_button, connecting
    assert connecting["stopHidden"] is False and connecting["stopText"] == "停止共享", connecting
    assert connecting["stopAria"] == "停止共享" and connecting["stopTitle"] == "停止共享", connecting
    assert connecting["stopRailText"] is True and connecting["recordRailText"] is True, connecting
    assert connecting["stopIconSize"] == {"width": "14", "height": "14"}, connecting
    assert connecting["recordHidden"] is False and connecting["recordText"] == "录制共享", connecting
    assert connecting["recordDisabled"] is False, connecting
    assert "你的屏幕" not in connecting["overlayText"], connecting
    assert "正在共享" not in connecting["overlayText"] and "正在接入" not in connecting["overlayText"], \
        connecting

    # 文字开关关闭时，共享悬浮层和摄像头悬停轨一样藏掉按钮文字、只留图标。
    # With labels off, the share overlay hides button text and keeps icons, like the tile rail.
    label_toggle = await page.evaluate("""() => {
      const btn = document.getElementById('btn-labels');
      btn.click();
      const stopText = document.querySelector('#share-overlay-stop .rail-text');
      const recText = document.querySelector('#share-overlay-record .rail-text');
      const hidden = {
        labels: document.documentElement.getAttribute('data-labels'),
        stopDisplay: getComputedStyle(stopText).display,
        recordDisplay: getComputedStyle(recText).display,
      };
      btn.click();
      return hidden;
    }""")
    assert label_toggle["labels"] == "off", label_toggle
    assert label_toggle["stopDisplay"] == "none" and label_toggle["recordDisplay"] == "none", label_toggle

    # 关掉文字后，画质按钮和停止按钮一样收成 0 8px。
    # With labels off the quality button shrinks to 0 8px like stop.
    overlay_chrome = await page.evaluate("""() => {
      const btn = document.getElementById('btn-labels');
      const stop = document.getElementById('share-overlay-stop');
      const resolution = document.getElementById('share-overlay-resolution');
      btn.click();
      const labelsOff = {
        stopPad: getComputedStyle(stop).padding,
        resolutionPad: getComputedStyle(resolution).padding,
        resolutionText: getComputedStyle(resolution.querySelector('.rail-text')).display,
      };
      btn.click();
      return labelsOff;
    }""")
    assert overlay_chrome["resolutionText"] == "none", overlay_chrome
    assert overlay_chrome["resolutionPad"] == overlay_chrome["stopPad"], overlay_chrome
    assert overlay_chrome["stopPad"] == "0px 8px", overlay_chrome

    # 共享窗格窄于 260px 时，和摄像头悬停轨一样藏掉文字只留图标。
    # In a share tile narrower than 260px the rail text hides just like the camera rail.
    narrow_tile = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const oldWidth = tile.style.width;
      const oldFlex = tile.style.flex;
      tile.style.width = '200px';
      tile.style.flex = '0 0 200px';
      const stopText = document.querySelector('#share-overlay-stop .rail-text');
      const recText = document.querySelector('#share-overlay-record .rail-text');
      const out = {
        stopDisplay: getComputedStyle(stopText).display,
        recordDisplay: getComputedStyle(recText).display,
      };
      tile.style.width = oldWidth;
      tile.style.flex = oldFlex;
      return out;
    }""")
    assert narrow_tile == {"stopDisplay": "none", "recordDisplay": "none"}, narrow_tile

    tile = page.locator('.tile[data-mid="share"]')
    await tile.hover()
    await page.wait_for_function(
        """() => {
          const o = document.getElementById('share-overlay');
          const cs = o ? getComputedStyle(o) : null;
          return !!(o && !o.hidden && cs && cs.opacity === '1' && cs.pointerEvents === 'auto');
        }""", timeout=3000)

    # 点覆盖层本身不触发窗格 Pin：Pinned 仍是 share。
    pinned_before = await page.evaluate("() => window.__webroomTestView().pinned")
    await page.evaluate("() => document.getElementById('share-overlay').click()")
    pinned_after = await page.evaluate("() => window.__webroomTestView().pinned")
    assert pinned_before == "share" and pinned_after == "share", (pinned_before, pinned_after)

    await page.evaluate(
        """arg => window.__webroomTestSeatUpdate({
          seats: arg.seats, share_user_id: arg.user, share_resolved: true,
        })""",
        {"seats": seats, "user": user})
    await page.wait_for_function(
        "() => window.__webroomTestShare().resolved === true", timeout=5000)
    await tile.hover()
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    ready = await page.evaluate("""() => ({
      opacity: getComputedStyle(document.getElementById('share-overlay')).opacity,
      recordText: document.getElementById('share-overlay-record').textContent.trim(),
      overlayText: document.getElementById('share-overlay').textContent,
    })""")
    assert ready["opacity"] == "1", ready
    assert ready["recordText"] == "录制共享", ready
    assert "正在共享" not in ready["overlayText"], ready

    # Host 录着这一路 Share 时，共享画面左上角常显与摄像头同款的「录制中」胶囊，
    # 录制按钮变成「停止录制」；悬浮层里不再另放一份录制提示。
    # While the Host records this Share, the Share tile keeps the camera-style
    # 「录制中」 capsule top left, the button reads 「停止录制」, and the overlay
    # carries no second recording indicator.
    await page.evaluate(
        """arg => window.__webroomTestSeatUpdate({
          seats: arg.seats, share_user_id: arg.user, share_resolved: true,
          recording_user_id: arg.user, recording_share: true,
        })""",
        {"seats": seats, "user": user})
    await page.wait_for_function(
        """() => {
          const rec = document.getElementById('share-overlay-record');
          const mark = document.querySelector('.tile[data-mid="share"] .tile-recording');
          return rec && rec.textContent.trim() === '停止录制' &&
            mark && mark.textContent.trim() === '录制中';
        }""", timeout=5000)
    # 移开鼠标：悬浮层隐藏，但左上角录制胶囊仍然可见。
    # Moving the mouse away hides the overlay while the top-left capsule stays visible.
    await page.mouse.move(5, 5)
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '0'",
        timeout=3000)
    recording = await page.evaluate("""() => {
      const rec = document.getElementById('share-overlay-record');
      const mark = document.querySelector('.tile[data-mid="share"] .tile-recording');
      const mr = mark ? mark.getBoundingClientRect() : null;
      return {
        recordAria: rec.getAttribute('aria-label'),
        recordTitle: rec.title,
        overlayIndicatorCount: document.querySelectorAll('.share-overlay-recording').length,
        markText: mark ? mark.textContent.trim() : '',
        markInShareTile: !!(mark && mark.closest('.tile[data-mid="share"]')),
        markVisible: !!(mark && mr && mr.width > 0 && mr.height > 0),
        markDot: !!(mark && mark.querySelector('.recording-dot')),
        markBadgeText: !!(mark && mark.querySelector('.badge-text')),
      };
    }""")
    assert recording["recordAria"] == "停止录制" and recording["recordTitle"] == "停止录制", recording
    assert recording["overlayIndicatorCount"] == 0, recording
    assert recording["markText"] == "录制中" and recording["markVisible"] is True, recording
    assert recording["markInShareTile"] is True and recording["markDot"] is True, recording
    assert recording["markBadgeText"] is True, recording

    # 文字开关关闭后，共享画面的录制胶囊也只剩红点。
    # With labels off, the Share tile's recording capsule keeps only the red dot.
    await page.click("#btn-labels")
    labels_off = await page.evaluate("""() => {
      const mark = document.querySelector('.tile[data-mid="share"] .tile-recording');
      const text = mark ? mark.querySelector('.badge-text') : null;
      const dot = mark ? mark.querySelector('.recording-dot') : null;
      const mr = mark ? mark.getBoundingClientRect() : null;
      const dr = dot ? dot.getBoundingClientRect() : null;
      return {
        labels: document.documentElement.getAttribute('data-labels'),
        textDisplay: text ? getComputedStyle(text).display : null,
        markVisible: !!(mark && mr && mr.width > 0 && mr.height > 0),
        dotVisible: !!(dot && dr && dr.width > 0 && dr.height > 0),
      };
    }""")
    assert labels_off == {
        "labels": "off", "textDisplay": "none", "markVisible": True, "dotVisible": True
    }, labels_off
    await page.click("#btn-labels")

    # 键盘焦点进入覆盖层时重新显示，按 Enter 停掉自己的共享。
    # Keyboard focus brings the overlay back, and Enter stops the share.
    await page.focus("#share-overlay-stop")
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    focused = await page.evaluate("() => document.activeElement && document.activeElement.id")
    assert focused == "share-overlay-stop", focused
    # 键盘落到停止/画质按钮时，两颗都要有同一圈 2px 强调色描边。
    # Keyboard focus on stop or quality draws the same 2px accent outline.
    await page.locator("#share-overlay-stop").press("ArrowLeft")
    stop_ring = await page.evaluate("""() => {
      const stop = document.getElementById('share-overlay-stop');
      return {
        width: getComputedStyle(stop).outlineWidth,
        style: getComputedStyle(stop).outlineStyle,
        color: getComputedStyle(stop).outlineColor,
      };
    }""")
    await page.locator("#share-overlay-resolution").press("ArrowLeft")
    resolution_ring = await page.evaluate("""() => {
      const resolution = document.getElementById('share-overlay-resolution');
      return {
        width: getComputedStyle(resolution).outlineWidth,
        style: getComputedStyle(resolution).outlineStyle,
        color: getComputedStyle(resolution).outlineColor,
      };
    }""")
    assert stop_ring == {"width": "2px", "style": "solid", "color": ACCENT_RGB}, stop_ring
    assert resolution_ring == stop_ring, (stop_ring, resolution_ring)
    await page.focus("#share-overlay-stop")
    await page.keyboard.press("Enter")
    await page.wait_for_function(
        """() => !document.querySelector(".tile[data-mid='share']") &&
          window.__webroomTestShare().owner === '' &&
          !document.getElementById('share-overlay')""",
        timeout=5000)
    after = await page.evaluate("""() => ({
      panel: document.getElementById('share-panel'),
      overlay: document.getElementById('share-overlay'),
      btnText: document.getElementById('btn-share').textContent.trim(),
      btnLive: document.getElementById('btn-share').classList.contains('live'),
      paneKids: Array.from(document.getElementById('pane-people').children).map(el => el.id),
    })""")
    assert after == {
        "panel": None, "overlay": None, "btnText": "共享屏幕", "btnLive": False,
        "paneKids": ["people-list"],
    }, after
    print("ok share overlay hovers inside the share tile and stops the share", flush=True)


async def test_share_overlay_resolution_menu_tiers_and_rollback(page, stack):
    """共享者的画质三档菜单（高清 / 超清 / 原画）：档位走共享 sender 的编码参数，失败回退并提示。

    菜单复用底栏档位的 openMenu，文案不带分辨率数字；选档只改共享 sender 的编码
    参数，不重开采集、不重协商。新共享从超清起，原画显式清掉旧的分辨率封顶。
    观看者没有这个入口（另一个用例钉住）。

    The sharer's three-tier share quality menu (高清 / 超清 / 原画): a tier writes
    the share sender's encoding parameters, a rejected switch rolls back with a
    toast. The menu reuses the dock tiers' openMenu and labels carry no resolution
    numbers; picking a tier only changes the share sender's parameters, never the
    capture or the SDP. A new share starts at 超清, and 原画 explicitly clears the
    old resolution cap. Viewers get no entry (pinned elsewhere).
    """
    user = USER_ID + "-tier-sharer"
    await install_fake_display(page, mode="ok", with_audio=False,
                               reported_width=3840, reported_height=2088)
    await record_peer_connections(page)
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-tier")
    await await_first_layout(page)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.pendingTxn === ''; }",
        timeout=15000)

    def sender_params():
        return page.evaluate("""() => {
          const pc = window.__fakePcs[window.__fakePcs.length - 1].pc;
          const sender = pc ? pc.getSenders()[0] : null;
          return sender ? sender.getParameters() : null;
        }""")

    started = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const select = document.getElementById('select-share-resolution');
      return { resolutionHidden: s.overlay.resolutionHidden,
               tier: s.shareTier, selectValue: select ? select.value : null,
               options: select ? select.options.length : 0 };
    }""")
    assert started["resolutionHidden"] is False, started
    assert started["tier"] == "1080" and started["selectValue"] == "1080", started
    assert started["options"] == 3, started
    params = await sender_params()
    assert params["degradationPreference"] == "maintain-resolution", params
    assert params["encodings"][0].get("scaleResolutionDownTo") == {
        "maxWidth": 1920, "maxHeight": 1080
    }, params
    assert abs(params["encodings"][0]["scaleResolutionDownBy"] - 2.0) < 1e-6, params
    assert params["encodings"][0]["maxBitrate"] == 2500000, params
    assert params["encodings"][0]["maxFramerate"] == 15, params
    await page.evaluate("""() => {
      window.__shareTierSnapshot = {
        pc: window.__fakePcs[window.__fakePcs.length - 1].pc,
        stream: window.__fakeDisplay.lastStream,
        videoTrack: window.__fakeDisplay.videoTrack,
      };
    }""")

    # 打开菜单：恰好三档，文案「高清 / 超清 / 原画」不带分辨率数字，当前档标 .on，
    # 样式与底栏设备菜单同源。
    # Open the menu: exactly three tiers labelled 高清 / 超清 / 原画 with no resolution
    # numbers, the current one marked .on, the same popover the dock device menus use.
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-resolution")
    menu = await page.evaluate("""() => ({
      popHidden: document.getElementById('menu-pop').hidden,
      items: Array.from(document.querySelectorAll('#menu-pop .menu-opt')).map(
        b => ({ text: b.textContent, on: b.classList.contains('on') })),
      options: Array.from(document.querySelectorAll('#select-share-resolution option')).map(
        o => ({ value: o.value, text: o.textContent })),
    })""")
    assert menu["popHidden"] is False, menu
    assert menu["items"] == [
        {"text": "高清", "on": False},
        {"text": "超清", "on": True},
        {"text": "原画", "on": False},
    ], menu
    assert menu["options"] == [
        {"value": "720", "text": "高清"},
        {"value": "1080", "text": "超清"},
        {"value": "original", "text": "原画"},
    ], menu

    # 从超清切原画：旧的分辨率封顶被显式清除，等比回退倍数回到 1，码率上限 6Mbps；
    # 只改共享 sender 的编码参数，采集流、共享 PC 与主连接都不动。
    # From 超清 to 原画: the old resolution cap is explicitly cleared, the relative
    # fallback is 1 and the bitrate cap becomes 6Mbps; only the share sender's
    # encoding parameters change, while the capture stream, share PC and meeting
    # connection stay untouched.
    await page.click("#menu-pop .menu-opt:nth-child(3)")
    original = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const select = document.getElementById('select-share-resolution');
      const snap = window.__shareTierSnapshot;
      return { tier: s.shareTier, selectValue: select.value,
               calls: window.__webroomNegotiationCount,
               captureCalls: window.__fakeDisplay.calls.length,
               localActive: s.localActive, hasPc: s.hasPc,
               samePc: window.__fakePcs[window.__fakePcs.length - 1].pc === snap.pc,
               sameStream: window.__fakeDisplay.lastStream === snap.stream,
               sameVideoTrack: window.__fakeDisplay.videoTrack === snap.videoTrack,
               videoState: window.__fakeDisplay.videoTrack
                 ? window.__fakeDisplay.videoTrack.readyState : null };
    }""")
    assert original["tier"] == "original" and original["selectValue"] == "original", original
    assert original["calls"] == 1 and original["captureCalls"] == 1, original
    assert original["localActive"] is True and original["hasPc"] is True, original
    assert original["samePc"] is True and original["sameStream"] is True, original
    assert original["sameVideoTrack"] is True and original["videoState"] == "live", original
    params = await sender_params()
    encoding = params["encodings"][0]
    assert encoding.get("scaleResolutionDownTo") is None, \
        "原画 must explicitly clear the old absolute cap: %r" % (params,)
    assert abs(encoding["scaleResolutionDownBy"] - 1.0) < 1e-6, \
        "the uncapped tier's relative fallback must be 1: %r" % (params,)
    assert encoding["maxBitrate"] == 6000000, params
    assert encoding["maxFramerate"] == 15, params
    assert params["degradationPreference"] == "maintain-resolution", params

    # 选高清：上限 1280×720、码率上限 1.2Mbps，采集与主连接不动。
    # Pick 高清: the cap is 1280×720 with a 1.2Mbps bitrate limit; the capture and
    # the meeting connection stay untouched.
    await page.click("#share-overlay-resolution")
    await page.click("#menu-pop .menu-opt:nth-child(1)")
    switched = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const select = document.getElementById('select-share-resolution');
      const snap = window.__shareTierSnapshot;
      return { tier: s.shareTier, selectValue: select.value,
               calls: window.__webroomNegotiationCount,
               captureCalls: window.__fakeDisplay.calls.length,
               samePc: window.__fakePcs[window.__fakePcs.length - 1].pc === snap.pc,
               sameStream: window.__fakeDisplay.lastStream === snap.stream,
               sameVideoTrack: window.__fakeDisplay.videoTrack === snap.videoTrack };
    }""")
    assert switched["tier"] == "720" and switched["selectValue"] == "720", switched
    assert switched["calls"] == 1 and switched["captureCalls"] == 1, switched
    assert switched["samePc"] is True and switched["sameStream"] is True, switched
    assert switched["sameVideoTrack"] is True, switched
    params = await sender_params()
    assert params["encodings"][0].get("scaleResolutionDownTo") == {
        "maxWidth": 1280, "maxHeight": 720
    }, params
    assert abs(params["encodings"][0]["scaleResolutionDownBy"] - 3.0) < 1e-6, params
    assert params["encodings"][0]["maxBitrate"] == 1200000, params
    assert params["encodings"][0]["maxFramerate"] == 15, params

    # setParameters 被拒：提示保留原画质，档位与参数回退，共享不断。
    # A rejected setParameters: the toast says the old quality was kept, the
    # tier and the parameters roll back, and the share lives on.
    await page.evaluate("""() => {
      const sender = window.__fakePcs[window.__fakePcs.length - 1].pc.getSenders()[0];
      sender.__nativeSetParameters = sender.setParameters;
      sender.setParameters = function () {
        return Promise.reject(new DOMException('rejected by test', 'InvalidAccessError'));
      };
    }""")
    await page.click("#share-overlay-resolution")
    await page.click("#menu-pop .menu-opt:nth-child(3)")
    rolled = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const select = document.getElementById('select-share-resolution');
      return { tier: s.shareTier, selectValue: select.value,
               toast: document.getElementById('meeting-toast-text').textContent,
               localActive: s.localActive, count: window.__webroomNegotiationCount };
    }""")
    assert rolled["tier"] == "720" and rolled["selectValue"] == "720", rolled
    assert rolled["toast"] == "切换到 原画 失败，已保留原画质", rolled
    assert rolled["localActive"] is True and rolled["count"] == 1, rolled
    params = await sender_params()
    assert params["encodings"][0].get("scaleResolutionDownTo") == {
        "maxWidth": 1280, "maxHeight": 720
    }, params
    assert params["encodings"][0]["maxBitrate"] == 1200000, params

    # 恢复后再选原画：这次成功，旧封顶照样被清掉。
    # Restore the real setParameters and pick 原画 again: this time it lands and
    # the old cap is cleared all the same.
    await page.evaluate("""() => {
      const sender = window.__fakePcs[window.__fakePcs.length - 1].pc.getSenders()[0];
      sender.setParameters = sender.__nativeSetParameters;
    }""")
    await page.click("#share-overlay-resolution")
    await page.click("#menu-pop .menu-opt:nth-child(3)")
    landed = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const select = document.getElementById('select-share-resolution');
      return { tier: s.shareTier, selectValue: select.value };
    }""")
    assert landed["tier"] == "original" and landed["selectValue"] == "original", landed
    params = await sender_params()
    assert params["encodings"][0].get("scaleResolutionDownTo") is None, params
    assert abs(params["encodings"][0]["scaleResolutionDownBy"] - 1.0) < 1e-6, params
    assert params["encodings"][0]["maxBitrate"] == 6000000, params

    # 停止后重新共享：档位复位超清，发送端参数回到 1920×1080 / 2.5Mbps。
    # Stop and share again: the tier returns to 超清 and the sender parameters
    # return to 1920×1080 / 2.5Mbps.
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]')", timeout=8000)
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.pendingTxn === ''; }",
        timeout=15000)
    fresh = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const select = document.getElementById('select-share-resolution');
      return { tier: s.shareTier, selectValue: select.value };
    }""")
    assert fresh["tier"] == "1080" and fresh["selectValue"] == "1080", fresh
    params = await sender_params()
    assert params["encodings"][0].get("scaleResolutionDownTo") == {
        "maxWidth": 1920, "maxHeight": 1080
    }, params
    assert params["encodings"][0]["maxBitrate"] == 2500000, params

    # 菜单开着时捕获轨 ended：共享节点拆掉，浮层也要一起关，不能留在原坐标。
    # Capture track ended while the menu is open: the share nodes go away and
    # the popover closes with them instead of lingering at the old coordinates.
    await page.hover('.tile[data-mid="share"]')
    await page.click("#share-overlay-resolution")
    opened = await page.evaluate("() => document.getElementById('menu-pop').hidden")
    assert opened is False, opened
    await page.evaluate("""() => {
      const track = window.__fakeDisplay.videoTrack;
      const ev = new Event('ended');
      if (track) track.dispatchEvent(ev);
    }""")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestShare().owner === ''",
        timeout=5000)
    menu_after = await page.evaluate("() => document.getElementById('menu-pop').hidden")
    assert menu_after is True, menu_after
    print("ok the sharer's tier menu writes sender parameters and rolls back on rejection", flush=True)


async def test_share_quality_menu_inside_real_fullscreen(page, stack):
    """真全屏期间打开共享画质菜单：菜单临时挂进共享格可见可选，退出全屏后关掉并搬回会议屏。

    The sharer's quality menu opened while the share tile is in real fullscreen is
    temporarily attached to the tile so it renders above the top layer, and a pick still
    switches the tier; leaving fullscreen closes it and moves it back to the meeting screen.
    """
    await install_fake_fullscreen(page)
    user = USER_ID + "-fs-quality"
    await install_fake_display(page, mode="ok", with_audio=False)
    await record_peer_connections(page)
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-fs-quality")
    await await_first_layout(page)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.pendingTxn === ''; }",
        timeout=15000)

    # 经全屏菜单选「全屏」：共享格进入真全屏。
    # Pick 全屏 from the fullscreen menu: the share tile enters real fullscreen.
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-fullscreen")
    await page.wait_for_function(
        "() => !document.getElementById('menu-pop').hidden", timeout=3000)
    await page.click("#menu-pop .menu-opt:nth-child(2)")
    await page.wait_for_function(
        """() => window.__webroomTestShare().fullscreen === true &&
          window.__fakeFullscreen.requests.length === 1""", timeout=5000)

    # 真全屏中悬停共享画面点「分辨率」：菜单挂进共享格且可见，选「原画」生效。
    # Hover the share picture in real fullscreen and click 分辨率: the menu is attached
    # inside the share tile and visible, and picking 原画 takes effect.
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-resolution")
    inside = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const pop = document.getElementById('menu-pop');
      return {
        hidden: pop.hidden,
        insideTile: tile.contains(pop),
        items: Array.from(pop.querySelectorAll('.menu-opt')).map(b => b.textContent),
      };
    }""")
    assert inside == {
        "hidden": False, "insideTile": True, "items": ["高清", "超清", "原画"],
    }, inside
    # 菜单里的滚轮不会传给共享格缩放手势，也不把菜单移出全屏。
    # A wheel over the menu does not reach the share tile's zoom gesture and does not
    # move the menu out of fullscreen.
    await page.evaluate("""() => {
      const item = document.querySelector('#menu-pop .menu-opt');
      item.dispatchEvent(new WheelEvent('wheel', {
        bubbles: true, cancelable: true, deltaY: -800,
      }));
    }""")
    wheel_on_menu = await page.evaluate(
        "() => ({ zoom: window.__webroomTestShare().zoomScale, fullscreen: window.__webroomTestShare().fullscreen })")
    assert wheel_on_menu == {"zoom": 1, "fullscreen": True}, wheel_on_menu
    await page.click("#menu-pop .menu-opt:nth-child(3)")
    picked = await page.evaluate("""() => {
      const s = window.__webroomTestShare();
      const pop = document.getElementById('menu-pop');
      const tile = document.querySelector('.tile[data-mid="share"]');
      return {
        tier: s.shareTier, hidden: pop.hidden, fullscreen: s.fullscreen,
        backOnScreen: pop.parentNode === document.getElementById('meeting-screen'),
        stillInTile: tile.contains(pop),
      };
    }""")
    assert picked == {
        "tier": "original", "hidden": True, "fullscreen": True,
        "backOnScreen": True, "stillInTile": False,
    }, picked

    # 真全屏中再次打开菜单，浏览器原生 Esc 退出（只派发 fullscreenchange）：菜单关掉
    # 并搬回会议屏，共享仍继续。
    # Open the menu again in real fullscreen and leave with the browser's native Esc
    # (only a fullscreenchange event): the menu closes, moves back to the meeting screen,
    # and the share continues.
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-resolution")
    await page.wait_for_function(
        "() => document.getElementById('menu-pop').hidden === false", timeout=3000)
    await page.evaluate("""() => {
      window.__fakeFullscreen.el = null;
      document.dispatchEvent(new Event('fullscreenchange'));
    }""")
    await page.wait_for_function(
        """() => {
          const s = window.__webroomTestShare();
          const pop = document.getElementById('menu-pop');
          return s.fullscreen === false && s.localActive === true &&
            pop.hidden === true &&
            pop.parentNode === document.getElementById('meeting-screen');
        }""", timeout=5000)
    print("ok the share quality menu stays visible and works in real fullscreen", flush=True)


async def test_relayout_without_share_keeps_dock_menu_open(page, stack):
    """无共享时打开底栏菜单，座位快照重排后菜单仍开着。

    无共享时每次 renderLayout 都会走到共享拆除。底栏菜单的打开按钮不在共享
    节点里，这次重排不该把菜单关掉。

    With no share, opening a dock menu and then feeding a seat snapshot must
    leave the menu open. Every layout pass still runs share teardown, but the
    dock opener is not inside a share node, so that teardown must not close it.
    """
    user = USER_ID + "-dock-relayout"
    await join_as(page, stack, user, room_id=ROOM_ID + "-dock-relayout")
    await await_first_layout(page)
    # 断开真实信令，避免本端注册触发的 seat_update 抢在断言前再重排一次。
    # Disconnect the real signaling so a late seat_update from local publish
    # cannot relayout again before the assertion.
    await page.evaluate("() => window.__webroomTestDisconnect()")

    await page.click("#btn-tier")
    opened = await page.evaluate("() => document.getElementById('menu-pop').hidden")
    assert opened is False, opened

    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [], share_user_id: '', share_resolved: false
    })""")
    after = await page.evaluate("""() => ({
      popHidden: document.getElementById('menu-pop').hidden,
      shareTile: !!document.querySelector('.tile[data-mid="share"]'),
      owner: window.__webroomTestShare() ? window.__webroomTestShare().owner : null,
    })""")
    assert after["popHidden"] is False, after
    assert after["shareTile"] is False, after
    assert after["owner"] == "", after
    print("ok a relayout with no share leaves the dock menu open", flush=True)


async def test_share_end_keeps_dock_menu_open(page, stack):
    """共享进行中打开底栏菜单，共享结束后底栏菜单仍开着。

    画质菜单的打开按钮在共享节点里，共享结束要关掉浮层；底栏菜单的打开按钮
    不在共享节点里，共享结束只拆共享画面，底栏菜单保持打开。

    Opening a dock menu while a share is live, then ending the share, must
    leave the dock menu open. The quality menu's opener sits inside the share
    node and still closes with it; the dock opener does not, so teardown
    leaves it.
    """
    user = USER_ID + "-dock-share-end"
    await install_fake_display(page, mode="ok", with_audio=False)
    await join_as(page, stack, user, room_id=ROOM_ID + "-dock-share-end")
    await await_first_layout(page)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.pendingTxn === ''; }",
        timeout=15000)

    await page.click("#btn-tier")
    opened = await page.evaluate("() => document.getElementById('menu-pop').hidden")
    assert opened is False, opened

    await page.evaluate("""() => {
      const track = window.__fakeDisplay.videoTrack;
      const ev = new Event('ended');
      if (track) track.dispatchEvent(ev);
    }""")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestShare().owner === ''",
        timeout=5000)
    after = await page.evaluate("""() => ({
      popHidden: document.getElementById('menu-pop').hidden,
      shareTile: !!document.querySelector('.tile[data-mid="share"]'),
    })""")
    assert after["shareTile"] is False, after
    assert after["popHidden"] is False, after
    print("ok ending a share leaves an open dock menu open", flush=True)


async def test_share_overlay_narrow_window_keeps_stop_entry(page, stack):
    """At 800px the share overlay still works on hover; the edge handle opens the drawer
    and there is no share block inside the participants pane."""
    user = USER_ID + "-sh-narrow"
    room = ROOM_ID + "-share-narrow"
    await install_fake_display(page, mode="ok", with_audio=True)
    await join_as(page, stack, user, room_id=room)
    await await_first_layout(page)
    await page.set_viewport_size({"width": 800, "height": 720})
    await page.wait_for_timeout(250)

    await page.click("#btn-share")
    await page.wait_for_function(
        """u => { const s = window.__webroomTestShare();
          return s && s.localActive && s.hasTile && s.serverUserID === u; }""",
        arg=user, timeout=10000)
    await page.evaluate("() => window.__webroomTestDisconnect()")
    await page.evaluate(
        """u => window.__webroomTestSeatUpdate({
          seats: [], share_user_id: u, share_resolved: true,
        })""", user)
    await page.wait_for_function(
        "() => window.__webroomTestShare().resolved === true", timeout=5000)

    closed = await page.evaluate("""() => {
      const sidebar = document.getElementById('sidebar');
      const overlay = document.getElementById('share-overlay');
      const stop = document.getElementById('share-overlay-stop');
      const handle = document.getElementById('btn-sidebar-open');
      const hr = handle ? handle.getBoundingClientRect() : null;
      return {
        narrow: window.__webroomTestSidebar().narrow,
        drawerOpen: window.__webroomTestSidebar().drawerOpen,
        sidebarVisibility: getComputedStyle(sidebar).visibility,
        overlayHidden: overlay.hidden,
        opacity: getComputedStyle(overlay).opacity,
        stopHidden: stop.hidden,
        shareTileControls: document.querySelector('.tile[data-mid="share"]')
          .querySelectorAll('button, input, select').length,
        panel: document.getElementById('share-panel'),
        handleVisible: !!(handle && !handle.hidden && hr && hr.width > 0 && hr.height > 0),
        btnShareText: document.getElementById('btn-share').textContent.trim(),
      };
    }""")
    assert closed["narrow"] is True and closed["drawerOpen"] is False, closed
    assert closed["sidebarVisibility"] == "hidden", closed
    assert closed["panel"] is None, closed
    assert closed["overlayHidden"] is False and closed["opacity"] == "0", closed
    assert closed["stopHidden"] is False, closed
    assert closed["handleVisible"] is True, closed
    assert closed["btnShareText"] == "停止共享", closed

    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-stop")
    await page.wait_for_function(
        """() => !document.querySelector(".tile[data-mid='share']") &&
          window.__webroomTestShare().owner === ''""",
        timeout=5000)
    stopped = await page.evaluate("""() => ({
      overlay: document.getElementById('share-overlay'),
      btnText: document.getElementById('btn-share').textContent.trim(),
      toast: document.getElementById('meeting-toast-text').textContent,
      meetingVisible: !document.getElementById('meeting-screen').hidden,
    })""")
    assert stopped == {
        "overlay": None, "btnText": "共享屏幕", "toast": "", "meetingVisible": True,
    }, stopped

    await page.click("#btn-sidebar-open")
    await page.wait_for_timeout(250)
    opened = await page.evaluate("""() => ({
      drawerOpen: window.__webroomTestSidebar().drawerOpen,
      paneKids: Array.from(document.getElementById('pane-people').children).map(el => el.id),
    })""")
    assert opened == {"drawerOpen": True, "paneKids": ["people-list"]}, opened
    await page.click("#btn-sidebar-close")
    print("ok narrow closed drawer has the share overlay and the edge handle", flush=True)


async def await_remote_camera_picture(page):
    """等到远端座位窗格已经解出一帧摄像头画面。

    两人必须先互相看见，再开始共享。入会当下立刻共享，可能赶在共享接收轨
    的 ontrack 之前，把挂画缺陷藏过去。

    Wait until a remote seat tile has decoded a camera frame.

    Two members must already see each other before sharing starts. Sharing in
    the same instant as join can race the share receive-track ontrack and hide
    the attach bug.
    """
    await page.wait_for_function(
        """() => {
          const videos = Array.from(document.querySelectorAll('.tile video'));
          return videos.some(v => {
            const tile = v.closest('.tile');
            return tile && tile.dataset.mid !== 'local' && tile.dataset.mid !== 'share' &&
              !v.hidden && v.videoWidth > 0 && v.videoHeight > 0;
          });
        }""",
        timeout=15000)


async def test_share_viewer_mute_button_toggles_share_audio(page, stack):
    """观看者的「静音共享声音」按钮：本端开关，只翻自己这端的 audio 元素。

    没收到共享音频轨时按钮不出现；注入共享音频轨后出现；点击翻转 muted 与
    文案；共享结束或换共享者后静音不复用，回到「开着」。全程不重协商。

    The viewer's mute-share-audio button is a local switch that flips only this
    page's audio element. It stays hidden until share audio tracks arrive,
    toggles muted and wording on click, and an ended share or a new sharer
    starts the next one unmuted. The meeting never renegotiates.
    """
    room = ROOM_ID + "-share-mute"
    user = USER_ID + "-mute-view"
    await join_as(page, stack, user, room_id=room)
    await await_first_layout(page)
    # 断开真实信令再注入：本端摄像头注册会触发服务端按真实状态广播的
    # seat_update（share 为空），把注入的共享者冲掉（实测）。
    # Disconnect the real signaling before injecting: this page's camera
    # registration makes the server broadcast a seat_update of its own truth
    # (share empty), which wipes the injected owner (measured).
    await page.evaluate("() => { window.__webroomTestDisconnect(); }")

    # 别人共享中、音频接收器还没收到包：悬浮层里没有静音按钮。
    # Someone else is sharing and the audio receiver has no packets yet: no
    # mute button.
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_user_id: 'alice',
      share_resolved: true,
    })""")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'alice' && s.hasTile; }",
        timeout=5000)
    before = await page.evaluate("() => window.__webroomTestShare()")
    assert before["overlay"]["hidden"] is False, before
    assert before["overlay"]["muteHidden"] is True, before
    assert before["overlay"]["resolutionHidden"] is True, before
    assert before["overlay"]["fullscreenHidden"] is False, before
    assert before["overlay"]["stopHidden"] is True, before
    # 喂进持续增长的包计数（getStats 之外的确定性缝）：轮询认定这路共享带
    # 声音，按钮在两秒内出现。
    # Feed a growing packet count (a deterministic seam beside getStats): the
    # poll rules the share carries sound and the button appears within one
    # cadence.
    await page.evaluate("""() => {
      let packets = 0;
      window.__webroomTestShareAudioStats = function () { packets += 12; return packets; };
    }""")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.overlay.muteHidden === false; }",
        timeout=6000)
    shown = await page.evaluate("() => window.__webroomTestShare()")
    assert shown["overlay"]["muteText"] == "静音共享", shown
    assert shown["overlay"]["mutePressed"] == "false", shown
    assert shown["audioMuted"] is False, shown

    # 悬浮后点击：只翻本端的 audio 元素与文案，不发帧、不重协商。
    # Hover then click: only this page's audio element and the wording flip; no
    # frame is sent and nothing renegotiates.
    await page.hover('.tile[data-mid="share"]')
    await page.wait_for_function(
        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
        timeout=3000)
    await page.click("#share-overlay-mute")
    muted = await page.evaluate("""() => {
      const a = document.querySelector('audio[data-share-audio]');
      const s = window.__webroomTestShare();
      return { muted: a.muted, text: s.overlay.muteText,
               pressed: s.overlay.mutePressed, count: window.__webroomNegotiationCount };
    }""")
    assert muted == {"muted": True, "text": "取消静音", "pressed": "true",
                     "count": 1}, muted

    # 关掉文字后静音按钮与全屏按钮同一 padding；键盘焦点描边也相同。
    # With labels off the mute button shares the fullscreen button's padding
    # and the same keyboard-focus outline.
    mute_chrome = await page.evaluate("""() => {
      const btn = document.getElementById('btn-labels');
      const mute = document.getElementById('share-overlay-mute');
      const fullscreen = document.getElementById('share-overlay-fullscreen');
      btn.click();
      const labelsOff = {
        mutePad: getComputedStyle(mute).padding,
        fullscreenPad: getComputedStyle(fullscreen).padding,
        muteText: getComputedStyle(mute.querySelector('.rail-text')).display,
      };
      btn.click();
      return labelsOff;
    }""")
    assert mute_chrome["muteText"] == "none", mute_chrome
    assert mute_chrome["mutePad"] == mute_chrome["fullscreenPad"], mute_chrome
    assert mute_chrome["fullscreenPad"] == "0px 8px", mute_chrome
    await page.locator("#share-overlay-fullscreen").press("ArrowLeft")
    fullscreen_ring = await page.evaluate("""() => {
      const fullscreen = document.getElementById('share-overlay-fullscreen');
      return {
        width: getComputedStyle(fullscreen).outlineWidth,
        style: getComputedStyle(fullscreen).outlineStyle,
        color: getComputedStyle(fullscreen).outlineColor,
      };
    }""")
    await page.locator("#share-overlay-mute").press("ArrowLeft")
    mute_ring = await page.evaluate("""() => {
      const mute = document.getElementById('share-overlay-mute');
      return {
        width: getComputedStyle(mute).outlineWidth,
        style: getComputedStyle(mute).outlineStyle,
        color: getComputedStyle(mute).outlineColor,
      };
    }""")
    assert fullscreen_ring == {"width": "2px", "style": "solid", "color": ACCENT_RGB}, fullscreen_ring
    assert mute_ring == fullscreen_ring, (fullscreen_ring, mute_ring)

    await page.click("#share-overlay-mute")
    unmuted = await page.evaluate("""() => {
      const a = document.querySelector('audio[data-share-audio]');
      const s = window.__webroomTestShare();
      return { muted: a.muted, text: s.overlay.muteText, pressed: s.overlay.mutePressed };
    }""")
    assert unmuted == {"muted": False, "text": "静音共享", "pressed": "false"}, unmuted

    # 共享结束再换人共享：静音不复用，回到「开着」，按钮照常出现。
    # The share ends and someone else starts one: muting does not carry over and
    # the button shows again.
    await page.click("#share-overlay-mute")
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'alice', resolved: true }],
      host_user_id: 'alice',
      share_resolved: false,
    })""")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.owner === '' && !s.hasTile; }",
        timeout=5000)
    await page.evaluate("""() => window.__webroomTestSeatUpdate({
      seats: [{ seat_id: '101', user_id: 'bob', resolved: true }],
      host_user_id: 'bob',
      share_user_id: 'bob',
      share_resolved: true,
    })""")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'bob' && s.hasTile; }",
        timeout=5000)
    await page.wait_for_function(
        "() => { const a = document.querySelector('audio[data-share-audio]'); return a && a.srcObject; }",
        timeout=5000)
    # 包计数仍在涨（钩子还开着），bob 的共享按带声对待：按钮要回来，且静音
    # 已被复位。
    # The packet count still grows (the hook is still on), so bob's share counts
    # as audio-bearing: the button returns and the mute has been reset.
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.overlay.muteHidden === false; }",
        timeout=6000)
    fresh = await page.evaluate("""() => {
      const a = document.querySelector('audio[data-share-audio]');
      const s = window.__webroomTestShare();
      return { muted: a.muted, text: s.overlay.muteText, hidden: s.overlay.muteHidden,
               count: window.__webroomNegotiationCount };
    }""")
    assert fresh == {"muted": False, "text": "静音共享", "hidden": False,
                     "count": 1}, fresh
    print("ok viewer mute button is local-only and resets with the share", flush=True)


async def test_share_owner_sees_no_mute_button(page, stack):
    """共享者自己的悬浮层没有「静音共享声音」按钮。

    共享者的本地预览从不播放自己的捕获声（共享音频元素只挂观看端的远端轨），
    这个按钮对共享者是空的，所以不显示。

    The sharer's own overlay has no mute-share-audio button: the local preview
    never plays its own capture (the share audio element only carries the remote
    track on viewers), so the button would be an empty control.
    """
    user = USER_ID + "-mute-owner"
    await install_fake_display(page, mode="ok", with_audio=True)
    await join_as(page, stack, user, room_id=ROOM_ID + "-share-mute-owner")
    await await_first_layout(page)
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.pendingTxn === ''; }",
        timeout=10000)
    state = await page.evaluate("() => window.__webroomTestShare()")
    assert state["overlay"]["muteHidden"] is True, state
    assert state["overlay"]["stopHidden"] is False, state
    await page.click("#btn-share")
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]')", timeout=5000)
    print("ok the sharer's own overlay has no mute-share-audio button", flush=True)


async def test_share_viewer_mute_button_follows_real_share_audio(page, stack, _context, browser):
    """真实媒体面下静音按钮跟着共享音频的 RTP 包走。

    判定是纯前端的包计数轮询（getStats 的 packetsReceived 还在涨才算带声）。
    先带声共享：oscillator 真出包，按钮出现并可本端静音；停掉后紧跟纯视频
    共享：音频接收器的包数冻在旧值，按钮必须消失并保持消失。这正是轨 muted
    信号会粘滞、包计数能修掉的衔接场景。

    Against the real media plane the mute button follows the share audio's RTP
    packets. The verdict is the client-side packet-count poll (getStats
    packetsReceived still growing). An audio-bearing share first: the oscillator
    really flows, the button shows and mutes locally; a video-only share right
    after: the audio receiver's count freezes at its old value, and the button
    must go and stay gone. This is exactly the handover where the track's muted
    sticks and the packet count does not.
    """
    room = ROOM_ID + "-share-mute-real"
    sharer = USER_ID + "-mute-real-a"
    viewer = USER_ID + "-mute-real-b"
    await install_fake_display(page, mode="ok", with_audio=True, animate=True)
    # oscillator 的 AudioContext 在无头环境里有时带着 suspended 起动，音频断流
    # 只冒几秒就冻住，带声阶段的 hover+click 就要在按钮的短暂窗口里赶时间。
    # 包一层构造即 resume，让带声共享稳定出包。
    # The oscillator's AudioContext sometimes comes up suspended under headless,
    # so the audio stalls after a few packets and the audio-bearing phase would
    # have to race the button's brief window for its hover+click. Wrap the
    # constructor to resume on creation so the audio flows steadily.
    await page.add_init_script("""
      (() => {
        const Native = window.AudioContext || window.webkitAudioContext;
        function AC() {
          const ac = new Native();
          const resumed = ac.resume();
          if (resumed && resumed.catch) resumed.catch(function () {});
          return ac;
        }
        AC.prototype = Native.prototype;
        window.AudioContext = AC;
      })();
    """)
    await record_peer_connections(page)
    await join_as(page, stack, sharer, room_id=room)
    await await_view_rendered(page)

    viewer_ctx = await browser.new_context()
    try:
        viewer_page = await viewer_ctx.new_page()
        await join_as(viewer_page, stack, viewer, room_id=room)
        await await_view_rendered(viewer_page)
        await page.wait_for_timeout(150)

        await page.click("#btn-share")
        await page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.localActive && s.hasPc && s.hasTile &&
                s.serverUserID === u && s.pendingTxn === '';
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.owner === u && s.hasTile;
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            "() => { const s = window.__webroomTestShare(); return s && s.resolved === true; }",
            timeout=15000)

        # 带声共享：音频包真的在收，unmute 提示加上包计数轮询把按钮带出来。
        # Audio-bearing share: packets really arrive; the unmute nudge plus the
        # packet-count poll bring the button up.
        await viewer_page.wait_for_function(
            "() => { const s = window.__webroomTestShare(); return s && s.overlay.muteHidden === false; }",
            timeout=20000)
        await viewer_page.hover('.tile[data-mid="share"]')
        await viewer_page.wait_for_function(
            "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
            timeout=3000)
        await viewer_page.click("#share-overlay-mute")
        muted = await viewer_page.evaluate("""() => {
          const a = document.querySelector('audio[data-share-audio]');
          const s = window.__webroomTestShare();
          return { muted: a.muted, text: s.overlay.muteText, count: window.__webroomNegotiationCount };
        }""")
        assert muted == {"muted": True, "text": "取消静音", "count": 1}, muted

        await page.click("#btn-share")
        await page.wait_for_function(
            "() => !document.querySelector('.tile[data-mid=\"share\"]')", timeout=8000)
        await viewer_page.wait_for_function(
            "() => { const s = window.__webroomTestShare(); return s && s.owner === '' && !s.hasTile; }",
            timeout=8000)

        # 纯视频共享（关掉假显示的声音）：音频包数冻在旧值，最多让最后几只在途
        # 包顶一拍，按钮必须消失并保持消失。
        # Video-only share (fake display audio off): the packet count freezes at
        # its old value — at most a last in-flight packet bumps it for one beat —
        # and the button must go and stay gone.
        await page.evaluate("() => { window.__fakeDisplay.withAudio = false; }")
        await page.click("#btn-share")
        await page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.localActive && s.hasTile && s.pendingTxn === '';
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.owner === u && s.hasTile;
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            "() => { const s = window.__webroomTestShare(); return s && s.resolved === true; }",
            timeout=15000)
        await viewer_page.wait_for_function(
            "() => { const s = window.__webroomTestShare(); return s && s.overlay.muteHidden === true; }",
            timeout=20000)
        # 再等一个轮询周期确认不回弹：冻住的包数不该再翻出按钮。
        # Wait one more poll cycle and confirm it does not come back: a frozen
        # count must not flip the button out again.
        await viewer_page.wait_for_timeout(2500)
        still_hidden = await viewer_page.evaluate(
            "() => { const s = window.__webroomTestShare(); return s && s.overlay.muteHidden; }")
        assert still_hidden is True, still_hidden

        await page.click("#btn-share")
        await page.wait_for_function(
            "() => !document.querySelector('.tile[data-mid=\"share\"]')", timeout=8000)
        print("ok the mute button follows real share audio packets", flush=True)
    finally:
        await viewer_ctx.close()


async def test_share_viewer_sees_real_share_picture(page, stack, _context, browser):
    """观看的人能从真实媒体面看到共享画面。

    两人入会并等到对方摄像头可见，然后一方开始共享。观看端不注入假的共享流。
    共享窗格必须解出真实帧。

    A viewing member sees the share picture from the real media plane.

    Both members join and wait until the remote camera is visible, then one
    starts sharing. The viewer does not inject a fake share stream. The share
    tile must decode a real frame.
    """
    room = ROOM_ID + "-share-real"
    sharer = USER_ID + "-sh-real-a"
    viewer = USER_ID + "-sh-real-b"
    await install_fake_display(page, mode="ok", with_audio=False, animate=True)
    await join_as(page, stack, sharer, room_id=room)
    await await_view_rendered(page)

    viewer_ctx = await browser.new_context()
    try:
        viewer_page = await viewer_ctx.new_page()
        await join_as(viewer_page, stack, viewer, room_id=room)
        await await_view_rendered(viewer_page)
        await await_remote_camera_picture(page)
        await await_remote_camera_picture(viewer_page)

        await page.click("#btn-share")
        await page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.localActive && s.hasPc && s.serverUserID === u && s.pendingTxn === '';
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            """u => {
              const s = window.__webroomTestShare();
              return s && s.owner === u && s.hasTile && s.resolved === true;
            }""", arg=sharer, timeout=15000)
        await viewer_page.wait_for_function(
            """() => {
              const tile = document.querySelector('.tile[data-mid="share"]');
              const video = tile && tile.querySelector('video');
              return video && !video.hidden && video.videoWidth > 0 && video.videoHeight > 0;
            }""",
            timeout=15000)
        picture = await viewer_page.evaluate("""() => {
          const tile = document.querySelector('.tile[data-mid="share"]');
          const video = tile.querySelector('video');
          return {
            hidden: video.hidden,
            width: video.videoWidth,
            height: video.videoHeight,
            hint: tile.querySelector('.tile-hint').textContent,
          };
        }""")
        assert picture["hidden"] is False, picture
        assert picture["width"] > 0 and picture["height"] > 0, picture
        print("ok viewer sees the real Share picture", flush=True)
    finally:
        await viewer_ctx.close()


async def test_share_viewer_cleanup_and_next_share_via_snapshot(page, stack):
    """seat_update 里共享消失时，观看端清掉共享窗格、隐藏音频、徽标和钉住的人。
    共享那对接收轨仍留在缓存里，下一位共享者源就绪后还能再挂上。

    Viewer-side cleanup when a share disappears in seat_update: share tile, hidden
    audio, badges and the pinned member go away. The two receive tracks reserved
    for sharing stay cached, so the next sharer can attach them again once the
    source is ready."""
    await join_as(page, stack, USER_ID + "-sh-clean", room_id=ROOM_ID + "-share-clean")
    await await_first_layout(page)
    await page.evaluate("() => { window.__webroomTestDisconnect(); }")
    mids = await page.evaluate("""() => {
      const mids = window.__webroomTestLayout().layout.mids.filter(m => m.kind === 'share');
      return {
        video: (mids.find(m => m.type === 'video') || {}).mid,
        audio: (mids.find(m => m.type === 'audio') || {}).mid,
      };
    }""")
    assert mids["video"] is not None and mids["audio"] is not None, mids
    seats_x = [{"seat_id": "101", "user_id": "sharer-x", "resolved": True}]
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-x', share_resolved: false})",
        seats_x)
    await page.wait_for_function(
        "() => !!document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestView().stageIDs.includes('share')",
        timeout=5000)
    await page.evaluate("""mids => {
      const canvas = document.createElement('canvas');
      canvas.width = 64; canvas.height = 36;
      canvas.getContext('2d').fillRect(0, 0, 64, 36);
      const vstream = canvas.captureStream(5);
      const ac = new (window.AudioContext || window.webkitAudioContext)();
      const dest = ac.createMediaStreamDestination();
      const osc = ac.createOscillator();
      osc.connect(dest); osc.start();
      window.__shareStreamsX = { video: vstream, audio: dest.stream };
      window.__webroomTestRemoteStream(mids.video, vstream);
      window.__webroomTestRemoteStream(mids.audio, dest.stream);
    }""", mids)
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-x', share_resolved: true})",
        seats_x)
    await page.wait_for_function(
        "() => { const t = document.querySelector('.tile[data-mid=\"share\"]'); return t && !t.querySelector('video').hidden; }",
        timeout=5000)
    shared = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const audio = document.querySelector('audio[data-share-audio]');
      return {
        videoTracks: tile.querySelector('video').srcObject
          ? tile.querySelector('video').srcObject.getVideoTracks().length : 0,
        audioStream: !!(audio && audio.srcObject),
      };
    }""")
    assert shared["videoTracks"] >= 1 and shared["audioStream"] is True, shared

    # 共享者离开：座位清空、share 字段消失。观看者的共享节点、隐藏音频、
    # 徽标与 Pinned 全部清掉，回到单人网格。
    # The sharer leaves: the seat clears and the share fields disappear. The
    # viewer loses the share node, hidden audio, badges and Pinned, returning
    # to the solo grid.
    vacant = [{"seat_id": "101", "user_id": "", "resolved": False}]
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: '', share_resolved: false})",
        vacant)
    await page.wait_for_function(
        "() => !document.querySelector('.tile[data-mid=\"share\"]') && "
        "!document.querySelector('audio[data-share-audio]') && window.__webroomTestShare().owner === ''",
        timeout=5000)
    after = await page.evaluate("""() => {
      const view = window.__webroomTestView();
      const share = window.__webroomTestShare();
      return {
        pinned: view.pinned,
        stageIDs: view.stageIDs,
        gridIDs: view.gridIDs,
        gridHidden: view.gridHidden,
        stageViewHidden: view.stageViewHidden,
        share: share,
        tileBadge: !!document.querySelector('.tile-badge.sharing'),
        rowBadge: !!document.querySelector('.people-share-badge'),
        audio: !!document.querySelector('audio[data-share-audio]'),
      };
    }""")
    assert after["pinned"] is None and after["stageIDs"] == [], after
    assert after["gridHidden"] is False and after["stageViewHidden"] is True, after
    assert after["share"]["owner"] == "" and after["share"]["hasTile"] is False, after
    assert after["share"]["hasAudio"] is False and after["share"]["audioHasStream"] is False, after
    assert after["share"]["hasStream"] is False and after["share"]["hasPc"] is False, after
    assert after["tileBadge"] is False and after["rowBadge"] is False, after
    assert after["audio"] is False, after

    # 另一位新人开始共享且源已就绪：Share Slot 仍是入会时那条接收轨，缓存还在，
    # 画面和声音应重新挂上，不能因为上一路结束就把缓存删掉。
    # A new sharer starts with the source ready: the Share Slot is still the
    # join-time receive track, and the cache is still there, so picture and
    # sound attach again. Ending the previous Share must not drop that cache.
    seats_y = [{"seat_id": "101", "user_id": "sharer-y", "resolved": True}]
    await page.evaluate(
        "s => window.__webroomTestSeatUpdate({seats: s, share_user_id: 'sharer-y', share_resolved: true})",
        seats_y)
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return !!document.querySelector('.tile[data-mid=\"share\"]') && s.owner === 'sharer-y'; }",
        timeout=5000)
    next_share = await page.evaluate("""() => {
      const tile = document.querySelector('.tile[data-mid="share"]');
      const audio = document.querySelector('audio[data-share-audio]');
      return {
        videoHidden: tile.querySelector('video').hidden,
        videoTracks: tile.querySelector('video').srcObject
          ? tile.querySelector('video').srcObject.getVideoTracks().length : 0,
        hintHidden: tile.querySelector('.tile-hint').hidden,
        audioExists: !!audio,
        audioHasStream: !!(audio && audio.srcObject),
      };
    }""")
    assert next_share["videoHidden"] is False and next_share["videoTracks"] >= 1, next_share
    assert next_share["hintHidden"] is True, next_share
    assert next_share["audioExists"] is True and next_share["audioHasStream"] is True, next_share

    # 测试钩子换上另一组流后仍能正常显示。
    # After the test hook installs another pair of streams, display still works.
    await page.evaluate("""mids => {
      const canvas = document.createElement('canvas');
      canvas.width = 64; canvas.height = 36;
      canvas.getContext('2d').fillRect(0, 0, 64, 36);
      const vstream = canvas.captureStream(5);
      const ac = new (window.AudioContext || window.webkitAudioContext)();
      const dest = ac.createMediaStreamDestination();
      const osc = ac.createOscillator();
      osc.connect(dest); osc.start();
      window.__webroomTestRemoteStream(mids.video, vstream);
      window.__webroomTestRemoteStream(mids.audio, dest.stream);
    }""", mids)
    await page.wait_for_function(
        "() => { const t = document.querySelector('.tile[data-mid=\"share\"]'); const a = document.querySelector('audio[data-share-audio]'); return t && !t.querySelector('video').hidden && a && !!a.srcObject; }",
        timeout=5000)
    print("ok viewer share cleanup and next-share reattach", flush=True)


async def test_share_explicit_leave_cleans_local_capture_and_pc(page, stack):
    """The sharer leaving from the dock stops capture tracks, closes the share PC,
    removes share nodes and returns to the join screen."""
    await install_fake_display(page, mode="ok", with_audio=True)
    await record_peer_connections(page)
    await join_as(page, stack, USER_ID + "-sh-leave", room_id=ROOM_ID + "-share-leave-local")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.hasPc; }",
        timeout=10000)
    assert await page.evaluate("() => window.__fakePcs.length") == 2

    await page.click("#btn-leave")
    await page.wait_for_selector("#join-screen:not([hidden])", timeout=10000)
    after = await page.evaluate("""() => ({
      meetingHidden: document.getElementById('meeting-screen').hidden,
      videoState: window.__fakeDisplay.videoTrack ? window.__fakeDisplay.videoTrack.readyState : null,
      audioState: window.__fakeDisplay.audioTrack ? window.__fakeDisplay.audioTrack.readyState : null,
      sharePcState: window.__fakePcs[1] ? window.__fakePcs[1].pc.signalingState : null,
      shareTile: !!document.querySelector('.tile[data-mid="share"]'),
      shareAudio: !!document.querySelector('audio[data-share-audio]'),
      shareHook: window.__webroomTestShare(),
      btnText: document.getElementById('btn-share').textContent.trim(),
    })""")
    assert after["meetingHidden"] is True, after
    assert after["videoState"] == "ended" and after["audioState"] == "ended", after
    assert after["sharePcState"] == "closed", after
    assert after["shareTile"] is False and after["shareAudio"] is False, after
    assert after["shareHook"] is None, after
    assert after["btnText"] == "共享屏幕", after
    print("ok explicit leave cleans local share capture and PC", flush=True)


async def test_share_media_restart_returns_to_join_and_cleans_local_share(page, stack):
    """A media-plane restart clears rooms and closes joined sockets; a sharing page
    returns to the join screen with its local capture tracks stopped and share PC closed."""
    await install_fake_display(page, mode="ok", with_audio=True)
    await record_peer_connections(page)
    await join_as(page, stack, USER_ID + "-sh-restart", room_id=ROOM_ID + "-share-restart")
    await await_first_layout(page)
    await page.wait_for_timeout(100)

    await page.click("#btn-share")
    await page.wait_for_function(
        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.hasPc; }",
        timeout=10000)
    assert await page.evaluate("() => window.__fakePcs.length") == 2

    req = urllib.request.Request(
        stack.hook_base + "/hook/on_server_started",
        data=b'{"mediaServerId":"id-1","general.mediaServerId":"id-1"}',
        headers={"Content-Type": "application/json"},
        method="POST")
    with urllib.request.urlopen(req, timeout=5) as resp:
        resp.read()
    await page.wait_for_selector("#join-screen:not([hidden])", timeout=10000)
    after = await page.evaluate("""() => ({
      meetingHidden: document.getElementById('meeting-screen').hidden,
      videoState: window.__fakeDisplay.videoTrack ? window.__fakeDisplay.videoTrack.readyState : null,
      audioState: window.__fakeDisplay.audioTrack ? window.__fakeDisplay.audioTrack.readyState : null,
      sharePcState: window.__fakePcs[1] ? window.__fakePcs[1].pc.signalingState : null,
      shareTile: !!document.querySelector('.tile[data-mid="share"]'),
      shareAudio: !!document.querySelector('audio[data-share-audio]'),
      shareHook: window.__webroomTestShare(),
    })""")
    assert after["meetingHidden"] is True, after
    assert after["videoState"] == "ended" and after["audioState"] == "ended", after
    assert after["sharePcState"] == "closed", after
    assert after["shareTile"] is False and after["shareAudio"] is False, after
    assert after["shareHook"] is None, after
    print("ok media restart returns to join screen and cleans local share", flush=True)


async def share_case(media_binary, signaling_binary, headless):
    """Two- and three-Member share flow in its own Stack (max_peers 3).

    Covers the viewer stage/label/audio, a late joiner seeing the active share, same-sharer
    snapshots not stealing a pinned Member, 演讲 returning to Share, grid mode, stop
    restoration to the three-person grid and back to the two-person PiP view.
    """
    from playwright.async_api import async_playwright

    work = Path(tempfile.mkdtemp(prefix="webroom-web-share-"))
    failures = []
    try:
        with Stack(media_binary, signaling_binary, work, max_peers=3) as stack:
            settle_startup_hook_retry()
            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("webroom_CHROME") or None,
                    args=CHROME_ARGS)
                contexts = []
                try:
                    room = ROOM_ID + "-share-flow"
                    ctx_a = await browser.new_context()
                    page_a = await ctx_a.new_page()
                    await install_fake_display(page_a, mode="ok", with_audio=True)
                    await record_peer_connections(page_a)
                    contexts.append(ctx_a)
                    await join_as(page_a, stack, "alice-sc", room_id=room)

                    ctx_b = await browser.new_context()
                    page_b = await ctx_b.new_page()
                    await install_fake_display(page_b, mode="ok", with_audio=True)
                    contexts.append(ctx_b)
                    await join_as(page_b, stack, "bob-sc", room_id=room)
                    await await_view_rendered(page_a)
                    await await_view_rendered(page_b)

                    # 两人无共享时仍是今天的小窗视图，切换隐藏。
                    # Two people with no share keep today's PiP view and hidden switch.
                    pre = await page_b.evaluate("""() => ({
                      view: window.__webroomTestView(),
                      segHidden: document.querySelector('.view-seg').hidden,
                      pipCount: document.querySelectorAll('.tile.pip-float').length,
                      stripHidden: document.getElementById('strip').hidden,
                    })""")
                    assert pre["view"]["stageViewHidden"] is False and pre["view"]["gridHidden"] is True, pre
                    assert pre["segHidden"] is True, pre
                    assert len(pre["view"]["stageIDs"]) == 2, pre
                    assert pre["pipCount"] == 1, pre
                    assert pre["stripHidden"] is True, pre

                    await page_a.click("#btn-share")
                    await page_a.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile; }",
                        timeout=10000)
                    await page_b.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'alice-sc' && s.hasTile; }",
                        timeout=10000)
                    await page_b.wait_for_function(
                        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'",
                        timeout=10000)

                    viewer = await page_b.evaluate("""() => {
                      const shareTile = document.querySelector('.tile[data-mid="share"]');
                      const seatTile = document.querySelector('.tile[data-seat-id]');
                      const seatId = seatTile ? seatTile.dataset.seatId : '';
                      const audio = document.querySelector('audio[data-share-audio]');
                      const row = Array.from(document.querySelectorAll('.people-row'))
                        .find(r => r.textContent.includes('alice-sc'));
                      const view = window.__webroomTestView();
                      return {
                        seatId: seatId,
                        label: shareTile.querySelector('.share-label').textContent,
                        controls: shareTile.querySelectorAll('button, input, select').length,
                        overlay: window.__webroomTestShare().overlay,
                        audioExists: !!audio,
                        audioHidden: audio ? audio.hidden : null,
                        cameraTile: !!seatTile,
                        cameraName: seatTile ? seatTile.querySelector('.tile-name').textContent : '',
                        tileBadge: (() => {
                          const b = seatTile && seatTile.querySelector('.tile-badge.sharing');
                          return b ? b.textContent : '';
                        })(),
                        rowText: row ? row.textContent : '',
                        pinned: view.pinned,
                        stageIDs: view.stageIDs,
                        stripIDs: view.stripIDs,
                        gridHidden: view.gridHidden,
                        stageViewHidden: view.stageViewHidden,
                        segHidden: document.querySelector('.view-seg').hidden,
                        focusPressed: document.getElementById('btn-view-focus').getAttribute('aria-pressed'),
                        gridPressed: document.getElementById('btn-view-grid').getAttribute('aria-pressed'),
                        pipCount: document.querySelectorAll('.tile.pip-float').length,
                        stripHidden: document.getElementById('strip').hidden,
                        inTiles: window.__webroomTestShare().inTiles,
                        count: window.__webroomNegotiationCount,
                      };
                    }""")
                    assert viewer["label"] == "alice-sc的屏幕", viewer
                    # 停/录/静音/分辨率/全屏五个按钮加画质菜单与全屏菜单的隐藏 select。
                    # Five buttons (stop, record, mute, resolution, fullscreen)
                    # plus the hidden selects of the quality menu and the fullscreen menu.
                    assert viewer["controls"] == 7, viewer
                    assert viewer["overlay"]["hidden"] is False, viewer
                    assert viewer["overlay"]["stopHidden"] is True, viewer
                    assert viewer["overlay"]["recordHidden"] is True, viewer
                    assert viewer["overlay"]["fullscreenHidden"] is False, viewer
                    assert viewer["overlay"]["fullscreenText"] == "全屏", viewer
                    assert viewer["audioExists"] is True and viewer["audioHidden"] is True, viewer
                    assert viewer["cameraTile"] is True and viewer["cameraName"] == "alice-sc", viewer
                    assert viewer["tileBadge"] == "共享中", viewer
                    assert "共享中" in viewer["rowText"], viewer
                    assert viewer["pinned"] == "share", viewer
                    assert viewer["stageIDs"] == ["share"], viewer
                    assert "local" in viewer["stripIDs"] and viewer["seatId"] in viewer["stripIDs"], viewer
                    assert viewer["gridHidden"] is True and viewer["stageViewHidden"] is False, viewer
                    assert viewer["segHidden"] is False, "share keeps the switch visible for two people: %r" % (viewer,)
                    assert viewer["focusPressed"] == "true" and viewer["gridPressed"] == "false", viewer
                    assert viewer["pipCount"] == 0, "two people with a share never use the pip: %r" % (viewer,)
                    assert viewer["stripHidden"] is False, viewer
                    assert viewer["inTiles"] is False, viewer
                    assert viewer["count"] == 1, viewer
                    seat_id = viewer["seatId"]

                    # 点底部条里的成员：成员上大窗，Share 留条里；共享者没换时后来的
                    # seat_update 不抢回大窗；点「演讲」回到 Share。
                    # Clicking the strip member stages them and leaves Share in the strip;
                    # a later snapshot for the same sharer must not steal the stage; 演讲
                    # returns to Share.
                    await page_b.evaluate(
                        "() => { window.__shareAudioNode = document.querySelector('audio[data-share-audio]'); }")
                    assert await page_b.evaluate(
                        "id => window.__webroomTestClickTile(id)", seat_id) is True
                    await page_b.wait_for_function(
                        "id => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === id; }",
                        arg=seat_id, timeout=5000)
                    pinned = await page_b.evaluate("""() => {
                      const v = window.__webroomTestView();
                      const audio = document.querySelector('audio[data-share-audio]');
                      return {
                        pinned: v.pinned,
                        stageIDs: v.stageIDs,
                        stripIDs: v.stripIDs,
                        audioSameNode: audio === window.__shareAudioNode,
                        audioConnected: !!(audio && audio.isConnected),
                        audioHidden: !!(audio && audio.hidden),
                        pipCount: document.querySelectorAll('.tile.pip-float').length,
                      };
                    }""")
                    assert pinned["pinned"] == seat_id, pinned
                    assert pinned["stageIDs"] == [seat_id], pinned
                    assert "share" in pinned["stripIDs"], pinned
                    assert pinned["audioSameNode"] is True, pinned
                    assert pinned["audioConnected"] is True and pinned["audioHidden"] is True, pinned
                    assert pinned["pipCount"] == 0, pinned

                    ctx_c = await browser.new_context()
                    page_c = await ctx_c.new_page()
                    await install_fake_display(page_c, mode="ok", with_audio=True)
                    contexts.append(ctx_c)
                    await join_as(page_c, stack, "carol-sc", room_id=room)
                    await page_c.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'alice-sc' && s.hasTile; }",
                        timeout=10000)
                    await page_c.wait_for_function(
                        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'",
                        timeout=10000)
                    carol = await page_c.evaluate("""() => {
                      const tile = document.querySelector('.tile[data-mid="share"]');
                      const view = window.__webroomTestView();
                      const audio = document.querySelector('audio[data-share-audio]');
                      const row = Array.from(document.querySelectorAll('.people-row'))
                        .find(r => r.textContent.includes('alice-sc'));
                      return {
                        label: tile ? tile.querySelector('.share-label').textContent : null,
                        audioHidden: audio ? audio.hidden : null,
                        rowText: row ? row.textContent : '',
                        pinned: view.pinned,
                        stageIDs: view.stageIDs,
                        stripIDs: view.stripIDs,
                        order: view.order,
                        segHidden: document.querySelector('.view-seg').hidden,
                        count: window.__webroomNegotiationCount,
                      };
                    }""")
                    assert carol["label"] == "alice-sc的屏幕", carol
                    assert carol["audioHidden"] is True, carol
                    assert "共享中" in carol["rowText"], carol
                    assert carol["pinned"] == "share", carol
                    assert carol["stageIDs"] == ["share"], carol
                    assert "share" in carol["order"] and "local" in carol["order"], carol
                    assert carol["segHidden"] is False, carol
                    assert carol["count"] == 1, carol

                    # 同一共享者的新座位快照没有把 bob 的大窗抢回 Share。
                    # The same-sharer seat snapshot did not steal bob's pinned stage.
                    bob_pinned = await page_b.evaluate("""() => {
                      const v = window.__webroomTestView();
                      return { pinned: v.pinned, stageIDs: v.stageIDs, stripIDs: v.stripIDs };
                    }""")
                    assert bob_pinned["pinned"] == seat_id, bob_pinned
                    assert bob_pinned["stageIDs"] == [seat_id], bob_pinned
                    assert "share" in bob_pinned["stripIDs"], bob_pinned
                    await page_b.click("#btn-view-focus")
                    await page_b.wait_for_function(
                        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'",
                        timeout=5000)
                    await page_b.click("#btn-view-grid")
                    await page_b.wait_for_function(
                        "() => window.__webroomTestView().gridHidden === false", timeout=5000)
                    grid = await page_b.evaluate("() => window.__webroomTestView()")
                    assert "share" in grid["gridIDs"] and len(grid["gridIDs"]) == 4, grid
                    assert await page_b.evaluate("() => window.__webroomTestClickTile('share')") is True
                    await page_b.wait_for_function(
                        "() => window.__webroomTestView().stageIDs.length === 1 && window.__webroomTestView().stageIDs[0] === 'share'",
                        timeout=5000)

                    # 第二位 Member 点共享被拒绝，提示「已经有人在共享」且不碰会议。
                    # A second Member is refused with 「已经有人在共享」 and the meeting stays.
                    calls_before = await page_b.evaluate("() => window.__fakeDisplay.calls.length")
                    await page_b.click("#btn-share")
                    await page_b.wait_for_timeout(300)
                    refused = await page_b.evaluate("""() => ({
                      toast: document.getElementById('meeting-toast-text').textContent,
                      calls: window.__fakeDisplay.calls.length,
                      localActive: window.__webroomTestShare().localActive,
                      owner: window.__webroomTestShare().owner,
                      meetingVisible: !document.getElementById('meeting-screen').hidden,
                      count: window.__webroomNegotiationCount,
                    })""")
                    assert refused["toast"] == "已经有人在共享", refused
                    assert refused["calls"] == calls_before, refused
                    assert refused["localActive"] is False and refused["owner"] == "alice-sc", refused
                    assert refused["meetingVisible"] is True and refused["count"] == 1, refused

                    # 直接注入一次真实 share_start：服务端在槽上回 SHARE_BUSY，页面用
                    # 会议里的话提示，自己的摄像头、麦克风与会议屏幕都还在。
                    # Inject a real share_start as well: the server refuses SHARE_BUSY
                    # on the slot, the page toasts meeting wording, and the second
                    # Member's camera, microphone and meeting screen stay alive.
                    if await page_b.is_visible("#meeting-toast-close"):
                        await page_b.click("#meeting-toast-close")
                    bob_media_before = await page_b.evaluate("() => window.__webroomTestMediaState()")
                    assert bob_media_before["micOn"] is True and bob_media_before["camOn"] is True, bob_media_before
                    assert bob_media_before["audioTrack"] == "live" and bob_media_before["videoTrack"] == "live", bob_media_before
                    sent_busy = await page_b.evaluate(
                        "() => window.__webroomTestSend({ method: 'share_start', "
                        "transaction_id: 'raw-share-busy-1', sdp: 'v=0\\r\\n' })")
                    assert sent_busy is True, sent_busy
                    await page_b.wait_for_function(
                        "() => document.getElementById('meeting-toast-text').textContent === '已经有人在共享'",
                        timeout=5000)
                    rejected_by_server = await page_b.evaluate("""() => {
                      const video = document.querySelector('.tile[data-mid="local"] video');
                      const previewTracks = video && video.srcObject
                        ? video.srcObject.getTracks().map(t => t.readyState) : [];
                      const pc = window.__webroomTestPc();
                      const senderTracks = pc && pc.getSenders
                        ? pc.getSenders().map(s => s.track ? s.track.readyState : 'none') : [];
                      return {
                        toast: document.getElementById('meeting-toast-text').textContent,
                        meetingVisible: !document.getElementById('meeting-screen').hidden,
                        joinHidden: document.getElementById('join-screen').hidden,
                        count: window.__webroomNegotiationCount,
                        media: window.__webroomTestMediaState(),
                        share: window.__webroomTestShare(),
                        previewTracks: previewTracks,
                        senderTracks: senderTracks,
                      };
                    }""")
                    assert rejected_by_server["toast"] == "已经有人在共享", rejected_by_server
                    assert rejected_by_server["meetingVisible"] is True and rejected_by_server["joinHidden"] is True, rejected_by_server
                    assert rejected_by_server["count"] == 1, rejected_by_server
                    assert rejected_by_server["share"]["localActive"] is False, rejected_by_server
                    assert rejected_by_server["share"]["owner"] == "alice-sc", rejected_by_server
                    assert rejected_by_server["media"]["micOn"] is True and rejected_by_server["media"]["camOn"] is True, rejected_by_server
                    assert rejected_by_server["media"]["audioTrack"] == "live", rejected_by_server
                    assert rejected_by_server["media"]["videoTrack"] == "live", rejected_by_server
                    assert "live" in rejected_by_server["previewTracks"], rejected_by_server
                    assert "live" in rejected_by_server["senderTracks"], rejected_by_server

                    # 共享者自己绕过按钮再发一次 share_start：同样 SHARE_BUSY，原共享
                    # 继续，页面仍显示「停止共享」和本地画面。
                    # The active sharer bypasses the button with another share_start:
                    # SHARE_BUSY again, the original share keeps running, and the page
                    # still shows 「停止共享」 and the local capture.
                    if await page_a.is_visible("#meeting-toast-close"):
                        await page_a.click("#meeting-toast-close")
                    alice_before_dup = await page_a.evaluate("""() => ({
                      media: window.__webroomTestMediaState(),
                      share: window.__webroomTestShare(),
                    })""")
                    assert alice_before_dup["share"]["localActive"] is True and alice_before_dup["share"]["hasPc"] is True, alice_before_dup
                    assert alice_before_dup["media"]["audioTrack"] == "live" and alice_before_dup["media"]["videoTrack"] == "live", alice_before_dup
                    sent_dup = await page_a.evaluate(
                        "() => window.__webroomTestSend({ method: 'share_start', "
                        "transaction_id: 'share-start-dup-1', sdp: 'v=0\\r\\n' })")
                    assert sent_dup is True, sent_dup
                    await page_a.wait_for_function(
                        "() => document.getElementById('meeting-toast-text').textContent === '已经有人在共享'",
                        timeout=5000)
                    alice_after_dup = await page_a.evaluate("""() => ({
                      toast: document.getElementById('meeting-toast-text').textContent,
                      meetingVisible: !document.getElementById('meeting-screen').hidden,
                      count: window.__webroomNegotiationCount,
                      btnText: document.getElementById('btn-share').textContent.trim(),
                      btnLive: document.getElementById('btn-share').classList.contains('live'),
                      media: window.__webroomTestMediaState(),
                      share: window.__webroomTestShare(),
                      displayTrack: window.__fakeDisplay.videoTrack
                        ? window.__fakeDisplay.videoTrack.readyState : null,
                    })""")
                    assert alice_after_dup["toast"] == "已经有人在共享", alice_after_dup
                    assert alice_after_dup["meetingVisible"] is True and alice_after_dup["count"] == 1, alice_after_dup
                    assert alice_after_dup["btnText"] == "停止共享" and alice_after_dup["btnLive"] is True, alice_after_dup
                    assert alice_after_dup["share"]["localActive"] is True, alice_after_dup
                    assert alice_after_dup["share"]["hasPc"] is True and alice_after_dup["share"]["hasTile"] is True, alice_after_dup
                    assert alice_after_dup["share"]["owner"] == "alice-sc", alice_after_dup
                    assert alice_after_dup["share"]["serverUserID"] == "alice-sc", alice_after_dup
                    assert alice_after_dup["media"]["audioTrack"] == "live" and alice_after_dup["media"]["videoTrack"] == "live", alice_after_dup
                    assert alice_after_dup["displayTrack"] == "live", alice_after_dup
                    await page_b.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); "
                        "return s && s.owner === 'alice-sc' && s.hasTile; }",
                        timeout=5000)

                    # 共享期间共享者把一位成员钉上大窗；停止共享仍要清掉 Pinned，回到
                    # 三人网格，而不是留在这个人身上。
                    # While sharing the sharer pins a Member on stage; stopping the share
                    # still clears Pinned and returns to the three-person grid rather than
                    # staying on that Member.
                    alice_remote = await page_a.evaluate("""() => {
                      const tile = document.querySelector('.tile[data-seat-id]');
                      return tile ? tile.dataset.seatId : '';
                    }""")
                    assert alice_remote, "alice should have a remote member tile"
                    assert await page_a.evaluate(
                        "id => window.__webroomTestClickTile(id)", alice_remote) is True
                    await page_a.wait_for_function(
                        """id => {
                          const v = window.__webroomTestView();
                          return v.stageIDs.length === 1 && v.stageIDs[0] === id;
                        }""",
                        arg=alice_remote, timeout=5000)

                    # 共享者停止：三个人都回到网格，徽标/节点/标签消失。
                    # The sharer stops: all three return to the grid and badges/nodes/labels
                    # disappear.
                    await page_a.click("#btn-share")
                    for name, pg in [("alice", page_a), ("bob", page_b), ("carol", page_c)]:
                        await pg.wait_for_function(
                            "() => !document.querySelector('.tile[data-mid=\"share\"]') && window.__webroomTestShare().owner === ''",
                            timeout=10000)
                        await pg.wait_for_function(
                            "() => window.__webroomTestView().gridHidden === false", timeout=10000)
                        stopped = await pg.evaluate("""() => {
                          const v = window.__webroomTestView();
                          return {
                            pinned: v.pinned,
                            gridHidden: v.gridHidden,
                            stageViewHidden: v.stageViewHidden,
                            gridIDs: v.gridIDs,
                            segHidden: document.querySelector('.view-seg').hidden,
                            tileBadge: !!document.querySelector('.tile-badge.sharing'),
                            rowBadge: !!document.querySelector('.people-share-badge'),
                            audio: !!document.querySelector('audio[data-share-audio]'),
                            btnText: document.getElementById('btn-share').textContent.trim(),
                            count: window.__webroomNegotiationCount,
                          };
                        }""")
                        assert stopped["pinned"] is None, (name, stopped)
                        assert stopped["gridHidden"] is False and stopped["stageViewHidden"] is True, (name, stopped)
                        assert len(stopped["gridIDs"]) == 3, (name, stopped)
                        assert stopped["segHidden"] is False, (name, stopped)
                        assert stopped["tileBadge"] is False and stopped["rowBadge"] is False, (name, stopped)
                        assert stopped["audio"] is False, (name, stopped)
                        assert stopped["count"] == 1, (name, stopped)
                        if name == "alice":
                            assert stopped["btnText"] == "共享屏幕", (name, stopped)

                    # 回到两人无共享：重新收起切换按钮并回到 PiP。
                    # Back to two people without a share: the switch hides again and PiP returns.
                    await ctx_c.close()
                    contexts.remove(ctx_c)
                    await page_a.wait_for_function(
                        """() => {
                          const v = window.__webroomTestView();
                          return v && v.gridHidden === true && v.stageViewHidden === false &&
                            document.querySelector('.view-seg').hidden === true &&
                            Array.from(document.querySelectorAll('.tile[data-seat-id]')).length === 1;
                        }""",
                        timeout=10000)
                    restored = await page_a.evaluate("""() => {
                      const v = window.__webroomTestView();
                      return {
                        view: v,
                        pipCount: document.querySelectorAll('.tile.pip-float').length,
                        stripHidden: document.getElementById('strip').hidden,
                      };
                    }""")
                    assert len(restored["view"]["stageIDs"]) == 2, restored
                    assert restored["view"]["pinned"] is None, restored
                    assert restored["pipCount"] == 1, restored
                    assert restored["stripHidden"] is True, restored
                finally:
                    for context in contexts:
                        try:
                            await context.close()
                        except Exception:
                            pass
                    await browser.close()
            if failures:
                stack.dump_logs()
    except Exception as exc:  # noqa: BLE001 - report every failure
        failures.append(("share", exc))
        print("FAIL share flow: %s" % exc, flush=True)
        import traceback
        traceback.print_exc()
    finally:
        if not failures:
            shutil.rmtree(work, ignore_errors=True)
        else:
            print("artifacts kept in %s" % work, flush=True)
    if not failures:
        print("ok share viewer, late joiner and stop restoration", flush=True)
    for name, exc in failures:
        print("FAIL %s: %s" % (name, exc), flush=True)
    return 1 if failures else 0


async def share_host_stop_case(media_binary, signaling_binary, headless):
    """Three-Member Host-stops-a-share flow in its own Stack (max_peers 3).

    Host + sharer + viewer: the Host gets 停止共享 in the hover overlay over the
    shared picture, never on the sharer's camera Tile rail; the sharer sees it on
    their own share overlay, the plain viewer sees none; a non-Host is refused by
    the server; Host-muting or restoring the sharer's microphone or camera leaves
    the Share running; a Host stop request against a non-sharer gets a clear
    failure; clicking 停止共享 toasts the sharer 「主持人已停止你的共享」, drops the
    Share on all three pages, and the freed slot starts a new Share.
    """
    from playwright.async_api import async_playwright

    work = Path(tempfile.mkdtemp(prefix="webroom-web-host-stop-"))
    failures = []
    try:
        with Stack(media_binary, signaling_binary, work, max_peers=3) as stack:
            settle_startup_hook_retry()
            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("webroom_CHROME") or None,
                    args=CHROME_ARGS)
                contexts = []
                try:
                    room = ROOM_ID + "-share-host-stop"
                    host_name = "alice-hs"
                    sharer_name = "bob-hs"
                    viewer_name = "carol-hs"

                    host_ctx = await browser.new_context()
                    contexts.append(host_ctx)
                    host = await host_ctx.new_page()
                    await install_fake_display(host, mode="ok", with_audio=True)
                    await capture_signaling_ws(host)
                    await join_as(host, stack, host_name, room_id=room)

                    sharer_ctx = await browser.new_context()
                    contexts.append(sharer_ctx)
                    sharer = await sharer_ctx.new_page()
                    await install_fake_display(sharer, mode="ok", with_audio=True)
                    await capture_signaling_ws(sharer)
                    await join_as(sharer, stack, sharer_name, room_id=room)

                    viewer_ctx = await browser.new_context()
                    contexts.append(viewer_ctx)
                    viewer = await viewer_ctx.new_page()
                    await install_fake_display(viewer, mode="ok", with_audio=True)
                    await capture_signaling_ws(viewer)
                    await join_as(viewer, stack, viewer_name, room_id=room)

                    for pg in (host, sharer, viewer):
                        await await_view_rendered(pg)

                    async def wait_tile(pg, name):
                        await pg.wait_for_function(
                            """(name) => Array.from(document.querySelectorAll('.tile[data-seat-id]'))
                                 .some(t => (t.querySelector('.tile-name') || {}).textContent === name)""",
                            arg=name, timeout=10000)

                    await wait_tile(host, sharer_name)
                    await wait_tile(host, viewer_name)
                    await wait_tile(sharer, host_name)
                    await wait_tile(sharer, viewer_name)
                    await wait_tile(viewer, host_name)
                    await wait_tile(viewer, sharer_name)

                    async def probe_pages():
                        out = {}
                        for label, pg in (("host", host), ("sharer", sharer), ("viewer", viewer)):
                            out[label] = await pg.evaluate("""() => {
                              const share = window.__webroomTestShare();
                              const view = window.__webroomTestView();
                              const toast = document.getElementById('meeting-toast');
                              const text = document.getElementById('meeting-toast-text');
                              return {
                                owner: share ? share.owner : null,
                                localActive: share ? !!share.localActive : null,
                                hasTile: share ? !!share.hasTile : null,
                                hasPc: share ? !!share.hasPc : null,
                                hasStream: share ? !!share.hasStream : null,
                                pendingTxn: share ? (share.pendingTxn || '') : null,
                                serverUserID: share ? share.serverUserID : null,
                                shareUserID: view ? view.shareUserID : null,
                                overlay: share ? share.overlay : null,
                                tileShareStopCount: document.querySelectorAll('.tile-share-stop').length,
                                negotiations: window.__webroomNegotiationCount,
                                toastVisible: !!(toast && !toast.hidden),
                                toastText: text ? text.textContent : '',
                              };
                            }""")
                        return out

                    async def assert_share_kept(label):
                        state = await probe_pages()
                        for name, s in state.items():
                            assert s["owner"] == sharer_name and s["hasTile"] is True, (label, name, s)
                            assert s["serverUserID"] == sharer_name and s["shareUserID"] == sharer_name, \
                                (label, name, s)
                            assert s["negotiations"] == 1, (label, name, s)
                        assert state["sharer"]["localActive"] is True and state["sharer"]["hasPc"] is True, \
                            (label, state["sharer"])
                        for name, s in state.items():
                            assert s["tileShareStopCount"] == 0, (label, name, s)
                        assert state["host"]["overlay"]["hidden"] is False and \
                            state["host"]["overlay"]["stopHidden"] is False and \
                            state["host"]["overlay"]["recordHidden"] is False, (label, state["host"])
                        assert state["sharer"]["overlay"]["hidden"] is False and \
                            state["sharer"]["overlay"]["stopHidden"] is False and \
                            state["sharer"]["overlay"]["recordHidden"] is True, (label, state["sharer"])
                        assert state["viewer"]["overlay"]["hidden"] is False and \
                            state["viewer"]["overlay"]["stopHidden"] is True and \
                            state["viewer"]["overlay"]["recordHidden"] is True and \
                            state["viewer"]["overlay"]["fullscreenHidden"] is False, \
                            (label, state["viewer"])
                        return state

                    # 无共享时谁都没有停止共享入口。
                    # With no Share nobody has a stop-share entry.
                    for label, pg in (("host", host), ("sharer", sharer), ("viewer", viewer)):
                        idle = await pg.evaluate("""() => ({
                          tileShareStop: document.querySelectorAll('.tile-share-stop').length,
                          overlay: document.getElementById('share-overlay'),
                        })""")
                        assert idle["tileShareStop"] == 0, (label, idle)
                        assert idle["overlay"] is None, (label, idle)

                    await sharer.click("#btn-share")
                    for pg in (host, sharer, viewer):
                        await pg.wait_for_function(
                            """(name) => {
                              const s = window.__webroomTestShare();
                              return s && s.owner === name && s.hasTile && s.serverUserID === name;
                            }""",
                            arg=sharer_name, timeout=10000)

                    host_overlay = await host.evaluate("""(name) => {
                      const tile = Array.from(document.querySelectorAll('.tile[data-seat-id]'))
                        .find(t => (t.querySelector('.tile-name') || {}).textContent === name);
                      const shareTile = document.querySelector('.tile[data-mid="share"]');
                      const overlay = document.getElementById('share-overlay');
                      const stop = document.getElementById('share-overlay-stop');
                      const rec = document.getElementById('share-overlay-record');
                      const stopRect = stop ? stop.querySelector('svg rect') : null;
                      return {
                        seatId: tile ? tile.dataset.seatId : '',
                        railButtons: tile ? Array.from(tile.querySelectorAll('.tile-rail button'))
                          .map(b => b.className) : [],
                        tileShareStop: document.querySelectorAll('.tile-share-stop').length,
                        overlayInShareTile: !!(shareTile && overlay && shareTile.contains(overlay)),
                        overlayHidden: overlay ? overlay.hidden : null,
                        opacity: overlay ? getComputedStyle(overlay).opacity : null,
                        pointerEvents: overlay ? getComputedStyle(overlay).pointerEvents : null,
                        stopHidden: stop ? stop.hidden : null,
                        stopText: stop ? stop.textContent.trim() : '',
                        recordHidden: rec ? rec.hidden : null,
                        recordText: rec ? rec.textContent.trim() : '',
                        stopRect: stopRect ? {
                          x: stopRect.getAttribute('x'), y: stopRect.getAttribute('y'),
                          w: stopRect.getAttribute('width'), h: stopRect.getAttribute('height'),
                        } : null,
                      };
                    }""", sharer_name)
                    assert host_overlay["seatId"], host_overlay
                    assert host_overlay["tileShareStop"] == 0, host_overlay
                    assert "tile-share-stop" not in " ".join(host_overlay["railButtons"]), host_overlay
                    assert host_overlay["overlayInShareTile"] is True, host_overlay
                    assert host_overlay["overlayHidden"] is False, host_overlay
                    assert host_overlay["opacity"] == "0" and host_overlay["pointerEvents"] == "none", \
                        host_overlay
                    assert host_overlay["stopHidden"] is False and host_overlay["stopText"] == "停止共享", \
                        host_overlay
                    assert host_overlay["recordHidden"] is False and \
                        host_overlay["recordText"] == "录制共享", host_overlay
                    assert host_overlay["stopRect"] == {"x": "7", "y": "7", "w": "10", "h": "10"}, \
                        host_overlay
                    seat_id = host_overlay["seatId"]

                    # Host 把鼠标移到共享画面上才看到停止/录制控件。
                    await host.hover('.tile[data-mid="share"]')
                    await host.wait_for_function(
                        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
                        timeout=3000)
                    await host.mouse.move(5, 5)

                    for label, pg in (("sharer", sharer), ("viewer", viewer)):
                        non_host = await pg.evaluate("""() => {
                          const share = window.__webroomTestShare();
                          return {
                            overlay: share ? share.overlay : null,
                            tileShareStop: document.querySelectorAll('.tile-share-stop').length,
                          };
                        }""")
                        assert non_host["tileShareStop"] == 0, (label, non_host)
                        if label == "sharer":
                            assert non_host["overlay"]["hidden"] is False and \
                                non_host["overlay"]["stopHidden"] is False and \
                                non_host["overlay"]["recordHidden"] is True, (label, non_host)
                        else:
                            assert non_host["overlay"]["hidden"] is False and \
                                non_host["overlay"]["stopHidden"] is True and \
                                non_host["overlay"]["recordHidden"] is True and \
                                non_host["overlay"]["fullscreenHidden"] is False, (label, non_host)

                    # 目标端只认指名自己的中继：别的/伪造/缺失的 user_id 都忽略；
                    # 不在共享的人收到指名自己的帧也安全忽略。
                    # The target applies only a relay naming itself: another,
                    # forged, or missing user_id is ignored, and someone who is
                    # not sharing safely ignores even a frame naming them.
                    forged = await sharer.evaluate("""(other) => {
                      window.__webroomTestSignal({ method: 'host_share_stop', user_id: other });
                      window.__webroomTestSignal({ method: 'host_share_stop' });
                      const s = window.__webroomTestShare();
                      return {
                        owner: s.owner, localActive: !!s.localActive, hasPc: !!s.hasPc,
                        toast: document.getElementById('meeting-toast-text').textContent,
                      };
                    }""", viewer_name)
                    assert forged["owner"] == sharer_name and forged["localActive"] is True and \
                        forged["hasPc"] is True, forged
                    assert "主持人已停止你的共享" not in forged["toast"], forged
                    ignored = await viewer.evaluate("""(selfName) => {
                      window.__webroomTestSignal({ method: 'host_share_stop', user_id: selfName });
                      const s = window.__webroomTestShare();
                      return {
                        owner: s.owner, localActive: !!s.localActive,
                        toast: document.getElementById('meeting-toast-text').textContent,
                      };
                    }""", viewer_name)
                    assert ignored["owner"] == sharer_name and ignored["localActive"] is False, ignored
                    assert ignored["toast"] != "主持人已停止你的共享", ignored

                    # 窄窗口、抽屉合上：Host 的共享悬停层仍在共享画面上工作。
                    # Narrow window with the drawer closed: the Host's share overlay still
                    # works over the shared picture.
                    await host.set_viewport_size({"width": 800, "height": 720})
                    await host.wait_for_function(
                        """() => {
                          const s = window.__webroomTestSidebar();
                          return s && s.narrow === true && s.drawerOpen === false;
                        }""",
                        timeout=5000)
                    await host.hover('.tile[data-mid="share"]')
                    await host.wait_for_function(
                        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
                        timeout=3000)
                    narrow = await host.evaluate("""() => {
                      const stop = document.getElementById('share-overlay-stop');
                      const r = stop ? stop.getBoundingClientRect() : null;
                      return {
                        overlayHidden: document.getElementById('share-overlay').hidden,
                        stopHidden: stop ? stop.hidden : null,
                        stopRect: r ? { width: r.width, height: r.height } : null,
                        tileShareStop: document.querySelectorAll('.tile-share-stop').length,
                      };
                    }""")
                    assert narrow["overlayHidden"] is False and narrow["stopHidden"] is False, narrow
                    assert narrow["stopRect"]["width"] > 0 and narrow["stopRect"]["height"] > 0, narrow
                    assert narrow["tileShareStop"] == 0, narrow
                    await host.mouse.move(5, 5)

                    tile_locator = host.locator('.tile[data-seat-id="%s"]' % seat_id)
                    await tile_locator.hover()
                    await tile_locator.locator(".tile-mute-audio").click()
                    await sharer.wait_for_function(
                        """() => {
                          const h = window.__webroomTestHostMute();
                          return h && h.hostMutedAudio === true && h.micOn === false;
                        }""",
                        timeout=10000)
                    await assert_share_kept("host_mute audio")

                    await tile_locator.hover()
                    await tile_locator.locator(".tile-mute-video").click()
                    await sharer.wait_for_function(
                        """() => {
                          const h = window.__webroomTestHostMute();
                          return h && h.hostMutedVideo === true && h.camOn === false;
                        }""",
                        timeout=10000)
                    await assert_share_kept("host_mute video")

                    await host.evaluate("""(name) => {
                      window.__webroomTestWs.send(JSON.stringify({
                        method: 'host_unmute', user_id: name, audio: true, video: false,
                      }));
                    }""", sharer_name)
                    await sharer.wait_for_function(
                        """() => {
                          const h = window.__webroomTestHostMute();
                          return h && h.hostMutedAudio === false && h.micOn === true;
                        }""",
                        timeout=10000)
                    await assert_share_kept("host_unmute audio")

                    # 不是 Host 的人不能停止别人的共享：页面无入口，绕过页面直接
                    # 发协议帧也被服务端拒绝，Share 保持。
                    # A non-Host cannot stop someone else's Share: no page entry, and a
                    # raw protocol frame bypassing the page is refused by the server while
                    # the Share stays up.
                    await viewer.evaluate("""(target) => {
                      window.__webroomTestWs.send(JSON.stringify({
                        method: 'host_share_stop',
                        transaction_id: 'raw-viewer-host-stop',
                        user_id: target,
                      }));
                    }""", sharer_name)
                    await viewer.wait_for_function(
                        """() => document.getElementById('meeting-toast-text').textContent ===
                          '只有 Host 可以停止别人的共享'""",
                        timeout=5000)
                    await assert_share_kept("non-host raw host_share_stop")

                    # Host 对一个没在共享的人发停止：得到明确的会议用语失败，Share 不动。
                    # The Host asking to stop someone who is not sharing gets a clear
                    # meeting-worded failure and the Share is untouched.
                    await host.evaluate("""(target) => {
                      window.__webroomTestWs.send(JSON.stringify({
                        method: 'host_share_stop',
                        transaction_id: 'raw-host-stop-non-sharer',
                        user_id: target,
                      }));
                    }""", viewer_name)
                    await host.wait_for_function(
                        """() => document.getElementById('meeting-toast-text').textContent ===
                          '对方没有在共享'""",
                        timeout=5000)
                    await assert_share_kept("host stop non-sharer error")

                    # Host 悬浮共享画面并点停止共享：对方看到提示，三人都失去 Share，
                    # 槽位空闲。
                    # The Host hovers the shared picture and clicks 停止共享: the sharer
                    # sees the sentence, all three lose the Share, and the slot is free.
                    await host.hover('.tile[data-mid="share"]')
                    await host.wait_for_function(
                        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
                        timeout=3000)
                    await host.click("#share-overlay-stop")
                    await sharer.wait_for_function(
                        """() => document.getElementById('meeting-toast-text').textContent ===
                          '主持人已停止你的共享'""",
                        timeout=5000)
                    for name, pg in (("host", host), ("sharer", sharer), ("viewer", viewer)):
                        await pg.wait_for_function(
                            """() => {
                              const s = window.__webroomTestShare();
                              const v = window.__webroomTestView();
                              return s && !s.localActive && s.owner === '' && !s.hasTile &&
                                !s.hasPc && !s.hasStream && s.serverUserID === '' &&
                                v.shareUserID === '' && !document.querySelector('.tile[data-mid="share"]');
                            }""",
                            timeout=10000)
                    await sharer.wait_for_timeout(300)
                    stopped = await probe_pages()
                    for name, s in stopped.items():
                        assert s["owner"] == "" and s["hasTile"] is False, (name, s)
                        assert s["overlay"] is None and s["tileShareStopCount"] == 0, (name, s)
                        assert s["negotiations"] == 1, (name, s)
                    assert stopped["sharer"]["toastText"] == "主持人已停止你的共享", stopped["sharer"]
                    assert stopped["sharer"]["localActive"] is False and \
                        stopped["sharer"]["hasPc"] is False, stopped["sharer"]
                    sharer_btn = await sharer.evaluate("""() => ({
                      text: document.getElementById('btn-share').textContent.trim(),
                      aria: document.getElementById('btn-share').getAttribute('aria-label'),
                    })""")
                    assert sharer_btn["text"] == "共享屏幕" and sharer_btn["aria"] == "共享屏幕", sharer_btn

                    # 槽位空闲：非 Host 的旁观者可以开始新的一路共享，Host 的停止入口跟着
                    # 当前共享者走，随后共享者用底栏按钮正常停止。
                    # The freed slot accepts a new Share from the non-Host viewer; the
                    # Host entry follows the current sharer, who then stops from the dock.
                    await viewer.click("#btn-share")
                    for pg in (host, sharer, viewer):
                        await pg.wait_for_function(
                            """(name) => {
                              const s = window.__webroomTestShare();
                              return s && s.owner === name && s.hasTile && s.serverUserID === name;
                            }""",
                            arg=viewer_name, timeout=10000)
                    moved = await host.evaluate("""() => {
                      const share = window.__webroomTestShare();
                      return {
                        owner: share ? share.owner : '',
                        overlay: share ? share.overlay : null,
                        tileShareStop: document.querySelectorAll('.tile-share-stop').length,
                      };
                    }""")
                    assert moved["owner"] == viewer_name, moved
                    assert moved["overlay"]["hidden"] is False and \
                        moved["overlay"]["stopHidden"] is False and \
                        moved["overlay"]["recordHidden"] is False, moved
                    assert moved["tileShareStop"] == 0, moved
                    await host.hover('.tile[data-mid="share"]')
                    await host.wait_for_function(
                        "() => getComputedStyle(document.getElementById('share-overlay')).opacity === '1'",
                        timeout=3000)
                    await host.mouse.move(5, 5)
                    await viewer.click("#btn-share")
                    for pg in (host, sharer, viewer):
                        await pg.wait_for_function(
                            """() => {
                              const s = window.__webroomTestShare();
                              return s && !s.localActive && s.owner === '' && !s.hasTile &&
                                s.serverUserID === '';
                            }""",
                            timeout=10000)
                finally:
                    for context in contexts:
                        try:
                            await context.close()
                        except Exception:
                            pass
                    await browser.close()
            if failures:
                stack.dump_logs()
    except Exception as exc:  # noqa: BLE001 - report every failure
        failures.append(("share_host_stop", exc))
        print("FAIL share host stop flow: %s" % exc, flush=True)
        import traceback
        traceback.print_exc()
    finally:
        if not failures:
            shutil.rmtree(work, ignore_errors=True)
        else:
            print("artifacts kept in %s" % work, flush=True)
    if not failures:
        print("ok host stops another member's share from the share overlay, narrow too", flush=True)
    for name, exc in failures:
        print("FAIL %s: %s" % (name, exc), flush=True)
    return 1 if failures else 0


async def share_leave_takeover_case(media_binary, signaling_binary, headless):
    """Share disappearance on the sharer leaving/connecting and on same-user takeover.

    A viewer in a three-person room loses the Share stage, strip slot, badges and
    hidden audio when the sharer's socket dies, returning to the two-person PiP view;
    the freed slot accepts a new sharer. Re-entering with the same user_id clears the
    old page's share transport, the viewer loses the old Share, the new page does not
    start sharing on its own, and the slot is free for someone to start a new share.
    """
    from playwright.async_api import async_playwright

    work = Path(tempfile.mkdtemp(prefix="webroom-web-share-leave-"))
    failures = []
    share_gone_js = """() => {
      const s = window.__webroomTestShare();
      return s && s.owner === '' && !document.querySelector('.tile[data-mid="share"]') &&
        !document.querySelector('audio[data-share-audio]') &&
        !document.querySelector('.tile-badge.sharing') &&
        !document.querySelector('.people-share-badge');
    }"""
    try:
        with Stack(media_binary, signaling_binary, work, max_peers=3) as stack:
            settle_startup_hook_retry()
            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("webroom_CHROME") or None,
                    args=CHROME_ARGS)
                contexts = []
                try:
                    # ---- 1) 共享者断线离开：观看者失去 Share、视图恢复、槽空闲 ----
                    # ---- 1) sharer disconnects: viewers lose Share, view restores, slot frees ----
                    room_leave = ROOM_ID + "-share-leave"
                    ctx_a = await browser.new_context()
                    page_a = await ctx_a.new_page()
                    await install_fake_display(page_a, mode="ok", with_audio=True)
                    contexts.append(ctx_a)
                    await join_as(page_a, stack, "alice-lv", room_id=room_leave)

                    ctx_b = await browser.new_context()
                    page_b = await ctx_b.new_page()
                    await install_fake_display(page_b, mode="ok", with_audio=True)
                    contexts.append(ctx_b)
                    await join_as(page_b, stack, "bob-lv", room_id=room_leave)

                    ctx_c = await browser.new_context()
                    page_c = await ctx_c.new_page()
                    await install_fake_display(page_c, mode="ok", with_audio=True)
                    contexts.append(ctx_c)
                    await join_as(page_c, stack, "carol-lv", room_id=room_leave)

                    for pg in (page_a, page_b, page_c):
                        await await_view_rendered(pg)
                    await page_a.wait_for_timeout(150)

                    await page_a.click("#btn-share")
                    await page_a.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.hasPc; }",
                        timeout=10000)
                    for name, pg in (("bob", page_b), ("carol", page_c)):
                        await pg.wait_for_function(
                            "() => { const s = window.__webroomTestShare(); return s && s.owner === 'alice-lv' && s.hasTile && !!document.querySelector('audio[data-share-audio]'); }",
                            timeout=10000)
                        await pg.wait_for_function(
                            "() => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === 'share'; }",
                            timeout=10000)

                    # 共享者直接关掉页面（WebSocket 断开、没有 leave 帧）。
                    # The sharer closes the page outright (socket dies, no leave frame).
                    await ctx_a.close()
                    contexts.remove(ctx_a)

                    for name, pg in (("bob", page_b), ("carol", page_c)):
                        await pg.wait_for_function(share_gone_js, timeout=15000)
                        await pg.wait_for_function(
                            """() => { const v = window.__webroomTestView();
                              return v.gridHidden === true && v.stageViewHidden === false &&
                                v.stageIDs.length === 2 && document.querySelector('.view-seg').hidden === true; }""",
                            timeout=10000)
                        gone = await pg.evaluate("""() => {
                          const view = window.__webroomTestView();
                          const share = window.__webroomTestShare();
                          return {
                            view: view,
                            share: share,
                            audio: !!document.querySelector('audio[data-share-audio]'),
                            tileBadge: !!document.querySelector('.tile-badge.sharing'),
                            rowBadge: !!document.querySelector('.people-share-badge'),
                          };
                        }""")
                        assert gone["view"]["pinned"] is None, (name, gone)
                        assert "share" not in gone["view"]["stageIDs"], (name, gone)
                        assert "share" not in gone["view"]["stripIDs"], (name, gone)
                        assert gone["share"]["owner"] == "" and gone["share"]["hasTile"] is False, (name, gone)
                        assert gone["share"]["hasAudio"] is False, (name, gone)
                        assert gone["share"]["audioHasStream"] is False, (name, gone)
                        assert gone["share"]["localActive"] is False and gone["share"]["hasPc"] is False, (name, gone)
                        assert gone["audio"] is False, (name, gone)
                        assert gone["tileBadge"] is False and gone["rowBadge"] is False, (name, gone)

                    # 槽空闲：剩下的 bob 能开始新共享，carol 看见的是新的共享者。
                    # The slot is free: remaining bob starts a fresh share and carol sees him.
                    await page_b.click("#btn-share")
                    await page_b.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.hasPc; }",
                        timeout=10000)
                    await page_c.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'bob-lv' && s.hasTile; }",
                        timeout=10000)
                    for ctx in (ctx_b, ctx_c):
                        await ctx.close()
                        contexts.remove(ctx)

                    # ---- 2) 同一 userId Takeover：旧共享消失，新页面不自动共享 ----
                    # ---- 2) same-userId takeover: old share gone, new page not sharing ----
                    room_takeover = ROOM_ID + "-share-takeover"
                    ctx_t1 = await browser.new_context()
                    page_t1 = await ctx_t1.new_page()
                    await install_fake_display(page_t1, mode="ok", with_audio=True)
                    await record_peer_connections(page_t1)
                    contexts.append(ctx_t1)
                    await join_as(page_t1, stack, "alice-tk", room_id=room_takeover)

                    ctx_t2 = await browser.new_context()
                    page_t2 = await ctx_t2.new_page()
                    await install_fake_display(page_t2, mode="ok", with_audio=True)
                    contexts.append(ctx_t2)
                    await join_as(page_t2, stack, "bob-tk", room_id=room_takeover)

                    await await_view_rendered(page_t1)
                    await await_view_rendered(page_t2)
                    await page_t1.wait_for_timeout(150)

                    await page_t1.click("#btn-share")
                    await page_t1.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.hasPc; }",
                        timeout=10000)
                    await page_t2.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'alice-tk' && s.hasTile && !!document.querySelector('audio[data-share-audio]'); }",
                        timeout=10000)
                    await page_t2.wait_for_function(
                        "() => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === 'share'; }",
                        timeout=10000)

                    ctx_t1b = await browser.new_context()
                    page_t1b = await ctx_t1b.new_page()
                    await install_fake_display(page_t1b, mode="ok", with_audio=True)
                    contexts.append(ctx_t1b)
                    await join_as(page_t1b, stack, "alice-tk", room_id=room_takeover)

                    # 观看者：旧 Share 消失、徽标与隐藏音频清理，回到两人 PiP。
                    # Viewer: old Share, badges and hidden audio disappear, back to two-person PiP.
                    await page_t2.wait_for_function(share_gone_js, timeout=15000)
                    await page_t2.wait_for_function(
                        """() => { const v = window.__webroomTestView();
                          return v.gridHidden === true && v.stageViewHidden === false &&
                            v.stageIDs.length === 2 && document.querySelector('.view-seg').hidden === true; }""",
                        timeout=10000)
                    viewer_gone = await page_t2.evaluate("""() => {
                      const view = window.__webroomTestView();
                      const share = window.__webroomTestShare();
                      return {
                        view: view,
                        share: share,
                        audio: !!document.querySelector('audio[data-share-audio]'),
                        tileBadge: !!document.querySelector('.tile-badge.sharing'),
                        rowBadge: !!document.querySelector('.people-share-badge'),
                      };
                    }""")
                    assert viewer_gone["view"]["pinned"] is None, viewer_gone
                    assert "share" not in viewer_gone["view"]["stageIDs"], viewer_gone
                    assert "share" not in viewer_gone["view"]["stripIDs"], viewer_gone
                    assert viewer_gone["share"]["owner"] == "" and viewer_gone["share"]["hasTile"] is False, viewer_gone
                    assert viewer_gone["share"]["hasAudio"] is False, viewer_gone
                    assert viewer_gone["share"]["audioHasStream"] is False, viewer_gone
                    assert viewer_gone["audio"] is False, viewer_gone
                    assert viewer_gone["tileBadge"] is False and viewer_gone["rowBadge"] is False, viewer_gone

                    # 新页面：正常完成入会协商，不在共享，也没有调用 getDisplayMedia。
                    # New page: negotiated normally, not sharing, never called getDisplayMedia.
                    new_page_state = await page_t1b.evaluate("""() => ({
                      share: window.__webroomTestShare(),
                      displayCalls: window.__fakeDisplay.calls.length,
                      tile: !!document.querySelector('.tile[data-mid="share"]'),
                      audio: !!document.querySelector('audio[data-share-audio]'),
                      count: window.__webroomNegotiationCount,
                    })""")
                    assert new_page_state["share"]["owner"] == "", new_page_state
                    assert new_page_state["share"]["localActive"] is False, new_page_state
                    assert new_page_state["share"]["hasPc"] is False, new_page_state
                    assert new_page_state["share"]["hasTile"] is False, new_page_state
                    assert new_page_state["displayCalls"] == 0, new_page_state
                    assert new_page_state["tile"] is False and new_page_state["audio"] is False, new_page_state
                    assert new_page_state["count"] == 1, new_page_state

                    # 旧页面：被接管断开后回入会屏，本地捕获轨停止、共享 PC 关闭、节点清掉。
                    # Old page: displaced and returned to join screen, capture stopped, share PC closed, nodes gone.
                    await page_t1.wait_for_selector("#join-screen:not([hidden])", timeout=10000)
                    old_page_state = await page_t1.evaluate("""() => ({
                      meetingHidden: document.getElementById('meeting-screen').hidden,
                      videoState: window.__fakeDisplay.videoTrack ? window.__fakeDisplay.videoTrack.readyState : null,
                      audioState: window.__fakeDisplay.audioTrack ? window.__fakeDisplay.audioTrack.readyState : null,
                      sharePcState: window.__fakePcs[1] ? window.__fakePcs[1].pc.signalingState : null,
                      tile: !!document.querySelector('.tile[data-mid="share"]'),
                      audio: !!document.querySelector('audio[data-share-audio]'),
                    })""")
                    assert old_page_state["meetingHidden"] is True, old_page_state
                    assert old_page_state["videoState"] == "ended", old_page_state
                    if old_page_state["audioState"] is not None:
                        assert old_page_state["audioState"] == "ended", old_page_state
                    assert old_page_state["sharePcState"] == "closed", old_page_state
                    assert old_page_state["tile"] is False and old_page_state["audio"] is False, old_page_state

                    # 槽空闲：观看者 bob 在接管后能开始新共享，新页面看见它。
                    # Slot is free: viewer bob starts a fresh share after the takeover and the new page sees it.
                    await page_t2.click("#btn-share")
                    await page_t2.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.localActive && s.hasTile && s.hasPc; }",
                        timeout=10000)
                    await page_t1b.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'bob-tk' && s.hasTile; }",
                        timeout=10000)
                    await page_t1b.wait_for_function(
                        "() => { const v = window.__webroomTestView(); return v.stageIDs.length === 1 && v.stageIDs[0] === 'share'; }",
                        timeout=10000)
                    print("ok share leave and takeover clear viewer and new page", flush=True)
                finally:
                    for context in contexts:
                        try:
                            await context.close()
                        except Exception:
                            pass
                    await browser.close()
            if failures:
                stack.dump_logs()
    except Exception as exc:  # noqa: BLE001 - report every failure
        failures.append(("share_leave_takeover", exc))
        print("FAIL share leave/takeover: %s" % exc, flush=True)
        import traceback
        traceback.print_exc()
    finally:
        if not failures:
            shutil.rmtree(work, ignore_errors=True)
        else:
            print("artifacts kept in %s" % work, flush=True)
    if not failures:
        print("ok share leave and takeover flow", flush=True)
    for name, exc in failures:
        print("FAIL %s: %s" % (name, exc), flush=True)
    return 1 if failures else 0


async def run(media_binary, signaling_binary, headless, only=""):
    from playwright.async_api import async_playwright

    # 逗号分隔的子串过滤，只跑单页用例：红绿循环里整组多浏览器栈太贵。
    # Comma-separated substring filter over the single-page cases: the
    # multi-browser stacks are too expensive to start inside a red-green loop.
    only = [s for s in only.split(",") if s]

    work = Path(tempfile.mkdtemp(prefix="webroom-web-"))
    failures = []
    try:
        with Stack(media_binary, signaling_binary, work) as stack:
            settle_startup_hook_retry()
            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("webroom_CHROME") or None,
                    args=CHROME_ARGS)
                try:
                    # 每个条目接受 (page, stack) 或 (page, stack, context, browser)。
                    # 多浏览器用例需要自己的第二个上下文，因此会拿到浏览器句柄；
                    # 只用一套签名会逼每个单页用例接受它用不到的参数。
                    # Each entry takes (page, stack) or (page, stack, context, browser).
                    # The multi-browser ones need their own second context, so they get
                    # the browser handle; keeping one signature for both would force
                    # every single-page test to accept arguments it never uses.
                    for test in (
                        test_wrong_password_stays_on_join_screen,
                        test_invite_link_prefills_random_user,
                        test_host_record_hooks,
                        test_correct_password_enters_with_one_local_preview,
                        test_no_media_permission_still_joins,
                        test_error_frame_before_negotiation_returns_to_join_screen,
                        test_error_frame_before_admission_returns_to_join_screen,
                        test_late_capture_after_the_join_screen_is_gone_does_not_throw,
                        test_disconnect_during_capture_keeps_the_disconnect_reason,
                        test_rejoin_during_capture_ignores_the_stale_capture,
                        test_disconnect_during_offer_keeps_the_disconnect_reason,
                        test_silence_after_open_times_out_on_the_join_screen,
                        test_second_joiner_appears_on_first,
                        test_departure_removes_tile,
                        test_error_frame_after_negotiation_keeps_the_meeting,
                        test_transfer_entry_disabled_while_recording,
                        test_repeated_seat_update_is_idempotent,
                        test_resolution_flip_toggles_placeholder,
                        test_resolved_without_video_keeps_placeholder,
                        test_video_muted_keeps_placeholder_with_track,
                        test_media_rail_icons_follow_mute_state,
                        test_mute_does_not_renegotiate,
                        test_camera_off_shows_placeholder,
                        test_tier_switch_delivers_the_tier,
                        test_failed_tier_switch_keeps_the_old_tier,
                        test_failed_tier_rollback_turns_the_camera_off,
                        test_tier_options_are_pruned_by_capability,
                        test_tier_stack_without_720_starts_at_480,
                        test_listen_only_hides_media_controls,
                        test_grid_columns_follow_the_container,
                        test_solo_hides_name_and_letterboxes,
                        test_solo_click_never_switches,
                        test_sidebar_starts_collapsed_with_tab_aligned_to_tile_top,
                        test_participant_sharing_badge_sits_before_name_like_host,
                        test_the_sidebar_lists_the_members,
                        test_the_layout_switch_follows_the_pin,
                        test_a_narrow_window_turns_the_column_into_a_drawer,
                        test_clicking_a_grid_tile_pins_it,
                        test_clicking_the_stage_unpins,
                        test_clicking_a_strip_tile_swaps_the_stage,
                        test_pinned_member_leaving_restores_the_grid,
                        test_a_departured_pin_leaves_no_stale_state,
                        test_pin_survives_a_resize_without_collapsing,
                        test_pinning_keeps_the_same_element_and_stream,
                        test_stage_tile_shrinks_to_the_picture_and_survives_resize,
                        test_pip_corner_anchors_to_the_picture,
                        test_portrait_picture_shows_whole_in_grid_and_strip,
                        test_chat_panel_starts_closed_and_opens_on_click,
                        test_message_while_closed_sets_dot_and_title_prefix,
                        test_opening_the_panel_clears_the_dot_and_prefix,
                        test_message_text_and_sender_are_rendered,
                        test_a_chat_url_is_clickable_and_copies,
                        test_an_open_panel_on_a_blurred_window_still_counts_as_unread,
                        test_blank_message_is_not_sent,
                        test_a_member_with_no_media_cannot_send_chat,
                        test_a_member_with_media_keeps_the_chat_box_enabled,
                        test_the_chat_entry_follows_the_data_channel_state,
                        test_the_send_button_explains_an_unready_channel,
                        test_a_malformed_frame_is_dropped_without_breaking_the_ui,
                        test_enter_sends_and_shift_enter_breaks_the_line,
                        test_a_muted_participant_is_not_highlighted,
                        test_the_quality_dot_is_unknown_before_the_stream,
                        test_each_tile_has_a_hidden_playable_audio_element,
                        test_dock_and_top_buttons_have_hover_tooltips,
                        test_joined_duration_pill_ticks_and_resets,
                        test_share_button_icon_cancel_fallback_and_error_text,
                        test_share_local_preview_badges_and_track_ended,
                        test_share_placeholder_view_and_badges_via_snapshot,
                        test_share_view_pin_lifecycle_and_departure,
                        test_share_solo_view_switch_and_equal_grid,
                        test_share_ice_disconnect_and_button_stop,
                        test_share_connect_timeout_ends_only_this_share,
                        test_share_survives_own_mic_camera_toggle,
                        test_share_survives_camera_tier_switch,
                        test_share_error_before_admission_stays_in_meeting,
                        test_share_start_unnegotiated_is_refused_without_leaving,
                        test_share_busy_for_other_txn_keeps_pending_start,
                        test_share_bad_offer_ends_only_this_attempt,

                        test_share_fullscreen_requests_tile_and_falls_back_when_refused,
                        test_share_fullscreen_menu_offers_page_and_browser,
                        test_share_fullscreen_relayout_and_error_event_fallback,
                        test_share_zoom_pan_persists_across_layout_and_resets,
                        test_share_zoom_bounds_follow_contain_picture_and_reclamp,
                        test_share_touch_pinch_drag_and_double_tap,
                        test_share_touch_real_order_and_click_suppression,
                        test_share_page_fullscreen_toggle_layout_and_exit,
                        test_share_fullscreen_fill_and_target_survive_the_stage_shrink,

                        test_share_overlay_self_host_hover_focus_and_stop,
                        test_share_overlay_narrow_window_keeps_stop_entry,
                        test_share_viewer_sees_real_share_picture,
                        test_share_viewer_cleanup_and_next_share_via_snapshot,
                        test_share_explicit_leave_cleans_local_capture_and_pc,
                        test_share_media_restart_returns_to_join_and_cleans_local_share,
                        test_share_viewer_mute_button_toggles_share_audio,
                        test_share_owner_sees_no_mute_button,
                        test_share_viewer_mute_button_follows_real_share_audio,
                        test_share_overlay_resolution_menu_tiers_and_rollback,
                        test_share_quality_menu_inside_real_fullscreen,
                        test_relayout_without_share_keeps_dock_menu_open,
                        test_share_end_keeps_dock_menu_open,
                        test_device_switching_does_not_renegotiate,
                        test_failed_mic_switch_stops_the_new_device_and_says_so,
                        test_the_device_fallback_is_visible_and_reaches_the_dropdown,
                    ):
                        if only and not any(s in test.__name__ for s in only):
                            continue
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

    # --only 是排查单用例的过滤：多浏览器栈整组启动太贵，过滤跑不带上它们。
    # --only filters single-page cases for triage; the multi-browser stacks are
    # too expensive to start and a filtered run does not include them.
    if only:
        print("only-filtered run finished; multi-browser stacks skipped", flush=True)
        return 0

    # 共享流程需要三名 Member，单独起一个 Stack（max_peers 3）。
    # Share flow needs three Members → its own Stack (max_peers 3).
    share_status = await share_case(media_binary, signaling_binary, headless)
    if share_status != 0:
        return share_status

    # Host 停别人共享需要三名 Member，单独起一个 Stack（max_peers 3）。
    # Host stopping another Member's Share needs three Members → its own Stack.
    host_stop_status = await share_host_stop_case(media_binary, signaling_binary, headless)
    if host_stop_status != 0:
        return host_stop_status

    # 共享者离开与接管需要三名 Member，单独起一个 Stack（max_peers 3）。
    # Share leave/takeover needs three Members → its own Stack (max_peers 3).
    leave_takeover_status = await share_leave_takeover_case(media_binary, signaling_binary, headless)
    if leave_takeover_status != 0:
        return leave_takeover_status

    # Host 录共享需要三名 Member 和 MP4 → 单独起一个 Stack（max_peers 3）。
    # Host recording the Share needs three Members and MP4 → its own Stack (max_peers 3).
    record_share_status = await host_record_share_case(media_binary, signaling_binary, headless)
    if record_share_status != 0:
        return record_share_status

    # Host 禁麦/摄像头隔离需要三名 Member → 单独起一个 Stack（max_peers 3）。
    # Host-mute isolation needs three Members → its own Stack (max_peers 3).
    iso_status = await host_mute_isolation_case(media_binary, signaling_binary, headless)
    if iso_status != 0:
        return iso_status

    # 满员用例单独一个 Stack（max_peers 9），所以放在共享 Stack 关闭之后跑。
    # The full-room case needs its own Stack (max_peers 9), so it runs after the shared one
    # closes.
    full_status = await full_room_case(media_binary, signaling_binary, headless)
    if full_status != 0:
        return full_status

    print("all browser seam assertions passed", flush=True)
    return 0



async def host_record_share_case(media_binary, signaling_binary, headless):
    """Host records the current Share from the hover overlay with a real media plane.

    Three real browsers (Host, sharer, viewer) run against a real MediaServer with MP4
    enabled and its record root inside this stack's own temp directory. The fake display
    animates its canvas so the Share Source really registers on the media plane; nothing
    is injected for recording state. Covers the Host-only control and state, the
    unresolved gate, stopping through record_stop with a usable preview link, an Uplink
    recording blocking a Share recording with RECORDING_BUSY, auto-stop with the file
    handed to the Host on self-stop / Host-stop-other / sharer disconnect / Host's own
    share, and that non-Hosts never see the recording entry, state, or tray.
    """
    from playwright.async_api import async_playwright

    work = Path(tempfile.mkdtemp(prefix="webroom-web-record-share-"))
    failures = []
    try:
        with Stack(media_binary, signaling_binary, work, max_peers=3, enable_mp4=True) as stack:
            settle_startup_hook_retry()

            def post_hook(path, body):
                req = urllib.request.Request(
                    stack.hook_base + path,
                    data=json.dumps(body).encode(),
                    headers={"Content-Type": "application/json"},
                    method="POST")
                with urllib.request.urlopen(req, timeout=5) as resp:
                    resp.read()

            def fetch_preview(url):
                with urllib.request.urlopen(stack.page_url + url, timeout=10) as resp:
                    data = resp.read()
                    return resp.status, len(data)

            host_probe_js = """() => {
              const overlay = document.getElementById('share-overlay');
              const rec = document.getElementById('share-overlay-record');
              const shareTile = document.querySelector('.tile[data-mid="share"]');
              const mark = shareTile ? shareTile.querySelector('.tile-recording') : null;
              const mr = mark ? mark.getBoundingClientRect() : null;
              const v = window.__webroomTestView();
              const os = overlay ? getComputedStyle(overlay) : null;
              const share = window.__webroomTestShare();
              return {
                viewRecording: v.recordingShare,
                viewRecordingUser: v.recordingUserID,
                overlay: share ? share.overlay : null,
                overlayHidden: overlay ? overlay.hidden : null,
                overlayOpacity: os ? os.opacity : null,
                overlayText: overlay ? overlay.textContent : '',
                recordHidden: !rec || rec.hidden,
                recordText: rec ? rec.textContent.trim() : '',
                recordAria: rec ? rec.getAttribute('aria-label') : '',
                recordTitle: rec ? rec.title : '',
                recordVisible: !!(rec && !rec.hidden && rec.getClientRects().length),
                overlayIndicatorCount: document.querySelectorAll('.share-overlay-recording').length,
                shareMarkText: mark ? mark.textContent.trim() : '',
                shareMarkVisible: !!(mark && !mark.hidden && mr && mr.width > 0 && mr.height > 0),
                cameraTileRecordingCount: document.querySelectorAll(
                  '.tile[data-seat-id] .tile-recording').length,
                localRecordingCount: document.querySelectorAll(
                  '.tile[data-mid="local"] .tile-recording').length,
                tileRecordingCount: document.querySelectorAll('.tile-recording').length,
                recordControls: v.recordControls,
                transferControls: v.transferControls,
                trayHidden: document.getElementById('record-tray').hidden,
                trayCopy: document.getElementById('record-tray-copy').textContent,
                trayHref: document.getElementById('record-tray-download').getAttribute('href'),
                toast: document.getElementById('meeting-toast-text').textContent,
                meetingVisible: !document.getElementById('meeting-screen').hidden,
                hostUserID: v.hostUserID,
                shareLabel: share ? share.tileLabel : '',
              };
            }"""

            non_host_probe_js = """() => {
              const overlay = document.getElementById('share-overlay');
              const rec = document.getElementById('share-overlay-record');
              const v = window.__webroomTestView();
              const share = window.__webroomTestShare();
              return {
                owner: share ? share.owner : '',
                viewRecording: v.recordingShare,
                viewRecordingUser: v.recordingUserID,
                overlay: share ? share.overlay : null,
                overlayHidden: !overlay || overlay.hidden,
                overlayText: overlay ? overlay.textContent : '',
                recordHidden: !rec || rec.hidden,
                recordText: rec ? rec.textContent.trim() : '',
                recordVisible: !!(rec && !rec.hidden && rec.getClientRects().length),
                overlayIndicatorCount: document.querySelectorAll('.share-overlay-recording').length,
                tileRecordingCount: document.querySelectorAll('.tile-recording').length,
                trayHidden: document.getElementById('record-tray').hidden,
                toast: document.getElementById('meeting-toast-text').textContent,
              };
            }"""

            async def assert_non_host_clean(pg, label):
                probe = await pg.evaluate(non_host_probe_js)
                assert probe["viewRecording"] is False and probe["viewRecordingUser"] == "", \
                    (label, probe)
                assert probe["recordHidden"] is True and probe["recordVisible"] is False, \
                    (label, probe)
                assert probe["recordText"] == "", (label, probe)
                assert probe["overlayIndicatorCount"] == 0, (label, probe)
                assert "录制" not in probe["overlayText"], \
                    "%s page's DOM reveals the Host-only recording control: %r" % (label, probe)
                assert probe["tileRecordingCount"] == 0 and probe["trayHidden"] is True, \
                    (label, probe)
                return probe

            async def hover_share(pg):
                await pg.hover('.tile[data-mid="share"]')
                await pg.wait_for_function(
                    "() => { const o = document.getElementById('share-overlay');"
                    " return !!(o && !o.hidden && getComputedStyle(o).opacity === '1'); }",
                    timeout=3000)

            async def click_share_record(pg):
                await hover_share(pg)
                await pg.click("#share-overlay-record")

            async def click_share_stop(pg):
                await hover_share(pg)
                await pg.click("#share-overlay-stop")

            async def wait_share_resolved(target_page, resolved=True, timeout=15000):
                await target_page.wait_for_function(
                    "flag => { const s = window.__webroomTestShare(); return s && s.resolved === flag; }",
                    arg=resolved, timeout=timeout)

            async def wait_recording(target_page, target, share):
                await target_page.wait_for_function(
                    """([target, share]) => {
                      const v = window.__webroomTestView();
                      return v && v.recordingUserID === target && v.recordingShare === share;
                    }""", arg=[target, share], timeout=15000)

            async def wait_recording_clear(target_page):
                await target_page.wait_for_function(
                    """() => {
                      const v = window.__webroomTestView();
                      return v && v.recordingUserID === '' && v.recordingShare === false;
                    }""", timeout=15000)

            async def wait_share_gone(target_page, label):
                await target_page.wait_for_function(
                    """() => {
                      const s = window.__webroomTestShare();
                      return s && s.owner === '' && !document.querySelector('.tile[data-mid="share"]');
                    }""", timeout=15000)

            async def wait_preview(pg, expected_owner, expected_text):
                await pg.wait_for_function(
                    "() => document.getElementById('record-tray').hidden === false", timeout=15000)
                data = await pg.evaluate("""() => ({
                  copy: document.getElementById('record-tray-copy').textContent,
                  href: document.getElementById('record-tray-download').getAttribute('href'),
                  name: document.getElementById('record-tray-download').getAttribute('download'),
                  videoSrc: document.getElementById('record-tray-video').getAttribute('src'),
                })""")
                assert data["href"] and data["href"].startswith("/record/"), data
                assert "secret" not in data["href"] and "?" not in data["href"], data
                assert data["copy"] == expected_text, data
                assert data["videoSrc"] == data["href"], data
                status, size = await asyncio.to_thread(fetch_preview, data["href"])
                assert status == 200 and size > 0, (status, size, data)
                return data

            async def click_tile_record(pg, user_name):
                ok = await pg.evaluate("""(name) => {
                  const tile = Array.from(document.querySelectorAll('.tile[data-seat-id]'))
                    .find(t => (t.querySelector('.tile-name') || {}).textContent === name);
                  const btn = tile && tile.querySelector('.tile-record');
                  if (!btn || btn.disabled) return false;
                  btn.click();
                  return true;
                }""", user_name)
                assert ok, "could not click the Tile record button for %s" % user_name

            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("webroom_CHROME") or None,
                    args=CHROME_ARGS)
                contexts = []
                try:
                    # Room id 不能含媒体面密钥 "e2e"：媒体面客户端会把返回路径里的密钥
                    # 字面量抹成 redacted，下载就会找不到文件。
                    # The room id must not contain the media-plane secret "e2e": the
                    # client redacts that literal from returned paths, which would make
                    # the download path point at no file.
                    room = "record-share-room"

                    ctx_host = await browser.new_context()
                    contexts.append(ctx_host)
                    host = await ctx_host.new_page()
                    await install_fake_display(host, mode="ok", with_audio=True, animate=True)
                    await join_as(host, stack, "host-rs", room_id=room)

                    ctx_sharer = await browser.new_context()
                    contexts.append(ctx_sharer)
                    sharer = await ctx_sharer.new_page()
                    await install_fake_display(sharer, mode="ok", with_audio=True, animate=True)
                    await join_as(sharer, stack, "sharer-rs", room_id=room)

                    ctx_viewer = await browser.new_context()
                    contexts.append(ctx_viewer)
                    viewer = await ctx_viewer.new_page()
                    await install_fake_display(viewer, mode="ok", with_audio=True, animate=True)
                    await join_as(viewer, stack, "viewer-rs", room_id=room)

                    await await_view_rendered(host)
                    await await_view_rendered(sharer)
                    await await_view_rendered(viewer)
                    await host.wait_for_timeout(500)

                    # 无共享时三边都没有共享块或悬浮层，也没有录制入口。
                    # With no Share none of the three shows a block, overlay or record entry.
                    for name, pg in (("host", host), ("sharer", sharer), ("viewer", viewer)):
                        idle = await pg.evaluate("""() => ({
                          panel: document.getElementById('share-panel'),
                          overlay: document.getElementById('share-overlay'),
                          paneKids: Array.from(document.getElementById('pane-people').children)
                            .map(el => el.id),
                        })""")
                        assert idle == {"panel": None, "overlay": None,
                                        "paneKids": ["people-list"]}, (name, idle)

                    # 共享者开始共享，真实媒体面把 Share Source 注册为就绪。
                    # The sharer starts sharing and the real media plane registers the
                    # Share Source as ready.
                    await sharer.click("#btn-share")
                    await host.wait_for_function(
                        "() => window.__webroomTestShare().owner === 'sharer-rs' && window.__webroomTestShare().resolved === true",
                        timeout=15000)
                    await host.wait_for_timeout(500)
                    await wait_share_resolved(host, True)
                    await viewer.wait_for_function(
                        "() => window.__webroomTestShare().owner === 'sharer-rs'", timeout=10000)
                    await host.wait_for_function(
                        "() => window.__webroomTestShare().overlay && "
                        "window.__webroomTestShare().overlay.stopHidden === false",
                        timeout=10000)

                    host_ui = await host.evaluate(host_probe_js)
                    assert host_ui["overlayHidden"] is False, host_ui
                    assert host_ui["overlayOpacity"] == "0", host_ui
                    assert host_ui["recordHidden"] is False and host_ui["recordVisible"] is True, host_ui
                    assert host_ui["recordText"] == "录制共享", host_ui
                    assert host_ui["recordAria"] == "录制共享" and host_ui["recordTitle"] == "录制共享", host_ui
                    assert host_ui["shareMarkText"] == "" and host_ui["shareMarkVisible"] is False, host_ui
                    assert host_ui["overlayIndicatorCount"] == 0, host_ui
                    assert "录制中" not in host_ui["overlayText"], host_ui
                    assert host_ui["shareLabel"] == "sharer-rs的屏幕", host_ui
                    assert host_ui["viewRecording"] is False, host_ui
                    await hover_share(host)
                    hovered_ui = await host.evaluate(host_probe_js)
                    assert hovered_ui["overlayOpacity"] == "1" and hovered_ui["recordVisible"] is True, \
                        hovered_ui
                    await host.mouse.move(5, 5)
                    await assert_non_host_clean(sharer, "sharer")
                    await assert_non_host_clean(viewer, "viewer")

                    # Share Source 未就绪：点录共享得到 RECORDING_GATE 的会议用语提示，不能开始。
                    # Share Source not ready: click gets the RECORDING_GATE meeting wording
                    # and no recording starts. The real media plane emits one stream-changed
                    # hook per schema, so wait until the manual unresolved state stays put
                    # instead of racing a late duplicate regist:true hook.
                    unresolved_stable = False
                    for _ in range(12):
                        post_hook("/hook/on_stream_changed",
                                  {"regist": False, "app": room, "stream": "sharer-rs.share"})
                        try:
                            await wait_share_resolved(host, False, timeout=1000)
                        except Exception:
                            continue
                        await host.wait_for_timeout(300)
                        if await host.evaluate("() => window.__webroomTestShare().resolved") is False:
                            unresolved_stable = True
                            break
                    assert unresolved_stable, "could not hold sharer-rs.share unresolved"
                    await wait_share_resolved(host, False, timeout=5000)
                    await click_share_record(host)
                    await host.wait_for_function(
                        "() => document.getElementById('meeting-toast-text').textContent === '共享尚未就绪，请稍后再试'",
                        timeout=5000)
                    not_ready = await host.evaluate(host_probe_js)
                    assert not_ready["viewRecording"] is False and not_ready["viewRecordingUser"] == "", not_ready
                    assert not_ready["shareMarkVisible"] is False, not_ready
                    assert not_ready["trayHidden"] is True, not_ready
                    await assert_non_host_clean(sharer, "sharer")
                    post_hook("/hook/on_stream_changed",
                              {"regist": True, "app": room, "stream": "sharer-rs.share"})
                    await wait_share_resolved(host, True)

                    # Host 开始录 Share：共享画面左上角常显「录制中」胶囊，按钮变「停止录制」，
                    # 不把标记贴到共享者摄像头 Tile，悬浮层里不重复放一份；窗格录制按钮禁用、
                    # 转让变灰但可点并解释原因，显式离开被页面挡住。
                    # The Host records the Share: the Share tile gets the always-visible
                    # 「录制中」capsule, the button switches to 「停止录制」, neither the sharer's
                    # camera Tile nor the overlay gets another mark; Tile record buttons disable,
                    # transfer greys out with its explanation, and leave is refused by the page.
                    await click_share_record(host)
                    await wait_recording(host, "sharer-rs", True)
                    rec_ui = await host.evaluate(host_probe_js)
                    assert rec_ui["recordText"] == "停止录制" and rec_ui["recordAria"] == "停止录制", rec_ui
                    assert rec_ui["shareMarkText"] == "录制中" and rec_ui["shareMarkVisible"] is True, rec_ui
                    assert rec_ui["overlayIndicatorCount"] == 0, rec_ui
                    assert rec_ui["tileRecordingCount"] == 1, rec_ui
                    assert rec_ui["cameraTileRecordingCount"] == 0, \
                        "a Share recording must not paint the sharer's camera Tile: %r" % (rec_ui,)
                    assert rec_ui["localRecordingCount"] == 0, rec_ui
                    assert all(c["disabled"] is True and c["label"] == "录制"
                               for c in rec_ui["recordControls"]), rec_ui
                    assert all(c["blocked"] is True and c["disabled"] is False
                               for c in rec_ui["transferControls"]), rec_ui
                    assert rec_ui["trayHidden"] is True, rec_ui
                    await assert_non_host_clean(sharer, "sharer")
                    await assert_non_host_clean(viewer, "viewer")

                    await host.click("#btn-leave")
                    await host.wait_for_function(
                        "() => document.getElementById('meeting-toast-text').textContent === '正在录制，请先停止再离开'",
                        timeout=5000)
                    leave_refused = await host.evaluate(host_probe_js)
                    assert leave_refused["meetingVisible"] is True and leave_refused["viewRecording"] is True, leave_refused
                    clicked_transfer = await host.evaluate("""() => {
                      const b = document.querySelector('.tile-rail:not([hidden]) .tile-transfer');
                      if (!b) return false;
                      b.click();
                      return true;
                    }""")
                    assert clicked_transfer, "Host has no visible transfer button"
                    await host.wait_for_function(
                        "() => document.getElementById('meeting-toast-text').textContent === '结束录制后才允许转主持'",
                        timeout=5000)
                    assert (await host.evaluate(host_probe_js))["hostUserID"] == "host-rs"

                    await host.wait_for_timeout(900)
                    await click_share_record(host)
                    await wait_recording_clear(host)
                    first_preview = await wait_preview(host, "sharer-rs", "sharer-rs 的录像")
                    stop_ui = await host.evaluate(host_probe_js)
                    assert stop_ui["recordText"] == "录制共享", stop_ui
                    assert stop_ui["shareMarkVisible"] is False and stop_ui["viewRecording"] is False, stop_ui
                    assert stop_ui["tileRecordingCount"] == 0, stop_ui
                    assert stop_ui["overlayHidden"] is False, stop_ui
                    await assert_non_host_clean(sharer, "sharer")
                    await assert_non_host_clean(viewer, "viewer")
                    await host.click("#record-tray-close")
                    await host.wait_for_function(
                        "() => document.getElementById('record-tray').hidden === true", timeout=5000)

                    # 已有 Uplink 录制时点「录制共享」：服务端回 RECORDING_BUSY，提示
                    # 「房间里已有一路录制」，原 Uplink 录制与红点保持不动。同时回归 Host
                    # 录 Uplink 的窗格入口与红点。
                    # With an Uplink recording active, clicking record-share gets the
                    # server's RECORDING_BUSY toast and leaves the Uplink recording, its
                    # mark and its state untouched; this also regresses the Host's Uplink
                    # recording entry and Tile mark.
                    assert (await host.evaluate(host_probe_js))["recordText"] == "录制共享"
                    await click_tile_record(host, "sharer-rs")
                    await wait_recording(host, "sharer-rs", False)
                    await host.wait_for_function(
                        "() => document.querySelectorAll('.tile-recording').length === 1",
                        timeout=5000)
                    uplink_ui = await host.evaluate(host_probe_js)
                    assert uplink_ui["recordText"] == "录制共享", uplink_ui
                    assert uplink_ui["shareMarkVisible"] is False, uplink_ui
                    assert uplink_ui["cameraTileRecordingCount"] == 1, uplink_ui
                    assert uplink_ui["tileRecordingCount"] == 1, uplink_ui
                    assert uplink_ui["trayHidden"] is True, uplink_ui
                    await click_share_record(host)
                    await host.wait_for_function(
                        "() => document.getElementById('meeting-toast-text').textContent === '房间里已有一路录制'",
                        timeout=5000)
                    busy_ui = await host.evaluate(host_probe_js)
                    assert busy_ui["viewRecordingUser"] == "sharer-rs" and busy_ui["viewRecording"] is False, busy_ui
                    assert busy_ui["tileRecordingCount"] == 1, busy_ui
                    assert busy_ui["cameraTileRecordingCount"] == 1, busy_ui
                    assert busy_ui["shareMarkVisible"] is False, busy_ui
                    assert busy_ui["recordText"] == "录制共享", busy_ui
                    await assert_non_host_clean(sharer, "sharer")
                    await click_tile_record(host, "sharer-rs")
                    await wait_recording_clear(host)
                    await wait_preview(host, "sharer-rs", "sharer-rs 的录像")
                    await host.click("#record-tray-close")
                    await host.wait_for_function(
                        "() => document.getElementById('record-tray').hidden === true", timeout=5000)

                    # 共享者自己停止共享：录制自动停，文件交给还在的 Host（托盘可见且可下载）。
                    # The sharer stops their own Share: the recording stops and the file goes
                    # to the Host still present (tray visible and downloadable).
                    await click_share_record(host)
                    await wait_recording(host, "sharer-rs", True)
                    await host.wait_for_timeout(800)
                    await sharer.click("#btn-share")
                    for name, pg in (("host", host), ("sharer", sharer), ("viewer", viewer)):
                        await wait_share_gone(pg, name)
                    await wait_recording_clear(host)
                    await wait_preview(host, "sharer-rs", "sharer-rs 的录像")
                    await assert_non_host_clean(sharer, "sharer")
                    await assert_non_host_clean(viewer, "viewer")
                    await host.click("#record-tray-close")
                    await host.wait_for_function(
                        "() => document.getElementById('record-tray').hidden === true", timeout=5000)

                    # 共享者换成旁观者，Host 在共享画面悬浮层点「停止共享」：目标发回
                    # share_stop 后录制自动停，文件交给 Host。
                    # The viewer shares next and the Host stops their Share from the share
                    # overlay: after the target sends share_stop the recording auto-stops and
                    # the file goes to the Host.
                    await viewer.click("#btn-share")
                    await host.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'viewer-rs' && s.hasTile; }",
                        timeout=15000)
                    await wait_share_resolved(host, True)
                    await click_share_record(host)
                    await wait_recording(host, "viewer-rs", True)
                    await host.wait_for_timeout(800)
                    await click_share_stop(host)
                    for name, pg in (("host", host), ("sharer", sharer), ("viewer", viewer)):
                        await wait_share_gone(pg, name)
                    await wait_recording_clear(host)
                    await wait_preview(host, "viewer-rs", "viewer-rs 的录像")
                    assert (await viewer.evaluate(non_host_probe_js))["toast"] == "主持人已停止你的共享"
                    await assert_non_host_clean(viewer, "viewer")
                    await host.click("#record-tray-close")
                    await host.wait_for_function(
                        "() => document.getElementById('record-tray').hidden === true", timeout=5000)

                    # 共享者断线离开：录制自动停，文件交给仍在的 Host，不随主持权交接。
                    # The sharer's page closes: the recording auto-stops and the file goes to
                    # the Host still there, not to the next Host.
                    await sharer.click("#btn-share")
                    await host.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'sharer-rs' && s.hasTile; }",
                        timeout=15000)
                    await wait_share_resolved(host, True)
                    await click_share_record(host)
                    await wait_recording(host, "sharer-rs", True)
                    await host.wait_for_timeout(800)
                    await ctx_sharer.close()
                    contexts.remove(ctx_sharer)
                    for name, pg in (("host", host), ("viewer", viewer)):
                        await wait_share_gone(pg, name)
                    await wait_recording_clear(host)
                    await wait_preview(host, "sharer-rs", "sharer-rs 的录像")
                    await assert_non_host_clean(viewer, "viewer")
                    await host.click("#record-tray-close")
                    await host.wait_for_function(
                        "() => document.getElementById('record-tray').hidden === true", timeout=5000)

                    # Host 自己共享并录自己的 Share：侧栏块里出现「录制共享」，共享者就是
                    # Host 本人；停止自己的共享后录制自动停，文件交给 Host 自己。
                    # The Host shares and records their own Share: the block shows the record
                    # control with 「你的屏幕」, and stopping it auto-stops the recording and
                    # hands the file to the Host themselves.
                    await host.click("#btn-share")
                    await host.wait_for_function(
                        """() => {
                          const s = window.__webroomTestShare();
                          return s && s.localActive && s.serverUserID === 'host-rs' && s.resolved === true;
                        }""", timeout=15000)
                    await viewer.wait_for_function(
                        "() => { const s = window.__webroomTestShare(); return s && s.owner === 'host-rs' && s.resolved === true; }",
                        timeout=15000)
                    own_ui = await host.evaluate(host_probe_js)
                    assert own_ui["shareLabel"] == "你的屏幕", own_ui
                    assert own_ui["overlayHidden"] is False, own_ui
                    assert own_ui["recordHidden"] is False and own_ui["recordText"] == "录制共享", own_ui
                    await assert_non_host_clean(viewer, "viewer")

                    await click_share_record(host)
                    await wait_recording(host, "host-rs", True)
                    own_rec = await host.evaluate(host_probe_js)
                    assert own_rec["recordText"] == "停止录制" and own_rec["recordAria"] == "停止录制", own_rec
                    assert own_rec["shareMarkText"] == "录制中" and own_rec["shareMarkVisible"] is True, own_rec
                    assert own_rec["tileRecordingCount"] == 1, own_rec
                    assert own_rec["cameraTileRecordingCount"] == 0, own_rec
                    assert own_rec["localRecordingCount"] == 0, own_rec
                    await assert_non_host_clean(viewer, "viewer")
                    await host.wait_for_timeout(800)
                    await host.click("#btn-share")
                    for name, pg in (("host", host), ("viewer", viewer)):
                        await wait_share_gone(pg, name)
                    await wait_recording_clear(host)
                    await wait_preview(host, "host-rs", "host-rs 的录像")
                    await assert_non_host_clean(viewer, "viewer")
                    print("ok Host records Share with Host-only controls, auto-stop and previews", flush=True)
                except Exception as exc:  # noqa: BLE001
                    failures.append(("host_record_share", exc))
                    print("FAIL Host records Share: %s" % exc, flush=True)
                    import traceback
                    traceback.print_exc()
                finally:
                    for context in contexts:
                        try:
                            await context.close()
                        except Exception:
                            pass
                    await browser.close()
            if failures:
                stack.dump_logs()
    finally:
        if not failures:
            shutil.rmtree(work, ignore_errors=True)
        else:
            print("artifacts kept in %s" % work, flush=True)
    for name, exc in failures:
        print("FAIL %s: %s" % (name, exc), flush=True)
    return 1 if failures else 0

async def host_mute_isolation_case(media_binary, signaling_binary, headless):
    """Three-Member Host-mute camera isolation, in its own Stack (max_peers 3)."""
    from playwright.async_api import async_playwright

    work = Path(tempfile.mkdtemp(prefix="webroom-web-iso-"))
    failures = []
    try:
        with Stack(media_binary, signaling_binary, work, max_peers=3) as stack:
            settle_startup_hook_retry()
            async with async_playwright() as pw:
                browser = await pw.chromium.launch(
                    headless=headless,
                    executable_path=os.environ.get("webroom_CHROME") or None,
                    args=CHROME_ARGS)
                try:
                    context = await browser.new_context()
                    page = await context.new_page()
                    try:
                        await test_host_mute_camera_does_not_blank_other_tiles(
                            page, stack, context, browser)
                    except Exception as exc:  # noqa: BLE001
                        failures.append(("test_host_mute_camera_does_not_blank_other_tiles", exc))
                        shot = work / "host_mute_isolation.png"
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

    for name, exc in failures:
        print("FAIL %s: %s" % (name, exc), flush=True)
    return 1 if failures else 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--media-server", required=True, help="MediaServer binary")
    parser.add_argument("--signaling", required=True, help="signaling service binary")
    parser.add_argument("--headful", action="store_true", help="show the browser")
    parser.add_argument("--only", default="",
                        help="comma-separated substrings; run only matching single-page tests")
    args = parser.parse_args()

    import asyncio
    sys.exit(asyncio.run(run(args.media_server, args.signaling, not args.headful,
                             only=args.only)))


if __name__ == "__main__":
    main()
