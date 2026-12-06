<!--
  403 拒绝原因提示。

  覆盖 US-P1-11：用户遇到 403 时想要知道具体原因，
  以便判断是找管理员申请权限还是本来就不该看。

  关键：区分「配置错误（该有权限）」与「本就不该看」，
  避免用户反复申诉本不该有的权限（降低 M-02 误拦申诉率）。

  安全约束：只展示原因分类与建议，不暴露资源是否存在
  （隐匿资源原则——无权与不存在返回相同状态）。
-->
<template>
  <div v-if="reason" class="denied-hint" role="alert">
    <div class="denied-hint__head">
      <span class="denied-hint__icon" aria-hidden="true">!</span>
      <strong class="denied-hint__title">{{ meta.title }}</strong>
    </div>

    <p class="denied-hint__explanation">{{ meta.explanation }}</p>

    <p v-if="meta.advice" class="denied-hint__advice">
      <strong>建议：</strong>{{ meta.advice }}
    </p>

    <div class="denied-hint__actions">
      <t-button
        v-if="showDiagnose"
        theme="default"
        size="small"
        @click="emit('diagnose')"
      >
        查看详细诊断
      </t-button>
      <t-button
        v-if="showRequest"
        theme="primary"
        size="small"
        @click="emit('request-access')"
      >
        申请权限
      </t-button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'
import {
  DENIAL_REASON_META,
  isDenialReason,
  resolveDenialReason,
} from '@/utils/enterprise/permissionReason'
import { trackEnterprise } from '@/utils/enterprise/tracking'
import type { AclAction } from '@/api/enterprise/types'

const props = withDefaults(
  defineProps<{
    /** 后端返回的 reason_code；为空时从 error 推导。 */
    reasonCode?: string | null
    /** 原始错误对象（用于回退推导）。 */
    error?: unknown
    /** 请求的动作（用于角色上限比较）。 */
    action?: AclAction
    /** 是否展示「查看详细诊断」入口。 */
    showDiagnose?: boolean
    /** 是否展示「申请权限」入口。 */
    showRequest?: boolean
  }>(),
  {
    reasonCode: null,
    showDiagnose: true,
    showRequest: false,
  },
)

const emit = defineEmits<{
  (e: 'diagnose'): void
  (e: 'request-access'): void
}>()

const reason = computed(() => {
  if (props.reasonCode && isDenialReason(props.reasonCode)) {
    return props.reasonCode
  }
  if (props.error !== undefined) {
    return resolveDenialReason(props.error)
  }
  return null
})

const meta = computed(() =>
  reason.value ? DENIAL_REASON_META[reason.value] : null,
)

/** 埋点：用户看到的拒绝原因分类（支撑 M-02 误拦申诉率分析）。 */
function trackOnce(): void {
  if (!reason.value) return
  trackEnterprise('permission_denied_reason', {
    reason: reason.value,
    action: props.action,
  })
}

// reason 变化时埋点（仅在有值时）
watch(
  () => reason.value,
  (r) => {
    if (r) trackOnce()
  },
  { immediate: true },
)
</script>

<style scoped>
.denied-hint {
  padding: 12px 16px;
  border-radius: 6px;
  border: 1px solid var(--td-error-color, #fca5a5);
  background: var(--td-error-color-light, #fef2f2);
}

.denied-hint__head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.denied-hint__icon {
  width: 20px;
  height: 20px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 50%;
  background: var(--td-error-color, #dc2626);
  color: #fff;
  font-size: 13px;
  font-weight: 700;
}

.denied-hint__title {
  font-size: 14px;
  color: var(--td-error-color, #991b1b);
}

.denied-hint__explanation {
  margin: 8px 0 0;
  font-size: 13px;
  line-height: 1.6;
  color: var(--td-text-color-primary, #1f2937);
}

.denied-hint__advice {
  margin: 8px 0 0;
  font-size: 13px;
  color: var(--td-text-color-secondary, #6b7280);
}

.denied-hint__actions {
  display: flex;
  gap: 8px;
  margin-top: 12px;
}
</style>
