#!/usr/bin/env bash
# Deploy a freshly built binary and skills, then restart the installed service.
# Defaults preserve a detected /opt/scopeweaver deployment; set LATTICEOPS_HOME,
# LATTICEOPS_SERVICE, or LATTICEOPS_LEGACY_LAYOUT=0 to choose another layout.
set -euo pipefail

SRC="${LATTICEOPS_SOURCE_DIR:-$(cd -- "$(dirname -- "$0")" && pwd)}"
LEGACY_LAYOUT="${LATTICEOPS_LEGACY_LAYOUT:-auto}"
INSTALL_DIR="${LATTICEOPS_HOME:-}"
SERVICE="${LATTICEOPS_SERVICE:-}"
APP_USER="${LATTICEOPS_USER:-latticeops}"
APP_GROUP="${LATTICEOPS_GROUP:-$APP_USER}"

if [[ -z "$INSTALL_DIR" ]]; then
  if [[ "$LEGACY_LAYOUT" != "0" ]] && { [[ -d /opt/scopeweaver ]] || systemctl list-unit-files scopeweaver.service >/dev/null 2>&1; }; then
    INSTALL_DIR=/opt/scopeweaver
  else
    INSTALL_DIR=/opt/latticeops
  fi
fi
if [[ -z "$SERVICE" ]]; then
  if [[ "$INSTALL_DIR" == "/opt/scopeweaver" ]]; then
    SERVICE=scopeweaver
  else
    SERVICE=latticeops
  fi
fi
if [[ "$INSTALL_DIR" == "/opt/scopeweaver" ]] && id scopeweaver >/dev/null 2>&1; then
  APP_USER=scopeweaver
  APP_GROUP=scopeweaver
fi

if [[ -x "$SRC/latticeops" ]]; then
  SRC_BIN="$SRC/latticeops"
elif [[ -x "$SRC/scopeweaver" ]]; then
  SRC_BIN="$SRC/scopeweaver"
else
  printf 'No built binary found in %s (expected latticeops or scopeweaver)\n' "$SRC" >&2
  exit 1
fi

TARGET_BIN=latticeops
[[ "$SERVICE" == "scopeweaver" ]] && TARGET_BIN=scopeweaver
install -m 0755 "$SRC_BIN" "$INSTALL_DIR/.$TARGET_BIN.new"
mv "$INSTALL_DIR/.$TARGET_BIN.new" "$INSTALL_DIR/$TARGET_BIN"
chown "$APP_USER:$APP_GROUP" "$INSTALL_DIR/$TARGET_BIN"
# Merge-copy skill definitions (update in place; operator-added skills are kept).
cp -a "$SRC/skills/." "$INSTALL_DIR/skills/"
chown -R "$APP_USER:$APP_GROUP" "$INSTALL_DIR/skills"
# Clear root-owned build leftovers from an earlier root-invoked build.
rm -rf "$SRC/web/.next/build.root-trash" "$SRC/server/webui/dist.root-trash" 2>/dev/null || true
if [[ -n "${SUDO_USER:-}" && "${SUDO_USER}" != "root" ]] && id "${SUDO_USER}" >/dev/null 2>&1; then
  chown -R "${SUDO_USER}:${SUDO_USER}" "$SRC/web/.next" "$SRC/server/webui" 2>/dev/null || true
fi
systemctl restart "$SERVICE"
sleep 3
systemctl --no-pager status "$SERVICE" | head -6
