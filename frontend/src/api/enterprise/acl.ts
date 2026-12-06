/**
 * 企业级 ACL 接口客户端。
 *
 * 路径前缀 `/api/v1/enterprise/acl`，与《架构实现方案-梁承宇》§3.10 的企业 API 清单一致。
 * 统一走 `@/utils/request`（携带 JWT、`X-Tenant-ID`、`X-Request-ID`、401 自动刷新）。
 */

import { get, post, put, del } from '@/utils/request'
import type {
  AclResourceRef,
  BatchAclRequest,
  BatchAclResponse,
  CreateAclEntryRequest,
  CreateAclEntryResponse,
  DiagnoseRequest,
  DiagnoseResponse,
  ListAclEntriesParams,
  ListAclEntriesResponse,
  MyPermissionsResponse,
  ReplaceAclRequest,
  ReplaceAclResponse,
} from './types'

const BASE = '/api/v1/enterprise/acl'

/**
 * 列表查询 ACL 条目。
 *
 * 返回的 `acl_version` 必须被调用方保存：任何写操作都要带 `expected_acl_version`
 * 做乐观锁，否则并发编辑会静默覆盖（US-P1-10）。
 */
export function listAclEntries(params: ListAclEntriesParams): Promise<ListAclEntriesResponse> {
  const query = new URLSearchParams()
  query.set('resource_type', params.resource_type)
  query.set('resource_id', params.resource_id)
  if (params.cursor) query.set('cursor', params.cursor)
  if (params.limit != null) query.set('limit', String(params.limit))
  return get(`${BASE}/entries?${query.toString()}`) as unknown as Promise<ListAclEntriesResponse>
}

/** 新增单条授权。`download`/`print`/`share` 等默认关闭的动作必须显式调用本接口。 */
export function createAclEntry(body: CreateAclEntryRequest): Promise<CreateAclEntryResponse> {
  return post(`${BASE}/entries`, body) as unknown as Promise<CreateAclEntryResponse>
}

/** 删除单条授权。撤销最后一个 `manage` 主体会被拒（`ACL_LAST_MANAGE_PROTECTED`，BR-14）。 */
export function deleteAclEntry(entryId: string): Promise<{ acl_version: number }> {
  return del(`${BASE}/entries/${encodeURIComponent(entryId)}`) as unknown as Promise<{ acl_version: number }>
}

/** 批量授权。任一资源失败时 `failed[]` 给出原因，整体 `granted` 为成功条数。 */
export function batchAcl(body: BatchAclRequest): Promise<BatchAclResponse> {
  return post(`${BASE}/batch`, body) as unknown as Promise<BatchAclResponse>
}

/**
 * 全量替换 ACL。
 *
 * **高危操作**：`entries` 是全量列表，未出现的既有条目将被移除（DR-10）。
 * 调用方必须先向用户展示差异并取得显式确认，再传 `confirm_diff: true`（AC-34）。
 * `expected_acl_version` 与服务端不符时返回 409 `ACL_VERSION_CONFLICT`。
 */
export function replaceAcl(body: ReplaceAclRequest): Promise<ReplaceAclResponse> {
  return put(`${BASE}/entries`, body) as unknown as Promise<ReplaceAclResponse>
}

/** 权限诊断：返回结构化决策链路（`decision_trace`）。 */
export function diagnoseAcl(body: DiagnoseRequest): Promise<DiagnoseResponse> {
  return post(`${BASE}/diagnose`, body) as unknown as Promise<DiagnoseResponse>
}

/** 我的权限总览。只列有权资源，不暴露无权资源的存在（BR-22 / AC-64）。 */
export function listMyPermissions(params?: {
  kb_id?: string
  cursor?: string
  limit?: number
}): Promise<MyPermissionsResponse> {
  const query = new URLSearchParams()
  if (params?.kb_id) query.set('kb_id', params.kb_id)
  if (params?.cursor) query.set('cursor', params.cursor)
  if (params?.limit != null) query.set('limit', String(params.limit))
  const qs = query.toString()
  return get(`${BASE}/my-permissions${qs ? `?${qs}` : ''}`) as unknown as Promise<MyPermissionsResponse>
}

/**
 * 查询当前用户对单个资源的有效权限。
 *
 * 企业 API 清单未单列该端点；一期至少需要 `decision_trace`（DR-14），
 * 因此复用 diagnose 的同一决策源，按资源列出全部动作。
 * **待后端确认**，见交付报告。
 */
export function getResourcePermissions(
  resource: AclResourceRef,
): Promise<{ acl_version: number; permissions: Record<string, unknown>; decision_trace: unknown[] }> {
  const query = new URLSearchParams()
  query.set('resource_type', resource.type)
  query.set('resource_id', resource.id)
  return get(`${BASE}/permissions?${query.toString()}`) as unknown as Promise<{
    acl_version: number
    permissions: Record<string, unknown>
    decision_trace: unknown[]
  }>
}
