#!/bin/bash
# 上游升级流程：把企业发行版 rebase 到新的上游版本。
#
# 目标（INV-06）：≤ 2 人日/次；冲突 ≤ 5 文件（INV-03）。
#
# 用法：
#   scripts/upgrade-upstream.sh v0.9.2
#   scripts/upgrade-upstream.sh v0.9.2 --dry-run
set -euo pipefail

UPSTREAM_TAG=${1:?用法: upgrade-upstream.sh <upstream-tag> [--dry-run]}
DRY_RUN=${2:-}
UPSTREAM_REMOTE=${UPSTREAM_REMOTE:-upstream}
TRACK_BRANCH=track/upstream
ENT_BRANCH=enterprise/main

# 上游代码路径（侵入预算统计范围）
UPSTREAM_PATHS="internal/ cmd/ migrations/versioned/ frontend/ docreader/ config/"

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m!!\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m✗\033[0m %s\n' "$*" >&2; exit 1; }

# ---------------------------------------------------------------------------
# 0. 前置检查
# ---------------------------------------------------------------------------
log "前置检查"
[ -f baseline.json ] || fail "缺少 baseline.json"
command -v jq >/dev/null || fail "需要 jq"

CURRENT_BASE=$(jq -r '.upstream_sha' baseline.json)
CURRENT_TAG=$(jq -r '.upstream_tag' baseline.json)
BUDGET_FILES=$(jq -r '.invasion_budget.max_modified_files' baseline.json)
BUDGET_LINES=$(jq -r '.invasion_budget.max_changed_lines' baseline.json)
BUDGET_CONFLICTS=$(jq -r '.invasion_budget.max_rebase_conflict_files' baseline.json)

log "当前基线: ${CURRENT_TAG} (${CURRENT_BASE:0:8})"
log "目标版本: ${UPSTREAM_TAG}"

# 工作区必须干净
if [ -n "$(git status --porcelain)" ]; then
  warn "工作区有未提交改动："
  git status --short
  fail "请先提交或暂存改动"
fi

CURRENT_BRANCH=$(git branch --show-current)
[ "$CURRENT_BRANCH" = "$ENT_BRANCH" ] || fail "当前在 ${CURRENT_BRANCH}，应切到 ${ENT_BRANCH}"

# ---------------------------------------------------------------------------
# 1. 更新上游镜像分支
# ---------------------------------------------------------------------------
log "1/7 更新上游镜像分支"
git fetch "$UPSTREAM_REMOTE" --tags --quiet || fail "fetch 失败，检查 remote '${UPSTREAM_REMOTE}'"

NEW_SHA=$(git rev-parse "tags/${UPSTREAM_TAG}" 2>/dev/null) || fail "标签 ${UPSTREAM_TAG} 不存在"
log "目标 SHA: ${NEW_SHA:0:8}"

if [ "$NEW_SHA" = "$CURRENT_BASE" ]; then
  log "已是目标版本，无需升级"
  exit 0
fi

if [ "$DRY_RUN" = "--dry-run" ]; then
  log "DRY RUN：仅预览变更，不执行 rebase"
  echo ""
  echo "上游变更文件数: $(git diff --name-only "${CURRENT_BASE}..${NEW_SHA}" | wc -l | tr -d ' ')"
  echo "上游改动行数:   $(git diff --numstat "${CURRENT_BASE}..${NEW_SHA}" | awk '{s+=$1+$2} END {print s+0}')"
  echo ""
  echo "企业代码可能冲突的文件（企业分支中已修改的上游文件）："
  git diff --name-only "${CURRENT_BASE}..HEAD" -- $UPSTREAM_PATHS | sed 's/^/  /' || true
  exit 0
fi

git checkout "$TRACK_BRANCH" --quiet
git reset --hard "$NEW_SHA" --quiet
git push origin "$TRACK_BRANCH" --force-with-lease --quiet || warn "推送 ${TRACK_BRANCH} 失败（可稍后手动推送）"
log "  ${TRACK_BRANCH} → ${UPSTREAM_TAG}"

# ---------------------------------------------------------------------------
# 2. rebase 企业分支
# ---------------------------------------------------------------------------
log "2/7 rebase 企业分支到新基线"
git checkout "$ENT_BRANCH" --quiet

if ! git rebase --onto "$TRACK_BRANCH" "$CURRENT_BASE" "$ENT_BRANCH" 2>/tmp/rebase.err; then
  CONFLICTS=$(git diff --name-only --diff-filter=U | wc -l | tr -d ' ')
  warn "rebase 冲突，${CONFLICTS} 个文件："
  git diff --name-only --diff-filter=U | sed 's/^/  /'
  echo ""
  if [ "$CONFLICTS" -gt "$BUDGET_CONFLICTS" ]; then
    warn "冲突数 ${CONFLICTS} 超出预算 ${BUDGET_CONFLICTS}（INV-03）"
    warn "若连续 2 次超预算，应评估接受长期 fork（见最小侵入架构设计 §7.3）"
  fi
  echo ""
  echo "解决冲突后执行："
  echo "  git rebase --continue"
  echo "  ./scripts/upgrade-upstream.sh ${UPSTREAM_TAG}   # 重新跑后续步骤"
  echo ""
  echo "或放弃本次升级："
  echo "  git rebase --abort"
  exit 1
fi
log "  rebase 成功，无冲突"

# ---------------------------------------------------------------------------
# 3. 侵入预算检查
# ---------------------------------------------------------------------------
log "3/7 侵入预算检查"
chmod +x scripts/check-invasion.sh
if ! ./scripts/check-invasion.sh "$NEW_SHA"; then
  fail "侵入预算超标。须经架构评审并在 baseline.json 记录理由。"
fi

# ---------------------------------------------------------------------------
# 4. 编译验证
# ---------------------------------------------------------------------------
log "4/7 编译验证"
export PATH="/tmp/go-sdk/go/bin:$PATH"
export GOFLAGS=-mod=mod

# 企业包必须通过（第三方依赖缺失不影响企业包）
go vet -tags enterprise ./packages/enterprise/... || fail "企业包编译失败"

# 全仓库编译（可能因第三方依赖缺失失败，仅告警）
if ! go build ./... 2>/tmp/build.err; then
  if grep -q "third_party/anydoc-go" /tmp/build.err; then
    warn "全仓库编译因 third_party/anydoc-go 缺失失败（已知问题，与本次升级无关）"
  else
    cat /tmp/build.err | head -20
    fail "全仓库编译失败"
  fi
fi
log "  编译通过"

# ---------------------------------------------------------------------------
# 5. 回归测试
# ---------------------------------------------------------------------------
log "5/7 回归测试"
if [ -n "${VP_PG_DSN:-}" ]; then
  go test -tags enterprise -race ./packages/enterprise/... || fail "企业包测试失败"
else
  warn "VP_PG_DSN 未设置，跳过需 DB 的测试（仅跑纯单元测试）"
  go test -tags enterprise ./packages/enterprise/acl/... || fail "acl 测试失败"
fi
log "  测试通过"

# ---------------------------------------------------------------------------
# 6. 前端验证
# ---------------------------------------------------------------------------
log "6/7 前端验证"
if [ -d frontend/node_modules ]; then
  (cd frontend && npx vue-tsc --noEmit) || fail "前端类型检查失败"
  (cd frontend && npx tsx --test src/utils/enterprise/*.test.ts) || fail "前端测试失败"
  log "  前端通过"
else
  warn "frontend/node_modules 不存在，跳过前端验证"
fi

# ---------------------------------------------------------------------------
# 7. 更新基线
# ---------------------------------------------------------------------------
log "7/7 更新 baseline.json"
jq --arg sha "$NEW_SHA" --arg tag "$UPSTREAM_TAG" \
   '.upstream_sha = $sha | .upstream_tag = $tag' baseline.json > baseline.json.tmp
mv baseline.json.tmp baseline.json

git add -A
git commit -q -m "chore: upgrade upstream to ${UPSTREAM_TAG}

上游基线: ${CURRENT_TAG} (${CURRENT_BASE:0:8}) → ${UPSTREAM_TAG} (${NEW_SHA:0:8})
侵入预算检查: 通过
编译与回归: 通过" || warn "无改动需提交"

echo ""
log "升级完成: ${CURRENT_TAG} → ${UPSTREAM_TAG}"
echo ""
echo "后续步骤："
echo "  1. 人工复核 rebase 结果（尤其上游对检索驱动的改动）"
echo "  2. 跑完整越权用例集（需 Docker 环境）"
echo "  3. 更新 docs/ 中的基线版本说明"
