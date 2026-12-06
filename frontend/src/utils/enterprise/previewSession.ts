/**
 * 预览会话句柄的重签发决策（US-P2-07 / US-P2-08 / BR-16 / BR-18 / AC-49）。
 *
 * 语义：
 *   - 句柄绑定 session + user + doc + version + audience + `authz_watermark`。
 *   - 页级请求**只校验句柄与授权水位**，不重走完整 `Authorize`。
 *   - `authz_watermark` 变更即失效。KB 级版本粒度下，**他人**撤权也会连带
 *     使本用户句柄失效（BR-16 爆炸半径）。
 *   - 失效时前端**自动重新签发**而非报错——否则用户会为别人的权限变更买单。
 *   - 重新签发会走完整 `Authorize`，因此真正的撤权会在重签时得到 403。
 *
 * 本模块只做**决策**，不含网络调用，便于单测覆盖三种 401 的分流。
 */

import { describeAclError, extractErrorCode } from './aclErrors'

/** 重签发原因，用于埋点 `preview_session_reissued.reason`。 */
export type ReissueReason = 'acl_version_changed' | 'expired'

/** 对一次页级请求失败的处置。 */
export type PreviewFailureAction =
  /** 自动重签一次并重试该页。 */
  | 'reissue'
  /** 句柄自然到期：不静默续期，提示用户刷新（AC-47）。 */
  | 'prompt_refresh'
  /** 句柄不属于当前用户：终止，不可重签。 */
  | 'abort'
  /** 其它错误：透出。 */
  | 'surface'

export interface PreviewFailureDecision {
  action: PreviewFailureAction
  reason?: ReissueReason
  /** 面向用户的 i18n key（`enterpriseAcl.preview.<key>`）。 */
  messageKey: string
}

/**
 * 决定一次页级请求失败后怎么办。
 *
 * @param error   `renderPreviewPage` 抛出的错误
 * @param retried 本次会话是否已经重签过（防止无限重签）
 */
export function decidePreviewFailure(error: unknown, retried: boolean): PreviewFailureDecision {
  const code = extractErrorCode(error)

  if (code === 'TOKEN_ACL_VERSION_MISMATCH') {
    if (retried) {
      // 已经重签过一次仍不匹配：水位在持续抖动，不能再自动重试。
      return { action: 'prompt_refresh', messageKey: 'authzChangedRepeated' }
    }
    return { action: 'reissue', reason: 'acl_version_changed', messageKey: 'authzChanged' }
  }

  if (code === 'TOKEN_EXPIRED') {
    // AC-47：句柄到期**不静默续期**，提示"预览已过期，请刷新"。
    return { action: 'prompt_refresh', reason: 'expired', messageKey: 'expired' }
  }

  if (code === 'TOKEN_USER_MISMATCH') {
    return { action: 'abort', messageKey: 'userMismatch' }
  }

  const descriptor = describeAclError(error)
  if (descriptor.handling === 'forbidden') {
    // 撤权后的重签会走完整 Authorize，得到 403——这是正确结果，不是"失效"。
    return { action: 'surface', messageKey: 'forbidden' }
  }
  return { action: 'surface', messageKey: 'generic' }
}

/**
 * 句柄是否即将到期（用于在到期前主动提示，而不是让用户读到一半被中断）。
 *
 * @param expiresAt ISO8601 到期时间
 * @param now       当前时间（毫秒），便于测试注入
 * @param thresholdMs 提前提示窗口，默认 2 分钟
 */
export function isHandleExpiring(
  expiresAt: string | null | undefined,
  now: number = Date.now(),
  thresholdMs = 2 * 60 * 1000,
): boolean {
  if (!expiresAt) return false
  const ts = Date.parse(expiresAt)
  if (!Number.isFinite(ts)) return false
  return ts - now <= thresholdMs
}

/** 句柄是否已过期。 */
export function isHandleExpired(
  expiresAt: string | null | undefined,
  now: number = Date.now(),
): boolean {
  if (!expiresAt) return false
  const ts = Date.parse(expiresAt)
  if (!Number.isFinite(ts)) return false
  return ts <= now
}
