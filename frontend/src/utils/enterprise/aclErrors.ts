/**
 * 企业 API 错误码到界面处置的统一映射。
 *
 * 目的是消灭"点了按钮才知道不行"的死路（#3098 的教训）：
 * 每个错误码都给出**用户能做什么**，而不是只抛一句"操作失败"。
 *
 * 纯函数，不含 Vue / 网络依赖。
 */

import type { AclErrorCode, EnterpriseApiError } from '@/api/enterprise/types'

/** 界面对一个错误的处置方式。 */
export type AclErrorHandling =
  /** 提示补授 `view` 前置，并提供一键补授动作。 */
  | 'prompt_prerequisite'
  /** 条目数超限：禁用新增并引导改用用户组。 */
  | 'entry_limit'
  /** 乐观锁冲突：展示服务端当前版本并引导刷新。 */
  | 'version_conflict'
  /** 最后一个 manage 被保护：解释原因并阻止。 */
  | 'last_manage_protected'
  /** 无权操作：引导联系管理员。 */
  | 'forbidden'
  /** 请求参数非法：修正输入。 */
  | 'invalid_request'
  /** 文件夹重名：换名。 */
  | 'folder_name_conflict'
  /** 文件夹层级过深：换位置。 */
  | 'folder_depth'
  /** 预览句柄失效：自动重签（BR-16 / BR-18）。 */
  | 'reissue_preview_token'
  /** 预览句柄不属于当前用户：不可重签，直接失败。 */
  | 'preview_user_mismatch'
  /** 资源不存在。 */
  | 'not_found'
  /** 其它：展示服务端消息。 */
  | 'generic'

export interface AclErrorDescriptor {
  code: AclErrorCode | string
  handling: AclErrorHandling
  /** i18n key 前缀，界面按 `enterpriseAcl.errors.<key>` 取文案。 */
  messageKey: string
  /** 是否应展示"重试"动作。 */
  retryable: boolean
  /** 建议的埋点事件（可选）。 */
  trackingEvent?: 'acl_last_manage_blocked' | 'preview_session_reissued'
}

const DESCRIPTORS: Record<string, AclErrorDescriptor> = {
  ACL_PREREQUISITE_NOT_MET: {
    code: 'ACL_PREREQUISITE_NOT_MET',
    handling: 'prompt_prerequisite',
    messageKey: 'prerequisiteNotMet',
    retryable: false,
  },
  ACL_ENTRY_LIMIT_EXCEEDED: {
    code: 'ACL_ENTRY_LIMIT_EXCEEDED',
    handling: 'entry_limit',
    messageKey: 'entryLimitExceeded',
    retryable: false,
  },
  ACL_VERSION_CONFLICT: {
    code: 'ACL_VERSION_CONFLICT',
    handling: 'version_conflict',
    messageKey: 'versionConflict',
    retryable: true,
  },
  ACL_LAST_MANAGE_PROTECTED: {
    code: 'ACL_LAST_MANAGE_PROTECTED',
    handling: 'last_manage_protected',
    messageKey: 'lastManageProtected',
    retryable: false,
    trackingEvent: 'acl_last_manage_blocked',
  },
  ACL_FORBIDDEN: {
    code: 'ACL_FORBIDDEN',
    handling: 'forbidden',
    messageKey: 'forbidden',
    retryable: false,
  },
  ACL_PERMISSION_DENIED: {
    code: 'ACL_PERMISSION_DENIED',
    handling: 'forbidden',
    messageKey: 'forbidden',
    retryable: false,
  },
  ACL_INVALID_ACTION: {
    code: 'ACL_INVALID_ACTION',
    handling: 'invalid_request',
    messageKey: 'invalidAction',
    retryable: false,
  },
  ACL_INVALID_SUBJECT_TYPE: {
    code: 'ACL_INVALID_SUBJECT_TYPE',
    handling: 'invalid_request',
    messageKey: 'invalidSubjectType',
    retryable: false,
  },
  FOLDER_NAME_CONFLICT: {
    code: 'FOLDER_NAME_CONFLICT',
    handling: 'folder_name_conflict',
    messageKey: 'folderNameConflict',
    retryable: false,
  },
  FOLDER_DEPTH_EXCEEDED: {
    code: 'FOLDER_DEPTH_EXCEEDED',
    handling: 'folder_depth',
    messageKey: 'folderDepthExceeded',
    retryable: false,
  },
  FOLDER_DEPTH_LIMIT_EXCEEDED: {
    code: 'FOLDER_DEPTH_LIMIT_EXCEEDED',
    handling: 'folder_depth',
    messageKey: 'folderDepthExceeded',
    retryable: false,
  },
  RESOURCE_NOT_FOUND: {
    code: 'RESOURCE_NOT_FOUND',
    handling: 'not_found',
    messageKey: 'resourceNotFound',
    retryable: false,
  },
  TOKEN_EXPIRED: {
    code: 'TOKEN_EXPIRED',
    handling: 'reissue_preview_token',
    messageKey: 'previewExpired',
    retryable: true,
    trackingEvent: 'preview_session_reissued',
  },
  TOKEN_ACL_VERSION_MISMATCH: {
    code: 'TOKEN_ACL_VERSION_MISMATCH',
    handling: 'reissue_preview_token',
    messageKey: 'previewAuthzChanged',
    retryable: true,
    trackingEvent: 'preview_session_reissued',
  },
  TOKEN_USER_MISMATCH: {
    code: 'TOKEN_USER_MISMATCH',
    handling: 'preview_user_mismatch',
    messageKey: 'previewUserMismatch',
    retryable: false,
  },
  TTL_EXCEEDED: {
    code: 'TTL_EXCEEDED',
    handling: 'invalid_request',
    messageKey: 'ttlExceeded',
    retryable: false,
  },
}

/**
 * 从 `request.ts` 抛出的错误对象中提取企业错误码。
 *
 * 后端错误体形状为 `{ success:false, error:{ code, message, details } }`，
 * 拦截器会把 `data` 展开到顶层，所以 `code` 可能在 `error.code` 或 `error.error.code`。
 */
export function extractErrorCode(error: unknown): string | null {
  if (!error || typeof error !== 'object') return null
  const err = error as EnterpriseApiError & { error?: { code?: string } }
  if (typeof err.code === 'string' && err.code) return err.code
  if (typeof err.error?.code === 'string' && err.error.code) return err.error.code
  return null
}

/** 取错误描述符。未知错误码返回 `generic`。 */
export function describeAclError(error: unknown): AclErrorDescriptor {
  const code = extractErrorCode(error)
  if (code && DESCRIPTORS[code]) return DESCRIPTORS[code]
  return {
    code: code ?? 'UNKNOWN',
    handling: 'generic',
    messageKey: 'generic',
    retryable: true,
  }
}

/**
 * 判断错误是否表示"预览句柄可自动重签"。
 *
 * 仅 `TOKEN_EXPIRED` 与 `TOKEN_ACL_VERSION_MISMATCH` 可重签；
 * `TOKEN_USER_MISMATCH` **不可**——重签会掩盖句柄被串用的异常。
 */
export function isReissuablePreviewError(error: unknown): boolean {
  return describeAclError(error).handling === 'reissue_preview_token'
}

/** 从错误对象中读取服务端返回的当前 `acl_version`（`ACL_VERSION_CONFLICT` 时）。 */
export function extractServerAclVersion(error: unknown): number | null {
  if (!error || typeof error !== 'object') return null
  const err = error as EnterpriseApiError & { error?: { details?: { acl_version?: number } } }
  const candidates = [err.acl_version, err.error?.details?.acl_version]
  for (const candidate of candidates) {
    if (typeof candidate === 'number' && Number.isFinite(candidate)) return candidate
  }
  return null
}

/** 从错误对象中读取服务端返回的当前条目数（`ACL_ENTRY_LIMIT_EXCEEDED` 时）。 */
export function extractEntryCount(error: unknown): number | null {
  if (!error || typeof error !== 'object') return null
  const err = error as EnterpriseApiError & { error?: { details?: { entry_count?: number } } }
  const candidates = [err.entry_count, err.error?.details?.entry_count]
  for (const candidate of candidates) {
    if (typeof candidate === 'number' && Number.isFinite(candidate)) return candidate
  }
  return null
}
