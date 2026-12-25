#!/usr/bin/env python3
"""Audit and repair a BlackArch host after a large rolling-release upgrade.

The tool is deliberately conservative:

* ``audit`` and ``plan`` are read-only.
* ``apply`` is a dry run unless ``--apply`` is supplied.
* destructive dead-end removal is off unless ``--remove-dead-ends`` is supplied
  and still requires a typed confirmation when applying.
* it never invokes recursive orphan cleanup or wipes the pacman cache.
* it does not read, store, prompt for, or otherwise process credentials.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import datetime as dt
import hashlib
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import sysconfig
import tempfile
import urllib.parse
import urllib.request
from dataclasses import dataclass
from pathlib import Path
from typing import Iterable, Optional

VERSION = "0.1.0"
ARCHIVE_ROOT = "https://archive.archlinux.org/packages"
PACMAN_LOCAL_DB = Path("/var/lib/pacman/local")
PACMAN_LOG = Path("/var/log/pacman.log")
COMPAT_ROOT = Path("/opt/blackarch-compat")
PYPI_OVERLAY_ROOT = Path("/opt/blackarch-python-overlay")
SCAN_PREFIXES = ("/usr/bin/", "/usr/sbin/", "/opt/", "/usr/share/")
STDLIB_BACKPORTS = {
    "argparse",
    "configparser",
    "contextlib2",
    "dataclasses",
    "enum34",
    "ipaddress",
    "monotonic",
    "typing",
}

REPO_COMPAT_PACKAGES = ("libxml2-legacy", "libprocps", "libxcrypt-compat")
REPO_RUNTIME_PACKAGES = ("python-tzdata", "python-greenery")
RESTORE_APPLICATION_ALLOWLIST = (
    "beebug",
    "billcipher",
    "byepass",
    "canalyzat0r",
    "chameleonmini",
    "eyewitness",
    "malboxes",
    "okadminfinder",
    "pepe",
    "pwdlyser",
    "yaaf",
)
VIRTUALIZATION_PACKAGES = ("virtualbox", "virtualbox-host-dkms", "libtpms", "malboxes")
PYPI_OVERLAY_REQUIREMENTS = ("ldap3-ad-auth==0.1.1", "unix-ar==0.2.1")

# Dependency-only KDE/PIM pieces are included as seeds as well as leaf applications.
# pacman -Rns expands and displays the complete recursive transaction for review.
DEAD_END_SEEDS = (
    "accounts-qml-module",
    "akonadi-notes",
    "cervisia",
    "colord-kde",
    "grantlee",
    "kfloppy",
    "kgamma5",
    "khotkeys",
    "kirigami2",
    "knotes",
    "kopete",
    "kpeoplevcard",
    "kross",
    "libkcompactdisc",
    "libkolabxml",
    "libqaccessibilityclient",
    "molequeue",
    "phonon-qt5-gstreamer",
    "qt-gstreamer",
    "qt5-webview",
    "qtkeychain-qt5",
    "recstudio",
    "telepathy-kde-accounts-kcm",
    "telepathy-kde-approver",
    "telepathy-logger-qt",
    "wpebackend-fdo",
    "xplc",
)

# Smoke tests are shallow no-target checks. A nonzero exit is not automatically a
# failure because many security tools use 1/2 for usage output; import and loader
# errors are considered failures regardless of exit status.
SMOKE_SPECS = (
    ("nmap", ("nmap", "--version")),
    ("masscan", ("masscan", "--version")),
    ("naabu", ("naabu", "-version")),
    ("rustscan", ("rustscan", "--version")),
    ("dnsx", ("dnsx", "-version")),
    ("httpx", ("httpx", "-version")),
    ("nuclei", ("nuclei", "-version")),
    ("ffuf", ("ffuf", "-V")),
    ("sqlmap", ("sqlmap", "--version")),
    ("nikto", ("nikto", "-Version")),
    ("dirsearch", ("dirsearch", "--version")),
    ("enum4linux-ng", ("enum4linux-ng", "--help")),
    ("smbmap", ("smbmap", "--help")),
    ("sslscan", ("sslscan", "--version")),
    ("tlsx", ("tlsx", "-version")),
    ("bettercap", ("bettercap", "-version")),
    ("evil-winrm", ("evil-winrm", "--version")),
    ("msfconsole", ("msfconsole", "--version")),
    ("wpscan", ("wpscan", "--version")),
    ("bloodhound-python", ("bloodhound-python", "--help")),
    ("adidnsdump", ("adidnsdump", "--help")),
    ("pwn", ("pwn", "--help")),
)


@dataclass(frozen=True)
class CommandResult:
    argv: tuple[str, ...]
    returncode: int
    stdout: str
    stderr: str
    timed_out: bool = False

    @property
    def output(self) -> str:
        return (self.stdout + "\n" + self.stderr).strip()


@dataclass(frozen=True)
class CompatSpec:
    package: str
    version_prefixes: tuple[str, ...]
    sonames: tuple[str, ...]
    note: str = ""
    optional_sonames: tuple[str, ...] = ()


# Historical compatibility candidates. The installer verifies the desired soname is
# actually present in the extracted package before copying anything. Ordered prefixes
# are deliberately narrow; false matches are harmless because content is inspected.
COMPAT_SPECS = (
    CompatSpec("libnet", ("1%3A1.1.6-",), ("libnet.so.1",), "libnet 1.1 ABI"),
    CompatSpec("libffi", ("3.2.1-", "3.3-"), ("libffi.so.6",), "libffi ABI 6"),
    CompatSpec("libconfig", ("1.7.3-",), ("libconfig.so.11",), "libconfig ABI 11"),
    CompatSpec("capstone", ("4.0.2-",), ("libcapstone.so.4",), "capstone 4"),
    CompatSpec("unicorn", ("1.0.3-",), ("libunicorn.so.1",), "unicorn 1"),
    CompatSpec("z3", ("4.8.9-",), ("libz3.so.4.8",), "z3 4.8"),
    CompatSpec("llvm-libs", ("10.0.1-",), ("libLLVM-10.so",), "LLVM 10 runtime"),
    CompatSpec("protobuf", ("3.12.4-",), ("libprotobuf.so.23",), "protobuf soname 23"),
    CompatSpec("protobuf", ("36.1-",), ("libprotobuf.so.36.1.0", "libutf8_validity.so.36.1.0"), "protobuf 36.1 ABI"),
    CompatSpec("grpc", ("1.84.3-", "1.84.0-"), ("libgpr.so.56", "libgrpc.so.56", "libgrpc++.so.1.84"), "grpc 1.84 ABI", optional_sonames=tuple(
            name for name in (
                "libaddress_sorting.so.56",
                "libgrpc++_alts.so.1.84",
                "libgrpc++_error_details.so.1.84",
                "libgrpc++_reflection.so.1.84",
                "libgrpc++_unsecure.so.1.84",
                "libgrpc_authorization_provider.so.1.84",
                "libgrpc_plugin_support.so.1.84",
                "libgrpc_unsecure.so.56",
                "libgrpcpp_channelz.so.1.84",
                "libupb_base_lib.so.56",
                "libupb_descriptor_lib.so.56",
                "libupb_hash_lib.so.56",
                "libupb_json_lib.so.56",
                "libupb_lex_lib.so.56",
                "libupb_mem_lib.so.56",
                "libupb_message_lib.so.56",
                "libupb_mini_descriptor_lib.so.56",
                "libupb_mini_table_lib.so.56",
                "libupb_reflection_lib.so.56",
                "libupb_textformat_lib.so.56",
                "libupb_wire_lib.so.56",
                "libutf8_range_lib.so.56",
            )
        )),
    CompatSpec("capnproto", ("1.0.2-",), ("libcapnp.so.1.0.2", "libkj.so.1.0.2"), "capnproto 1.0.2 ABI"),
    CompatSpec("gpsd", ("3.27-",), ("libgps.so.32",), "gpsd libgps ABI 32"),
    CompatSpec("guile2.0", ("2.0.14-",), ("libguile-2.0.so.22",), "Guile 2.0"),
    CompatSpec("libnids", ("1.24-",), ("libnids.so.1.24",), "libnids 1.24"),
    CompatSpec("graphviz", ("2.44.1-", "2.46.1-", "2.47.3-"), ("libcgraph.so.6", "libgvc.so.6"), "graphviz cgraph/gvc ABI 6", optional_sonames=("libcdt.so.5", "libpathplan.so.4", "libxdot.so.4")),
    CompatSpec("leptonica", ("1.82.0-", "1.80.0-", "1.79.0-"), ("liblept.so.5",), "leptonica ABI 5"),
    CompatSpec("tesseract", ("4.1.1-",), ("libtesseract.so.4",), "tesseract ABI 4"),
    CompatSpec("sndio", ("1.8.1-",), ("libsndio.so.7",), "sndio ABI 7"),
    CompatSpec("libdwarf", ("20210528-", "20201201-", "20191104-"), ("libdwarf.so.1",), "legacy libdwarf"),
    CompatSpec("hiredis", ("1.2.0-",), ("libhiredis.so.1.1.0",), "hiredis 1.x ABI"),
    CompatSpec("libical", ("3.0.15-", "3.0.14-"), ("libical.so.3",), "libical 3 ABI"),
    CompatSpec("gpgme", ("1.13.1-", "1.12.0-"), ("libgpgme.so.11",), "gpgme ABI 11"),
    CompatSpec("woff2", ("1.0.2-",), ("libwoff2dec.so.1.0.2", "libwoff2common.so.1.0.2"), "woff2 1.0.2 ABI"),
    CompatSpec("hamlib", ("3.3-",), ("libhamlib.so.2",), "hamlib 3.x ABI"),
    CompatSpec("mbedtls", ("2.28.1-", "2.28.0-", "2.16.7-"), ("libmbedtls.so.12", "libmbedx509.so.0", "libmbedcrypto.so.3"), "mbedtls 2.x ABI"),
    CompatSpec("libffi", ("3.3-4", "3.3-"), ("libffi.so.7",), "libffi ABI 7"),
    CompatSpec("icu", ("71.1-",), ("libicudata.so.71", "libicui18n.so.71", "libicuuc.so.71"), "ICU 71 ABI"),
    CompatSpec("libassuan", ("2.5.7-", "2.5.6-"), ("libassuan.so.0",), "libassuan ABI 0"),
    CompatSpec("libunistring", ("0.9.10-", "1.0-"), ("libunistring.so.2",), "libunistring ABI 2"),
    CompatSpec("binutils", ("2.45.1-1", "2.45.1-", "2.45-"), ("libsframe.so.2",), "libsframe ABI 2"),
    CompatSpec("boost-libs", ("1.78.0-",), tuple(f"libboost_{n}.so.1.78.0" for n in ("filesystem", "iostreams", "log", "program_options", "thread")), "boost 1.78 ABI", optional_sonames=tuple(f"libboost_{n}.so.1.78.0" for n in ("atomic", "chrono", "container", "context", "coroutine", "date_time", "fiber", "graph", "json", "locale", "log_setup", "random", "regex", "serialization", "system", "timer", "type_erasure", "wave", "wserialization"))),
    CompatSpec("boost-libs", ("1.86.0-",), ("libboost_thread.so.1.86.0",), "boost 1.86 ABI", optional_sonames=tuple(f"libboost_{n}.so.1.86.0" for n in ("atomic", "chrono", "date_time", "filesystem", "regex", "system"))),
    CompatSpec("boost-libs", ("1.88.0-",), ("libboost_filesystem.so.1.88.0", "libboost_thread.so.1.88.0"), "boost 1.88 ABI", optional_sonames=tuple(f"libboost_{n}.so.1.88.0" for n in ("atomic", "chrono", "date_time", "iostreams", "program_options", "regex", "system"))),
)


def utc_now() -> str:
    return dt.datetime.now(dt.timezone.utc).isoformat().replace("+00:00", "Z")


def run_capture(argv: Iterable[str], timeout: int = 20, env: Optional[dict] = None) -> CommandResult:
    args = tuple(str(a) for a in argv)
    try:
        proc = subprocess.run(
            args,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            errors="replace",
            timeout=timeout,
            check=False,
            env=env,
        )
        return CommandResult(args, proc.returncode, proc.stdout, proc.stderr)
    except FileNotFoundError as exc:
        return CommandResult(args, 127, "", str(exc))
    except subprocess.TimeoutExpired as exc:
        def text(value):
            if value is None:
                return ""
            if isinstance(value, bytes):
                return value.decode("utf-8", "replace")
            return str(value)
        return CommandResult(args, 124, text(exc.stdout), text(exc.stderr), timed_out=True)


def run_inherited(argv: Iterable[str]) -> int:
    args = [str(a) for a in argv]
    print("+ " + shlex.join(args), flush=True)
    try:
        return subprocess.call(args)
    except FileNotFoundError:
        print(f"missing executable: {args[0]}", file=sys.stderr)
        return 127


def command_text(argv: Iterable[str], timeout: int = 20) -> str:
    result = run_capture(argv, timeout=timeout)
    return result.output


def confirm(prompt: str, assume_yes: bool = False) -> bool:
    if assume_yes:
        print(prompt + " yes (--yes)")
        return True
    if not sys.stdin.isatty():
        print(prompt + " no (non-interactive)")
        return False
    answer = input(prompt + " [y/N] ").strip().lower()
    return answer in {"y", "yes"}


def require_remove_confirmation(assume_yes: bool = False) -> bool:
    # --yes intentionally does not bypass this step. Package removal is destructive,
    # and the approved repair workflow requires a separate explicit confirmation.
    if assume_yes:
        print("--yes does not bypass destructive dead-end removal confirmation")
    if not sys.stdin.isatty():
        print("refusing dead-end removal: type confirmation requires an interactive terminal")
        return False
    print("Dead-end package removal is destructive. pacman will show the full recursive transaction.")
    return input("Type REMOVE to continue: ").strip() == "REMOVE"


def write_json(path: Path, value) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    tmp.replace(path)


def read_json(path: Path):
    return json.loads(path.read_text(encoding="utf-8"))


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def split_pacman_lines(output: str) -> list[str]:
    return [line.strip() for line in output.splitlines() if line.strip()]


def installed_packages() -> set[str]:
    return set(split_pacman_lines(command_text(["pacman", "-Qq"], timeout=30)))


def package_installed(name: str) -> bool:
    return run_capture(["pacman", "-Qq", name], timeout=5).returncode == 0


def blackarch_repo_packages() -> set[str]:
    result = run_capture(["pacman", "-Sl", "blackarch"], timeout=30)
    names = set()
    for line in result.stdout.splitlines():
        parts = line.split()
        if len(parts) >= 2 and parts[0] == "blackarch":
            names.add(parts[1])
    return names


def repo_info(name: str, cache: Optional[dict] = None) -> dict:
    if cache is not None and name in cache:
        return cache[name]
    result = run_capture(["pacman", "-Si", name], timeout=10)
    info = {"name": name, "available": result.returncode == 0, "fields": {}}
    current_key = None
    if result.returncode == 0:
        for line in result.stdout.splitlines():
            if " : " in line:
                key, value = line.split(" : ", 1)
                key = key.strip().lower().replace(" ", "_")
                current_key = key
                info["fields"][key] = value.strip()
            elif current_key and line.startswith("    "):
                info["fields"][current_key] += " " + line.strip()
        info["repository"] = info["fields"].get("repository", "")
        info["version"] = info["fields"].get("version", "")
        info["description"] = info["fields"].get("description", "")
        info["groups"] = info["fields"].get("groups", "").split()
    if cache is not None:
        cache[name] = info
    return info


def parse_localdb() -> dict[str, dict]:
    packages = {}
    if not PACMAN_LOCAL_DB.is_dir():
        return packages
    for entry in PACMAN_LOCAL_DB.iterdir():
        if not entry.is_dir():
            continue
        desc = entry / "desc"
        if not desc.is_file():
            continue
        try:
            text = desc.read_text(encoding="utf-8", errors="replace")
        except (OSError, PermissionError):
            continue
        fields = {}
        key = None
        for line in text.splitlines():
            if line.startswith("%") and line.endswith("%"):
                key = line.strip("%")
                fields.setdefault(key, [])
            elif key and line:
                fields[key].append(line)
        name = fields.get("NAME", [None])[0]
        if name:
            packages[name] = {
                "name": name,
                "version": fields.get("VERSION", [""])[0],
                "install_reason": fields.get("REASON", ["0"])[0],
                "db_dir": str(entry),
            }
    return packages


_LOCALDB_FILE_INDEX: Optional[dict[str, list[str]]] = None


def _parse_files_section(text: str) -> list[str]:
    files = []
    in_files = False
    for line in text.splitlines():
        if line == "%FILES%":
            in_files = True
            continue
        if line.startswith("%") and line.endswith("%"):
            in_files = False
            continue
        if in_files and line and not line.endswith("/"):
            files.append("/" + line.lstrip("/"))
    return files


def localdb_file_index() -> dict[str, list[str]]:
    """Return package -> file list using one pass over pacman's local database."""
    global _LOCALDB_FILE_INDEX
    if _LOCALDB_FILE_INDEX is not None:
        return _LOCALDB_FILE_INDEX
    index: dict[str, list[str]] = {}
    if PACMAN_LOCAL_DB.is_dir():
        for entry in PACMAN_LOCAL_DB.iterdir():
            if not entry.is_dir():
                continue
            try:
                desc_text = (entry / "desc").read_text(encoding="utf-8", errors="replace")
            except (OSError, PermissionError):
                continue
            match = re.search(r"(?m)^%NAME%\n([^\n]+)$", desc_text)
            if not match:
                continue
            try:
                files_text = (entry / "files").read_text(encoding="utf-8", errors="replace")
            except (OSError, PermissionError):
                files_text = ""
            index[match.group(1)] = _parse_files_section(files_text)
    _LOCALDB_FILE_INDEX = index
    return index


def package_file_list(pkg: str) -> list[str]:
    files = localdb_file_index().get(pkg)
    if files is not None:
        return files
    result = run_capture(["pacman", "-Qlq", pkg], timeout=10)
    return [line for line in result.stdout.splitlines() if line and not line.endswith("/")]


def is_elf(path: Path) -> bool:
    try:
        with path.open("rb") as handle:
            return handle.read(4) == b"\x7fELF"
    except (OSError, PermissionError):
        return False


def elf_machine(path: Path) -> int | None:
    """Return the ELF e_machine value (3=i386, 62=x86_64) when readable."""
    try:
        with path.open("rb") as handle:
            header = handle.read(20)
        if len(header) < 20 or header[:4] != b"\x7fELF":
            return None
        return int.from_bytes(header[18:20], "little")
    except (OSError, PermissionError):
        return None


def ldd_missing(path: Path) -> list[str]:
    result = run_capture(["ldd", str(path)], timeout=8, env={**os.environ, "LC_ALL": "C"})
    missing = []
    for line in result.stdout.splitlines():
        if "=> not found" not in line:
            continue
        left = line.split("=>", 1)[0].strip()
        if left:
            missing.append(left)
    return sorted(set(missing))


def scan_blackarch_elf() -> dict:
    repo_names = blackarch_repo_packages()
    installed = installed_packages()
    blackarch_installed = sorted(repo_names & installed)
    package_files = {pkg: package_file_list(pkg) for pkg in blackarch_installed}
    package_basenames = {pkg: {Path(raw).name for raw in files} for pkg, files in package_files.items()}
    candidate_rows = []
    for pkg in blackarch_installed:
        for raw in package_files[pkg]:
            if not raw.startswith(SCAN_PREFIXES):
                continue
            path = Path(raw)
            try:
                if not path.is_file() or path.is_symlink():
                    continue
                mode = path.stat().st_mode
                # Scan executable ELF entrypoints/helpers, not shared-library plugins.
                # Direct ldd scans of private plugin libraries create false positives for
                # runtimes such as Samba/pth-toolkit, DynamoRIO, and bundled JVMs whose
                # private library directories are intentionally not in ldconfig.
                if not (mode & 0o111):
                    continue
                if ".so" in path.name:
                    continue
                if not is_elf(path):
                    continue
            except OSError:
                continue
            candidate_rows.append({"package": pkg, "path": raw, "machine": elf_machine(path)})

    def worker(row):
        missing = ldd_missing(Path(row["path"]))
        return {**row, "missing": missing}

    rows = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as executor:
        for row in executor.map(worker, candidate_rows, chunksize=4):
            rows.append(row)

    # Internal helper executables below /usr/share or /opt often intentionally rely on
    # bundled private runtime directories. Keep that evidence, but do not count it
    # as system ABI breakage unless the missing soname is absent from the package
    # itself. Public entrypoints in /usr/bin and /usr/sbin always remain visible;
    # for example Zeek's missing private libhilti/libspicy is real user-facing breakage.
    ldd_missing_count = 0
    private_runtime_count = 0
    foreign_arch_count = 0
    for row in rows:
        if not row["missing"]:
            continue
        ldd_missing_count += 1
        row["private_missing"] = []
        if row["path"].startswith(("/usr/share/", "/opt/")):
            bundled = package_basenames.get(row["package"], set())
            private = [soname for soname in row["missing"] if soname in bundled]
            if private:
                row["private_missing"] = private
                row["missing"] = [soname for soname in row["missing"] if soname not in set(private)]
        if row["private_missing"] and not row["missing"]:
            private_runtime_count += 1
        row["foreign_arch_missing"] = []
        if row["missing"] and row.get("machine") not in (None, 62):
            row["foreign_arch_missing"] = row["missing"]
            row["missing"] = []
            foreign_arch_count += 1
    broken = [row for row in rows if row["missing"]]
    by_soname = {}
    for row in broken:
        for soname in row["missing"]:
            item = by_soname.setdefault(soname, {"packages": set(), "binaries": []})
            item["packages"].add(row["package"])
            item["binaries"].append({"package": row["package"], "path": row["path"]})
    return {
        "blackarch_packages": len(blackarch_installed),
        "elf_files_scanned": len(rows),
        "broken_count": len(broken),
        "ldd_missing_count": ldd_missing_count,
        "private_runtime_count": private_runtime_count,
        "foreign_arch_count": foreign_arch_count,
        "broken": broken,
        "private_runtime": [row for row in rows if row.get("private_missing")],
        "foreign_arch": [row for row in rows if row.get("foreign_arch_missing")],
        "by_soname": {k: {"packages": sorted(v["packages"]), "binaries": v["binaries"]} for k, v in sorted(by_soname.items())},
    }


def parse_shebang(first_line: str) -> Optional[dict]:
    if not first_line.startswith("#!"):
        return None
    rest = first_line[2:].strip()
    if not rest:
        return {"kind": "empty", "command": "", "valid": False}
    try:
        parts = shlex.split(rest)
    except ValueError:
        parts = rest.split()
    if not parts:
        return {"kind": "empty", "command": "", "valid": False}
    command = parts[0]
    kind = "direct"
    if command.endswith("/env") or command == "env":
        kind = "env"
        index = 1
        while index < len(parts) and parts[index].startswith("-"):
            if parts[index] in {"-S", "--split-string"}:
                index += 1
                break
            index += 1
        if index >= len(parts):
            return {"kind": kind, "command": "", "valid": False}
        command = parts[index]
    if "/" in command:
        valid = Path(command).exists()
    else:
        valid = shutil.which(command) is not None
    return {"kind": kind, "command": command, "valid": valid}


def scan_script_interpreters() -> dict:
    repo_names = blackarch_repo_packages()
    blackarch_installed = sorted(repo_names & installed_packages())
    rows = []
    for pkg in blackarch_installed:
        for raw in package_file_list(pkg):
            if not raw.startswith(("/usr/bin/", "/usr/sbin/")):
                continue
            path = Path(raw)
            try:
                if not path.is_file() or path.is_symlink():
                    continue
                with path.open("rb") as handle:
                    first = handle.read(512).splitlines()[0].decode("utf-8", "replace")
            except (IndexError, OSError, PermissionError, UnicodeDecodeError):
                continue
            parsed = parse_shebang(first)
            if parsed is None:
                continue
            rows.append({"package": pkg, "path": raw, **parsed})
    missing = [row for row in rows if not row["valid"]]
    by_command = {}
    for row in missing:
        by_command.setdefault(row["command"] or "<empty>", []).append({"package": row["package"], "path": row["path"]})
    return {"scripts_scanned": len(rows), "missing_count": len(missing), "missing": missing, "by_command": by_command}


def parse_pacman_log_removals(log_path: Path = PACMAN_LOG) -> dict:
    if not log_path.is_file():
        return {"events": [], "cluster": [], "cluster_start": None, "cluster_end": None}
    events = []
    pattern = re.compile(r"^\[([^]]+)\] \[ALPM\] removed ([^ ]+) \(([^)]+)\)")
    try:
        lines = log_path.read_text(encoding="utf-8", errors="replace").splitlines()
    except (OSError, PermissionError):
        return {"events": [], "cluster": [], "cluster_start": None, "cluster_end": None}
    for line in lines:
        match = pattern.match(line)
        if not match:
            continue
        raw_ts, name, version = match.groups()
        try:
            timestamp = dt.datetime.strptime(raw_ts, "%Y-%m-%dT%H:%M:%S%z")
        except ValueError:
            continue
        events.append({"time": timestamp, "package": name, "version": version})
    events.sort(key=lambda row: row["time"])
    clusters = []
    current = []
    for event in events:
        if current and (event["time"] - current[-1]["time"]).total_seconds() > 1800:
            clusters.append(current)
            current = []
        current.append(event)
    if current:
        clusters.append(current)
    cluster = max(clusters, key=len, default=[])
    serializable = [
        {"time": event["time"].isoformat(), "package": event["package"], "version": event["version"]}
        for event in cluster
    ]
    return {
        "events_count": len(events),
        "cluster": serializable,
        "cluster_count": len(serializable),
        "cluster_start": serializable[0]["time"] if serializable else None,
        "cluster_end": serializable[-1]["time"] if serializable else None,
    }


def classify_removed_packages(cluster: list[dict]) -> dict:
    def info_for(event):
        return event["package"], repo_info(event["package"])

    # pacman -Si is independent per package; parallelizing avoids spending most of
    # the audit in sequential sync-database invocations on a full BlackArch host.
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as executor:
        infos = dict(executor.map(info_for, cluster))
    rows = []
    for event in cluster:
        info = infos[event["package"]]
        rows.append({
            **event,
            "available": info["available"],
            "repository": info.get("repository", ""),
            "repo_version": info.get("version", ""),
            "groups": info.get("groups", []),
            "description": info.get("description", ""),
        })
    return {
        "rows": rows,
        "available_count": sum(1 for row in rows if row["available"]),
        "unavailable_count": sum(1 for row in rows if not row["available"]),
        "leaf_restore_candidates": select_leaf_restore_candidates(rows),
    }


def select_leaf_restore_candidates(rows: list[dict]) -> list[str]:
    names = []
    exclusions = (
        "python-",
        "python2-",
        "haskell-",
        "lib",
        "pyside",
        "qt",
        "telepathy-",
    )
    for row in rows:
        name = row["package"]
        if not row.get("available"):
            continue
        groups = set(row.get("groups") or [])
        blackarch_leaf = any(group.startswith("blackarch") for group in groups) and not name.startswith(exclusions)
        if blackarch_leaf or name in RESTORE_APPLICATION_ALLOWLIST:
            names.append(name)
    for name in RESTORE_APPLICATION_ALLOWLIST:
        if name not in names and any(row["package"] == name and row.get("available") for row in rows):
            names.append(name)
    return sorted(set(names))


def parse_pip_check(output: str) -> dict:
    missing = []
    conflicts = []
    for line in output.splitlines():
        line = line.strip()
        req_missing = re.match(r"^(.+?) ([^ ]+) requires ([^,]+), which is not installed\.", line)
        if req_missing:
            dist, version, requirement = req_missing.groups()
            missing.append({"distribution": dist, "version": version, "requirement": requirement})
            continue
        conflict = re.match(r"^(.+?) ([^ ]+) has requirement (.+?), but you have (.+?)\.$", line)
        if conflict:
            dist, version, requirement, installed = conflict.groups()
            conflicts.append({"distribution": dist, "version": version, "requirement": requirement, "installed": installed})
    false_positive_names = {item["requirement"].split("[", 1)[0].split("=", 1)[0].split("<", 1)[0].split(">", 1)[0].strip().lower() for item in missing}
    false_positives = sorted(false_positive_names & STDLIB_BACKPORTS)
    real_missing = [item for item in missing if item["requirement"].split("[", 1)[0].split("=", 1)[0].split("<", 1)[0].split(">", 1)[0].strip().lower() not in STDLIB_BACKPORTS]
    return {
        "missing": missing,
        "real_missing": real_missing,
        "conflicts": conflicts,
        "missing_count": len(missing),
        "real_missing_count": len(real_missing),
        "conflict_count": len(conflicts),
        "stdlib_backport_false_positives": false_positives,
    }


def runtime_residue() -> dict:
    rows = []
    checks = []
    for parent in (Path("/usr/lib"),):
        for child in sorted(parent.glob("python*")):
            if child.is_dir() and re.match(r"python\d+\.\d+$", child.name):
                checks.append(("python", child))
        for child in sorted((parent / "perl5").glob("*")) if (parent / "perl5").is_dir() else []:
            if child.is_dir() and re.match(r"\d+\.\d+$", child.name):
                checks.append(("perl", child))
    for root in (Path("/usr/lib/ruby"),):
        for child in sorted(root.glob("*")) if root.is_dir() else []:
            if child.is_dir() and re.match(r"\d+\.\d+\.\d+$", child.name):
                checks.append(("ruby", child))
    for runtime, path in checks:
        count = 0
        try:
            for root, _dirs, files in os.walk(path):
                count += len(files)
                if count > 100000:
                    break
        except (OSError, PermissionError):
            count = -1
        rows.append({"runtime": runtime, "path": str(path), "file_count_estimate": count})
    return rows


def collect_system_state() -> dict:
    failed = command_text(["systemctl", "--failed", "--no-legend", "--plain"], timeout=10)
    journal = command_text(["journalctl", "-b", "-p", "err", "--no-pager", "-n", "160"], timeout=20)
    return {
        "kernel": command_text(["uname", "-r"]),
        "python": command_text(["python3", "--version"]),
        "ruby": command_text(["ruby", "--version"]),
        "perl": command_text(["perl", "-e", "print $^V"]),
        "bactl": {
            "installed": package_installed("bactl"),
            "enabled": command_text(["systemctl", "is-enabled", "bactl.service"]),
            "active": command_text(["systemctl", "is-active", "bactl.service"]),
        },
        "dkms": command_text(["dkms", "status"], timeout=10),
        "failed_units": failed,
        "journal_errors_tail": journal,
    }


def run_smoke_tests(specs=SMOKE_SPECS, timeout: int = 8) -> list[dict]:
    env = os.environ.copy()
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    env["LC_ALL"] = "C"
    rows = []
    for name, argv in specs:
        executable = shutil.which(argv[0])
        if not executable:
            rows.append({"name": name, "status": "missing", "argv": list(argv), "output": ""})
            continue
        result = run_capture(argv, timeout=timeout, env=env)
        output = result.output[-2500:]
        lower = output.lower()
        if result.timed_out:
            status = "timeout"
        elif "modulenotfounderror" in lower or "importerror" in lower or "error while loading shared libraries" in lower:
            status = "fail"
        elif result.returncode in {0, 1, 2}:
            status = "pass"
        else:
            status = "warn"
        rows.append({"name": name, "status": status, "returncode": result.returncode, "argv": list(argv), "output": output})
    return rows


def collect_pacman_state() -> dict:
    foreign = split_pacman_lines(command_text(["pacman", "-Qm"], timeout=20))
    foreign_names = sorted({line.split()[0] for line in foreign if line.split()})
    orphans = split_pacman_lines(command_text(["pacman", "-Qtdq"], timeout=20))
    explicit = split_pacman_lines(command_text(["pacman", "-Qeq"], timeout=30))
    return {
        "database_check": command_text(["pacman", "-Dk"], timeout=60),
        "foreign_count": len(foreign_names),
        "foreign": foreign_names,
        "orphan_count": len(orphans),
        "orphans": orphans,
        "explicit_count": len(explicit),
        "pending_upgrades": split_pacman_lines(command_text(["pacman", "-Qu"], timeout=20)),
    }


def compat_coverage(elf_scan: dict) -> dict:
    missing = set(elf_scan.get("by_soname", {}))
    covered = {}
    uncovered = sorted(missing)
    for spec in COMPAT_SPECS:
        hit = sorted(set(spec.sonames) & missing)
        if hit:
            covered[spec.package + ":" + ",".join(spec.version_prefixes)] = hit
            uncovered = sorted(set(uncovered) - set(hit))
    repo_covered = sorted(set(("libxml2.so.2", "libprocps.so.8", "libcrypt.so.1")) & missing)
    return {
        "archive_covered": covered,
        "archive_uncovered": [soname for soname in uncovered if soname not in set(repo_covered)],
        "repo_covered": repo_covered,
        "zeek_ldpath_covered": sorted(set(("libhilti.so", "libspicy.so")) & missing),
    }


def build_audit(args=None) -> dict:
    print("[audit] collecting pacman state", flush=True)
    pacman_state = collect_pacman_state()
    print("[audit] parsing post-upgrade removal cluster", flush=True)
    removals = parse_pacman_log_removals()
    removal_rows = classify_removed_packages(removals.get("cluster", []))
    print("[audit] scanning BlackArch ELF linkage (this can take a minute)", flush=True)
    elf_scan = scan_blackarch_elf()
    print("[audit] scanning script interpreters", flush=True)
    script_scan = scan_script_interpreters()
    print("[audit] parsing Python packaging state", flush=True)
    pip_result = run_capture(["python3", "-m", "pip", "check"], timeout=90)
    pip_check = parse_pip_check(pip_result.output)
    pip_check["returncode"] = pip_result.returncode
    pip_check["raw_tail"] = pip_result.output[-8000:]
    print("[audit] collecting system state", flush=True)
    system = collect_system_state()
    print("[audit] running shallow smoke tests", flush=True)
    smoke = run_smoke_tests()
    audit = {
        "schema": 1,
        "tool": "blackarch_repair.py",
        "version": VERSION,
        "generated_at": utc_now(),
        "hostname": command_text(["hostname"]),
        "system": system,
        "pacman": pacman_state,
        "removed_cluster": {**removals, **removal_rows},
        "elf": elf_scan,
        "scripts": script_scan,
        "python": pip_check,
        "runtime_residue": runtime_residue(),
        "smoke": smoke,
        "compatibility_coverage": compat_coverage(elf_scan),
        "dead_end_seed_candidates": sorted(set(DEAD_END_SEEDS) & installed_packages()),
    }
    return audit


def md_escape(value) -> str:
    return str(value).replace("|", "\\|")


def write_markdown_report(path: Path, audit: dict) -> None:
    lines = []
    lines.append("# BlackArch post-upgrade audit")
    lines.append("")
    lines.append(f"Generated: `{audit['generated_at']}` on `{audit.get('hostname', '')}`")
    lines.append("")
    lines.append("## Headline findings")
    lines.append("")
    lines.append(f"- `bactl` installed: `{audit['system']['bactl']['installed']}`, enabled: `{audit['system']['bactl']['enabled']}`, active: `{audit['system']['bactl']['active']}`")
    lines.append(f"- post-upgrade removal cluster: **{audit['removed_cluster'].get('cluster_count', 0)} packages** ({audit['removed_cluster'].get('cluster_start')} to {audit['removed_cluster'].get('cluster_end')})")
    lines.append(f"- removed packages still in repos: **{audit['removed_cluster'].get('available_count', 0)}**, absent: **{audit['removed_cluster'].get('unavailable_count', 0)}**")
    lines.append(f"- ELF files scanned: **{audit['elf']['elf_files_scanned']}**; system missing-library binaries: **{audit['elf']['broken_count']}** (raw ldd hits: {audit['elf'].get('ldd_missing_count', audit['elf']['broken_count'])}, bundled-private: {audit['elf'].get('private_runtime_count', 0)}, non-x86_64: {audit['elf'].get('foreign_arch_count', 0)})")
    lines.append(f"- scripts scanned: **{audit['scripts']['scripts_scanned']}**; invalid interpreters: **{audit['scripts']['missing_count']}**")
    lines.append(f"- pip missing requirements: **{audit['python']['missing_count']}** ({audit['python']['real_missing_count']} after stdlib-backport filtering); conflicts: **{audit['python']['conflict_count']}**")
    lines.append(f"- foreign packages: **{audit['pacman']['foreign_count']}**; orphans: **{audit['pacman']['orphan_count']}**")
    smoke_counts = {}
    for row in audit["smoke"]:
        smoke_counts[row["status"]] = smoke_counts.get(row["status"], 0) + 1
    lines.append(f"- smoke tests: `{smoke_counts}`")
    lines.append("")
    lines.append("## Pacman database check")
    lines.append("")
    lines.append("```text")
    lines.append(audit["pacman"].get("database_check", "") or "(no output)")
    lines.append("```")
    lines.append("")
    lines.append("## Missing shared libraries")
    lines.append("")
    lines.append("| soname | packages | binary count |")
    lines.append("|---|---:|---:|")
    for soname, data in audit["elf"].get("by_soname", {}).items():
        lines.append(f"| `{md_escape(soname)}` | {len(data['packages'])} | {len(data['binaries'])} |")
    lines.append("")
    lines.append("## Compatibility coverage")
    lines.append("")
    coverage = audit.get("compatibility_coverage", {})
    lines.append(f"- current repo compatibility: `{', '.join(coverage.get('repo_covered', [])) or 'none'}`")
    lines.append(f"- Zeek ldpath fix: `{', '.join(coverage.get('zeek_ldpath_covered', [])) or 'not needed'}`")
    lines.append("- Arch Archive candidates:")
    for key, sonames in coverage.get("archive_covered", {}).items():
        lines.append(f"  - `{key}` → `{', '.join(sonames)}`")
    lines.append(f"- no automated mapping yet: `{', '.join(coverage.get('archive_uncovered', [])) or 'none'}`")
    lines.append("")
    lines.append("## Smoke failures")
    lines.append("")
    for row in audit["smoke"]:
        if row["status"] in {"fail", "missing", "timeout"}:
            first = (row.get("output") or "").splitlines()[:3]
            lines.append(f"- **{row['name']}** `{row['status']}` rc={row.get('returncode')}: `{' | '.join(first)}`")
    lines.append("")
    lines.append("## Removed package restore candidates")
    lines.append("")
    lines.append("Leaf applications selected for curated restore:")
    lines.append("")
    lines.append("`" + " ".join(audit["removed_cluster"].get("leaf_restore_candidates", [])) + "`")
    lines.append("")
    lines.append("## Dead-end removal seed candidates")
    lines.append("")
    lines.append("`" + " ".join(audit.get("dead_end_seed_candidates", [])) + "`")
    lines.append("")
    lines.append("## Runtime residue")
    lines.append("")
    lines.append("| runtime | path | file count |")
    lines.append("|---|---|---:|")
    for row in audit.get("runtime_residue", []):
        lines.append(f"| {row['runtime']} | `{row['path']}` | {row['file_count_estimate']} |")
    lines.append("")
    lines.append("## Interpretation")
    lines.append("")
    lines.append("`pip check` is not expected to become perfectly clean because many BlackArch tools publish mutually incompatible or obsolete requirements. Treat it as evidence for targeted isolation, not as a mandate to downgrade shared system packages.")
    path.write_text("\n".join(lines) + "\n", encoding="utf-8")


def write_html_report(path: Path, audit: dict) -> None:
    # Lightweight self-contained HTML wrapper around the Markdown evidence. This is
    # intentionally simple and does not require a Markdown library.
    md_path = path.with_name("report.md")
    if not md_path.exists():
        write_markdown_report(md_path, audit)
    import html

    content = md_path.read_text(encoding="utf-8", errors="replace")
    body = "<pre>" + html.escape(content) + "</pre>"
    path.write_text(
        "<!doctype html><meta charset='utf-8'><title>BlackArch audit</title>"
        "<style>body{font-family:sans-serif;max-width:1200px;margin:2rem auto}pre{white-space:pre-wrap;font-family:monospace}</style>"
        + body,
        encoding="utf-8",
    )


def save_audit_reports(audit: dict, output_dir: Path) -> dict:
    output_dir.mkdir(parents=True, exist_ok=True)
    json_path = output_dir / "audit.json"
    md_path = output_dir / "report.md"
    html_path = output_dir / "report.html"
    write_json(json_path, audit)
    write_markdown_report(md_path, audit)
    write_html_report(html_path, audit)
    return {"json": str(json_path), "markdown": str(md_path), "html": str(html_path)}


def load_audit(path: Optional[str]) -> Optional[dict]:
    if not path:
        return None
    try:
        return read_json(Path(path))
    except (OSError, json.JSONDecodeError) as exc:
        print(f"warning: could not load audit JSON {path}: {exc}", file=sys.stderr)
        return None


def command_exists(name: str) -> bool:
    return shutil.which(name) is not None


def create_backup(root: Path, audit: Optional[dict], copy_pacman_db: bool = True) -> Path:
    root.mkdir(parents=True, exist_ok=True)
    write_json(root / "pre-repair-audit.json", audit or {})
    commands = {
        "pacman-Qq.txt": ["pacman", "-Qq"],
        "pacman-Qeq.txt": ["pacman", "-Qeq"],
        "pacman-Qm.txt": ["pacman", "-Qm"],
        "pacman-Qtdq.txt": ["pacman", "-Qtdq"],
        "pacman-Dk.txt": ["pacman", "-Dk"],
        "pip-check.txt": ["python3", "-m", "pip", "check"],
        "dkms-status.txt": ["dkms", "status"],
        "systemd-failed.txt": ["systemctl", "--failed", "--no-legend"],
    }
    for filename, argv in commands.items():
        result = run_capture(argv, timeout=90)
        (root / filename).write_text(result.output + "\n", encoding="utf-8")
    config_dir = root / "config"
    config_dir.mkdir(exist_ok=True)
    for source in (Path("/etc/pacman.conf"), Path("/etc/pacman.d"), Path("/etc/systemd/system/bactl.service")):
        if not source.exists():
            continue
        dest = config_dir / source.name
        try:
            if source.is_dir():
                shutil.copytree(source, dest, dirs_exist_ok=True)
            else:
                shutil.copy2(source, dest)
        except (OSError, shutil.Error) as exc:
            (root / "backup-errors.log").open("a", encoding="utf-8").write(f"{source}: {exc}\n")
    if copy_pacman_db and PACMAN_LOCAL_DB.is_dir():
        try:
            shutil.copytree(PACMAN_LOCAL_DB, root / "pacman-local-db", symlinks=True, dirs_exist_ok=True)
        except (OSError, shutil.Error) as exc:
            (root / "backup-errors.log").open("a", encoding="utf-8").write(f"pacman local db copy failed: {exc}\n")
    return root


def filter_repo_packages(names: Iterable[str]) -> list[str]:
    cache = {}
    return sorted({name for name in names if repo_info(name, cache).get("available")})


def filter_not_installed(names: Iterable[str]) -> list[str]:
    return sorted({name for name in names if not package_installed(name)})


def pacman_install(names: list[str], apply: bool, assume_yes: bool, label: str) -> bool:
    names = filter_not_installed(filter_repo_packages(names))
    if not names:
        print(f"[{label}] nothing to install")
        return True
    print(f"[{label}] pacman install candidates ({len(names)}): " + " ".join(names))
    if not apply:
        print(f"[{label}] dry-run only")
        return True
    if not confirm(f"Install these {len(names)} packages with pacman?", assume_yes):
        print(f"[{label}] skipped")
        return False
    rc = run_inherited(["pacman", "-S", "--needed", *names])
    if rc == 0:
        return True
    print(f"[{label}] batch pacman exited {rc}")
    if len(names) == 1 or not confirm(f"[{label}] Retry packages individually so one bad package does not block the rest?", assume_yes):
        print(f"[{label}] batch left for report/manual review")
        return False
    failed = []
    for name in names:
        if package_installed(name):
            continue
        print(f"[{label}] individual install: {name}")
        one_rc = run_inherited(["pacman", "-S", "--needed", name])
        if one_rc != 0:
            failed.append(name)
    if failed:
        print(f"[{label}] individual failures: {' '.join(failed)}")
        return False
    return True


def pacman_remove(names: list[str], apply: bool, recursive: bool = True) -> int:
    if not names:
        return 0
    argv = ["pacman", "-Rns" if recursive else "-R", *names]
    return run_inherited(argv)


def stage_bactl(apply: bool, assume_yes: bool) -> dict:
    state = {
        "installed": package_installed("bactl"),
        "enabled": command_text(["systemctl", "is-enabled", "bactl.service"]),
        "active": command_text(["systemctl", "is-active", "bactl.service"]),
    }
    print(f"[bactl] before: {state}")
    if not apply:
        print("[bactl] dry-run: would stop, remove package, and mask service")
        return {**state, "action": "dry-run"}
    run_inherited(["systemctl", "stop", "bactl.service"])
    removed = True
    if state["installed"]:
        if confirm("Remove package 'bactl' with pacman -Rns? The transaction will be shown by pacman.", assume_yes):
            removed = pacman_remove(["bactl"], apply=True, recursive=True) == 0
        else:
            removed = False
    mask_rc = run_inherited(["systemctl", "mask", "bactl.service"])
    mask_path = Path("/etc/systemd/system/bactl.service")
    try:
        masked = mask_path.is_symlink() and os.readlink(mask_path) == "/dev/null"
    except OSError:
        masked = False
    if not masked:
        try:
            if mask_path.exists() or mask_path.is_symlink():
                mask_path.unlink()
            os.symlink("/dev/null", mask_path)
            print(f"[bactl] manually masked via {mask_path} -> /dev/null")
            masked = True
        except OSError as exc:
            print(f"[bactl] warning: could not create mask symlink: {exc}")
    wants = Path("/etc/systemd/system/multi-user.target.wants/bactl.service")
    if wants.exists() or wants.is_symlink():
        try:
            wants.unlink()
        except OSError as exc:
            print(f"[bactl] warning: could not remove wants link: {exc}")
    after = {
        "installed": package_installed("bactl"),
        "enabled": command_text(["systemctl", "is-enabled", "bactl.service"]),
        "active": command_text(["systemctl", "is-active", "bactl.service"]),
    }
    print(f"[bactl] after: {after}")
    return {"before": state, "after": after, "removed": removed, "mask_rc": mask_rc, "masked": masked, "action": "applied"}


def stage_repo_restore(audit: dict, apply: bool, assume_yes: bool, include_virtualization: bool) -> dict:
    outcomes = {}
    outcomes["compatibility"] = pacman_install(REPO_COMPAT_PACKAGES, apply, assume_yes, "repo compatibility")
    outcomes["runtime"] = pacman_install(REPO_RUNTIME_PACKAGES, apply, assume_yes, "repo runtime dependencies")
    restore = audit.get("removed_cluster", {}).get("leaf_restore_candidates", [])
    if not restore:
        restore = [name for name in RESTORE_APPLICATION_ALLOWLIST if repo_info(name).get("available")]
    if not include_virtualization:
        restore = [name for name in restore if name not in {"malboxes"}]
    outcomes["applications"] = pacman_install(restore, apply, assume_yes, "restored BlackArch applications")
    if include_virtualization:
        outcomes["virtualization"] = pacman_install(VIRTUALIZATION_PACKAGES, apply, assume_yes, "virtualization restore")
    return outcomes


def stage_utidylib_db_repair(apply: bool, assume_yes: bool) -> dict:
    """Repair the known python2-utidylib license-path database co-ownership.

    The BlackArch python2 package incorrectly installs its license below the
    python-utidylib licensing directory. The same file is correctly owned by the
    Python 3 package, so removing only the stale python2 local-db file entries is
    the minimal non-destructive database repair. No filesystem file is deleted.
    """
    matches = sorted(PACMAN_LOCAL_DB.glob("python2-utidylib-*/files")) if PACMAN_LOCAL_DB.is_dir() else []
    if not matches:
        return {"action": "not-installed"}
    files_path = matches[-1]
    try:
        text = files_path.read_text(encoding="utf-8", errors="replace")
    except (OSError, PermissionError) as exc:
        return {"action": "unreadable", "error": str(exc), "path": str(files_path)}
    bad = {
        "usr/share/licenses/python-utidylib/",
        "usr/share/licenses/python-utidylib/LICENSE",
    }
    present = sorted(line for line in text.splitlines() if line in bad)
    if not present:
        return {"action": "already-clean", "path": str(files_path)}
    print("[utidylib] stale python2 ownership entries: " + ", ".join(present))
    if not apply:
        print("[utidylib] dry-run: would remove only those entries from pacman's python2 local-db file list")
        return {"action": "dry-run", "entries": present, "path": str(files_path)}
    if not confirm("Repair pacman DB by removing stale python2-utidylib license ownership entries?", assume_yes):
        return {"action": "skipped", "entries": present, "path": str(files_path)}
    try:
        backup = files_path.with_name("files.pre-blackarch-repair")
        if not backup.exists():
            shutil.copy2(files_path, backup)
        lines = text.splitlines()
        files_path.write_text("\n".join(line for line in lines if line not in bad) + "\n", encoding="utf-8")
    except OSError as exc:
        return {"action": "failed", "error": str(exc), "entries": present, "path": str(files_path)}
    check = command_text(["pacman", "-Dk"], timeout=60)
    return {"action": "applied", "entries": present, "path": str(files_path), "pacman_dk": check}


def stage_python_overlay(apply: bool, assume_yes: bool) -> dict:
    requirements = list(PYPI_OVERLAY_REQUIREMENTS)
    print("[python-overlay] requirements: " + " ".join(requirements))
    if not apply:
        print("[python-overlay] dry-run: would install into /opt and expose with one .pth file")
        return {"action": "dry-run", "requirements": requirements}
    if not confirm("Install additive PyPI overlay packages (no downgrades/system replacement)?", assume_yes):
        return {"action": "skipped", "requirements": requirements}
    PYPI_OVERLAY_ROOT.mkdir(parents=True, exist_ok=True)
    rc = run_inherited([
        sys.executable,
        "-m",
        "pip",
        "install",
        "--disable-pip-version-check",
        "--no-input",
        "--no-compile",
        "--no-deps",
        "--upgrade",
        "--target",
        str(PYPI_OVERLAY_ROOT),
        *requirements,
    ])
    if rc != 0:
        return {"action": "failed", "pip_rc": rc, "requirements": requirements}
    purelib = Path(sysconfig.get_path("purelib"))
    pth = purelib / "blackarch-python-overlay.pth"
    try:
        purelib.mkdir(parents=True, exist_ok=True)
        pth.write_text(str(PYPI_OVERLAY_ROOT) + "\n", encoding="utf-8")
    except OSError as exc:
        return {"action": "failed", "error": f"could not write {pth}: {exc}"}
    manifest = {
        "created_at": utc_now(),
        "requirements": requirements,
        "root": str(PYPI_OVERLAY_ROOT),
        "pth": str(pth),
        "mode": "additive-no-deps",
    }
    write_json(PYPI_OVERLAY_ROOT / "manifest.json", manifest)
    validation = {}
    for module in ("ldap3_ad_auth", "unix_ar"):
        check = run_capture([sys.executable, "-c", f"import {module}"], timeout=10)
        validation[module] = {"ok": check.returncode == 0, "output": check.output[-500:]}
    return {"action": "applied", **manifest, "validation": validation}


def archive_index(package: str) -> list[str]:
    url = f"{ARCHIVE_ROOT}/{package[0]}/{urllib.parse.quote(package)}/"
    with urllib.request.urlopen(url, timeout=25) as response:
        text = response.read().decode("utf-8", "replace")
    names = sorted(set(re.findall(r'href="([^"/]+-x86_64\.pkg\.tar\.(?:zst|xz))"', text)))
    return names


def download_url(url: str, target: Path) -> None:
    with urllib.request.urlopen(url, timeout=90) as response, target.open("wb") as handle:
        shutil.copyfileobj(response, handle)


def verify_signature(package_file: Path, signature_file: Path) -> tuple[bool, str]:
    keyring = Path("/etc/pacman.d/gnupg/pubring.gpg")
    if not keyring.is_file() or not command_exists("gpgv"):
        return False, "pacman keyring or gpgv unavailable"
    result = run_capture(["gpgv", "--keyring", str(keyring), str(signature_file), str(package_file)], timeout=20)
    return result.returncode == 0, result.output.strip()


def select_archive_candidates(package: str, prefixes: tuple[str, ...]) -> list[str]:
    try:
        names = archive_index(package)
    except Exception:
        return []
    selected = []
    for prefix in prefixes:
        matches = [name for name in names if name.startswith(package + "-" + prefix)]
        if matches:
            selected.append(matches[-1])
    return list(dict.fromkeys(selected))


def copy_soname_closure(extract_root: Path, soname: str, destination: Path) -> list[str]:
    matches = [p for p in extract_root.glob("usr/lib/**/" + soname) if p.exists() or p.is_symlink()]
    if not matches:
        return []
    copied = []
    source = matches[0]
    chain = []
    current = source
    seen = set()
    while len(chain) < 10 and current.is_symlink() and current not in seen:
        seen.add(current)
        chain.append(current)
        target = os.readlink(current)
        if os.path.isabs(target):
            target_path = extract_root / target.lstrip("/")
        else:
            target_path = current.parent / target
        current = target_path
        if not current.exists():
            break
    if not current.exists():
        return []
    target_dest = destination / current.name
    shutil.copy2(current, target_dest)
    copied.append(str(target_dest))
    for link in chain:
        dest_link = destination / link.name
        if dest_link.exists() or dest_link.is_symlink():
            dest_link.unlink()
        os.symlink(os.readlink(link), dest_link)
        copied.append(str(dest_link))
    return copied


def install_compat_spec(spec: CompatSpec, destination: Path) -> dict:
    candidates = select_archive_candidates(spec.package, spec.version_prefixes)
    if not candidates:
        return {"status": "no-archive-candidate", "package": spec.package, "sonames": list(spec.sonames)}
    errors = []
    with tempfile.TemporaryDirectory(prefix="blackarch-compat-") as tmp:
        tmpdir = Path(tmp)
        for filename in candidates:
            encoded = urllib.parse.quote(filename, safe="%")
            base_url = f"{ARCHIVE_ROOT}/{spec.package[0]}/{urllib.parse.quote(spec.package)}/{encoded}"
            package_file = tmpdir / filename
            signature_file = tmpdir / (filename + ".sig")
            try:
                download_url(base_url, package_file)
                download_url(base_url + ".sig", signature_file)
                verified, verify_output = verify_signature(package_file, signature_file)
                if not verified:
                    errors.append(f"{filename}: signature verification failed: {verify_output}")
                    continue
                extract_dir = tmpdir / ("extract-" + hashlib.sha256(filename.encode()).hexdigest()[:10])
                extract_dir.mkdir()
                result = run_capture(["bsdtar", "-xf", str(package_file), "-C", str(extract_dir)], timeout=120)
                if result.returncode != 0:
                    errors.append(f"{filename}: extraction failed: {result.output[-500:]}")
                    continue
                copied = []
                missing = []
                optional_missing = []
                for soname in dict.fromkeys((*spec.sonames, *spec.optional_sonames)):
                    files = copy_soname_closure(extract_dir, soname, destination)
                    if files:
                        copied.extend(files)
                    elif soname in spec.sonames:
                        missing.append(soname)
                    else:
                        optional_missing.append(soname)
                if missing:
                    errors.append(f"{filename}: desired soname(s) absent: {', '.join(missing)}")
                    continue
                return {
                    "status": "installed",
                    "package": spec.package,
                    "archive_file": filename,
                    "url": base_url,
                    "sha256": sha256_file(package_file),
                    "signature": "verified",
                    "sonames": list(spec.sonames),
                    "optional_sonames": list(spec.optional_sonames),
                    "optional_missing": optional_missing,
                    "copied": copied,
                    "note": spec.note,
                }
            except Exception as exc:
                errors.append(f"{filename}: {exc}")
    return {"status": "failed", "package": spec.package, "sonames": list(spec.sonames), "errors": errors}


def stage_python23_shim(audit: dict, apply: bool, assume_yes: bool) -> dict:
    missing = audit.get("scripts", {}).get("by_command", {})
    if "python23" not in missing:
        return {"action": "not-needed"}
    target = Path("/usr/local/bin/python23")
    interpreter = shutil.which("python2") or shutil.which("python2.7")
    if not interpreter:
        return {"action": "python2-missing", "affected": missing.get("python23", [])}
    if not apply:
        print(f"[python23-shim] dry-run: would create {target} -> {interpreter}")
        return {"action": "dry-run", "target": str(target), "interpreter": interpreter, "affected": missing.get("python23", [])}
    if not confirm(f"Create additive /usr/local/bin/python23 compatibility shim for two scripts, pointing to {interpreter}?", assume_yes):
        return {"action": "skipped", "target": str(target)}
    try:
        target.parent.mkdir(parents=True, exist_ok=True)
        if target.exists() or target.is_symlink():
            if target.is_symlink() and os.readlink(target) == interpreter:
                return {"action": "already-present", "target": str(target), "interpreter": interpreter}
            return {"action": "refused-existing-path", "target": str(target)}
        os.symlink(interpreter, target)
    except OSError as exc:
        return {"action": "failed", "target": str(target), "error": str(exc)}
    return {"action": "applied", "target": str(target), "interpreter": interpreter, "affected": missing.get("python23", [])}


def validate_elf_repair_rows(rows: list[dict], limit: int = 150) -> list[dict]:
    validation = []
    for row in rows[:limit]:
        path = Path(row["path"])
        remaining = ldd_missing(path) if path.exists() else ["<path-missing>"]
        before = list(row.get("missing", []))
        validation.append({
            "package": row.get("package", ""),
            "path": row.get("path", ""),
            "before": before,
            "remaining": remaining,
            "resolved": bool(before) and not remaining,
            "improved": len(remaining) < len(before),
        })
    return validation


def stage_compat_libraries(audit: dict, apply: bool, assume_yes: bool) -> dict:
    missing = set(audit.get("elf", {}).get("by_soname", {}))
    needed_specs = []
    for spec in COMPAT_SPECS:
        if set(spec.sonames) & missing:
            needed_specs.append(spec)
    print(f"[compat] archive candidate specs covering current missing sonames: {len(needed_specs)}")
    if not apply:
        for spec in needed_specs:
            print(f"[compat] would try {spec.package} {spec.version_prefixes} for {', '.join(spec.sonames)}")
        print("[compat] dry-run only")
        return {"action": "dry-run", "spec_count": len(needed_specs)}
    if not needed_specs:
        return {"action": "not-needed", "results": []}
    if not confirm(f"Install verified historical compatibility libraries into {COMPAT_ROOT}/lib?", assume_yes):
        return {"action": "skipped", "spec_count": len(needed_specs)}
    libdir = COMPAT_ROOT / "lib"
    libdir.mkdir(parents=True, exist_ok=True)
    manifest_path = COMPAT_ROOT / "manifest.json"
    manifest = {"entries": []}
    if manifest_path.is_file():
        try:
            manifest = read_json(manifest_path)
        except json.JSONDecodeError:
            manifest = {"entries": [], "previous_manifest_invalid": True}
    results = []
    for spec in needed_specs:
        print(f"[compat] processing {spec.package} for {', '.join(spec.sonames)}")
        result = install_compat_spec(spec, libdir)
        print(f"[compat] {spec.package}: {result['status']}")
        results.append(result)
    entries = [entry for entry in manifest.get("entries", []) if entry.get("package") not in {r.get("package") for r in results}]
    entries.extend(results)
    write_json(manifest_path, {"updated_at": utc_now(), "entries": entries})
    ldconf = Path("/etc/ld.so.conf.d/blackarch-compat.conf")
    try:
        ldconf.write_text(str(libdir) + "\n", encoding="utf-8")
    except OSError as exc:
        return {"action": "failed", "error": f"could not write {ldconf}: {exc}", "results": results}
    ld_rc = run_inherited(["ldconfig"])
    validation = validate_elf_repair_rows(audit.get("elf", {}).get("broken", []))
    return {"action": "applied", "ldconfig_rc": ld_rc, "results": results, "validation": validation}


def stage_zeek_ldpath(audit: dict, apply: bool, assume_yes: bool) -> dict:
    missing = set(audit.get("elf", {}).get("by_soname", {}))
    needed = {"libhilti.so", "libspicy.so"} & missing
    libdir = Path("/usr/share/zeek/lib")
    if not needed or not libdir.is_dir():
        return {"action": "not-needed"}
    if not apply:
        print("[zeek] dry-run: would add /usr/share/zeek/lib to ldconfig for libhilti/libspicy")
        return {"action": "dry-run", "sonames": sorted(needed)}
    if not confirm("Add /usr/share/zeek/lib to ldconfig for Zeek private runtime libraries?", assume_yes):
        return {"action": "skipped", "sonames": sorted(needed)}
    conf = Path("/etc/ld.so.conf.d/blackarch-zeek.conf")
    try:
        conf.write_text(str(libdir) + "\n", encoding="utf-8")
    except OSError as exc:
        return {"action": "failed", "error": str(exc)}
    rc = run_inherited(["ldconfig"])
    return {"action": "applied", "config": str(conf), "ldconfig_rc": rc, "sonames": sorted(needed)}


def stage_dead_end_removal(apply: bool, assume_yes: bool, enabled: bool) -> dict:
    installed = sorted(set(DEAD_END_SEEDS) & installed_packages())
    if not installed:
        print("[dead-ends] no seed packages installed")
        return {"action": "not-needed", "seeds": []}
    print(f"[dead-ends] seed packages installed ({len(installed)}): " + " ".join(installed))
    if not enabled:
        print("[dead-ends] not requested; use --remove-dead-ends after reviewing the list")
        return {"action": "not-requested", "seeds": installed}
    if not apply:
        print("[dead-ends] dry-run: would run pacman -Rns on the seed list after typed confirmation")
        return {"action": "dry-run", "seeds": installed}
    if not require_remove_confirmation(assume_yes):
        return {"action": "refused", "seeds": installed}
    rc = pacman_remove(installed, apply=True, recursive=True)
    return {"action": "applied" if rc == 0 else "pacman-failed", "rc": rc, "seeds": installed}


def stage_tyton(apply: bool, assume_yes: bool) -> dict:
    status = command_text(["dkms", "status"], timeout=15)
    if "tyton" not in status:
        return {"action": "not-installed"}
    if re.search(r"tyton/[^:]+: installed", status):
        return {"action": "already-installed", "status": status}
    kernel = command_text(["uname", "-r"])
    headers = Path("/lib/modules") / kernel / "build"
    if not headers.exists():
        return {"action": "headers-missing", "kernel": kernel, "headers": str(headers)}
    if not apply:
        print(f"[tyton] dry-run: would run dkms install tyton/80.56494f3 -k {kernel}")
        return {"action": "dry-run", "kernel": kernel}
    if not confirm(f"Attempt one controlled DKMS build of tyton for {kernel}?", assume_yes):
        return {"action": "skipped", "kernel": kernel}
    result = run_capture(["dkms", "install", "tyton/80.56494f3", "-k", kernel], timeout=300)
    print(result.output[-4000:])
    outcome = {"action": "applied" if result.returncode == 0 else "build-failed", "rc": result.returncode, "output": result.output[-8000:], "kernel": kernel}
    if result.returncode != 0:
        print("[tyton] build failed; inspect output before deciding whether to retire/remove tyton")
    return outcome


def stage_sslh_investigation(apply: bool) -> dict:
    exe = shutil.which("systemd-sslh-generator") or "/usr/lib/systemd/system-generators/systemd-sslh-generator"
    if not Path(exe).exists():
        return {"action": "not-installed"}
    with tempfile.TemporaryDirectory(prefix="sslh-generator-") as tmp:
        dirs = []
        for name in ("normal", "early", "late"):
            path = Path(tmp) / name
            path.mkdir()
            dirs.append(str(path))
        result = run_capture([exe, *dirs], timeout=10)
    return {
        "action": "diagnosed-readonly",
        "generator": exe,
        "returncode": result.returncode,
        "output": result.output[-3000:],
        "note": "This reproduction uses temporary generator output directories and does not mutate systemd. Diagnosis: /etc/sslh is absent, so the generator treats configuration as absent; while reporting that condition it opens /dev/kmsg with a truncating write mode and exits 255. No replacement sslh configuration is invented automatically; configure sslh or remove the unused package deliberately.",
    }


def refresh_host_tools_marker(apply: bool) -> dict:
    marker = Path("/opt/scopeweaver/data/.host-tools-stale")
    if not marker.parent.is_dir():
        return {"action": "not-applicable"}
    if not apply:
        return {"action": "dry-run", "marker": str(marker)}
    try:
        marker.write_text(utc_now() + "\n", encoding="utf-8")
        return {"action": "marked", "marker": str(marker)}
    except OSError as exc:
        return {"action": "failed", "error": str(exc), "marker": str(marker)}


def print_plan(audit: dict) -> None:
    print("BlackArch repair execution plan")
    print("================================")
    print("\n1. Create timestamped backup under /root/blackarch-repair-backup-<timestamp>.")
    print("2. Stop/remove/mask bactl. No recursive orphan cleanup and no cache wipe will be run.")
    print("3. Verify pacman -Qu is empty before installing anything.")
    print("4. Install current repo compatibility/runtime packages:")
    print("   " + " ".join(REPO_COMPAT_PACKAGES + REPO_RUNTIME_PACKAGES))
    restore = [pkg for pkg in audit.get("removed_cluster", {}).get("leaf_restore_candidates", []) if pkg != "malboxes"]
    print("5. Restore curated BlackArch leaf applications (malboxes/vagrant/virtualbox only with --with-virtualization):")
    print("   " + (" ".join(restore) if restore else "(none detected; pass a fresh audit)"))
    print("6. Install additive Python overlay requirements:")
    print("   " + " ".join(PYPI_OVERLAY_REQUIREMENTS))
    print("7. Add Zeek private library path if libhilti/libspicy are missing.")
    print("8. Optionally install verified Arch Archive compatibility libraries for these sonames:")
    coverage = audit.get("compatibility_coverage", {})
    for key, sonames in coverage.get("archive_covered", {}).items():
        print(f"   {key}: {', '.join(sonames)}")
    print("   Unmapped sonames remain for rebuild/manual review:")
    print("   " + (", ".join(coverage.get("archive_uncovered", [])) or "none"))
    seeds = sorted(set(DEAD_END_SEEDS) & installed_packages())
    print("9. If --remove-dead-ends is supplied, pacman -Rns will show/review expansion for seeds:")
    print("   " + (" ".join(seeds) or "none installed"))
    print("10. Attempt one tyton DKMS rebuild; investigate sslh generator read-only; refresh host-tools marker.")
    print("\nRecommended interactive root command:")
    print("sudo python3 /home/boris/Projects/scopeweaver/scripts/blackarch_repair.py apply --apply --with-compat")
    print("Add --remove-dead-ends only when ready to review/type REMOVE for the destructive cleanup transaction.")


def verify_current(output_dir: Optional[Path] = None, fast: bool = False) -> dict:
    print("[verify] collecting package/system consistency", flush=True)
    system = collect_system_state()
    pacman_state = collect_pacman_state()
    smoke = run_smoke_tests(timeout=5 if fast else 8)
    pip_result = run_capture(["python3", "-m", "pip", "check"], timeout=90)
    pip_check = parse_pip_check(pip_result.output)
    result = {
        "generated_at": utc_now(),
        "system": system,
        "pacman": pacman_state,
        "python": pip_check,
        "smoke": smoke,
        "smoke_counts": {},
        "scopeweaver": {},
    }
    for row in smoke:
        result["smoke_counts"][row["status"]] = result["smoke_counts"].get(row["status"], 0) + 1
    if not fast:
        print("[verify] rescanning ELF linkage", flush=True)
        result["elf"] = scan_blackarch_elf()
        result["compatibility_coverage"] = compat_coverage(result["elf"])
    health = run_capture(["curl", "-fsS", "--max-time", "5", "http://127.0.0.1:8787/api/health"], timeout=8)
    result["scopeweaver"]["health_rc"] = health.returncode
    result["scopeweaver"]["health_output"] = health.output[:1000]
    result["scopeweaver"]["service_user"] = command_text(["sh", "-c", "systemctl show -p User --value scopeweaver.service 2>/dev/null || systemctl show -p User --value latticeops.service 2>/dev/null || true"])
    result["scopeweaver"]["dumpcap"] = command_text(["sh", "-c", "ls -l /usr/bin/dumpcap 2>/dev/null; getcap /usr/bin/dumpcap 2>/dev/null || true"])
    index_paths = [Path("/opt/scopeweaver/data/host-tools-index.json"), Path("/opt/latticeops/data/host-tools-index.json")]
    for index in index_paths:
        if index.is_file():
            try:
                data = read_json(index)
                result["scopeweaver"]["host_tools_index"] = {
                    "path": str(index),
                    "total_tools": data.get("total_tools"),
                    "total_binaries": data.get("total_binaries"),
                    "wordlists": len(data.get("wordlists", [])) if isinstance(data.get("wordlists"), list) else None,
                }
                break
            except (OSError, json.JSONDecodeError) as exc:
                result["scopeweaver"]["host_tools_index"] = {"path": str(index), "error": str(exc)}
    if output_dir:
        output_dir.mkdir(parents=True, exist_ok=True)
        write_json(output_dir / "verify.json", result)
        lines = ["# BlackArch repair verification", "", f"Generated: `{result['generated_at']}`", ""]
        lines.append(f"- bactl: `{result['system']['bactl']}`")
        lines.append(f"- pacman pending upgrades: `{len(result['pacman']['pending_upgrades'])}`")
        lines.append(f"- smoke counts: `{result['smoke_counts']}`")
        lines.append(f"- pip real missing/conflicts: `{result['python']['real_missing_count']}/{result['python']['conflict_count']}`")
        if "elf" in result:
            lines.append(f"- ELF binaries with missing libraries: `{result['elf']['broken_count']}` of `{result['elf']['elf_files_scanned']}`")
        lines.append("")
        lines.append("```text")
        lines.append(result["pacman"].get("database_check", "") or "(pacman -Dk no output)")
        lines.append("```")
        (output_dir / "verify.md").write_text("\n".join(lines) + "\n", encoding="utf-8")
    return result


def apply_main(args) -> int:
    if args.apply and os.geteuid() != 0:
        print("error: apply --apply must be run as root (for example with sudo)", file=sys.stderr)
        return 2
    audit = load_audit(args.audit_json)
    if audit is None:
        print("[apply] building fresh audit first; use --audit-json to reuse one", flush=True)
        audit = build_audit(args)
    backup = None
    if args.apply:
        timestamp = dt.datetime.now().strftime("%Y%m%dT%H%M%S")
        backup = Path(args.backup_dir or f"/root/blackarch-repair-backup-{timestamp}")
        print(f"[backup] writing pre-repair evidence to {backup}")
        create_backup(backup, audit, copy_pacman_db=not args.skip_pacman_db_copy)
    pending = audit.get("pacman", {}).get("pending_upgrades", [])
    if pending and not args.allow_outdated:
        print("error: pacman reports pending upgrades; refusing partial-upgrade repair. Run a full system upgrade first or pass --allow-outdated.", file=sys.stderr)
        print("\n".join(pending[:40]), file=sys.stderr)
        return 3
    results = {
        "started_at": utc_now(),
        "apply": bool(args.apply),
        "backup": str(backup) if backup else None,
        "stages": {},
    }
    results["stages"]["bactl"] = stage_bactl(args.apply, args.yes)
    results["stages"]["repo_restore"] = stage_repo_restore(audit, args.apply, args.yes, args.with_virtualization)
    results["stages"]["utidylib_db_repair"] = stage_utidylib_db_repair(args.apply, args.yes)
    results["stages"]["python_overlay"] = stage_python_overlay(args.apply, args.yes)
    results["stages"]["python23_shim"] = stage_python23_shim(audit, args.apply, args.yes)
    results["stages"]["zeek_ldpath"] = stage_zeek_ldpath(audit, args.apply, args.yes)
    if args.with_compat:
        results["stages"]["compat_libraries"] = stage_compat_libraries(audit, args.apply, args.yes)
    else:
        print("[compat] skipped; pass --with-compat after reviewing archive candidates")
        results["stages"]["compat_libraries"] = {"action": "not-requested"}
    results["stages"]["dead_end_removal"] = stage_dead_end_removal(args.apply, args.yes, args.remove_dead_ends)
    results["stages"]["tyton"] = {"action": "skipped-by-flag"} if getattr(args, "skip_tyton", False) else stage_tyton(args.apply, args.yes)
    results["stages"]["sslh"] = stage_sslh_investigation(args.apply)
    results["stages"]["host_tools"] = refresh_host_tools_marker(args.apply)
    results["finished_at"] = utc_now()
    output = Path(args.output or (str(backup / "apply-results.json") if backup else "blackarch-repair-apply-results.json"))
    if output.parent and (args.apply or str(output).startswith(str(Path.home())) or output.parent.exists()):
        try:
            write_json(output, results)
        except OSError as exc:
            print(f"warning: could not write apply results {output}: {exc}", file=sys.stderr)
    print("\nApply stage summary")
    print("===================")
    for name, outcome in results["stages"].items():
        print(f"{name}: {outcome.get('action', outcome)}")
    print(f"results: {output}")
    if not args.apply:
        print("\nDry-run only. Re-run as root with --apply after reviewing the actions.")
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--version", action="version", version=f"%(prog)s {VERSION}")
    sub = parser.add_subparsers(dest="command", required=True)

    audit_p = sub.add_parser("audit", help="run a read-only audit and write reports")
    audit_p.add_argument("--output-dir", type=Path, default=None, help="report directory (default: ~/blackarch-repair-audit-<timestamp>)")
    audit_p.add_argument("--json", action="store_true", help="print audit JSON to stdout as well as writing reports")

    plan_p = sub.add_parser("plan", help="print exact planned repair actions without changing the system")
    plan_p.add_argument("--audit-json", help="reuse an audit.json instead of scanning again")

    apply_p = sub.add_parser("apply", help="plan or apply repair stages")
    apply_p.add_argument("--apply", action="store_true", help="actually execute root mutations; without this the command is a dry-run")
    apply_p.add_argument("--audit-json", help="reuse an audit.json instead of scanning again")
    apply_p.add_argument("--yes", action="store_true", help="answer yes to non-destructive prompts; dead-end removal still requires typing REMOVE")
    apply_p.add_argument("--with-virtualization", action="store_true", help="include virtualbox/libtpms/malboxes restoration")
    apply_p.add_argument("--skip-tyton", action="store_true", help="do not retry the Tyton DKMS build")
    apply_p.add_argument("--with-compat", action="store_true", help="install verified historical Arch Archive compatibility libraries")
    apply_p.add_argument("--remove-dead-ends", action="store_true", help="enable reviewed dead-end package removal; requires typed REMOVE confirmation in interactive apply")
    apply_p.add_argument("--backup-dir", help="explicit backup directory for apply mode")
    apply_p.add_argument("--skip-pacman-db-copy", action="store_true", help="do not copy /var/lib/pacman/local into the backup")
    apply_p.add_argument("--allow-outdated", action="store_true", help="allow repair even when pacman -Qu is non-empty")
    apply_p.add_argument("--output", help="write apply result JSON to this path")

    verify_p = sub.add_parser("verify", help="run post-repair verification")
    verify_p.add_argument("--output-dir", type=Path, default=None, help="write verify.json/verify.md here")
    verify_p.add_argument("--fast", action="store_true", help="skip the slower full ELF rescan")
    verify_p.add_argument("--json", action="store_true", help="print JSON to stdout")
    return parser


def main(argv: Optional[list[str]] = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.command == "audit":
        output_dir = args.output_dir
        if output_dir is None:
            stamp = dt.datetime.now().strftime("%Y%m%dT%H%M%S")
            output_dir = Path.home() / f"blackarch-repair-audit-{stamp}"
        audit = build_audit(args)
        paths = save_audit_reports(audit, output_dir)
        print("\nAudit reports")
        print("=============")
        for key, value in paths.items():
            print(f"{key}: {value}")
        print("\nSummary")
        print("=======")
        print(f"removed cluster: {audit['removed_cluster'].get('cluster_count', 0)} packages; {audit['removed_cluster'].get('available_count', 0)} available, {audit['removed_cluster'].get('unavailable_count', 0)} unavailable")
        print(f"ELF missing-library binaries: {audit['elf']['broken_count']} of {audit['elf']['elf_files_scanned']} scanned")
        print(f"invalid script interpreters: {audit['scripts']['missing_count']} of {audit['scripts']['scripts_scanned']} scanned")
        print(f"pip real missing/conflicts: {audit['python']['real_missing_count']}/{audit['python']['conflict_count']}")
        print(f"smoke: { {row['status']: sum(1 for r in audit['smoke'] if r['status'] == row['status']) for row in audit['smoke']} }")
        if args.json:
            print(json.dumps(audit, indent=2, sort_keys=True))
        return 0
    if args.command == "plan":
        audit = load_audit(args.audit_json)
        if audit is None:
            print("[plan] building fresh audit first; use --audit-json to reuse one", flush=True)
            audit = build_audit(args)
        print_plan(audit)
        return 0
    if args.command == "apply":
        return apply_main(args)
    if args.command == "verify":
        result = verify_current(args.output_dir, fast=args.fast)
        print("\nVerification summary")
        print("====================")
        print(f"bactl: {result['system']['bactl']}")
        print(f"smoke: {result['smoke_counts']}")
        print(f"pip real missing/conflicts: {result['python']['real_missing_count']}/{result['python']['conflict_count']}")
        if "elf" in result:
            print(f"ELF missing-library binaries: {result['elf']['broken_count']} of {result['elf']['elf_files_scanned']}")
        print("pacman -Dk:")
        print(result["pacman"].get("database_check", "") or "(no output)")
        if args.output_dir:
            print(f"reports: {args.output_dir / 'verify.json'} and {args.output_dir / 'verify.md'}")
        if args.json:
            print(json.dumps(result, indent=2, sort_keys=True))
        return 0
    parser.error("unknown command")
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
