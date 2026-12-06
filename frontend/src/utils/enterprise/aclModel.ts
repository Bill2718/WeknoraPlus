/**
 * ACL 动作矩阵与默认值（设计文档 6.3 / BR-13 / BR-14 / BR-21）。
 *
 * 本模块是**纯函数**，不含 Vue / 网络依赖，便于单测覆盖。
 * 所有"哪些动作默认关闭""哪些动作需要 view 前置""条目数阈值"都在这里定一处，
 * 界面与校验逻辑共用，避免出现"按钮能点但后端必拒"的死路（#3098 的教训）。
 */

import type { AclAction, AclEffect, AclSubjectType } from '@/api/enterprise/types'

/** 全部动作，顺序即界面展示顺序（由低阶到高阶）。 */
export const ACL_ACTIONS: readonly AclAction[] = [
  'view',
  'retrieve',
  'download',
  'print',
  'edit',
  'share',
  'manage',
] as const

/** 全部主体类型。 */
export const ACL_SUBJECT_TYPES: readonly AclSubjectType[] = [
  'user',
  'group',
  'department',
  'tenant_all',
] as const

/** 全部效果。 */
export const ACL_EFFECTS: readonly AclEffect[] = ['allow', 'deny'] as const

/**
 * 默认关闭的动作：未显式授权即不可用（6.3 关键安全默认值）。
 *
 * `download` / `print` / `share` 三项默认关闭是本次改造的核心安全默认值，
 * 界面必须让用户看得到"这是默认关闭的"，而不是"这里没配所以是灰的"。
 */
export const DEFAULT_OFF_ACTIONS: readonly AclAction[] = ['download', 'print', 'share'] as const

/**
 * 需要 `view` 作为前置的动作（6.3 "依赖前置"列）。
 *
 * 授予这些动作但主体无 `view` 时，后端返回 422 `ACL_PREREQUISITE_NOT_MET`。
 * 界面必须**先**提示补 `view`，而不是让用户撞一次 422。
 */
export const VIEW_PREREQUISITE_ACTIONS: readonly AclAction[] = [
  'download',
  'print',
  'edit',
  'manage',
  'share',
  'retrieve',
] as const

/** 条目数软上限：达到该值即告警（BR-13 / AC-31）。 */
export const ACL_ENTRY_WARN_THRESHOLD = 150

/**
 * 条目数硬上限：第 201 条被硬拒绝（BR-13 / AC-31）。
 *
 * 口径：按资源计；`deny` 计入；`tenant_all` 计入；**继承来的条目不计入**。
 */
export const ACL_ENTRY_HARD_LIMIT = 200

/** 判断动作是否默认关闭。 */
export function isDefaultOffAction(action: AclAction): boolean {
  return DEFAULT_OFF_ACTIONS.includes(action)
}

/** 判断动作是否需要 `view` 前置。 */
export function requiresViewPrerequisite(action: AclAction): boolean {
  return VIEW_PREREQUISITE_ACTIONS.includes(action)
}

/**
 * 新增授权表单的**默认勾选状态**。
 *
 * 只有 `view` 默认勾选：`download` / `print` / `share` 默认关闭是安全默认值，
 * 其余高阶动作必须由用户显式选择。把它们预勾上等于把"默认关闭"偷偷变成"默认开启"。
 */
export function defaultSelectedActions(): AclAction[] {
  return ['view']
}

/**
 * 校验一组待授予动作是否满足 `view` 前置。
 *
 * @param actions 本次要授予的动作
 * @param existingActions 该主体在该资源上**已有**的 allow 动作
 * @returns 缺失 `view` 时返回需要提示的动作列表；满足时返回空数组
 */
export function findMissingViewPrerequisite(
  actions: readonly AclAction[],
  existingActions: readonly AclAction[] = [],
): AclAction[] {
  const needsView = actions.some(requiresViewPrerequisite)
  if (!needsView) return []
  const hasView = actions.includes('view') || existingActions.includes('view')
  return hasView ? [] : actions.filter(requiresViewPrerequisite)
}

/** 条目数阈值状态。 */
export type EntryCountLevel = 'ok' | 'warning' | 'blocked'

/**
 * 计算条目数所处的阈值状态。
 *
 * - `ok`      < 150
 * - `warning` 150 ~ 200（第 150 条起告警）
 * - `blocked` > 200（第 201 条硬拒绝）
 *
 * @param currentCount 当前显式条目数
 * @param addingCount  本次拟新增条数
 */
export function entryCountLevel(currentCount: number, addingCount = 0): EntryCountLevel {
  const projected = currentCount + addingCount
  if (projected > ACL_ENTRY_HARD_LIMIT) return 'blocked'
  if (projected >= ACL_ENTRY_WARN_THRESHOLD) return 'warning'
  return 'ok'
}

/**
 * 是否还允许新增条目。
 *
 * `blocked` 时界面必须禁用新增入口并引导改用用户组（US-P2-06 / BR-13），
 * 而不是让用户提交后吃一个 400。
 */
export function canAddEntry(currentCount: number, addingCount = 1): boolean {
  return entryCountLevel(currentCount, addingCount) !== 'blocked'
}

/**
 * 判断一组条目是否仍保留至少一个 `manage` allow 主体（BR-14）。
 *
 * 任何资源在任何时刻至少保留一个 `manage` 主体，否则资源被锁死。
 * 撤销最后一个 `manage` 会被后端拒绝（`ACL_LAST_MANAGE_PROTECTED`）。
 *
 * `tenant_all` 的 `manage` 同样计入（它是真实可管理的主体）。
 */
export function hasManageSubject(
  entries: ReadonlyArray<{ action: AclAction; effect: AclEffect }>,
): boolean {
  return entries.some(e => e.action === 'manage' && e.effect === 'allow')
}

/**
 * 判断移除若干条目后是否会失去最后一个 `manage` 主体。
 *
 * 按**条数**计算而非按形状过滤：同一资源上完全可以有两个 `manage allow` 主体
 * （例如创建者 + 空间 Admin），移除其中一个不应被判为孤儿化。
 *
 * @param entries  当前全部条目
 * @param removing 本次拟移除的条目
 */
export function wouldOrphanManage(
  entries: ReadonlyArray<{ action: AclAction; effect: AclEffect }>,
  removing: ReadonlyArray<{ action: AclAction; effect: AclEffect }>,
): boolean {
  const currentManage = entries.filter(e => e.action === 'manage' && e.effect === 'allow').length
  const removingManage = removing.filter(e => e.action === 'manage' && e.effect === 'allow').length
  if (removingManage === 0) return false
  return currentManage - removingManage <= 0
}

/**
 * 是否允许对 `tenant_all` 写 `deny`（BR-21）。
 *
 * **禁止**。deny 优先于 allow，对 `tenant_all` 写 deny 会导致全员失权。
 * "除某人外全员可见"应表达为 `tenant_all allow` + 该人 `deny`。
 */
export function isTenantAllDenyForbidden(
  subjectType: AclSubjectType,
  effect: AclEffect,
): boolean {
  return subjectType === 'tenant_all' && effect === 'deny'
}

/**
 * 同主体同动作的 allow / deny 冲突检测（AC-36 / BR-10）。
 *
 * 后端返回 400 明确错误，**不静默取 deny**。界面前置拦截并说明原因。
 *
 * @returns 冲突的 `subjectType:subjectId#action` 列表；无冲突返回空数组
 */
export function findEffectConflicts(
  entries: ReadonlyArray<{
    subject_type: AclSubjectType
    subject_id: string
    action: AclAction
    effect: AclEffect
  }>,
): string[] {
  const seen = new Map<string, AclEffect>()
  const conflicts = new Set<string>()
  for (const entry of entries) {
    const key = `${entry.subject_type}:${entry.subject_id}#${entry.action}`
    const previous = seen.get(key)
    if (previous !== undefined && previous !== entry.effect) {
      conflicts.add(key)
    } else {
      seen.set(key, entry.effect)
    }
  }
  return [...conflicts]
}
