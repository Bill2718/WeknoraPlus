/**
 * 企业级安全预览接口客户端。
 *
 * 设计要点（设计文档 6.6 / BR-18 / BR-20）：
 *   - 签发时执行一次完整 `Authorize`，返回的句柄绑定
 *     session + user + doc + version + audience + `authz_watermark`（= acl_version）。
 *   - 页级请求**只校验句柄有效性与当前授权水位**，不重走 `Authorize`。
 *   - `authz_watermark` 变更即失效（撤权实时生效，G-06 ≤ 5 秒）。
 *   - KB 级版本粒度会导致他人句柄连带失效（BR-16），此时前端**自动重新签发**而非报错。
 *
 * 水印口径统一为 PV-03（BR-19）：**工号或受控用户标识 + 时间 + 来源空间**，
 * 不含姓名（SR-06 个人信息最小化）。
 */

import { get, post } from '@/utils/request'
import type { AclResourceRef } from './types'

const BASE = '/api/v1/enterprise/preview'

export interface IssuePreviewTokenRequest {
  resource: AclResourceRef
  /** 有效期（秒）。服务端有上限，超限返回 422 `TTL_EXCEEDED`。 */
  ttl?: number
  /** 目标版本；缺省为当前发布版本。草稿不对员工端可见（BR-06）。 */
  version_id?: string
}

export interface PreviewWatermark {
  /**
   * 水印文本。**不得包含姓名**（BR-19 / SR-06）。
   * 形如 `E10234 · 2026-12-06 00:53 · 空间A`。
   */
  text: string
  /** 受控用户标识（工号或等价受控 ID）。 */
  subject_label: string
  /** 来源空间名。 */
  source_space: string
  /** 渲染时间（ISO8601）。 */
  rendered_at: string
  opacity?: number
}

export interface IssuePreviewTokenResponse {
  /** 会话句柄。页级请求携带它。 */
  token: string
  /** 句柄到期时间（ISO8601）。到期后 401，**不静默续期**（AC-47）。 */
  expires_at: string
  /** 水印 ID，用于审计关联。 */
  watermark_id: string
  /** 签发时的授权水位（= acl_version）。 */
  authz_watermark: number
  watermark?: PreviewWatermark
}

export interface RenderPreviewPageParams {
  token: string
  /** 页码，从 1 开始。 */
  page: number
  /** 渲染产物格式。页图不暴露原件字节（PV-02）。 */
  format?: 'image' | 'text'
}

/**
 * 签发预览会话句柄。
 *
 * 句柄到期或授权水位变更后必须重新调用本接口——重新签发会走完整 `Authorize`，
 * 因此撤权后的重签发会得到 403，而不是继续放行。
 */
export function issuePreviewToken(
  body: IssuePreviewTokenRequest,
): Promise<IssuePreviewTokenResponse> {
  return post(`${BASE}/tokens`, body) as unknown as Promise<IssuePreviewTokenResponse>
}

/**
 * 请求单页渲染产物。
 *
 * 失败时抛出带 `code` 的错误：
 *   - `TOKEN_EXPIRED`               句柄自然到期（AC-47）
 *   - `TOKEN_ACL_VERSION_MISMATCH`  授权水位已变（撤权或 KB 级连带失效，BR-16/BR-18）
 *   - `TOKEN_USER_MISMATCH`         句柄不属于当前用户（不可重签，直接失败）
 *
 * 调用方（`usePreviewSession`）需区分三者：前两者自动重签一次，
 * `TOKEN_USER_MISMATCH` 必须终止并提示。
 */
export async function renderPreviewPage(
  params: RenderPreviewPageParams,
): Promise<Blob> {
  const query = new URLSearchParams()
  query.set('token', params.token)
  query.set('page', String(params.page))
  if (params.format) query.set('format', params.format)
  const response = await get(`${BASE}/render?${query.toString()}`, {
    responseType: 'blob',
  })
  return response as unknown as Blob
}
