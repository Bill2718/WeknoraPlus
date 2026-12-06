<!--
  继承断开影响面确认。

  覆盖 US-P2-02 / AC-22。

  背景：设置 inherit_acl = false 会使所有「仅靠继承获得权限」的主体
  立即失权。这是唯一会造成大面积失权的操作，必须带影响面展示与二次确认。

  关键业务规则：
    - copy_parent_entries = true：复制父级当前生效条目作为起点
    - copy_parent_entries = false：清空，子资源须重新显式授权
    - deny 不受继承中断影响（BR-01）—— 父级 deny 仍然生效

  安全提示：断开继承不等于绕过父级拒绝。
-->
<template>
  <t-dialog
    :visible="visible"
    header="断开权限继承"
    :confirm-btn="{
      content: confirmLabel,
      theme: 'danger',
      disabled: !canConfirm,
      loading: submitting,
    }"
    :cancel-btn="{ content: '取消' }"
    :close-on-overlay-click="false"
    @confirm="onConfirm"
    @close="emit('cancel')"
  >
    <div class="inherit-break">
      <!-- 影响面 -->
      <div class="inherit-break__impact">
        <span class="inherit-break__impact-num">{{ affectedSubjectCount }}</span>
        <div class="inherit-break__impact-body">
          <strong>个主体将失去访问权</strong>
          <span class="inherit-break__impact-note">
            这些主体当前仅靠继承获得权限，断开后立即失效（≤ 5 秒）。
          </span>
        </div>
      </div>

      <!-- deny 仍然生效的安全说明 -->
      <t-alert
        theme="info"
        message="父级的「拒绝」条目不受影响，仍会生效。断开继承不能绕过上级拒绝。"
        class="inherit-break__note"
      />

      <!-- 复制选项 -->
      <fieldset class="inherit-break__options">
        <legend>断开后的处理方式</legend>

        <label class="inherit-break__option">
          <t-radio v-model="copyMode" value="copy" />
          <div class="inherit-break__option-body">
            <strong>复制父级条目作为起点</strong>
            <span>保留当前生效的权限，后续可逐条调整。适合目录整理场景。</span>
          </div>
        </label>

        <label class="inherit-break__option">
          <t-radio v-model="copyMode" value="clear" />
          <div class="inherit-break__option-body">
            <strong>清空，须重新显式授权</strong>
            <span>子资源从零开始配置权限。适合需要严格隔离的场景。</span>
          </div>
        </label>
      </fieldset>

      <!-- 二次确认 -->
      <label v-if="affectedSubjectCount > 0" class="inherit-break__ack">
        <t-checkbox v-model="acknowledged" />
        <span>
          我已确认 <strong>{{ affectedSubjectCount }}</strong> 个主体将立即失去访问权。
        </span>
      </label>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { trackEnterprise } from '@/utils/enterprise/tracking'

const props = defineProps<{
  visible: boolean
  /** 受影响主体数（由后端 SetInheritACL 的 affected 返回或预估）。 */
  affectedSubjectCount: number
  /** 资源引用，用于埋点。 */
  resourceId?: string
  submitting?: boolean
}>()

const emit = defineEmits<{
  (e: 'confirm', copyParentEntries: boolean): void
  (e: 'cancel'): void
}>()

const copyMode = ref<'copy' | 'clear'>('copy')
const acknowledged = ref(false)

const canConfirm = computed(
  () => props.affectedSubjectCount === 0 || acknowledged.value,
)

const confirmLabel = computed(() =>
  props.affectedSubjectCount > 0
    ? `确认断开（影响 ${props.affectedSubjectCount} 个主体）`
    : '确认断开',
)

function onConfirm(): void {
  if (!canConfirm.value) return
  trackEnterprise('acl_inherit_toggle', {
    resource_id: props.resourceId,
    enabled: false,
    copy_parent_entries: copyMode.value === 'copy',
    affected_subject_count: props.affectedSubjectCount,
  })
  emit('confirm', copyMode.value === 'copy')
}

// 每次打开重置状态
watch(
  () => props.visible,
  (v) => {
    if (v) {
      acknowledged.value = false
      copyMode.value = 'copy'
    }
  },
)
</script>

<style scoped>
.inherit-break {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.inherit-break__impact {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px 16px;
  border-radius: 6px;
  background: var(--td-error-color-light, #fef2f2);
  border: 1px solid var(--td-error-color, #fca5a5);
}

.inherit-break__impact-num {
  font-size: 28px;
  font-weight: 700;
  color: var(--td-error-color, #dc2626);
  font-variant-numeric: tabular-nums;
}

.inherit-break__impact-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 14px;
}

.inherit-break__impact-note {
  font-size: 12px;
  color: var(--td-text-color-secondary, #6b7280);
}

.inherit-break__note {
  margin: 0;
}

.inherit-break__options {
  margin: 0;
  padding: 12px;
  border: 1px solid var(--td-component-stroke, #e5e7eb);
  border-radius: 6px;
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.inherit-break__options legend {
  padding: 0 6px;
  font-size: 13px;
  font-weight: 600;
  color: var(--td-text-color-secondary, #6b7280);
}

.inherit-break__option {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  cursor: pointer;
}

.inherit-break__option-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 13px;
}

.inherit-break__option-body span {
  color: var(--td-text-color-secondary, #6b7280);
  font-size: 12px;
}

.inherit-break__ack {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 12px;
  background: var(--td-warning-color-light, #fffbeb);
  border: 1px solid var(--td-warning-color, #f59e0b);
  border-radius: 6px;
  font-size: 13px;
  cursor: pointer;
}
</style>
