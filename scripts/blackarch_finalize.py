#!/usr/bin/env python3
"""Final conservative retirement/wrapper repair pass for the BlackArch host.

Run as root after reviewing the printed package transaction. This intentionally
uses one pacman transaction so the full recursive dependency expansion is visible.
"""
from __future__ import annotations

import os
import shutil
import subprocess
import sys
import tempfile
from datetime import datetime, timezone
from pathlib import Path

REMOVE_PACKAGES = [
    # Confirmed leaf packages whose primary executables are ABI-broken and not
    # repairable from retained official archives.
    "yaf",
    "grr",
    "mausezahn",
    "proxenet",
    "pth-toolkit",
    "scap-workbench",
    # Restored leaf applications found to be Python3/Qt-era dead ends.
    "canalyzat0r",
    "yaaf",
    "pepe",
    # sslh is unused/unconfigured and its generator fails at boot; tyton is
    # upstream-incompatible with the running 7.x kernel series.
    "sslh",
    "tyton",
]

WRAPPERS = {
    Path("/usr/bin/okadminfinder"): """#!/bin/sh
cd /usr/share/okadminfinder
exec python3 main.py \"$@\"
""",
    Path("/usr/bin/chamtool"): """#!/bin/sh
cd /usr/share/chameleonmini/Software/ChamTool
exec python3 chamtool.py \"$@\"
""",
    Path("/usr/bin/chamlog"): """#!/bin/sh
cd /usr/share/chameleonmini/Software/ChamTool
exec python3 chamlog.py \"$@\"
""",
}


def installed(package: str) -> bool:
    return subprocess.run(["pacman", "-Q", package], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0


def main() -> int:
    if os.geteuid() != 0:
        print("error: run as root, for example with sudo", file=sys.stderr)
        return 2
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    backup = Path(f"/root/blackarch-finalize-backup-{stamp}")
    backup.mkdir(parents=True)
    print(f"backup: {backup}")

    for path, content in WRAPPERS.items():
        if path.exists() and not (backup / path.name).exists():
            shutil.copy2(path, backup / path.name)
        before = path.read_text(errors="replace") if path.exists() else ""
        if before != content:
            path.write_text(content)
            path.chmod(0o755)
            print(f"repaired wrapper: {path}")
        else:
            print(f"wrapper already correct: {path}")

    targets = [name for name in REMOVE_PACKAGES if installed(name)]
    print("retirement seeds:", " ".join(targets) if targets else "none")
    if not targets:
        return 0
    print("\npacman will now show the full recursive removal transaction.")
    print("Review it carefully; answer y only if every expanded package is acceptable.")
    return subprocess.call(["pacman", "-Rns", *targets])


if __name__ == "__main__":
    raise SystemExit(main())
