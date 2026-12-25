#!/usr/bin/env bash
# LatticeOps install script: 1) all-in-Docker  2) build and run locally
set -euo pipefail
cd "$(cd "$(dirname "$0")" && pwd)"

info(){ printf '\033[36m[*]\033[0m %s\n' "$*"; }
ok(){   printf '\033[32m[+]\033[0m %s\n' "$*"; }
warn(){ printf '\033[33m[!]\033[0m %s\n' "$*"; }
die(){  printf '\033[31m[x]\033[0m %s\n' "$*" >&2; exit 1; }
ask(){  local p="$1" d="${2:-}" a; read -rp "$p${d:+ [$d]}: " a; echo "${a:-$d}"; }
rand(){ head -c 18 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 24; }

# Detect only; configuring LatticeOps never changes the host Ollama daemon.
choose_host_ollama(){
  OLLAMA_MODEL=''
  if command -v curl >/dev/null 2>&1 && curl -fsS --connect-timeout 1 --max-time 2 http://127.0.0.1:11434/api/tags >/dev/null 2>&1; then
    info 'Detected Ollama on the host' >&2
    if [ "$(ask 'Configure LatticeOps to use host Ollama? (y/n)' n)" = y ]; then
      OLLAMA_MODEL="$(ask 'Downloaded model name (no download will be started)' 'qwen2.5-coder:7b')"
      case "$OLLAMA_MODEL" in *[!A-Za-z0-9_./:@-]*|'') die 'Invalid model name' ;; esac
    fi
  fi
}

# ── docker environment detection / auto-install ─────────────
ensure_docker(){
  if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
    ok 'Found docker and docker compose'; return
  fi
  warn 'docker / docker compose not found'
  case "$(uname -s)" in
    Linux)
      if [ "$(ask 'Install Docker automatically? (y/n)' y)" = y ]; then
        curl -fsSL https://get.docker.com | sh
        sudo usermod -aG docker "$USER" || true
        ok 'Docker installed (group change needs re-login to use without sudo)'
      else
        die 'Please install docker yourself and retry'
      fi ;;
    Darwin) die 'On macOS install Docker Desktop: https://www.docker.com/products/docker-desktop/' ;;
    *)      die 'Please install docker yourself and retry' ;;
  esac
}

# ── 1) all-in-Docker ────────────────────────────────────────
install_docker(){
  ensure_docker
  if [ ! -f .env ]; then
    cp .env.example .env 2>/dev/null || true
    local pw key
    pw="$(ask 'Postgres password (Enter for a random one)' "$(rand)")"
    key="$(ask 'ANTHROPIC_API_KEY (optional, can set later in the UI)' '')"
    sed -i.bak "s|^POSTGRES_PASSWORD=.*|POSTGRES_PASSWORD=${pw}|" .env
    sed -i.bak "s|^ANTHROPIC_API_KEY=.*|ANTHROPIC_API_KEY=${key}|" .env
    rm -f .env.bak
    choose_host_ollama
    if [ -n "$OLLAMA_MODEL" ]; then
      sed -i.bak 's|^LATTICEOPS_LLM_PROVIDER=.*|LATTICEOPS_LLM_PROVIDER=ollama|' .env
      sed -i.bak "s|^LATTICEOPS_LLM_MODEL=.*|LATTICEOPS_LLM_MODEL=${OLLAMA_MODEL}|" .env
      sed -i.bak 's|^LATTICEOPS_LLM_BASE_URL=.*|LATTICEOPS_LLM_BASE_URL=http://host.docker.internal:11434|' .env
      rm -f .env.bak
    fi
    ok '.env generated (POSTGRES_PASSWORD set)'
  else
    info 'Reusing existing .env'
  fi
  info 'Building LatticeOps from this checkout…'
  docker compose build latticeops
  docker compose up -d
  ok 'Started → http://localhost:8787'
  info 'View logs: docker compose logs -f latticeops'
}

# ── 2) build and run locally ────────────────────────────────
install_local(){
  echo 'Database setup:'
  echo '  1) Connect to an existing PostgreSQL'
  echo '  2) Start a PostgreSQL with Docker (needs docker)'
  case "$(ask 'Choose' 1)" in
    2)
      ensure_docker
      local pw; pw="$(ask 'Postgres password (Enter for a random one)' "$(rand)")"
      docker run -d --name latticeops-pg -p 5432:5432 \
        -e POSTGRES_USER=latticeops -e POSTGRES_PASSWORD="$pw" -e POSTGRES_DB=latticeops \
        -v latticeops-pg:/var/lib/postgresql/data postgres:16-alpine
      DB_HOST=127.0.0.1 DB_PORT=5432 DB_USER=latticeops DB_PASS="$pw" DB_NAME=latticeops DB_SSL=disable ;;
    *)
      DB_HOST="$(ask 'Database host' 127.0.0.1)"
      DB_PORT="$(ask 'Port' 5432)"
      DB_USER="$(ask 'User' latticeops)"
      DB_PASS="$(ask 'Password' '')"
      DB_NAME="$(ask 'Database name' latticeops)"
      DB_SSL="$(ask 'sslmode (disable/require)' disable)" ;;
  esac

  # Existing configuration belongs to the operator; never overwrite it.
  if [ -f config.json ]; then
    info 'Reusing existing config.json'
  else
    choose_host_ollama
    local llm_json=''
    if [ -n "$OLLAMA_MODEL" ]; then
      llm_json=", \"llm\": {\"provider\": \"ollama\", \"base_url\": \"http://127.0.0.1:11434\", \"model\": \"${OLLAMA_MODEL}\", \"context_window_k\": 32, \"keep_alive\": \"30m\", \"llm_max_concurrent\": 1}"
    fi
  cat > config.json <<JSON
{
  "database": {
    "host": "${DB_HOST}",
    "port": ${DB_PORT},
    "user": "${DB_USER}",
    "password": "${DB_PASS}",
    "dbname": "${DB_NAME}",
    "sslmode": "${DB_SSL}"
  }${llm_json}
}
JSON
  ok 'config.json generated'
  fi

  # go environment check
  command -v go >/dev/null 2>&1 || die 'Go not found, install Go (>=1.26): https://go.dev/dl/'
  ok "Go: $(go version)"

  # Embedding the frontend needs node to produce the static output
  if command -v npm >/dev/null 2>&1; then
    info 'Building the frontend static output…'
    ( cd web && npm ci && npm run build:static )
    mkdir -p server/webui && rm -rf server/webui/dist && cp -r web/out server/webui/dist
    info 'Compiling the single binary with the frontend embedded…'
    CGO_ENABLED=0 go build -tags embedui -trimpath -o latticeops ./cmd/latticeops
  else
    warn 'npm not found: building the backend WITHOUT the embedded frontend (run npm run dev for the frontend)'
    CGO_ENABLED=0 go build -o latticeops ./cmd/latticeops
  fi
  ok 'Build complete → ./latticeops'

  info 'Starting… (Ctrl-C to quit)'
  ./start.sh
}

echo "=============================="
echo "  LatticeOps install"
echo "  1) All-in-Docker install"
echo "  2) Local run (go build)"
echo "=============================="
case "$(ask 'Choose' 1)" in
  1) install_docker ;;
  2) install_local ;;
  *) die 'Invalid choice' ;;
esac
