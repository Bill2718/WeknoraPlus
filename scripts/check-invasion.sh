#!/bin/bash
# 侵入预算检查：确保企业改动不超出最小侵入承诺
# 用法：scripts/check-invasion.sh [base_ref]
set -euo pipefail

BASE=${1:-upstream-v0.9.1-baseline}
BUDGET_FILES=$(jq -r '.invasion_budget.max_modified_files' baseline.json)
BUDGET_LINES=$(jq -r '.invasion_budget.max_changed_lines' baseline.json)
MIN_RATIO=$(jq -r '.invasion_budget.min_enterprise_ratio' baseline.json)

# 上游代码范围：internal/ cmd/ migrations/versioned/ frontend/ docreader/ config/
UPSTREAM_PATHS="internal/ cmd/ migrations/versioned/ frontend/ docreader/ config/"

# 关键口径：只统计「上游基线中已存在的文件被改动」。
# 新增文件（上游基线中不存在）不构成侵入 —— 它们不产生 rebase 冲突。
# git diff --diff-filter=M 正是这个语义：仅 Modified，排除 Added/Deleted/Renamed。
MODIFIED=$(git diff --name-only --diff-filter=M "$BASE"..HEAD -- $UPSTREAM_PATHS 2>/dev/null | wc -l | tr -d ' ')
LINES=$(git diff --numstat --diff-filter=M "$BASE"..HEAD -- $UPSTREAM_PATHS 2>/dev/null | awk '{s+=$1+$2} END {print s+0}')

# 企业新增代码：上游路径下新增的文件 + packages/enterprise/ + migrations/enterprise/
ENT_ADDED=$(git diff --numstat --diff-filter=A "$BASE"..HEAD -- $UPSTREAM_PATHS 2>/dev/null | awk '{s+=$1} END {print s+0}')
ENT_LINES=$((ENT_ADDED + $(git diff --numstat "$BASE"..HEAD -- packages/enterprise/ migrations/enterprise/ 2>/dev/null | awk '{s+=$1+$2} END {print s+0}')))

TOTAL=$((LINES + ENT_LINES))
if [ "$TOTAL" -eq 0 ]; then RATIO="1.000"; else
  RATIO=$(awk -v e="$ENT_LINES" -v t="$TOTAL" 'BEGIN {printf "%.3f", e/t}')
fi

echo "┌─────────────────────────────────────────┐"
echo "│ 侵入预算检查 (base: $BASE)"
echo "├─────────────────────────────────────────┤"
printf "│ 上游文件修改: %-4s / %-4s          %s\n" "$MODIFIED" "$BUDGET_FILES" \
  "$([ "$MODIFIED" -le "$BUDGET_FILES" ] && echo '✅' || echo '❌ 超预算')"
printf "│ 上游代码改动: %-4s / %-4s 行       %s\n" "$LINES" "$BUDGET_LINES" \
  "$([ "$LINES" -le "$BUDGET_LINES" ] && echo '✅' || echo '❌ 超预算')"
printf "│ 企业代码占比: %-6s (目标 ≥ %s)    %s\n" "$RATIO" "$MIN_RATIO" \
  "$(awk -v r="$RATIO" -v m="$MIN_RATIO" 'BEGIN {exit !(r>=m)}' && echo '✅' || echo '❌ 低于目标')"
echo "└─────────────────────────────────────────┘"

if [ "$MODIFIED" -gt "$BUDGET_FILES" ] || [ "$LINES" -gt "$BUDGET_LINES" ]; then
  echo ""
  echo "❌ 超出侵入预算。修改的上游文件："
  git diff --name-only --diff-filter=M "$BASE"..HEAD -- $UPSTREAM_PATHS 2>/dev/null | sed 's/^/   /'
  echo ""
  echo "若确需超出，须经架构评审并在 baseline.json 记录理由。"
  exit 1
fi
if ! awk -v r="$RATIO" -v m="$MIN_RATIO" 'BEGIN {exit !(r>=m)}'; then
  echo "❌ 企业代码占比低于目标。"
  exit 1
fi
echo "✅ 侵入预算检查通过"
