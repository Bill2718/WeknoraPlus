/**
 * 全量替换 ACL 的差异计算（US-P1-10 / AC-34 / DR-10）。
 *
 * `PUT /acl` 的语义是"**未出现在列表中的既有条目将被移除**"。这是静默删权的高危操作：
 * 客户端漏传一个字段就等于删掉全部授权，而乐观锁只能防并发、防不了单人误操作。
 *
 * 因此提交前必须：
 *   1. 计算差异（新增 N / 移除 M / 保留 K）；
 *   2. 展示给用户；
 *   3. 取得**显式确认**（`confirm_diff=true`）后才提交。
 *
 * 本模块是纯函数，不含 Vue / 网络依赖。
 */

import type { AclAction, AclEffect, AclSubjectType } from '@/api/enterprise/types'
import { findEffectConflicts, hasManageSubject } from './aclModel'

/** 差异计算所需的最小条目形状（服务端条目与待提交条目都满足）。 */
export interface DiffableEntry {
  subject_type: AclSubjectType
  subject_id: string
  action: AclAction
  effect: AclEffect
}

/**
 * 条目身份键。
 *
 * **不含 `effect`**：AC-36 规定同一主体同一动作不可同时存在 allow 与 deny。
 * 因此"同一主体同一动作"是同一条目，effect 翻转表现为"移除旧 + 新增新"。
 */
export function entryIdentity(entry: DiffableEntry): string {
  return `${entry.subject_type}:${entry.subject_id}#${entry.action}`
}

/** 一条差异项。 */
export interface AclDiffItem extends DiffableEntry {
  /** 便于展示的主体名（可选）。 */
  subject_name?: string
}

export interface AclDiff {
  /** 本次新增的条目。 */
  added: AclDiffItem[]
  /** 本次被移除的条目——**这是静默删权的来源，必须高亮**。 */
  removed: AclDiffItem[]
  /** 保持不变的条目。 */
  kept: AclDiffItem[]
  /** 是否存在移除项。无移除时无需二次确认。 */
  hasRemovals: boolean
  /** 提交是否被前端拦截（存在 allow/deny 冲突或会孤儿化 manage）。 */
  blocked: boolean
  /** 拦截原因，供界面展示。 */
  blockReasons: AclDiffBlockReason[]
}

export type AclDiffBlockReason =
  | 'effect_conflict'
  | 'last_manage_removed'
  | 'no_manage_subject'

/**
 * 计算全量替换的差异。
 *
 * @param current 服务端当前条目（**仅显式条目**；继承条目不参与替换）
 * @param next    待提交的完整条目列表
 */
export function computeAclDiff(
  current: readonly AclDiffItem[],
  next: readonly AclDiffItem[],
): AclDiff {
  const currentByKey = new Map<string, AclDiffItem>()
  for (const entry of current) {
    currentByKey.set(entryIdentity(entry), entry)
  }

  const nextByKey = new Map<string, AclDiffItem>()
  for (const entry of next) {
    nextByKey.set(entryIdentity(entry), entry)
  }

  const added: AclDiffItem[] = []
  const removed: AclDiffItem[] = []
  const kept: AclDiffItem[] = []

  for (const [key, entry] of nextByKey) {
    const existing = currentByKey.get(key)
    if (!existing) {
      added.push(entry)
    } else if (existing.effect !== entry.effect) {
      // effect 翻转：语义上是"移除旧授权 + 新增新授权"，两条都要让用户看见。
      removed.push(existing)
      added.push(entry)
    } else {
      kept.push(entry)
    }
  }

  for (const [key, entry] of currentByKey) {
    if (!nextByKey.has(key)) removed.push(entry)
  }

  const blockReasons: AclDiffBlockReason[] = []
  if (findEffectConflicts(next).length > 0) blockReasons.push('effect_conflict')
  if (!hasManageSubject(next)) {
    // 替换后无人可管理：区分"原本就没有"与"本次删掉了最后一个"。
    blockReasons.push(hasManageSubject(current) ? 'last_manage_removed' : 'no_manage_subject')
  }

  return {
    added,
    removed,
    kept,
    hasRemovals: removed.length > 0,
    blocked: blockReasons.length > 0,
    blockReasons,
  }
}

/**
 * 是否需要用户显式确认。
 *
 * 保守口径：只要存在移除项就必须确认——即使只移除一条 deny，
 * 那也可能正是某人的隔离依据（US-P1-03）。
 */
export function requiresExplicitConfirmation(diff: AclDiff): boolean {
  return diff.hasRemovals
}

/** 差异摘要，用于埋点 `acl_diff_preview` 的属性与确认框标题。 */
export function diffSummary(diff: AclDiff): {
  added: number
  removed: number
  kept: number
} {
  return {
    added: diff.added.length,
    removed: diff.removed.length,
    kept: diff.kept.length,
  }
}
