/**
 * 权限拒绝原因的五分类（US-P2-13 / US-P1-11 / AC-29 补充）。
 *
 * "用户不知道自己为什么看不到"是 ACL 系统最常见的体验问题（RK-10）。
 * 本模块把服务端的结构化判定归一为**恰好五类**，并给出每类的建议动作：
 *
 *   | reason           | 含义             | 建议动作                       |
 *   |------------------|------------------|--------------------------------|
 *   | `no_grant`       | 未授权           | 找管理员申请权限               |
 *   | `inherit_broken` | 继承已断开       | 找管理员申请权限（需重新显式授权）|
 *   | `deny_hit`       | 命中 deny        | **你本来就不该看**（显式拒绝）  |
 *   | `role_cap`       | 角色上限不足     | 找管理员申请权限（需提升角色）  |
 *   | `default_off`    | 默认关闭         | 找管理员申请权限（需显式授权）  |
 *
 * **断开继承与 deny 命中两类必须可辨识**（US-P2-13 明确要求）：
 * 二者的处置路径完全不同——`deny_hit` 是有人刻意拒绝你，联系管理员"申请"是错的；
 * `inherit_broken` 则是配置断链，申请是正确路径。
 */

import type {
  AclAction,
  DecisionTraceStep,
  DiagnoseResponse,
  PermissionDenialReason,
} from '@/api/enterprise/types'
import { isDefaultOffAction } from './aclModel'

/** 五类原因，顺序即展示优先级。 */
export const PERMISSION_DENIAL_REASONS: readonly PermissionDenialReason[] = [
  'no_grant',
  'inherit_broken',
  'deny_hit',
  'role_cap',
  'default_off',
] as const

/** 建议动作取向。 */
export type DenialAdviceKind =
  /** 找管理员申请权限。 */
  | 'request_access'
  /** 你本来就不该看——不要引导用户去申请。 */
  | 'not_supposed_to_see'

/** 每类原因的展示元数据。 */
export interface DenialReasonMeta {
  reason: PermissionDenialReason
  advice: DenialAdviceKind
  /**
   * 视觉标识。**不得仅靠颜色区分**（NFR-27）：
   * 每个 reason 都有独立图标 + 文字标签，色弱用户与读屏软件都能分辨。
   */
  icon: string
  /** 语义色 token，供样式使用；始终与图标/文字同时出现。 */
  tone: 'warning' | 'danger' | 'neutral'
}

/**
 * 五类原因的元数据。
 *
 * `deny_hit` 是唯一 `not_supposed_to_see` 的类别——它表示有人显式拒绝了该主体，
 * 引导"申请权限"会制造无效工单。
 */
export const DENIAL_REASON_META: Readonly<Record<PermissionDenialReason, DenialReasonMeta>> = {
  no_grant: {
    reason: 'no_grant',
    advice: 'request_access',
    icon: 'lock-on',
    tone: 'neutral',
  },
  inherit_broken: {
    reason: 'inherit_broken',
    advice: 'request_access',
    icon: 'link-off',
    tone: 'warning',
  },
  deny_hit: {
    reason: 'deny_hit',
    advice: 'not_supposed_to_see',
    icon: 'close-circle',
    tone: 'danger',
  },
  role_cap: {
    reason: 'role_cap',
    advice: 'request_access',
    icon: 'user-clear',
    tone: 'warning',
  },
  default_off: {
    reason: 'default_off',
    advice: 'request_access',
    icon: 'shield-exclamation',
    tone: 'neutral',
  },
}

/** 判断字符串是否为合法的五类原因之一。 */
export function isDenialReason(value: unknown): value is PermissionDenialReason {
  return (
    typeof value === 'string' &&
    (PERMISSION_DENIAL_REASONS as readonly string[]).includes(value)
  )
}

/**
 * 从诊断响应中解析原因分类。
 *
 * 优先级：
 *   1. 服务端显式给出的 `reason`（权威）。
 *   2. 从 `trace` 中按固定优先级推导——`deny_hit` > `inherit_broken` > `role_cap`
 *      > `default_off` > `no_grant`。
 *   3. 兜底 `no_grant`。
 *
 * 推导而非直接信任 `reason` 的原因：`decision_trace` 是结构化事实，
 * 而 `reason` 字段在部分后端版本可能缺省（DR-14 提到一期 UI 可能后置）。
 */
export function resolveDenialReason(
  response: Pick<DiagnoseResponse, 'effect' | 'reason' | 'trace' | 'role_cap'>,
  action: AclAction,
): PermissionDenialReason | null {
  if (response.effect === 'allow') return null
  if (isDenialReason(response.reason)) return response.reason
  return deriveReasonFromTrace(response.trace ?? [], action, response.role_cap)
}

/**
 * 从决策链路推导原因分类。
 *
 * 判定顺序刻意固定：`deny_hit` 优先于一切——deny 是全局否决，
 * 即使同时存在"继承断开"或"角色上限不足"，真正起作用的仍是 deny。
 *
 * **关键区分**：`result` 里的 `view=deny` 只是**判定结果**，不代表"命中了 deny 条目"。
 * 一次纯粹的"未授权"同样会得到 `deny` 结果。因此 `deny_hit` 只认两类证据：
 *   1. 步骤上结构化的 `reason === 'deny_hit'`；
 *   2. `detail` 文本明确提到 deny **条目** / 显式拒绝。
 * 否则会把最常见的"未授权"误报成"命中 deny"，直接误导用户去申诉（US-P1-11）。
 */
export function deriveReasonFromTrace(
  trace: readonly DecisionTraceStep[],
  action: AclAction,
  roleCap?: string | null,
): PermissionDenialReason {
  // 1. 结构化 reason 优先：后端已经给出判定，不需要猜。
  const structured = trace.map(step => step.reason).filter(isDenialReason)
  for (const reason of PRIORITY) {
    if (structured.includes(reason)) return reason
  }

  // 2. 退到 detail 文本启发式。**不读 `result`**——它只表达结论。
  const detail = trace.map(step => step.detail ?? '').join(' \n ')

  if (DENY_HIT_PATTERN.test(detail)) return 'deny_hit'
  if (INHERIT_BROKEN_PATTERN.test(detail)) return 'inherit_broken'
  if (ROLE_CAP_PATTERN.test(detail)) return 'role_cap'
  if (roleCap && !capCoversAction(roleCap, action)) return 'role_cap'
  if (isDefaultOffAction(action) && DEFAULT_OFF_PATTERN.test(detail)) return 'default_off'

  return 'no_grant'
}

/** 推导优先级：`deny_hit` 是全局否决，必须最先判定。 */
const PRIORITY: readonly PermissionDenialReason[] = [
  'deny_hit',
  'inherit_broken',
  'role_cap',
  'default_off',
  'no_grant',
]

/** 明确指向"命中 deny 条目"的证据，而非仅仅"结果是 deny"。 */
const DENY_HIT_PATTERN =
  /显式\s*deny|deny\s*条目|拒绝条目|命中\s*deny|显式拒绝|\bexplicit\s+deny\b|\bdeny\s+entry\b/i

/** 明确指向"继承链被断开"的证据。 */
const INHERIT_BROKEN_PATTERN =
  /inherit_acl\s*=\s*false|继承已断开|继承中断|停止继承|inherit\w*\s*(broken|off|disabled)/i

/** 明确指向"角色上限不足"的证据。 */
const ROLE_CAP_PATTERN = /角色上限|role.?cap|上限为|超出角色/i

/** 明确指向"默认关闭"的证据。 */
const DEFAULT_OFF_PATTERN = /默认关闭|按默认|default\s*off/i

/**
 * 动作的粗粒度等级，用于比较角色上限是否覆盖所请求动作。
 *
 * 等级仅用于**展示层判断**"角色上限是否可能挡住这个动作"，
 * 不参与任何真实授权决策（授权决策只在后端）。
 */
const ACTION_RANK: Record<AclAction, number> = {
  view: 1,
  retrieve: 1,
  download: 2,
  print: 2,
  edit: 3,
  share: 4,
  manage: 5,
}

/** 判断 `cap`（形如 `edit` / `view`）是否覆盖 `action`。未知 cap 保守视为不覆盖。 */
export function capCoversAction(cap: string, action: AclAction): boolean {
  const capRank = ACTION_RANK[cap as AclAction]
  if (capRank === undefined) return false
  return capRank >= ACTION_RANK[action]
}

/** 取某类原因的展示元数据。未知值兜底为 `no_grant`。 */
export function denialReasonMeta(reason: PermissionDenialReason): DenialReasonMeta {
  return DENIAL_REASON_META[reason] ?? DENIAL_REASON_META.no_grant
}

/**
 * 判断是否应引导用户"申请权限"。
 *
 * `deny_hit` 返回 false：那是显式拒绝，引导申请会制造无效工单，
 * 且暗示"这是配置错误"，与事实相反。
 */
export function shouldSuggestRequestingAccess(reason: PermissionDenialReason): boolean {
  return denialReasonMeta(reason).advice === 'request_access'
}
