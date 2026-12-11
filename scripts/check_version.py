#!/usr/bin/env python3
"""Check that everything which states the version agrees with spec/VERSION.

scripts/gen_ssot.py keeps the *generated* constants in step: the kernel, the
Python SDK and the TypeScript SDK read the version out of spec/VERSION and its
--check fails when one of them is stale. This is for everything it does not
generate — the places a person types the version, which is where a release goes
wrong: an installer that fetches the previous release, a README whose download
link is one version behind its own headline, a tag that names a version the
binary does not report.

    python scripts/check_version.py              # the tree agrees with itself
    python scripts/check_version.py --tag v0.5.0 # ...and with this tag (release.yml)

It only looks at the kernel's version line. The media subsystem has its own
(media/VERSION, tags media/v*), and its links are left alone.
"""
from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent

# Every release link to the kernel's line: .../releases/tag/v0.5.0 and
# .../releases/download/v0.5.0/... The media line is .../releases/tag/media/v0.2.0
# and does not match: what follows tag/ there is "media", not the v.
RELEASE_LINK = re.compile(r"releases/(?:tag|download)/v(\d+\.\d+\.\d+)")

# Files whose release links must all name the current version.
LINKED = ["README.md", "README-ES.md", "QUICKSTART.md", "QUICKSTART-ES.md", "GUIDE.md", "GUIDE-ES.md"]

# (file, pattern with one group, what it is). Each must match exactly once and
# the group must be the version.
STATED = [
    ("README.md", r"\*\*v(\d+\.\d+\.\d+) — pre-1\.0", "the status line"),
    ("README-ES.md", r"\*\*v(\d+\.\d+\.\d+) — pre-1\.0", "the status line"),
    ("GUIDE.md", r"\*\*Status: v(\d+\.\d+\.\d+) ", "the status line"),
    ("GUIDE-ES.md", r"\*\*Estado: v(\d+\.\d+\.\d+) ", "the status line"),
    ("SECURITY.md", r"\| `aura` — the kernel \| `v(\d+\.\d+\.\d+)` \|", "the kernel row of the release table"),
    ("scripts/install.sh", r'VERSION="\$\{AURA_VERSION:-v(\d+\.\d+\.\d+)\}"', "the version it installs by default"),
    ("scripts/install.ps1", r"else \{ 'v(\d+\.\d+\.\d+)' \}", "the version it installs by default"),
]


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--tag", help="a release tag that must name this version, e.g. v0.5.0")
    args = ap.parse_args()

    version = (ROOT / "spec" / "VERSION").read_text(encoding="utf-8").strip()
    problems: list[str] = []
    if not re.fullmatch(r"\d+\.\d+\.\d+", version):
        print(f"spec/VERSION is {version!r}, which is not MAJOR.MINOR.PATCH")
        return 1

    for name, pattern, what in STATED:
        text = (ROOT / name).read_text(encoding="utf-8")
        found = re.findall(pattern, text)
        if len(found) != 1:
            problems.append(f"{name}: expected {what} once, found it {len(found)} time(s)")
        elif found[0] != version:
            problems.append(f"{name}: {what} says {found[0]}")

    for name in LINKED:
        text = (ROOT / name).read_text(encoding="utf-8")
        for number, line in enumerate(text.splitlines(), 1):
            for linked in RELEASE_LINK.findall(line):
                if linked != version:
                    problems.append(f"{name}:{number}: links to the v{linked} release")

    ui = json.loads((ROOT / "ui" / "package.json").read_text(encoding="utf-8")).get("version")
    if ui != version:
        problems.append(f"ui/package.json: version is {ui}")

    changelog = ROOT / "CHANGELOG.md"
    if not changelog.exists():
        problems.append("CHANGELOG.md: missing")
    elif not re.search(rf"^## \[?{re.escape(version)}\]?(\s|$)", changelog.read_text(encoding="utf-8"), re.M):
        problems.append(f"CHANGELOG.md: no section for {version}")

    if args.tag is not None and args.tag != "v" + version:
        problems.append(
            f"the tag is {args.tag} and spec/VERSION is {version}: "
            f"either tag v{version}, or bump spec/VERSION and everything this script names")

    if problems:
        print(f"spec/VERSION is {version}, and these do not agree with it:")
        for p in problems:
            print("  " + p)
        return 1
    extra = f", and the tag {args.tag} names it" if args.tag else ""
    print(f"version {version}: the installers, the docs, the UI and the changelog agree{extra}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
