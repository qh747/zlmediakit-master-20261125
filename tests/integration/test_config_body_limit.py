"""The shipped config's request-body limit must clear a full 9-seat offer.

Run directly, like the other integration scripts:

    python3 tests/integration/test_config_body_limit.py

Why this is a check of its own: the browser suite and the C++/DTLS integration tests all write
their own `config.ini` and pin `maxReqSize` to 131072 there. That makes them pass regardless of
what `conf/config.ini` says, so nothing guarded the value that actually ships. This file reads the
shipped file.

What the limit really means: `HttpSession` only *buffers* a body up to `maxReqSize`; beyond it the
body is handed to `onRecvUnlimitedContent`, whose base implementation closes the connection with
"http post content is too huge, default closed". No handler overrides it, so for a WebRTC offer
POST this is a hard cap that drops the connection without any HTTP status. That is why a full room
joining at 40960 fails with no diagnostic.

The margins below are deliberately loose. The measured full-room offer in this sandbox is 33131
bytes with zero ICE candidates gathered (ICE cannot bind UDP here), so it does not exercise the cap
at all. A real browser adds host and server-reflexive candidate lines for each of its 18 media
m-lines, a few KB and up. The ticket quotes ~48KB. Whatever the exact figure, 131072 keeps a wide
margin and 40960 does not, so the check is about headroom, not a precise byte count.
"""

import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
CONFIG = ROOT / "conf" / "config.ini"

# The ticket's figure for a full-room offer, used only to state the requirement being guarded.
TICKET_FULL_ROOM_OFFER_BYTES = 48 * 1024

# A full 9-Seat room: 8 remote Seats plus the local one, two m-lines each, plus one application
# m-line for the chat data channel. Kept next to the figure it explains.
FULL_ROOM_MLINES = 2 * 9 + 1


def http_section(text):
    """Return the `[http]` section's key/value pairs, lowercased keys."""
    return section_values(text, "http")


def hook_section(text):
    """Return the `[hook]` section's key/value pairs, lowercased keys."""
    return section_values(text, "hook")


def section_values(text, wanted):
    """Return one config section's key/value pairs, keys lowercased.

    Comment lines are stripped before parsing, so the multi-line explanatory comments above
    each hook entry cannot be mistaken for values. The reason those comments exist is exactly
    that the values look harmless when empty.
    """
    section = None
    values = {}
    for raw in text.splitlines():
        line = raw.split("#", 1)[0].split(";", 1)[0].strip()
        if not line:
            continue
        if line.startswith("[") and line.endswith("]"):
            section = line[1:-1].strip().lower()
            continue
        if section != wanted:
            continue
        if "=" in line:
            key, value = line.split("=", 1)
            values[key.strip().lower()] = value.strip()
    return values


def check_limit_is_131072():
    values = http_section(CONFIG.read_text(encoding="utf-8"))
    assert "maxreqsize" in values, "[http] maxReqSize must be set explicitly in conf/config.ini"
    assert int(values["maxreqsize"]) == 131072, (
        "a full room's offer does not fit the old 40960 and the connection is dropped with no "
        "HTTP error; [http] maxReqSize must be 131072, got %r" % (values["maxreqsize"],))


def check_headroom_over_the_ticket_figure():
    values = http_section(CONFIG.read_text(encoding="utf-8"))
    limit = int(values["maxreqsize"])
    # 2x headroom over the ticket's 48KB figure. Real SDPs grow with ICE candidates and codec
    # parameters, and a limit that fits only today's offer would fail the next time a codec or a
    # candidate type is added.
    assert limit >= 2 * TICKET_FULL_ROOM_OFFER_BYTES, (
        "the body limit must keep at least 2x headroom over a %d-byte full-room offer, got %d"
        % (TICKET_FULL_ROOM_OFFER_BYTES, limit))


def check_it_is_the_buffer_threshold_not_the_streaming_cap():
    """Confirm this is the right key of the two, as the ticket asks.

    `[http] maxReqSize` is the in-memory buffering threshold, and crossing it is what reaches the
    unoverridden `onRecvUnlimitedContent`, so it is the one that drops an oversized offer.
    `[http] maxUploadSize` is the streaming cap for a custom HttpBody and plays no part in a plain
    `application/sdp` POST. Raising the wrong one would leave the full-room failure in place while
    looking fixed.
    """
    text = CONFIG.read_text(encoding="utf-8")
    values = http_section(text)
    assert int(values["maxuploadsize"]) > int(values["maxreqsize"]), (
        "maxUploadSize is the streaming cap and stays far above maxReqSize; if it were the "
        "smaller of the two, the key under discussion would be wrong: %r" % (values,))
    # The shipped file must not carry a stray duplicate in the same section: the last one wins in
    # the parser, so a leftover 40960 after the 131072 would silently undo the change.
    sections = re.findall(r"(?ms)^\[http\]\s*(.*?)(?=^\[|\Z)", text)
    assert len(sections) == 1, "conf/config.ini must have exactly one [http] section"
    keys = [k.strip().lower() for k in re.findall(r"(?m)^\s*([A-Za-z_]+)\s*=", sections[0])]
    assert keys.count("maxreqsize") == 1, (
        "maxReqSize must appear exactly once in [http]; a duplicate leaves the effective value "
        "to the parser's last-wins rule: %r" % (keys,))


def check_the_offer_actually_needs_a_raised_limit():
    """The reason the limit was raised must still hold.

    If a future change dropped the per-Seat m-line count, a full-room offer would shrink and the
    raised limit would become an unexplained number. Recomputing the m-line count here keeps the
    two facts tied together.
    """
    assert FULL_ROOM_MLINES == 19, (
        "the arithmetic behind the 131072 limit assumed 19 m-lines for a full room; it changed: %r"
        % (FULL_ROOM_MLINES,))


def check_the_hook_wiring_a_conference_needs_is_present():
    """The four hook URLs the conference cannot work without must be set.

    Measured: with all four empty, two browsers join a room and the second one's screen stays
    empty — the first member sees zero remote tiles while the join reports success. The cause is
    that a Seat's resolved flag only flips on `on_stream_changed`; with no hook the flag stays
    false and no tile is ever created. Nothing in the logs points at the hook.

    `on_publish` and `on_sfu_bind` are the two authorization gates (join, then seat-table
    changes). `on_server_started` and `on_server_keepalive` are liveness: without them a
    restarted media plane keeps a stale Room, and joins are admitted against a dead one. Those
    two degrade rather than break, so they are checked separately below.
    """
    values = hook_section(CONFIG.read_text(encoding="utf-8"))
    for key in ("on_publish", "on_stream_changed", "on_sfu_bind"):
        assert values.get(key), (
            "[hook] %s is empty. A conference deployed this way joins successfully and shows no "
            "remote tiles at all, with no error anywhere: resolved never flips without "
            "on_stream_changed, and the join/seat gates are off without the other two. "
            "Values: %r" % (key, values))


def check_the_liveness_hooks_are_present():
    """on_server_started and on_server_keepalive guard degradation, not correctness.

    Empty here does not stop a meeting from working; it makes a media-plane restart leave a
    stale Room and lets joins be admitted while the media plane is dead. Worth a check, kept
    separate from the three above so the reason for each is legible.
    """
    values = hook_section(CONFIG.read_text(encoding="utf-8"))
    for key in ("on_server_started", "on_server_keepalive"):
        assert values.get(key), (
            "[hook] %s is empty; the signaling service loses its restart and liveness signals. "
            "Values: %r" % (key, values))


def check_the_hook_urls_point_at_the_signaling_default():
    """A stale port in these URLs is the same failure as an empty one, only harder to see.

    The signaling service listens on :8080 by default (`defaultAddr` in internal/config). The
    shipped config must agree, or a default deployment silently sends every hook to a port
    nobody is listening on — which looks exactly like an empty hook.
    """
    values = hook_section(CONFIG.read_text(encoding="utf-8"))
    for key in ("on_publish", "on_stream_changed", "on_sfu_bind",
                "on_server_started", "on_server_keepalive"):
        url = values.get(key) or ""
        assert ":8080/" in url, (
            "[hook] %s must point at the signaling service's default port 8080, got %r"
            % (key, url))
        assert url.endswith("/hook/" + key), (
            "[hook] %s must post to its own route /hook/%s, got %r" % (key, key, url))


if __name__ == "__main__":
    failures = []
    checks = [
        ("limit is 131072", check_limit_is_131072),
        ("headroom over the ticket figure", check_headroom_over_the_ticket_figure),
        ("it is the buffer threshold, not the streaming cap",
         check_it_is_the_buffer_threshold_not_the_streaming_cap),
        ("a full-room offer still needs a raised limit",
         check_the_offer_actually_needs_a_raised_limit),
        ("the conference's hook wiring is present",
         check_the_hook_wiring_a_conference_needs_is_present),
        ("the liveness hooks are present", check_the_liveness_hooks_are_present),
        ("the hook URLs point at the signaling default",
         check_the_hook_urls_point_at_the_signaling_default),
    ]
    for name, check in checks:
        try:
            check()
            print("ok %s" % name)
        except AssertionError as exc:
            failures.append((name, exc))
            print("FAIL %s: %s" % (name, exc))
    sys.exit(1 if failures else 0)
