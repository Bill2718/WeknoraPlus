/**
 * 企业级 ACL（资源级授权）接口契约。
 *
 * 对接后端 `packages/enterprise` 暴露的 `/api/v1/enterprise/acl/*`。
 * 类型与错误码以《架构实现方案-梁承宇》§3.10 与《企业级权限管理升级方案》8.2 为准。
 *
 * 术语对照：
 *   - subject  授权主体（user / group / department / tenant_all）
 *   - action   动作（view / download / print / edit / manage / share / retrieve）
 *   - effect   效果（allow / deny）。**deny 优先于任何 allow**（BR-01 / FR-04）
 *   - resource 资源引用，形如 `knowledge:k-abc` / `folder:f-2` / `kb:kb-1`
 */

/** 授权主体类型。`department` 目前由 OIDC claim 映射为 group（DR-13）。 */
export type AclSubjectType = 'user' | 'group' | 'department' | 'tenant_all'

/**
 * 动作枚举。
 *
 * 与设计文档 6.3 动作矩阵的差异：额外包含 `retrieve`（检索层授权），
 * 它不作用于单篇文档的读写，而作用于"该文档能否进入检索召回"。
 */
export type AclAction =
  | 'view'
  | 'download'
  | 'print'
  | 'edit'
  | 'manage'
  | 'share'
  | 'retrieve'

/** 授权效果。`deny` 优先于任何 `allow`，且不受 `inherit_acl` 影响（BR-01）。 */
export type AclEffect = 'allow' | 'deny'

/** 资源类型。 */
export type AclResourceType = 'knowledge' | 'folder' | 'kb'

/** 资源引用。`id` 为稳定 ID；文件夹移动后显式条目仍绑定该 ID（BR-02）。 */
export interface AclResourceRef {
  type: AclResourceType
  id: string
}

/** 权限来源。`inherit` 表示来自祖先文件夹的继承链。 */
export type AclGrantSource = 'explicit' | 'inherit' | 'default' | 'role_cap'

/** 一条 ACL 条目（服务端投影）。 */
export interface AclEntry {
  /** 条目稳定 ID（继承来的条目也带 ID，但 `inherited` 为 true）。 */
  id: string
  subject_type: AclSubjectType
  subject_id: string
  /** 主体展示名。后端未返回时前端回退到 `subject_id`。 */
  subject_name?: string
  action: AclAction
  effect: AclEffect
  /** 授权来源。继承条目在界面上必须标注来源（US-P2-01）。 */
  source: AclGrantSource
  /**
   * 继承来源描述，形如 `folder:f-2`。仅 `source === 'inherit'` 时有值。
   * 界面展示为"继承自 folder:f-2"。
   */
  inherited_from?: string | null
  /** 条目过期时间（ISO8601）。`null` / 缺省表示长期有效。 */
  expires_at?: string | null
  created_at?: string
  created_by?: string
}

/** 列表响应。游标分页。 */
export interface ListAclEntriesResponse {
  items: AclEntry[]
  next_cursor?: string | null
  /** 当前资源的 acl_version，用于乐观锁。 */
  acl_version: number
  /** 本资源显式条目总数（不含继承，BR-13）。 */
  explicit_entry_count?: number
  /** 文件夹场景：是否继承父级 ACL。 */
  inherit_acl?: boolean
  /** 文件夹场景：父文件夹引用。 */
  parent_ref?: string | null
}

/** 列表查询参数。 */
export interface ListAclEntriesParams {
  resource_type: AclResourceType
  resource_id: string
  cursor?: string
  limit?: number
}

/** 新增单条授权。 */
export interface CreateAclEntryRequest {
  resource: AclResourceRef
  subject_type: AclSubjectType
  subject_id: string
  action: AclAction
  effect: AclEffect
  expires_at?: string | null
}

export interface CreateAclEntryResponse {
  entry_id: string
  acl_version: number
}

/** 批量授权。 */
export interface BatchAclRequest {
  resource_ids: string[]
  resource_type: AclResourceType
  subject: { subject_type: AclSubjectType; subject_id: string }
  actions: AclAction[]
  effect: AclEffect
}

export interface BatchAclResponse {
  granted: number
  failed: Array<{ resource_id: string; code: string; message?: string }>
  acl_version: number
}

/**
 * 全量替换 ACL。
 *
 * **高危**：`entries` 是全量列表，未出现在列表中的既有条目将被移除（DR-10）。
 * 客户端必须先展示差异并取得显式确认（`confirm_diff=true`）后才可提交（AC-34）。
 *
 * 契约说明：企业 API 清单（§3.10）未列出全量替换端点，此处按 REST 语义取
 * `PUT /acl/entries`（与 GET/POST 同一集合资源）。**待后端确认**，见交付报告。
 */
export interface ReplaceAclRequest {
  resource: AclResourceRef
  expected_acl_version: number
  entries: Array<Omit<AclEntry, 'id' | 'source' | 'inherited_from' | 'created_at' | 'created_by'>>
  /** 显式确认差异。缺省或 false 时服务端不执行任何变更。 */
  confirm_diff: boolean
}

export interface ReplaceAclResponse {
  acl_version: number
  added: number
  removed: number
  kept: number
}

/**
 * 权限诊断的五类原因（US-P2-13 / AC-29 补充）。
 *
 * - `no_grant`        未授权：没有任何 allow 条目命中
 * - `inherit_broken`  继承已断开：祖先链 `inherit_acl=false` 导致继承授权不生效
 * - `deny_hit`        命中 deny：显式 deny 条目命中（deny 优先于 allow）
 * - `role_cap`        角色上限不足：L1 租户角色上限低于所请求动作
 * - `default_off`     默认关闭：download / print / share 未显式授权时默认关闭
 */
export type PermissionDenialReason =
  | 'no_grant'
  | 'inherit_broken'
  | 'deny_hit'
  | 'role_cap'
  | 'default_off'

/** 决策链路中的一步。 */
export interface DecisionTraceStep {
  step: number
  /** `L1` 租户角色上限 / `L2` 资源 ACL / `L3` 属性策略 / `min` 取较小值。 */
  layer: 'L1' | 'L2' | 'L3' | 'min' | string
  /** 形如 `view=allow` / `cap=edit` / `download=deny`。 */
  result: string
  /** 人类可读的判定依据。 */
  detail: string
  /** 该步若是否决，可标注原因分类。 */
  reason?: PermissionDenialReason
}

export interface DiagnoseRequest {
  resource: AclResourceRef
  action: AclAction
  /** 可选：诊断指定主体（管理员视角）。缺省为当前用户。 */
  subject?: { subject_type: AclSubjectType; subject_id: string }
}

export interface DiagnoseResponse {
  /** 最终判定。 */
  effect: AclEffect
  /** 允许时为 `null`。 */
  reason: PermissionDenialReason | null
  trace: DecisionTraceStep[]
  /** L1 角色上限，形如 `edit` / `view`。 */
  role_cap?: string | null
  /** 授权版本围栏（= acl_version）。 */
  version_fence?: number
}

/** 我的权限总览中的一条资源权限。 */
export interface MyPermissionResource {
  resource: AclResourceRef
  acl_version: number
  permissions: Partial<Record<AclAction, AclActionGrant>>
}

export interface AclActionGrant {
  allowed: boolean
  source: AclGrantSource
  /** 继承来源，形如 `folder:f-2`。 */
  from?: string | null
  effect?: AclEffect
  /** 不可用时的原因分类。 */
  reason?: PermissionDenialReason
  /** 服务端给出的原因描述（可能已是本地化文案）。 */
  message?: string
}

export interface MyPermissionsResponse {
  resources: MyPermissionResource[]
  next_cursor?: string | null
}

/** 企业 API 错误码。 */
export type AclErrorCode =
  | 'ACL_INVALID_ACTION'
  | 'ACL_INVALID_SUBJECT_TYPE'
  | 'ACL_FORBIDDEN'
  | 'ACL_PERMISSION_DENIED'
  | 'ACL_ENTRY_LIMIT_EXCEEDED'
  | 'ACL_PREREQUISITE_NOT_MET'
  | 'ACL_VERSION_CONFLICT'
  | 'ACL_LAST_MANAGE_PROTECTED'
  | 'FOLDER_NAME_CONFLICT'
  | 'FOLDER_DEPTH_EXCEEDED'
  | 'FOLDER_DEPTH_LIMIT_EXCEEDED'
  | 'RESOURCE_NOT_FOUND'
  | 'TOKEN_EXPIRED'
  | 'TOKEN_ACL_VERSION_MISMATCH'
  | 'TOKEN_USER_MISMATCH'
  | 'TTL_EXCEEDED'
  | 'MIGRATION_IN_PROGRESS'
  | 'REVISION_CONFLICT'
  | 'INVALID_STATE_TRANSITION'

/** 统一错误形状。`request.ts` 的拦截器会把 HTTP status 提升到 `status` 字段。 */
export interface EnterpriseApiError {
  status?: number
  message?: string
  code?: AclErrorCode | string
  /** 当前条目数（`ACL_ENTRY_LIMIT_EXCEEDED` 时返回，AC-31）。 */
  entry_count?: number
  /** 当前服务端版本（`ACL_VERSION_CONFLICT` 时返回）。 */
  acl_version?: number
  /** `ACL_PREREQUISITE_NOT_MET` 时返回缺失的前置动作。 */
  missing_prerequisite?: AclAction
  details?: unknown
}

/** 资源引用的字符串形式，形如 `knowledge:k-abc`。 */
export function formatResourceRef(ref: AclResourceRef): string {
  return `${ref.type}:${ref.id}`
}

/** 解析 `knowledge:k-abc` 形式的字符串。无法解析时返回 null。 */
export function parseResourceRef(raw: string | null | undefined): AclResourceRef | null {
  if (!raw) return null
  const idx = raw.indexOf(':')
  if (idx <= 0) return null
  const type = raw.slice(0, idx)
  const id = raw.slice(idx + 1)
  if (!id) return null
  if (type !== 'knowledge' && type !== 'folder' && type !== 'kb') return null
  return { type, id }
}
