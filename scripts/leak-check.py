#!/usr/bin/env python3
"""Fail when a file in the repository names anything on the private deny-list.

The deny-list (scripts/leak-denylist.txt) holds salted SHA-256 hashes of
names, so the names themselves never enter the repository. Every tracked
file, and every untracked file that git does not ignore, is checked: its path
and its text. Text is split into words (case-insensitive, camelCase and
snake_case split apart) and every run of one to MAX_WORDS words is hashed and
looked up. A name therefore matches as a whole word: an entry for "ann" does
not match "annual".

Usage:
  python3 -I scripts/leak-check.py            check the repository
  python3 -I scripts/leak-check.py --hash     print the deny-list line for a name
                                              (typed at a prompt, not echoed)

Exit status: 0 clean, 1 a deny-listed name was found, 2 usage or input error.
See docs/dev/conventions.md#leak-check.
"""

from __future__ import annotations

import argparse
import getpass
import hashlib
import os
import re
import subprocess
import sys

SALT = b"go-wisp leak-check v1\x00"
MAX_WORDS = 4
DEFAULT_DENYLIST = os.path.join("scripts", "leak-denylist.txt")
HEX64 = re.compile(r"^[0-9a-f]{64}$")
CAMEL = re.compile(r"(?<=[a-z0-9])(?=[A-Z])")
WORD = re.compile(r"[^\W_]+")


def words(text: str) -> list[str]:
    """Split text into lower-case words; camelCase and snake_case split too."""
    return WORD.findall(CAMEL.sub(" ", text).casefold())


def digest(phrase: str) -> str:
    return hashlib.sha256(SALT + phrase.encode("utf-8")).hexdigest()


def phrase_hashes(text: str):
    """Yield the hash of every run of 1..MAX_WORDS consecutive words."""
    ws = words(text)
    for i in range(len(ws)):
        for n in range(1, MAX_WORDS + 1):
            if i + n > len(ws):
                break
            yield digest(" ".join(ws[i : i + n]))


def load_denylist(path: str) -> set[str]:
    entries: set[str] = set()
    with open(path, encoding="utf-8") as f:
        for lineno, raw in enumerate(f, 1):
            line = raw.split("#", 1)[0].strip()
            if not line:
                continue
            if not HEX64.match(line):
                print(f"{path}:{lineno}: not a 64-character lower-case hex hash", file=sys.stderr)
                sys.exit(2)
            entries.add(line)
    return entries


def repo_files() -> list[str]:
    out = subprocess.run(
        ["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard"],
        check=True,
        capture_output=True,
    ).stdout
    return sorted({p for p in out.decode("utf-8").split("\0") if p})


def check(denylist_path: str) -> int:
    deny = load_denylist(denylist_path)
    if not deny:
        print("leak-check: the deny-list is empty; nothing to check")
        return 0

    skip = os.path.normpath(denylist_path)
    findings = 0
    files = repo_files()
    for path in files:
        if os.path.normpath(path) == skip or not os.path.isfile(path):
            continue
        if any(h in deny for h in phrase_hashes(path)):
            print(f"{path}: the path contains a deny-listed name")
            findings += 1
        with open(path, "rb") as f:
            data = f.read()
        if b"\0" in data[:8192]:
            continue  # binary
        for lineno, line in enumerate(data.decode("utf-8", "replace").splitlines(), 1):
            if any(h in deny for h in phrase_hashes(line)):
                # The matched text is not printed, so CI logs don't repeat it.
                print(f"{path}:{lineno}: contains a deny-listed name")
                findings += 1

    if findings:
        print(f"leak-check: {findings} finding(s) in {len(files)} files", file=sys.stderr)
        return 1
    print(f"leak-check: {len(files)} files clean against {len(deny)} deny-list entries")
    return 0


def hash_name() -> int:
    if sys.stdin.isatty():
        name = getpass.getpass("Name to deny-list (not echoed): ")
    else:
        name = sys.stdin.readline()
    ws = words(name)
    if not ws:
        print("leak-check: the name has no letters or digits", file=sys.stderr)
        return 2
    if len(ws) > MAX_WORDS:
        print(f"leak-check: at most {MAX_WORDS} words per entry", file=sys.stderr)
        return 2
    print(digest(" ".join(ws)))
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--hash", action="store_true", help="print the deny-list hash of a name read from the terminal or stdin")
    parser.add_argument("--denylist", default=DEFAULT_DENYLIST, help="deny-list file (default: %(default)s)")
    args = parser.parse_args()
    if args.hash:
        return hash_name()
    return check(args.denylist)


if __name__ == "__main__":
    sys.exit(main())
