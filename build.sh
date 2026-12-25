#!/usr/bin/env bash
# LatticeOps cross-platform release builder.
#
# The default mode builds one target and embeds the already-exported frontend.
# `./build.sh --release` builds and packages all supported desktop/server targets.
#
# Environment variables (legacy ARTEX_* equivalents remain supported):
#   LATTICEOPS_TARGET_OS=linux             One target OS in single-target mode.
#   LATTICEOPS_TARGET_ARCH=amd64           One target arch in single-target mode.
#   LATTICEOPS_TARGETS=linux/amd64,...     Comma-separated targets for multi-target mode.
#   LATTICEOPS_BUILD_VERSION=v0.3.3        Version embedded in the binary and archive name.
#   LATTICEOPS_OUTPUT=/path/to/latticeops Explicit binary path in single-target mode.
#   LATTICEOPS_OUTPUT_DIR=dist             Directory for default binary paths.
#   LATTICEOPS_PACKAGE=1                   Create a zip archive for each target.
#   LATTICEOPS_PACKAGE_DIR=dist            Directory for release archives.
#   LATTICEOPS_COMPRESS=off                UPX mode: off, auto, or required.
#   LATTICEOPS_UPX_ARGS="--best --lzma"    Arguments passed to UPX.
#   LATTICEOPS_SKIP_FRONTEND=1             Reuse server/webui/dist (for CI artifact builds).
#   LATTICEOPS_SKIP_NPM_CI=1               Skip npm ci while rebuilding the frontend.
#   LATTICEOPS_GOSUMDB=sum.golang.org      Go checksum database.
set -euo pipefail

cd "$(cd "$(dirname "$0")" && pwd)"

info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok() { printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[!]\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Usage: ./build.sh [--target OS/ARCH | --release] [--upx | --no-compress]
Default: build the current system and architecture.
--release: build and zip Linux/macOS amd64/arm64 and Windows amd64.
--target OS/ARCH: select a target, for example windows/amd64.
--upx: require UPX compression (may reduce compatibility on some Linux systems).
--no-compress: use Go linker stripping and zip compression without UPX.
--help: show help.
Override targets with LATTICEOPS_TARGETS=linux/amd64,windows/amd64 ./build.sh --release.
EOF
}

RELEASE_TARGETS_DEFAULT="linux/amd64,linux/arm64,darwin/amd64,darwin/arm64,windows/amd64"
LATTICEOPS_RELEASE="${LATTICEOPS_RELEASE:-${SCOPEWEAVER_RELEASE:-${ARTEX_RELEASE:-0}}}"
LATTICEOPS_COMPRESS="${LATTICEOPS_COMPRESS:-${SCOPEWEAVER_COMPRESS:-${ARTEX_COMPRESS:-off}}}"
LATTICEOPS_PACKAGE="${LATTICEOPS_PACKAGE:-${SCOPEWEAVER_PACKAGE:-${ARTEX_PACKAGE:-0}}}"
LATTICEOPS_TARGET_OS="${LATTICEOPS_TARGET_OS:-${SCOPEWEAVER_TARGET_OS:-${ARTEX_TARGET_OS:-}}}"
LATTICEOPS_TARGET_ARCH="${LATTICEOPS_TARGET_ARCH:-${SCOPEWEAVER_TARGET_ARCH:-${ARTEX_TARGET_ARCH:-}}}"
LATTICEOPS_TARGETS="${LATTICEOPS_TARGETS:-${SCOPEWEAVER_TARGETS:-${ARTEX_TARGETS:-}}}"
LATTICEOPS_BUILD_VERSION="${LATTICEOPS_BUILD_VERSION:-${SCOPEWEAVER_BUILD_VERSION:-${ARTEX_BUILD_VERSION:-}}}"
LATTICEOPS_OUTPUT="${LATTICEOPS_OUTPUT:-${SCOPEWEAVER_OUTPUT:-${ARTEX_OUTPUT:-}}}"
LATTICEOPS_OUTPUT_DIR="${LATTICEOPS_OUTPUT_DIR:-${SCOPEWEAVER_OUTPUT_DIR:-${ARTEX_OUTPUT_DIR:-dist}}}"
LATTICEOPS_PACKAGE_DIR="${LATTICEOPS_PACKAGE_DIR:-${SCOPEWEAVER_PACKAGE_DIR:-${ARTEX_PACKAGE_DIR:-$LATTICEOPS_OUTPUT_DIR}}}"
LATTICEOPS_UPX_ARGS="${LATTICEOPS_UPX_ARGS:-${SCOPEWEAVER_UPX_ARGS:-${ARTEX_UPX_ARGS:---best --lzma}}}"
LATTICEOPS_SKIP_FRONTEND="${LATTICEOPS_SKIP_FRONTEND:-${SCOPEWEAVER_SKIP_FRONTEND:-${ARTEX_SKIP_FRONTEND:-0}}}"
LATTICEOPS_SKIP_NPM_CI="${LATTICEOPS_SKIP_NPM_CI:-${SCOPEWEAVER_SKIP_NPM_CI:-${ARTEX_SKIP_NPM_CI:-0}}}"
LATTICEOPS_GOSUMDB="${LATTICEOPS_GOSUMDB:-${SCOPEWEAVER_GOSUMDB:-${ARTEX_GOSUMDB:-sum.golang.org}}}"

while [ "$#" -gt 0 ]; do
  case "$1" in
    --release)
      LATTICEOPS_RELEASE=1
      LATTICEOPS_PACKAGE=1
      shift
      ;;
    --target)
      [ "$#" -ge 2 ] || die "--target requires OS/ARCH"
      target_arg="$2"
      case "$target_arg" in
        */*)
          LATTICEOPS_TARGET_OS="${target_arg%%/*}"
          LATTICEOPS_TARGET_ARCH="${target_arg##*/}"
          LATTICEOPS_TARGETS="$target_arg"
          ;;
        *) die "Target must be OS/ARCH, e.g. linux/amd64" ;;
      esac
      shift 2
      ;;
    --no-compress)
      LATTICEOPS_COMPRESS=0
      shift
      ;;
    --upx)
      LATTICEOPS_COMPRESS=required
      shift
      ;;
    --help|-h)
      usage
      exit 0
      ;;
    *) die "Unknown argument: $1 (see --help)" ;;
  esac
done

command -v go >/dev/null 2>&1 || die "Go not found (Go 1.26 or later required)"

if [ -z "${LATTICEOPS_BUILD_VERSION:-}" ]; then
  if command -v git >/dev/null 2>&1 && git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    LATTICEOPS_BUILD_VERSION="$(git describe --tags --always --dirty)"
  else
    LATTICEOPS_BUILD_VERSION="dev"
  fi
fi
# Release tags are commonly passed as v0.3.3; keep the binary version consistent.
LATTICEOPS_BUILD_VERSION="${LATTICEOPS_BUILD_VERSION#v}"

if [ "${LATTICEOPS_RELEASE}" = "1" ]; then
  LATTICEOPS_TARGETS="${LATTICEOPS_TARGETS:-$RELEASE_TARGETS_DEFAULT}"
else
  LATTICEOPS_TARGET_OS="${LATTICEOPS_TARGET_OS:-$(GOSUMDB="$LATTICEOPS_GOSUMDB" go env GOOS)}"
  LATTICEOPS_TARGET_ARCH="${LATTICEOPS_TARGET_ARCH:-$(GOSUMDB="$LATTICEOPS_GOSUMDB" go env GOARCH)}"
  LATTICEOPS_TARGETS="${LATTICEOPS_TARGETS:-${LATTICEOPS_TARGET_OS}/${LATTICEOPS_TARGET_ARCH}}"
fi

if [ "${LATTICEOPS_SKIP_FRONTEND:-0}" = "1" ]; then
  [ -d server/webui/dist ] || die "LATTICEOPS_SKIP_FRONTEND=1 but server/webui/dist is missing"
else
  command -v npm >/dev/null 2>&1 || die "npm not found (Node.js/npm required for frontend export)"
  command -v rsync >/dev/null 2>&1 || die "rsync not found"
  info "Building frontend static assets"
  if [ "${LATTICEOPS_SKIP_NPM_CI:-0}" != "1" ]; then
    (cd web && npm ci)
  fi
  (cd web && npm run build:static)
  info "Syncing frontend to server/webui/dist"
  mkdir -p server/webui/dist
  rsync -a --delete web/out/ server/webui/dist/
fi

compress_binary() {
  binary="$1"
  goos="$2"
  case "$LATTICEOPS_COMPRESS" in
    0|off|false|none)
      info "Skipping UPX: $binary"
      return 0
      ;;
    auto|required|true|1) ;;
    *) die "LATTICEOPS_COMPRESS must be off, auto, or required" ;;
  esac

  if ! command -v upx >/dev/null 2>&1; then
    if [ "$LATTICEOPS_COMPRESS" = "required" ]; then
      die "LATTICEOPS_COMPRESS=required but upx was not found"
    fi
    warn "upx not found; retaining linker output: $binary"
    return 0
  fi

  before=$(wc -c < "$binary" | tr -d ' ')
  upx_args="$LATTICEOPS_UPX_ARGS"
  [ "$goos" = "darwin" ] && upx_args="$upx_args --force-macos"
  # shellcheck disable=SC2086
  if ! upx $upx_args -- "$binary"; then
    if [ "$LATTICEOPS_COMPRESS" = "required" ]; then
      die "UPX compression failed: $binary"
    fi
    warn "UPX does not support this format; retaining binary: $binary"
    return 0
  fi
  after=$(wc -c < "$binary" | tr -d ' ')
  ok "UPX complete: $binary (${before} -> ${after} bytes)"
}

package_binary() {
  binary="$1"
  goos="$2"
  goarch="$3"
  package_name="latticeops-${LATTICEOPS_BUILD_VERSION}-${goos}-${goarch}"
  package_root="${LATTICEOPS_PACKAGE_DIR}/${package_name}"
  archive="${LATTICEOPS_PACKAGE_DIR}/${package_name}.zip"

  command -v zip >/dev/null 2>&1 || die "Packaging requires zip"
  rm -rf "$package_root" "$archive"
  mkdir -p "$package_root"
  cp "$binary" "$package_root/"
  # Package the platform supervisor so updates can restart the process.
  if [ "$goos" = "windows" ]; then
    cp start.bat "$package_root/"
  else
    cp start.sh "$package_root/"
    chmod +x "$package_root/start.sh"
  fi
  cp -R skills "$package_root/"
  cp config.example.json "$package_root/"
  if [ -d docs ]; then cp -R docs "$package_root/"; fi
  mkdir -p "$package_root/sidequestion"
  cp sidequestion/*.md "$package_root/sidequestion/"
  # Ship the adapter sources without local dependencies, credentials or runtime state.
  mkdir -p "$package_root/adapters/agent"
  cp adapters/agent/package.json adapters/agent/package-lock.json adapters/agent/README.md adapters/agent/pi-extension.js "$package_root/adapters/agent/"
  cp -R adapters/agent/src adapters/agent/test "$package_root/adapters/agent/"
  mkdir -p "$package_root/adapters/opencode-sdk"
  cp adapters/opencode-sdk/package.json adapters/opencode-sdk/bun.lock adapters/opencode-sdk/README.md "$package_root/adapters/opencode-sdk/"
  cp -R adapters/opencode-sdk/src adapters/opencode-sdk/test "$package_root/adapters/opencode-sdk/"
  (cd "$LATTICEOPS_PACKAGE_DIR" && zip -q -r -9 "$(basename "$archive")" "$(basename "$package_root")")
  rm -rf "$package_root"
  ok "Release archive: $archive"
}

build_target() {
  target="$1"
  case "$target" in
    */*) ;;
    *) die "Invalid target: $target (expected OS/ARCH)" ;;
  esac
  goos="${target%%/*}"
  goarch="${target##*/}"
  case "$goos" in
    linux|darwin|windows) ;;
    *) die "Unsupported OS: $goos (use linux, darwin, windows)" ;;
  esac

  binary_name="latticeops"
  [ "$goos" = "windows" ] && binary_name="latticeops.exe"
  if [ -n "${LATTICEOPS_OUTPUT:-}" ] && [ "$LATTICEOPS_RELEASE" != "1" ]; then
    output="$LATTICEOPS_OUTPUT"
  else
    output="${LATTICEOPS_OUTPUT_DIR}/latticeops-${goos}-${goarch}/${binary_name}"
  fi
  mkdir -p "$(dirname "$output")"

  info "Building ${goos}/${goarch}, version ${LATTICEOPS_BUILD_VERSION}"
  GOSUMDB="$LATTICEOPS_GOSUMDB" \
  CGO_ENABLED=0 \
  GOOS="$goos" \
  GOARCH="$goarch" \
  go build \
    -tags embedui \
    -trimpath \
    -ldflags "-s -w -buildid= -X main.version=${LATTICEOPS_BUILD_VERSION}" \
    -o "$output" \
    ./cmd/latticeops

  compress_binary "$output" "$goos"
  if command -v file >/dev/null 2>&1; then file "$output"; fi
  if [ "$LATTICEOPS_PACKAGE" = "1" ]; then package_binary "$output" "$goos" "$goarch"; fi
  ok "Build complete: $output"
}

write_checksums() {
  [ "$LATTICEOPS_PACKAGE" = "1" ] || return 0
  checksum_file="$LATTICEOPS_PACKAGE_DIR/SHA256SUMS"
  if command -v sha256sum >/dev/null 2>&1; then
    (cd "$LATTICEOPS_PACKAGE_DIR" && for archive in *.zip; do sha256sum "$archive"; done > "$(basename "$checksum_file")")
  elif command -v shasum >/dev/null 2>&1; then
    (cd "$LATTICEOPS_PACKAGE_DIR" && for archive in *.zip; do shasum -a 256 "$archive"; done > "$(basename "$checksum_file")")
  else
    warn "sha256sum and shasum unavailable; skipping SHA256SUMS"
    return 0
  fi
  ok "Checksum file: $checksum_file"
}

mkdir -p "$LATTICEOPS_OUTPUT_DIR"
if [ "$LATTICEOPS_PACKAGE" = "1" ]; then mkdir -p "$LATTICEOPS_PACKAGE_DIR"; fi

old_ifs="$IFS"
IFS=','
read -r -a targets <<< "$LATTICEOPS_TARGETS"
IFS="$old_ifs"
[ "${#targets[@]}" -gt 0 ] || die "LATTICEOPS_TARGETS cannot be empty"
for target in "${targets[@]}"; do
  target="${target//[[:space:]]/}"
  [ -n "$target" ] || continue
  build_target "$target"
done

if [ "$LATTICEOPS_PACKAGE" = "1" ]; then
  write_checksums
  info "Release archives generated in: $LATTICEOPS_PACKAGE_DIR"
fi
