#!/usr/bin/env bash
# Native Arch/BlackArch installer for LatticeOps. This path intentionally uses
# no Docker: PostgreSQL, Chromium, the service account, capabilities, and systemd
# are all host-native. The script is idempotent and never overwrites config.json.
set -euo pipefail

USER_NAME="latticeops"
INSTALL_DIR="/opt/latticeops"
BINARY=""
ADDR="127.0.0.1:8787"
PROXY="127.0.0.1:8788"
ADDR_SET=0
PROXY_SET=0
SKIP_CAPS=0
SKIP_NPM=0
NO_START=0
DRY_RUN=0
ASSUME_YES=0
REFRESH_KEYRINGS=0
KEYRINGS_REFRESHED=0
BOOTSTRAP_OK=0

usage() {
  cat <<USAGE
Usage: $0 [--user NAME] [--install-dir DIR] [--binary PATH] [--addr HOST:PORT]
          [--proxy HOST:PORT] [--skip-caps] [--skip-npm] [--no-start]
          [--refresh-keyrings] [--dry-run] [--yes]

Installs LatticeOps natively on Arch/BlackArch. Must run as root.

--no-start  Offline/chroot mode: enable services without starting them, never
            wait for health endpoints, and bootstrap PostgreSQL by manually
            starting it with pg_ctl (falling back to a first-boot service that
            finishes role/database creation on the first real boot).
--skip-npm  Skip api-recon npm ci and global Playwright package installation.
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --user) USER_NAME="${2:?missing user}"; shift 2 ;;
    --install-dir) INSTALL_DIR="${2:?missing install dir}"; shift 2 ;;
    --binary) BINARY="${2:?missing binary path}"; shift 2 ;;
    --addr) ADDR="${2:?missing addr}"; ADDR_SET=1; shift 2 ;;
    --proxy) PROXY="${2:?missing proxy}"; PROXY_SET=1; shift 2 ;;
    --skip-caps) SKIP_CAPS=1; shift ;;
    --skip-npm) SKIP_NPM=1; shift ;;
    --no-start) NO_START=1; shift ;;
    --refresh-keyrings) REFRESH_KEYRINGS=1; shift ;;
    --dry-run) DRY_RUN=1; shift ;;
    --yes|-y) ASSUME_YES=1; shift ;;
    --help|-h) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

info() { printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok()   { printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn() { printf '\033[33m[!]\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }
run() {
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run]'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}
run_sh() {
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '[dry-run] sh -c %q\n' "$1"
  else
    sh -c "$1"
  fi
}
rand() { head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 32; }

blackarch_repo_configured() {
  grep -Eq '^[[:space:]]*\[blackarch\][[:space:]]*$' /etc/pacman.conf 2>/dev/null
}

# Old BlackArch ISO images (notably the 2023.04.01 Full ISO) can carry expired
# packaging keys. Refreshing the pacman keyrings is idempotent and is required
# before installing new packages on those images.
refresh_keyrings() {
  local populate=(archlinux) keyring_packages=(archlinux-keyring)
  if blackarch_repo_configured; then
    populate+=(blackarch)
    keyring_packages+=(blackarch-keyring)
  fi
  info "Refreshing pacman keyrings: ${keyring_packages[*]}"
  run pacman-key --init
  run pacman-key --populate "${populate[@]}"
  run pacman -Sy --noconfirm "${keyring_packages[@]}"
  KEYRINGS_REFRESHED=1
}

install_runtime_packages() {
  if [ "$DRY_RUN" -eq 1 ]; then
    run pacman -Sy --needed --noconfirm "${packages[@]}"
    return 0
  fi
  if ! pacman -Sy --needed --noconfirm "${packages[@]}"; then
    if [ "$KEYRINGS_REFRESHED" -eq 1 ]; then
      die "pacman package installation failed even after keyring refresh"
    fi
    warn "pacman package installation failed; refreshing keyrings and retrying once"
    refresh_keyrings
    pacman -Sy --needed --noconfirm "${packages[@]}"
  fi
}

[ -f /etc/arch-release ] || die "this installer supports Arch Linux/BlackArch only (/etc/arch-release missing)"
command -v pacman >/dev/null 2>&1 || die "pacman not found"
[ "$(id -u)" -eq 0 ] || die "run as root"
[ "$USER_NAME" != "root" ] || die "refusing to use root as the service user"
printf '%s' "$USER_NAME" | grep -Eq '^[a-z_][a-z0-9_-]*$' || die "invalid service user name: $USER_NAME"
case "$INSTALL_DIR" in /*) ;; *) die "--install-dir must be absolute" ;; esac
[ -z "$BINARY" ] || [ -x "$BINARY" ] || die "--binary is not executable: $BINARY"

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
REPO_ROOT=$(cd "$SCRIPT_DIR/.." && pwd)
DB_USER="latticeops"
DB_NAME="latticeops"

info "LatticeOps native BlackArch installation"
info "user=$USER_NAME install_dir=$INSTALL_DIR addr=$ADDR proxy=$PROXY"
if [ "$ASSUME_YES" -ne 1 ] && [ "$DRY_RUN" -ne 1 ]; then
  printf 'Continue with pacman package installation and systemd service changes? [y/N] '
  read -r answer
  case "$answer" in y|Y|yes|YES) ;; *) die "cancelled" ;; esac
fi

# Runtime/build dependencies. A supplied prebuilt binary removes the Go toolchain
# and base-devel requirement but not the Node/browser/runtime requirements.
packages=(postgresql nodejs npm python ripgrep chromium git jq curl wget unzip libcap)
if [ -z "$BINARY" ]; then
  packages+=(go base-devel)
fi
keyrings_missing=0
pacman -Q archlinux-keyring >/dev/null 2>&1 || keyrings_missing=1
if blackarch_repo_configured && ! pacman -Q blackarch-keyring >/dev/null 2>&1; then
  keyrings_missing=1
fi
if [ "$REFRESH_KEYRINGS" -eq 1 ] || [ "$keyrings_missing" -eq 1 ]; then
  refresh_keyrings
fi
info "Installing required pacman packages: ${packages[*]}"
install_runtime_packages

# Dedicated non-root service account with a real, writable home. A writable home
# is required for tool caches, browser profiles, npm/runtime state, and shells.
if ! getent group "$USER_NAME" >/dev/null 2>&1; then
  run groupadd "$USER_NAME"
fi
if id "$USER_NAME" >/dev/null 2>&1; then
  info "Reusing service user $USER_NAME"
  run usermod -g "$USER_NAME" -d "$INSTALL_DIR" -s /usr/bin/bash "$USER_NAME" || true
else
  run useradd -m -g "$USER_NAME" -d "$INSTALL_DIR" -s /usr/bin/bash "$USER_NAME"
fi
run mkdir -p "$INSTALL_DIR" "$INSTALL_DIR/data"
run chown "$USER_NAME:$USER_NAME" "$INSTALL_DIR"

# Native PostgreSQL initialization and startup. Arch's package uses postgres as
# the service account and /var/lib/postgres/data as its default cluster.
if [ ! -f /var/lib/postgres/data/PG_VERSION ]; then
  info "Initializing PostgreSQL cluster"
  run mkdir -p /var/lib/postgres/data
  run chown postgres:postgres /var/lib/postgres/data
  run chmod 0700 /var/lib/postgres/data
  run runuser -u postgres -- initdb -D /var/lib/postgres/data --locale=C --encoding=UTF8
fi
if [ "$NO_START" -eq 1 ]; then
  run systemctl enable postgresql
else
  run systemctl enable --now postgresql
fi

if [ "$DRY_RUN" -eq 1 ]; then
  DB_PASSWORD='<generated-on-install>'
else
  DB_PASSWORD="$(rand)"
fi

# Idempotent role/database creation. An existing role password is rotated only
# when first-run config.json is absent and the old generated password is unrecoverable.
# hostarg selects a non-default unix socket directory (manual pg_ctl bootstrap).
create_db_objects() {
  local hostarg="${1:-}"
  local psqlcmd=(runuser -u postgres -- psql)
  [ -z "$hostarg" ] || psqlcmd+=(-h "$hostarg")
  if ! "${psqlcmd[@]}" -tAc "SELECT 1 FROM pg_roles WHERE rolname='$DB_USER'" | grep -qx 1; then
    "${psqlcmd[@]}" -v ON_ERROR_STOP=1 <<SQL
CREATE ROLE "$DB_USER" LOGIN PASSWORD '$DB_PASSWORD'
SQL
  elif [ ! -f "$INSTALL_DIR/config.json" ]; then
    # A missing first-run config means the previously generated password is
    # unrecoverable; rotate the role password once so the new config can connect.
    "${psqlcmd[@]}" -v ON_ERROR_STOP=1 <<SQL
ALTER ROLE "$DB_USER" LOGIN PASSWORD '$DB_PASSWORD'
SQL
  fi
  if ! "${psqlcmd[@]}" -tAc "SELECT 1 FROM pg_database WHERE datname='$DB_NAME'" | grep -qx 1; then
    "${psqlcmd[@]}" -v ON_ERROR_STOP=1 -c "CREATE DATABASE \"$DB_NAME\" OWNER \"$DB_USER\""
  fi
}

# Manual PostgreSQL bootstrap for offline/chroot installs: systemd cannot start
# services without a running PID 1, so postgres is started directly with pg_ctl
# on a private unix socket, provisioned, and cleanly stopped again.
pg_manual_bootstrap() {
  local sockdir pglog rc
  sockdir="$(mktemp -d /tmp/sw-pgboot.XXXXXX)" || return 1
  pglog="$(mktemp /tmp/sw-pgboot-log.XXXXXX)" || { rm -rf "$sockdir"; return 1; }
  chown postgres:postgres "$sockdir" "$pglog" || { rm -rf "$sockdir" "$pglog"; return 1; }
  if ! runuser -u postgres -- pg_ctl -D /var/lib/postgres/data -l "$pglog" -o "-k $sockdir" -w -t 90 start >/dev/null 2>&1; then
    rm -rf "$sockdir" "$pglog"
    return 1
  fi
  rc=0
  create_db_objects "$sockdir" || rc=1
  runuser -u postgres -- pg_ctl -D /var/lib/postgres/data -w -t 60 stop >/dev/null 2>&1 || true
  rm -rf "$sockdir" "$pglog"
  return "$rc"
}

install_firstboot_fallback() {
  warn "manual PostgreSQL bootstrap failed; installing first-boot provisioning service"
  run install -m 0755 "$REPO_ROOT/deploy/firstboot/latticeops-firstboot-db" /usr/local/sbin/latticeops-firstboot-db
  run install -m 0644 "$REPO_ROOT/deploy/systemd/latticeops-firstboot.service" /etc/systemd/system/latticeops-firstboot.service
  run systemctl enable latticeops-firstboot.service
}

if [ "$DRY_RUN" -eq 0 ]; then
  if [ "$NO_START" -eq 1 ]; then
    if pg_manual_bootstrap; then
      BOOTSTRAP_OK=1
      ok "PostgreSQL role/database provisioned via manual bootstrap"
    else
      install_firstboot_fallback
    fi
  else
    create_db_objects
  fi
else
  run_sh "runuser -u postgres -- psql -c 'create role/database if absent'"
fi

# Build the embedded Go + Next.js single binary, or install the supplied one.
if [ -n "$BINARY" ]; then
  info "Using supplied binary $BINARY"
  run install -m 0755 "$BINARY" "$INSTALL_DIR/latticeops"
else
  info "Building embedded LatticeOps binary"
  build_tmp="$(mktemp -d)"
  trap 'rm -rf "$build_tmp"' EXIT
  if [ "$DRY_RUN" -eq 1 ]; then
    run_sh "cd '$REPO_ROOT' && LATTICEOPS_OUTPUT='$build_tmp/latticeops' ./build.sh"
    run_sh "install -m 0755 '$build_tmp/latticeops' '$INSTALL_DIR/latticeops'"
  else
    (cd "$REPO_ROOT" && LATTICEOPS_OUTPUT="$build_tmp/latticeops" ./build.sh)
    install -m 0755 "$build_tmp/latticeops" "$INSTALL_DIR/latticeops"
  fi
fi

# Runtime files. The binary discovers config.json, data/, and skills/ beside itself.
run install -m 0755 "$REPO_ROOT/start.sh" "$INSTALL_DIR/start.sh"
run mkdir -p "$INSTALL_DIR/skills"
for skill_dir in "$REPO_ROOT"/skills/*; do
  [ -d "$skill_dir" ] || continue
  skill_name="$(basename "$skill_dir")"
  run rm -rf "$INSTALL_DIR/skills/$skill_name"
  run cp -a "$skill_dir" "$INSTALL_DIR/skills/$skill_name"
done

# JavaScript helper dependencies for the bundled API-recon and browser workflows.
if [ "$SKIP_NPM" -eq 1 ]; then
  info "Skipping npm dependency installation (--skip-npm)"
else
  if [ -f "$INSTALL_DIR/skills/api-recon/scripts/package.json" ]; then
    if [ "$DRY_RUN" -eq 1 ]; then
      run_sh "cd '$INSTALL_DIR/skills/api-recon/scripts' && npm ci"
    elif ! (cd "$INSTALL_DIR/skills/api-recon/scripts" && npm ci); then
      if [ "$NO_START" -eq 1 ]; then
        warn "api-recon npm ci failed; re-run the installer after first boot to retry"
      else
        die "api-recon npm ci failed"
      fi
    fi
  fi
  if [ "$DRY_RUN" -eq 1 ]; then
    run_sh "PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install -g @playwright/cli @playwright/mcp"
  elif ! PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1 npm install -g @playwright/cli @playwright/mcp; then
    if [ "$NO_START" -eq 1 ]; then
      warn "global Playwright install failed; re-run the installer after first boot to retry"
    else
      die "global Playwright install failed"
    fi
  fi
fi

# Database configuration. This file contains a generated password and is always
# mode 0600. Existing operator configuration is never overwritten.
if [ ! -f "$INSTALL_DIR/config.json" ]; then
  if [ "$DRY_RUN" -eq 1 ]; then
    info "[dry-run] write $INSTALL_DIR/config.json mode 0600 with generated database password"
  else
    cat > "$INSTALL_DIR/config.json" <<JSON
{
  "database": {
    "host": "127.0.0.1",
    "port": 5432,
    "user": "$DB_USER",
    "password": "$DB_PASSWORD",
    "dbname": "$DB_NAME",
    "sslmode": "disable"
  },
  "skill_dir": "$INSTALL_DIR/skills"
}
JSON
    chmod 0600 "$INSTALL_DIR/config.json"
  fi
else
  info "Reusing existing $INSTALL_DIR/config.json"
fi

# Verify connectivity using the effective config rather than assuming a password.
# In --no-start mode PostgreSQL is stopped again before the first real boot, so
# this check only runs when the server is expected to be up.
if [ "$DRY_RUN" -eq 0 ] && [ "$NO_START" -eq 0 ]; then
  cfg_dsn=$(jq -r '.database.dsn // empty' "$INSTALL_DIR/config.json")
  if [ -n "$cfg_dsn" ]; then
    psql "$cfg_dsn" -tAc 'SELECT 1' | grep -qx 1 || die "PostgreSQL connectivity check failed"
  else
    cfg_pass=$(jq -r '.database.password // empty' "$INSTALL_DIR/config.json")
    cfg_user=$(jq -r '.database.user // "latticeops"' "$INSTALL_DIR/config.json")
    cfg_db=$(jq -r '.database.dbname // "latticeops"' "$INSTALL_DIR/config.json")
    cfg_host=$(jq -r '.database.host // "127.0.0.1"' "$INSTALL_DIR/config.json")
    cfg_port=$(jq -r '.database.port // 5432' "$INSTALL_DIR/config.json")
    PGPASSWORD="$cfg_pass" psql -h "$cfg_host" -p "$cfg_port" -U "$cfg_user" -d "$cfg_db" -tAc 'SELECT 1' | grep -qx 1 || die "PostgreSQL connectivity check failed"
  fi
  ok "PostgreSQL connectivity verified"
fi

# Host environment, capability helper, pacman hook, and service unit.
run mkdir -p /etc/latticeops /usr/local/sbin /usr/share/libalpm/hooks /etc/systemd/system
env_file=/etc/latticeops/latticeops.env
env_created=0
if [ ! -f "$env_file" ]; then
  run install -m 0640 -o root -g "$USER_NAME" "$REPO_ROOT/deploy/env/latticeops.env.example" "$env_file"
  env_created=1
fi
# Preserve existing listen addresses unless explicitly overridden. New env files
# track the effective installer values. Keep the file root-owned but readable by
# the service group; existing stricter permissions are not loosened.
if [ "$DRY_RUN" -eq 0 ] && [ -f "$env_file" ]; then
  chown root:"$USER_NAME" "$env_file"
  env_mode="$(stat -c '%a' "$env_file")"
  if [ $((8#$env_mode & 8#137)) -ne 0 ]; then
    chmod 0640 "$env_file"
  fi
  if [ "$env_created" -eq 1 ] || [ "$ADDR_SET" -eq 1 ]; then
    sed -i "s|^LATTICEOPS_ADDR=.*|LATTICEOPS_ADDR=$ADDR|" "$env_file"
  fi
  if [ "$env_created" -eq 1 ] || [ "$PROXY_SET" -eq 1 ]; then
    sed -i "s|^LATTICEOPS_PROXY=.*|LATTICEOPS_PROXY=$PROXY|" "$env_file"
  fi
fi
run install -m 0755 "$REPO_ROOT/deploy/caps/latticeops-apply-caps" /usr/local/sbin/latticeops-apply-caps
run install -m 0644 "$REPO_ROOT/deploy/pacman/90-latticeops-caps.hook" /usr/share/libalpm/hooks/90-latticeops-caps.hook
# Optional pentest egress gate: install the helpers and unit but leave the
# enforce marker absent so the gate is dormant until pentest-egress-activate.
run install -m 0755 "$REPO_ROOT/deploy/opsec/pentest-egress-gate" /usr/local/sbin/pentest-egress-gate
run install -m 0755 "$REPO_ROOT/deploy/opsec/pentest-egress-activate" /usr/local/sbin/pentest-egress-activate
run install -m 0755 "$REPO_ROOT/deploy/opsec/pentest-egress-verify" /usr/local/sbin/pentest-egress-verify
run install -m 0644 "$REPO_ROOT/deploy/opsec/pentest-egress-gate.service" /etc/systemd/system/pentest-egress-gate.service

unit_tmp="$(mktemp)"
if [ "$DRY_RUN" -eq 1 ]; then
  info "[dry-run] render systemd unit for user=$USER_NAME dir=$INSTALL_DIR"
  rm -f "$unit_tmp"
else
  sed -e "s|^User=latticeops|User=$USER_NAME|" \
      -e "s|^Group=latticeops|Group=$USER_NAME|" \
      -e "s|/opt/latticeops|$INSTALL_DIR|g" \
      "$REPO_ROOT/deploy/systemd/latticeops.service" > "$unit_tmp"
  install -m 0644 "$unit_tmp" /etc/systemd/system/latticeops.service
  rm -f "$unit_tmp"
fi

# Ownership comes after file installation and npm dependency installation.
run chown -R "$USER_NAME:$USER_NAME" "$INSTALL_DIR"
run chmod 0600 "$INSTALL_DIR/config.json"

if [ "$SKIP_CAPS" -eq 1 ]; then
  warn "Skipping capability application (--skip-caps)"
else
  run env "LATTICEOPS_DATA_DIR=$INSTALL_DIR/data" /usr/local/sbin/latticeops-apply-caps
fi

if [ "$NO_START" -eq 1 ]; then
  # daemon-reload requires a running systemd as PID 1 (fails in chroots);
  # enable is a pure symlink operation and works offline.
  run systemctl daemon-reload || warn "systemctl daemon-reload failed (expected in chroot; harmless)"
  run systemctl enable latticeops.service
else
  run systemctl daemon-reload
  run systemctl enable --now latticeops.service
fi

health_host="$ADDR"
case "$health_host" in :*) health_host="127.0.0.1$health_host" ;; esac
if [ "$DRY_RUN" -eq 0 ] && [ "$NO_START" -eq 0 ]; then
  info "Waiting for LatticeOps health endpoint"
  healthy=0
  for _ in $(seq 1 60); do
    if curl -fsS --max-time 2 "http://$health_host/api/health" >/dev/null 2>&1; then
      healthy=1
      break
    fi
    sleep 1
  done
  [ "$healthy" -eq 1 ] || die "service did not become healthy; inspect: journalctl -u latticeops -xe"
fi

ok "LatticeOps installed"
cat <<SUMMARY

Summary:
  service:   latticeops.service ($USER_NAME)
  install:   $INSTALL_DIR
  UI:        http://$health_host
  config:    $INSTALL_DIR/config.json (0600; preserved on reinstall)
  env:       /etc/latticeops/latticeops.env
  verify:    sudo $REPO_ROOT/scripts/verify-blackarch.sh --user $USER_NAME --install-dir $INSTALL_DIR

SUMMARY
