#!/usr/bin/env python3
"""Fails when an image holds Claude Code, which must never be published.

Usage: docker save <image> | python3 -I scripts/check-no-claude.py <image>

Every layer is read, not only the final filesystem: a file that a later layer deletes is still published. It fails on a
file or link named claude or claude.exe, on anything named claude-code, on the installer's claude/versions/<version>,
and on a file with the checksum of a Claude Code that the Dockerfiles pin, whatever its name. It does not look inside
archives that are files of a layer. A layer it cannot read fails too, as does a layer or an archive that does not end
with the end-of-archive blocks (tarfile stops silently at a damaged or cut one), a layer of the manifest that it did not
read, and a Dockerfile with a download of Claude Code that has no checksum it recognises.
"""

import argparse
import hashlib
import json
import pathlib
import re
import sys
import tarfile

FILE_NAMES = re.compile(r"(^|/)claude(\.exe)?$")
ANY_NAMES = re.compile(r"(^|/)claude-code(/|$)|(^|/)claude/versions/[^/]+")
# The files that pin Claude Code, and how: an ARG, or the checksum of an ADD from the download server.
PINNING = ("Dockerfile", "docker/brain.Dockerfile")
PINS = (
    re.compile(r"CLAUDE_CODE_SHA256=([0-9a-f]{64})"),
    re.compile(r"--checksum=sha256:([0-9a-f]{64})\s*\\\s*https://downloads\.claude\.ai/"),
)
DOWNLOADS = "https://downloads.claude.ai/"
BLOCK = tarfile.BLOCKSIZE


class Member(tarfile.TarInfo):
    """A member that notes on its archive when the end-of-archive block was reached."""

    @classmethod
    def fromtarfile(cls, archive):
        try:
            return super().fromtarfile(archive)
        except tarfile.EOFHeaderError:
            archive.ended = True
            raise


def whole(archive):
    """Whether an archive that was read through ends as one does: two zero blocks, and nothing but zeros after."""
    if not getattr(archive, "ended", False):
        return False
    # The first block has been read.
    rest = 0
    while chunk := archive.fileobj.read(1 << 20):
        if chunk.count(0) != len(chunk):
            return False
        rest += len(chunk)
    return rest >= BLOCK


def pinned(root):
    sums = set()
    for name in PINNING:
        text = (root / name).read_text(encoding="utf-8")
        found = [digest for pin in PINS for digest in pin.findall(text)]
        downloads = sum(line.count(DOWNLOADS) for line in text.splitlines() if not line.lstrip().startswith("#"))
        if not found or len(found) != downloads:
            sys.exit(f"check-no-claude: {len(found)} Claude Code checksums for {downloads} downloads in {name}")
        sums |= set(found)
    return sums


class Replay:
    """A stream with its first bytes, already read, put back."""

    def __init__(self, head, rest):
        self.head, self.rest = head, rest

    def read(self, size):
        if not self.head:
            return self.rest.read(size)
        out, self.head = self.head[:size], self.head[size:]
        if len(out) < size:
            out += self.rest.read(size - len(out))
        return out


def scan_layer(layer, sums, hits):
    files = 0
    for entry in layer:
        path = entry.name
        if ANY_NAMES.search(path) or (not entry.isdir() and FILE_NAMES.search(path)):
            hits.append(path)
        if entry.isreg():
            files += 1
            digest = hashlib.sha256()
            data = layer.extractfile(entry)
            while chunk := data.read(1 << 20):
                digest.update(chunk)
            if digest.hexdigest() in sums:
                hits.append(f"{path} (the checksum of a pinned Claude Code)")
    return files


def scan(stream, sums):
    """Reads a docker save archive: returns the number of layers and files, and what was found."""
    layers, files, hits = set(), 0, []
    listed = None
    with tarfile.open(fileobj=stream, mode="r|*", tarinfo=Member) as image:
        for member in image:
            if not member.isreg() or member.size == 0:
                continue
            data = image.extractfile(member)
            head = data.read(512)
            blob = Replay(head, data)
            # Manifests, configurations and attestations; anything else has to be a layer.
            if head.lstrip()[:1] in (b"{", b"["):
                document = json.loads(blob.read(member.size))
                if member.name == "manifest.json":
                    listed = {name for entry in document for name in entry["Layers"]}
                continue
            try:
                with tarfile.open(fileobj=blob, mode="r|*", tarinfo=Member) as layer:
                    files += scan_layer(layer, sums, hits)
                    if not whole(layer):
                        sys.exit(f"check-no-claude: cannot read {member.name} as a layer: it is damaged or cut short")
            except tarfile.TarError as err:
                sys.exit(f"check-no-claude: cannot read {member.name} as a layer: {err}")
            layers.add(member.name)
        if not whole(image):
            raise tarfile.ReadError("the archive is damaged or cut short")
    if listed is None:
        raise tarfile.ReadError("no manifest.json")
    if missing := listed - layers:
        raise tarfile.ReadError(f"layers of the manifest were not read: {', '.join(sorted(missing))}")
    return len(layers), files, hits


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("image", help="the image's name, for the messages")
    parser.add_argument("--root", type=pathlib.Path, default=pathlib.Path(__file__).resolve().parent.parent,
                        help="where the Dockerfiles that pin Claude Code are")
    args = parser.parse_args()
    sums = pinned(args.root)
    try:
        layers, files, hits = scan(sys.stdin.buffer, sums)
    except (tarfile.TarError, ValueError, KeyError, TypeError) as err:
        sys.exit(f"check-no-claude: cannot read {args.image}: {err}")
    # To the end, so that docker save does not fail on a closed pipe.
    while sys.stdin.buffer.read(1 << 20):
        pass
    if hits:
        print("\n".join(hits), file=sys.stderr)
        sys.exit(f"check-no-claude: {args.image} holds Claude Code (above): it must not be published")
    if not layers:
        sys.exit(f"check-no-claude: {args.image} has no layer to read")
    print(f"no Claude Code in {args.image}: {layers} layers, {files} files")


if __name__ == "__main__":
    main()
