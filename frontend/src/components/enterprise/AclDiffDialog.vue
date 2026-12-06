<!--
  全量替换（PUT）差异确认对话框。

  覆盖 US-P1-10 / AC-34 —— P0 安全要求。

  背景：PUT /acl 的语义是「未出现在列表中的既有条目将被移除」。
  客户端漏传字段 = 静默删除全部授权。乐观锁只能防并发，防不了单人误操作。

  因此提交前必须：
    1. 展示变更差异（新增 N / 移除 M / 保留 K）
    2. 移除条目需逐条列出（让用户看清会失去什么）
    3. 要求显式确认才提交

  阻断规则（requiresExplicitConfirmation）：
    - 存在移除条目 → 必须确认
    - 命中阻断原因（最后 manage 主体、deny 冲突等）→ 禁止提交
-->
<template>
  <t-dialog
    :visible="visible"
    header="确认权限变更"
    :confirm-btn="{
      content: confirmLabel,
      theme: hasRemovals ? 'danger' : 'primary',
      disabled: !canConfirm,
      loading: submitting,
    }"
    :cancel-btn="{ content: '取消' }"
    :close-on-overlay-click="false"
    @confirm="onConfirm"
    @close="onCancel"
  >
    <div class="acl-diff">
      <!-- 概要 -->
      <p class="acl-diff__summary">
        即将对 <code>{{ resourceLabel }}</code> 应用以下变更：
      </p>

      <ul class="acl-diff__stats">
        <li class="acl-diff__stat acl-diff__stat--add">
          <span aria-hidden="true">＋</span>
          <span>新增 <strong>{{ diff.added.length }}</strong> 条</span>
        </li>
        <li
          class="acl-diff__stat"
          :class="diff.removed.length > 0 ? 'acl-diff__stat--remove' : ''"
        >
          <span aria-hidden="true">－</span>
          <span>移除 <strong>{{ diff.removed.length }}</strong> 条</span>
        </li>
        <li class="acl-diff__stat acl-diff__stat--keep">
          <span aria-hidden="true">＝</span>
          <span>保留 <strong>{{ diff.kept.length }}</strong> 条</span>
        </li>
      </ul>

      <!-- 移除条目：必须逐条列出（这是静默删权的风险点） -->
      <section v-if="diff.removed.length > 0" class="acl-diff__section">
        <h4 class="acl-diff__heading acl-diff__heading--danger">
          将被移除的权限（{{ diff.removed.length }}）
        </h4>
        <p class="acl-diff__warn">
          这些主体将立即失去对应访问权。
        </p>
        <table class="acl-diff__table">
          <caption class="sr-only">将被移除的授权条目</caption>
          <thead>
            <tr>
              <th scope="col">主体</th>
              <th scope="col">动作</th>
              <th scope="col">效果</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in diff.removed" :key="entryIdentity(item)">
              <td>{{ subjectLabel(item) }}</td>
              <td>{{ actionLabel(item.action) }}</td>
              <td>
                <span :class="item.effect === 'deny' ? 'is-deny' : 'is-allow'">
                  {{ item.effect === 'deny' ? '拒绝' : '允许' }}
                </span>
              </td>
            </tr>
          </tbody>
        </table>
      </section>

      <!-- 新增条目 -->
      <section v-if="diff.added.length > 0" class="acl-diff__section">
        <h4 class="acl-diff__heading acl-diff__heading--add">
          将新增的权限（{{ diff.added.length }}）
        </h4>
        <table class="acl-diff__table">
          <caption class="sr-only">将新增的授权条目</caption>
          <thead>
            <tr>
              <th scope="col">主体</th>
              <th scope="col">动作</th>
              <th scope="col">效果</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in diff.added" :key="entryIdentity(item)">
              <td>{{ subjectLabel(item) }}</td>
              <td>{{ actionLabel(item.action) }}</td>
              <td>
                <span :class="item.effect === 'deny' ? 'is-deny' : 'is-allow'">
                  {{ item.effect === 'deny' ? '拒绝' : '允许' }}
                </span>
              </td>
            </tr>
          </tbody>
        </table>
      </section>

      <!-- 阻断原因：禁止提交 -->
      <t-alert
        v-for="reason in diff.blockReasons"
        :key="reason"
        theme="error"
        :message="blockReasonMessage(reason)"
        class="acl-diff__block"
      />

      <!-- 显式确认勾选（有移除时必须勾选） -->
      <label v-if="hasRemovals" class="acl-diff__confirm">
        <t-checkbox v-model="acknowledged" />
        <span>
          我已确认将移除 {{ diff.removed.length }} 条权限，
          相关主体将立即失去访问权。
        </span>
      </label>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { entryIdentity } from '@/utils/enterprise/aclDiff'
import type { AclDiff, AclDiffBlockReason } from '@/utils/enterprise/aclDiff'
import { trackEnterprise } from '@/utils/enterprise/tracking'
import type {
  AclAction,
  AclResourceRef,
  AclSubjectType,
} from '@/api/enterprise/types'

const props = defineProps<{
  visible: boolean
  diff: AclDiff
  resource: AclResourceRef
  submitting?: boolean
}>()

const emit = defineEmits<{
  (e: 'confirm'): void
  (e: 'cancel'): void
}>()

const acknowledged = ref(false)

const resourceLabel = computed(() => `${props.resource.type}:${props.resource.id}`)

const hasRemovals = computed(() => props.diff.removed.length > 0)

/** 有阻断原因时禁止提交。 */
const canConfirm = computed(
  () => props.diff.blockReasons.length === 0 && (!hasRemovals.value || acknowledged.value),
)

const confirmLabel = computed(() => (hasRemovals.value ? '确认移除并保存' : '确认保存'))

function subjectTypeLabel(t: AclSubjectType): string {
  const map: Record<AclSubjectType, string> = {
    user: '用户',
    group: '用户组',
    department: '部门',
    tenant_all: '全员',
  }
  return map[t] ?? t
}

function actionLabel(a: AclAction): string {
  const map: Record<AclAction, string> = {
    view: '查看',
    download: '下载',
    print: '打印',
    edit: '编辑',
    manage: '管理',
    share: '分享',
    retrieve: '检索召回',
  }
  return map[a] ?? a
}

function subjectLabel(item: {
  subject_type: AclSubjectType
  subject_id: string
  subject_name?: string
}): string {
  return `${subjectTypeLabel(item.subject_type)} ${item.subject_name || item.subject_id}`
}

function blockReasonMessage(reason: AclDiffBlockReason): string {
  const map: Record<AclDiffBlockReason, string> = {
    last_manage_protected: '不能移除最后一个「管理」主体，否则该资源将无人可管理。',
    conflicting_effect: '同一主体对同一动作不能同时存在允许与拒绝。',
    tenant_all_deny: '不能对「全员」设置拒绝。',
    prerequisite_not_met: '授予该动作前需先授予「查看」。',
    entry_limit_exceeded: '授权条目数已达上限，请改用用户组。',
  }
  return map[reason] ?? `无法提交：${reason}`
}

function onConfirm(): void {
  if (!canConfirm.value) return
  trackEnterprise('acl_diff_preview', {
    resource_type: props.resource.type,
    added: props.diff.added.length,
    removed: props.diff.removed.length,
    kept: props.diff.kept.length,
    confirmed: true,
  })
  emit('confirm')
}

function onCancel(): void {
  trackEnterprise('acl_diff_preview', {
    resource_type: props.resource.type,
    added: props.diff.added.length,
    removed: props.diff.removed.length,
    kept: props.diff.kept.length,
    confirmed: false,
  })
  emit('cancel')
}

// 每次打开重置勾选状态（避免上次确认残留）
watch(
  () => props.visible,
  (v) => {
    if (v) acknowledged.value = false
  },
)
</script>

<style scoped>
.acl-diff {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.acl-diff__summary {
  margin: 0;
  font-size: 14px;
}

.acl-diff__summary code {
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 13px;
  padding: 1px 4px;
  background: var(--td-bg-color-component, #f3f4f6);
  border-radius: 3px;
}

.acl-diff__stats {
  display: flex;
  gap: 16px;
  margin: 0;
  padding: 0;
  list-style: none;
  font-size: 14px;
}

.acl-diff__stat {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.acl-diff__stat--add {
  color: var(--td-success-color, #059669);
}

.acl-diff__stat--remove {
  color: var(--td-error-color, #dc2626);
  font-weight: 600;
}

.acl-diff__stat--keep {
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diff__section {
  border-top: 1px solid var(--td-component-stroke, #e5e7eb);
  padding-top: 12px;
}

.acl-diff__heading {
  margin: 0 0 8px;
  font-size: 14px;
  font-weight: 600;
}

.acl-diff__heading--danger {
  color: var(--td-error-color, #dc2626);
}

.acl-diff__heading--add {
  color: var(--td-success-color, #059669);
}

.acl-diff__warn {
  margin: 0 0 8px;
  font-size: 13px;
  color: var(--td-error-color, #b91c1c);
}

.acl-diff__table {
  width: 100%;
  border-collapse: collapse;
  font-size: 13px;
}

.acl-diff__table th,
.acl-diff__table td {
  padding: 6px 10px;
  text-align: left;
  border-bottom: 1px solid var(--td-component-stroke, #e5e7eb);
}

.acl-diff__table th {
  font-weight: 600;
  color: var(--td-text-color-secondary, #6b7280);
  font-size: 12px;
}

.is-deny {
  color: var(--td-error-color, #dc2626);
  font-weight: 600;
}

.is-allow {
  color: var(--td-success-color, #059669);
}

.acl-diff__block {
  margin: 0;
}

.acl-diff__confirm {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 12px;
  background: var(--td-error-color-light, #fef2f2);
  border: 1px solid var(--td-error-color, #fca5a5);
  border-radius: 6px;
  font-size: 13px;
  cursor: pointer;
}

.sr-only {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0, 0, 0, 0);
  white-space: nowrap;
  border: 0;
}
</style>
