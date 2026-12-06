/**
 * 企业级文件夹接口客户端。
 *
 * 文件夹在二期从"字符串路径"升级为"实体树"（设计文档 6.5）。
 * 继承开关的语义与风险见 {@link patchFolder}。
 */

import { get, post, patch, del } from '@/utils/request'
import type { AclResourceRef } from './types'

const BASE = '/api/v1/enterprise/folders'

export interface EnterpriseFolder {
  id: string
  kb_id: string
  parent_id: string | null
  name: string
  /** 层级深度。服务端上限 20（AC-40）。 */
  depth: number
  /** 是否继承父级 ACL。 */
  inherit_acl: boolean
  acl_version: number
  /** 非权威，仅用于展示（BR-02）。 */
  path_cache?: string
  document_count?: number
  child_count?: number
}

export interface ListFoldersParams {
  kb_id: string
  parent_id?: string | null
  cursor?: string
  limit?: number
}

export interface ListFoldersResponse {
  items: EnterpriseFolder[]
  next_cursor?: string | null
}

export interface CreateFolderRequest {
  kb_id: string
  parent_id?: string | null
  name: string
}

export interface PatchFolderRequest {
  parent_id?: string | null
  name?: string
  /**
   * 继承开关。`false` = 断开继承，所有仅靠继承获得权限的主体立即失权。
   * 断开时服务端返回 `affected_subjects`（US-P2-02 / AC-22）。
   */
  inherit_acl?: boolean
  /**
   * 断开继承时是否复制父级当前生效条目作为起点。
   * `true` = 复制（保留现状）；`false` = 清空（从零开始显式授权）。
   * 仅在 `inherit_acl === false` 时有意义。
   */
  copy_parent_entries?: boolean
  expected_acl_version?: number
}

export interface AffectedSubjects {
  /** 受影响主体数量。 */
  count: number
  /** 可选的分组明细，仅用于展示，不含主体身份列表（避免泄露）。 */
  by_type?: Partial<Record<'user' | 'group' | 'department' | 'tenant_all', number>>
}

export interface PatchFolderResponse {
  folder: EnterpriseFolder
  /** 仅在继承开关变化时返回。 */
  affected_subjects?: AffectedSubjects
  /** 移动导致的继承来源变化影响的主体数量（AC-38）。 */
  inheritance_changed_subjects?: AffectedSubjects
}

export function listFolders(params: ListFoldersParams): Promise<ListFoldersResponse> {
  const query = new URLSearchParams()
  query.set('kb_id', params.kb_id)
  if (params.parent_id != null) query.set('parent_id', params.parent_id)
  if (params.cursor) query.set('cursor', params.cursor)
  if (params.limit != null) query.set('limit', String(params.limit))
  return get(`${BASE}?${query.toString()}`) as unknown as Promise<ListFoldersResponse>
}

export function createFolder(body: CreateFolderRequest): Promise<{ folder: EnterpriseFolder }> {
  return post(BASE, body) as unknown as Promise<{ folder: EnterpriseFolder }>
}

/**
 * 更新文件夹（改名 / 移动 / 继承开关）。
 *
 * **断开继承是高危操作**：会使所有仅靠继承获得权限的主体立即失权。
 * 调用方必须先展示 `affected_subjects.count` 并取得二次确认，再提交（US-P2-02）。
 */
export function patchFolder(id: string, body: PatchFolderRequest): Promise<PatchFolderResponse> {
  return patch(`${BASE}/${encodeURIComponent(id)}`, body) as unknown as Promise<PatchFolderResponse>
}

export function deleteFolder(id: string): Promise<{ success: boolean }> {
  return del(`${BASE}/${encodeURIComponent(id)}`) as unknown as Promise<{ success: boolean }>
}

/** 文件夹的 ACL 资源引用。 */
export function folderRef(folder: Pick<EnterpriseFolder, 'id'>): AclResourceRef {
  return { type: 'folder', id: folder.id }
}
