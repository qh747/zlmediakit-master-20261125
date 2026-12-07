#!/usr/bin/env python3
"""Check relative links and the README index under docs/webrtc_sfu.

Ignores external URLs, in-page anchors, and links inside fenced or inline code.
Exits 0 when every relative target exists and README.md links every other
markdown file in that tree. Exits 1 otherwise.
"""

import argparse
import re
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
DOC_ROOT = ROOT / "docs" / "webrtc_sfu"
README_NAME = "README.md"

_FENCE_RE = re.compile(r"^( {0,3})(`{3,}|~{3,})")
_INLINE_CODE_RE = re.compile(r"``.+?``|`.+?`", re.DOTALL)
_LINK_RE = re.compile(r"!?\[[^\]\n]*\]\(([^)\n]+)\)")
_REF_RE = re.compile(r"^[ ]{0,3}\[[^\]]+\]:[ \t]*<?([^>\s]+)>?")


def strip_code(text):
    """Replace fenced blocks and inline code with blank text, keeping line breaks."""
    out = []
    fence = None
    for line in text.splitlines(keepends=True):
        if fence is None:
            match = _FENCE_RE.match(line)
            if match:
                fence = match.group(2)[0]
                out.append("\n" if line.endswith("\n") else "")
                continue
            out.append(_INLINE_CODE_RE.sub(lambda m: " " * len(m.group(0)), line))
        else:
            stripped = line.lstrip()
            if stripped.startswith(fence) and stripped.strip(fence + " \t\r\n") == "":
                fence = None
            out.append("\n" if line.endswith("\n") else "")
    return "".join(out)


def destination(raw):
    """Return the URL part of a markdown destination, without an optional title."""
    raw = raw.strip()
    if not raw:
        return ""
    if raw.startswith("<"):
        end = raw.find(">")
        return raw[1:end] if end != -1 else raw[1:]
    if raw[0] in "\"'":
        return ""
    for mark in (" \"", " '", " ("):
        at = raw.find(mark)
        if at != -1:
            return raw[:at]
    return raw.split()[0]


def link_targets(text):
    """Yield (line_number, raw_target) for markdown links outside code."""
    visible = strip_code(text)
    for lineno, line in enumerate(visible.splitlines(), start=1):
        for match in _LINK_RE.finditer(line):
            yield lineno, destination(match.group(1))
        ref = _REF_RE.match(line)
        if ref:
            yield lineno, ref.group(1)


def classify(target):
    """Return the path to check, or None when the target is not a file link."""
    target = target.strip()
    if not target or target.startswith("#"):
        return None
    lower = target.lower()
    if lower.startswith(("http://", "https://", "mailto:", "//")):
        return None
    path = target.split("#", 1)[0].split("?", 1)[0]
    if not path:
        return None
    return path


def resolve(md_file, path):
    return (md_file.parent / path).resolve()


def check(doc_root):
    """Return a list of error strings. Empty means the tree passes."""
    errors = []
    if not doc_root.is_dir():
        return ["missing directory %s" % doc_root]

    md_files = sorted(p for p in doc_root.rglob("*.md") if p.is_file())
    readme = doc_root / README_NAME
    indexed = set()

    for md in md_files:
        try:
            text = md.read_text(encoding="utf-8")
        except OSError as exc:
            errors.append("%s: %s" % (md, exc))
            continue
        for lineno, raw in link_targets(text):
            path = classify(raw)
            if path is None:
                continue
            target = resolve(md, path)
            if not target.is_file():
                errors.append("%s:%d: missing %s" % (md, lineno, path))
                continue
            try:
                rel = target.relative_to(doc_root.resolve())
            except ValueError:
                continue
            if md.resolve() == readme.resolve() and rel.suffix == ".md":
                indexed.add(rel.as_posix())

    if not readme.is_file():
        errors.append("%s: missing %s" % (doc_root, README_NAME))
        return errors

    for md in md_files:
        rel = md.resolve().relative_to(doc_root.resolve()).as_posix()
        if rel == README_NAME:
            continue
        if rel not in indexed:
            errors.append("%s: index missing %s" % (readme, rel))
    return errors


def self_test():
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        overview = root / "overview"
        overview.mkdir()
        readme = root / README_NAME
        page = overview / "architecture.md"
        orphan = overview / "orphan.md"
        readme.write_text(
            "\n".join([
                "# Index",
                "",
                "See [architecture](overview/architecture.md).",
                "",
                "```",
                "[gone](overview/missing.md)",
                "```",
                "",
                "A [site](https://example.com/x) and a [local](#here).",
                "",
            ]),
            encoding="utf-8",
        )
        page.write_text(
            "See [the index](../README.md).\n`[nope](missing.md)`\n",
            encoding="utf-8",
        )
        orphan.write_text("Orphan.\n", encoding="utf-8")
        errors = check(root)
        if not any("index missing overview/orphan.md" in item for item in errors):
            raise SystemExit("self-test: expected orphan index error, got %s" % errors)
        if any("missing.md" in item for item in errors):
            raise SystemExit("self-test: code or anchor link was checked: %s" % errors)
        orphan.unlink()
        page.write_text("Broken [link](no-such.md).\n", encoding="utf-8")
        errors = check(root)
        if not any("no-such.md" in item for item in errors):
            raise SystemExit("self-test: expected missing target, got %s" % errors)
        page.write_text("See [the index](../README.md#top).\n", encoding="utf-8")
        errors = check(root)
        if errors:
            raise SystemExit("self-test: expected pass, got %s" % errors)
    print("self-test ok")


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args(argv)
    if args.self_test:
        self_test()
        return 0
    errors = check(DOC_ROOT)
    if errors:
        for item in errors:
            print(item, file=sys.stderr)
        return 1
    count = sum(1 for _ in DOC_ROOT.rglob("*.md")) if DOC_ROOT.is_dir() else 0
    print("ok: %d markdown files under %s" % (count, DOC_ROOT.relative_to(ROOT)))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
