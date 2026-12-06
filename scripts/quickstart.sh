#!/bin/bash
# 企业版一键启动脚本（克隆后使用）。
#
# 前提：Docker 已安装并运行。
#
# 用法：
#   ./scripts/quickstart.sh           # 构建 + 启动依赖 + 启动服务
#   ./scripts/quickstart.sh --check   # 仅环境检查
set -euo pipefail

REPO_ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$REPO_ROOT"

# --- 颜色输出 ---
log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
ok()   { printf '\033[1;32m  ✓\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m  !\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m  ✗\033[0m %s\n' "$*" >&2; exit 1; }

# --- 配置（可用环境变量覆盖）---
DB_CONTAINER=${DB_CONTAINER:-weknora-plus-pg}
REDIS_CONTAINER=${REDIS_CONTAINER:-weknora-plus-redis}
NETWORK=${NETWORK:-weknora-plus-net}
DB_NAME=${DB_NAME:-weknora_ent}
DB_USER=${DB_USER:-postgres}
DB_PASSWORD=${DB_PASSWORD:-weknora123}
DB_PORT=${DB_PORT:-55432}
APP_PORT=${APP_PORT:-8080}
BINARY=${BINARY:-./weknora-enterprise}

# =====================================================================
# 1. 环境检查
# =====================================================================
log "1/5 环境检查"

command -v go >/dev/null 2>&1 || fail "未找到 go。请安装 Go 1.26+：https://go.dev/dl/"
GO_VER=$(go version | grep -oE 'go[0-9]+\.[0-9]+' | head -1 | sed 's/go//')
REQUIRED_MAJOR=1
REQUIRED_MINOR=26
if [ "${GO_VER%%.*}" -lt "$REQUIRED_MAJOR" ] || \
   { [ "${GO_VER%%.*}" -eq "$REQUIRED_MAJOR" ] && [ "${GO_VER##*.}" -lt "$REQUIRED_MINOR" ]; }; then
  fail "Go 版本过低：需要 1.26+，当前 ${GO_VER}"
fi
ok "Go ${GO_VER}"

command -v docker >/dev/null 2>&1 || fail "未找到 docker。请安装 Docker Desktop"
docker info >/dev/null 2>&1 || fail "Docker 未运行，请先启动 Docker Desktop"
ok "Docker 已运行"

if [ "${1:-}" = "--check" ]; then
  log "环境检查通过"
  exit 0
fi

# =====================================================================
# 2. 构建企业版
# =====================================================================
log "2/5 构建企业版"

# Go 代理：官方源在国内可能不可达
export GOPROXY=${GOPROXY:-"https://goproxy.cn,direct"}
export GOFLAGS=${GOFLAGS:--mod=mod}

go build -tags enterprise -o "$BINARY" ./cmd/server 2>&1 | grep -vE "^go: downloading|warning:|note:|^#" || true
[ -f "$BINARY" ] || fail "构建失败"
ok "二进制: $BINARY ($(du -h "$BINARY" | cut -f1))"

# =====================================================================
# 3. 启动依赖服务
# =====================================================================
log "3/5 启动依赖服务"

# 网络
docker network inspect "$NETWORK" >/dev/null 2>&1 || docker network create "$NETWORK" >/dev/null
ok "网络: $NETWORK"

# PostgreSQL（ParadeDB：含 pgvector + pg_search 扩展）
if docker ps --format '{{.Names}}' | grep -qx "$DB_CONTAINER"; then
  ok "PostgreSQL 已运行"
else
  docker rm -f "$DB_CONTAINER" >/dev/null 2>&1 || true
  docker run -d --name "$DB_CONTAINER" --network "$NETWORK" \
    -e POSTGRES_PASSWORD="$DB_PASSWORD" \
    -e POSTGRES_DB="$DB_NAME" \
    -p "${DB_PORT}:5432" \
    paradedb/paradedb:v0.25.11-pg17 >/dev/null
  log "  等待 PostgreSQL 就绪..."
  for i in $(seq 1 60); do
    docker exec "$DB_CONTAINER" pg_isready -U "$DB_USER" >/dev/null 2>&1 && break
    sleep 1
  done
  docker exec "$DB_CONTAINER" pg_isready -U "$DB_USER" >/dev/null 2>&1 \
    || fail "PostgreSQL 启动超时"
  ok "PostgreSQL 就绪（端口 ${DB_PORT}）"
fi

# Redis（必须映射端口到宿主机，否则本地进程连不上）
REDIS_PORT=${REDIS_PORT:-6379}
if docker ps --format '{{.Names}}' | grep -qx "$REDIS_CONTAINER"; then
  ok "Redis 已运行"
else
  # 端口冲突检测：6379 是常用端口，可能被其他服务占用
  if lsof -i ":${REDIS_PORT}" >/dev/null 2>&1 || \
     docker ps --format '{{.Ports}}' | grep -q ":${REDIS_PORT}->"; then
    warn "端口 ${REDIS_PORT} 已被占用"
    # 尝试复用已有的 Redis（若是本机 Redis，直接用）
    if redis-cli -h localhost -p "${REDIS_PORT}" ping >/dev/null 2>&1; then
      ok "复用本机已有 Redis（端口 ${REDIS_PORT}）"
    else
      fail "端口 ${REDIS_PORT} 被其他服务占用且无法连接。
  解决方案：
    1. 指定其他端口：REDIS_PORT=6380 ./scripts/quickstart.sh
    2. 停止占用该端口的服务
    3. 若已有可用 Redis，设置 REDIS_ADDR=host:port"
    fi
  else
    docker rm -f "$REDIS_CONTAINER" >/dev/null 2>&1 || true
    docker run -d --name "$REDIS_CONTAINER" --network "$NETWORK" \
      -p "${REDIS_PORT}:6379" redis:7.0-alpine >/dev/null
    sleep 2
    ok "Redis 就绪（端口 ${REDIS_PORT}）"
  fi
fi

# =====================================================================
# 4. 启动企业版
# =====================================================================
log "4/5 启动企业版"

# 端口检查：服务端口在 config/config.yaml 中固定为 8080，无环境变量覆盖。
# 若 8080 被占用，需修改 config.yaml 或停止占用进程。
if lsof -i ":${APP_PORT}" >/dev/null 2>&1; then
  warn "端口 ${APP_PORT} 已被占用"
  warn "服务端口在 config/config.yaml 的 server.port 中配置（默认 8080）"
  warn "解决方案："
  warn "  1. 停止占用进程：lsof -ti:${APP_PORT} | xargs kill"
  warn "  2. 或修改 config/config.yaml 的 server.port"
  fail "端口冲突，无法启动"
fi

export DB_DRIVER=postgres
export DB_HOST=localhost
export DB_PORT="$DB_PORT"
export DB_USER="$DB_USER"
export DB_PASSWORD="$DB_PASSWORD"
export DB_NAME="$DB_NAME"
export REDIS_ADDR="localhost:${REDIS_PORT:-6379}"
export GIN_MODE=${GIN_MODE:-debug}
export LOG_LEVEL=${LOG_LEVEL:-info}
export TZ=${TZ:-Asia/Shanghai}

log "  访问: http://localhost:${APP_PORT}"
log "  企业 API: http://localhost:${APP_PORT}/api/v1/enterprise/acl/entries"
log "  按 Ctrl+C 停止"
echo ""

# 前台运行（迁移在启动时自动执行）
exec "$BINARY"
