/**
 * 企业权限管理前端埋点（设计文档 12.3 + 产品侧补充）。
 *
 * 仓库当前没有统一的埋点 SDK，因此本模块提供**可插拔的发射器**：
 *   - 默认通过 `window` 上的 CustomEvent 广播（`weknora:enterprise-track`），
 *     宿主可挂监听器转发到自己的分析后端；
 *   - 若宿主注入了 `window.__WEKNORA_TRACK__`，则同时直接调用它。
 *
 * 埋点**不得**携带文档正文、完整提问、令牌或姓名（SR-04 / SR-06）。
 */

import type { AclResourceType, PermissionDenialReason } from '@/api/enterprise/types'

export const ENTERPRISE_TRACK_EVENT = 'weknora:enterprise-track'

/** 埋点事件名。 */
export type EnterpriseTrackEvent =
  | 'acl_config_view'
  | 'acl_entry_add'
  | 'acl_inherit_toggle'
  | 'permission_diagnose'
  | 'permission_denied_view'
  | 'acl_diff_preview'
  | 'acl_last_manage_blocked'
  | 'preview_session_reissued'
  | 'permission_denied_reason'

/** 各事件的属性形状。 */
export interface EnterpriseTrackPayloads {
  acl_config_view: { resource_type: AclResourceType; resource_id: string; entry_count: number }
  acl_entry_add: { subject_type: string; action: string; effect: string }
  acl_inherit_toggle: { folder_id: string; inherit_acl: boolean; affected_count: number }
  permission_diagnose: { resource_type: AclResourceType; result: 'allow' | 'deny' }
  permission_denied_view: { resource_type: AclResourceType; action: string; reason: string }
  acl_diff_preview: {
    resource_type: AclResourceType
    added: number
    removed: number
    kept: number
    confirmed: boolean
  }
  acl_last_manage_blocked: { resource_type: AclResourceType; resource_id: string }
  preview_session_reissued: {
    reason: 'acl_version_changed' | 'expired'
    elapsed_ms: number
  }
  permission_denied_reason: { reason: PermissionDenialReason }
}

export interface EnterpriseTrackRecord<E extends EnterpriseTrackEvent = EnterpriseTrackEvent> {
  event: E
  payload: EnterpriseTrackPayloads[E]
  /** 客户端时间戳（毫秒）。 */
  ts: number
}

type TrackSink = (record: EnterpriseTrackRecord) => void

declare global {
  interface Window {
    __WEKNORA_TRACK__?: TrackSink
  }
}

/** 供测试与宿主替换的发射器。 */
let sink: TrackSink | null = null

/** 注册自定义发射器（测试或宿主集成用）。传 `null` 恢复默认。 */
export function setEnterpriseTrackSink(next: TrackSink | null): void {
  sink = next
}

/**
 * 发射一条埋点。
 *
 * 任何异常都被吞掉——埋点失败绝不能影响权限配置主流程。
 */
export function trackEnterprise<E extends EnterpriseTrackEvent>(
  event: E,
  payload: EnterpriseTrackPayloads[E],
): void {
  const record: EnterpriseTrackRecord<E> = { event, payload, ts: Date.now() }
  try {
    if (sink) {
      sink(record as EnterpriseTrackRecord)
      return
    }
    if (typeof window === 'undefined') return
    if (typeof window.__WEKNORA_TRACK__ === 'function') {
      window.__WEKNORA_TRACK__(record as EnterpriseTrackRecord)
      return
    }
    if (typeof CustomEvent === 'function') {
      window.dispatchEvent(new CustomEvent(ENTERPRISE_TRACK_EVENT, { detail: record }))
    }
  } catch {
    // 埋点失败不影响主流程。
  }
}
