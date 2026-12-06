#!/bin/bash
# 启动企业版 WeKnora（本地验证用）。
#
# 前提：
#   - ParadeDB 容器运行在 55432（vp-pg，密码 vp123）
#   - Redis 容器运行（WeKnora-redis）
#   - 已构建企业版二进制：/tmp/weknora-enterprise
#
# 用法：scripts/start-enterprise-local.sh
set -euo pipefail

BINARY=${BINARY:-/tmp/weknora-enterprise}
REPO_ROOT=$(cd "$(dirname "$0")/.." && pwd)

if [ ! -f "$BINARY" ]; then
  echo "✗ 二进制不存在: $BINARY"
  echo "  构建：cd $REPO_ROOT && CGO_ENABLED=1 go build -tags enterprise -o $BINARY ./cmd/server"
  exit 1
fi

# --- 数据库配置（指向 vp-pg 容器）---
export DB_DRIVER=postgres
export DB_HOST=localhost
export DB_PORT=55432
export DB_USER=postgres
export DB_PASSWORD=vp123
export DB_NAME=weknora_ent
export DB_SSLMODE=disable

# --- Redis ---
# 注意：容器 IP（如 172.18.0.2）从宿主机不可达（Docker 网络隔离），
# 必须用映射到宿主机的端口。
export REDIS_ADDR=${REDIS_ADDR:-localhost:6379}
export REDIS_PASSWORD=
export REDIS_DB=0

# --- 运行时 ---
export GIN_MODE=debug
export LOG_LEVEL=info
export TZ=Asia/Shanghai
export WEKNORA_SANDBOX_DOCKER_ENABLED=false

# --- 企业版能力校验 ---
# 泄露面防护：企业模式必须关闭 resource_urls=public（leakguard 启动校验）
export WEKNORA_RESOURCE_URLS_PUBLIC=disabled

echo "==> 企业版启动配置"
echo "    二进制:   $BINARY"
echo "    数据库:   ${DB_DRIVER}://${DB_USER}@${DB_HOST}:${DB_PORT}/${DB_NAME}"
echo "    Redis:    ${REDIS_ADDR}"
echo "    GIN_MODE: ${GIN_MODE}"
echo ""

# --- 准备数据库 ---
echo "==> 准备数据库 ${DB_NAME}"
docker exec vp-pg psql -U postgres -tc \
  "SELECT 1 FROM pg_database WHERE datname='${DB_NAME}'" | grep -q 1 \
  || docker exec vp-pg psql -U postgres -c "CREATE DATABASE ${DB_NAME}" >/dev/null
echo "    ✓ 数据库就绪"

# --- 启动 ---
echo ""
echo "==> 启动企业版（Ctrl+C 停止）"
echo "    访问: http://localhost:8080"
echo "    企业 API: http://localhost:8080/api/v1/enterprise/acl/entries"
echo ""
cd "$REPO_ROOT"
exec "$BINARY"
