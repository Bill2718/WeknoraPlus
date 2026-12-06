<!--
  企业 ACL 权限配置面板。

  覆盖用户故事：US-P1-01（单文档授权）、US-P1-02（可预览不可下载）、
  US-P1-03（显式拒绝）、US-P2-01（文件夹继承）。

  关键业务规则（产品评审确认）：
    - download / print / share 默认关闭，需显式授权
    - deny 优先于 allow（BR-01），且不受 inherit_acl 影响
    - 授予 download 需先有 view（AC-18），否则后端返回 422
    - 条目数软上限 200：150 起告警，201 硬拒绝（AC-31）
    - 撤销最后一个 manage 主体被拒（AC-32 / BR-14）
    - 禁止对 tenant_all 写 deny（BR-21）

  无障碍（NFR-25~28）：
    - 授权状态不靠颜色区分，配文字标签
    - 关键操作键盘可达
    - 对比度 ≥ WCAG AA
-->
<template>
  <div class="acl-panel">
    <!-- 头部：资源标识与版本 -->
    <header class="acl-panel__header">
      <div class="acl-panel__title">
        <h3 id="acl-panel-heading">访问权限</h3>
        <span class="acl-panel__resource">{{ resourceLabel }}</span>
      </div>
      <div class="acl-panel__meta">
        <span class="acl-panel__version" :title="`授权版本 ${aclVersion}，变更后递增`">
          版本 {{ aclVersion }}
        </span>
        <t-button
          theme="default"
          size="small"
          :loading="loading"
          @click="reload"
        >
          刷新
        </t-button>
      </div>
    </header>

    <!-- 条目数告警（AC-31 软上限） -->
    <t-alert
      v-if="entryCountWarning"
      theme="warning"
      :message="entryCountWarning"
      class="acl-panel__alert"
    />

    <!-- 错误提示 -->
    <t-alert
      v-if="errorMessage"
      theme="error"
      :message="errorMessage"
      class="acl-panel__alert"
    />

    <!-- 条目列表 -->
    <section aria-labelledby="acl-panel-heading" class="acl-panel__body">
      <t-loading :loading="loading" size="small">
        <table v-if="entries.length > 0" class="acl-table">
          <caption class="sr-only">
            {{ resourceLabel }} 的授权条目，共 {{ entries.length }} 条
          </caption>
          <thead>
            <tr>
              <th scope="col">主体</th>
              <th scope="col">动作</th>
              <th scope="col">效果</th>
              <th scope="col">来源</th>
              <th scope="col">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="entry in entries" :key="entry.id">
              <td>
                <span class="acl-subject">
                  <span class="acl-subject__type">{{ subjectTypeLabel(entry.subject_type) }}</span>
                  <span class="acl-subject__id">{{ entry.subject_name || entry.subject_id }}</span>
                </span>
              </td>
              <td>
                <span class="acl-action">
                  {{ actionLabel(entry.action) }}
                  <span
                    v-if="isDefaultOffAction(entry.action) && entry.effect === 'allow'"
                    class="acl-badge acl-badge--sensitive"
                  >敏感</span>
                </span>
              </td>
              <td>
                <!-- 效果不靠颜色区分：图标 + 文字（NFR-27） -->
                <span
                  class="acl-effect"
                  :class="entry.effect === 'deny' ? 'acl-effect--deny' : 'acl-effect--allow'"
                >
                  <span aria-hidden="true">{{ entry.effect === 'deny' ? '✕' : '✓' }}</span>
                  <span>{{ entry.effect === 'deny' ? '拒绝' : '允许' }}</span>
                </span>
              </td>
              <td>
                <span v-if="entry.source === 'inherit'" class="acl-source acl-source--inherit">
                  继承自 {{ entry.inherited_from || '上级' }}
                </span>
                <span v-else-if="entry.source === 'default'" class="acl-source acl-source--default">
                  默认
                </span>
                <span v-else class="acl-source acl-source--explicit">
                  显式
                </span>
              </td>
              <td>
                <t-button
                  v-if="entry.source !== 'inherit'"
                  theme="default"
                  size="small"
                  variant="text"
                  :disabled="!canManage"
                  :aria-label="`撤销 ${subjectLabel(entry)} 的 ${actionLabel(entry.action)} 权限`"
                  @click="confirmRevoke(entry)"
                >
                  撤销
                </t-button>
                <span v-else class="acl-source__hint" title="继承条目需在上级修改">
                  上级修改
                </span>
              </td>
            </tr>
          </tbody>
        </table>
        <p v-else class="acl-panel__empty">
          尚未配置授权条目。当前按知识库级权限生效。
        </p>
      </t-loading>
    </section>

    <!-- 新增条目表单 -->
    <section v-if="canManage" class="acl-panel__form" aria-labelledby="acl-add-heading">
      <h4 id="acl-add-heading">新增授权</h4>

      <div class="acl-form">
        <label class="acl-form__field">
          <span>主体类型</span>
          <t-select v-model="draft.subject_type" :options="subjectTypeOptions" />
        </label>

        <label v-if="draft.subject_type !== 'tenant_all'" class="acl-form__field">
          <span>主体</span>
          <t-input
            v-model="draft.subject_id"
            placeholder="用户或用户组 ID"
            :disabled="draft.subject_type === 'tenant_all'"
          />
        </label>

        <label class="acl-form__field">
          <span>动作</span>
          <t-select v-model="draft.action" :options="actionOptions" />
        </label>

        <label class="acl-form__field">
          <span>效果</span>
          <t-select v-model="draft.effect" :options="effectOptions" />
        </label>
      </div>

      <!-- 前置动作提示（AC-18） -->
      <p v-if="prerequisiteHint" class="acl-form__hint acl-form__hint--warn">
        {{ prerequisiteHint }}
      </p>

      <!-- deny 优先提示 -->
      <p v-if="draft.effect === 'deny'" class="acl-form__hint acl-form__hint--deny">
        拒绝优先于任何允许，且不受继承开关影响（即使上级断开继承，此拒绝仍生效）。
      </p>

      <div class="acl-form__actions">
        <t-button
          theme="primary"
          :loading="submitting"
          :disabled="!draftValid"
          @click="submitCreate"
        >
          添加
        </t-button>
      </div>
    </section>

    <p v-else class="acl-panel__readonly">
      你没有该资源的管理权限，无法修改授权配置。
    </p>

    <!-- 撤销确认（防误操作） -->
    <t-dialog
      v-model:visible="revokeDialogVisible"
      header="撤销授权"
      :confirm-btn="{ content: '确认撤销', theme: 'danger' }"
      :cancel-btn="{ content: '取消' }"
      @confirm="executeRevoke"
    >
      <p>
        确定撤销 <strong>{{ pendingRevoke ? subjectLabel(pendingRevoke) : '' }}</strong>
        的 <strong>{{ pendingRevoke ? actionLabel(pendingRevoke.action) : '' }}</strong> 权限？
      </p>
      <p class="acl-dialog__warn">
        撤销后该主体将立即失去对应访问权（≤ 5 秒生效）。
      </p>
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  ACL_ACTIONS,
  ACL_ENTRY_HARD_LIMIT,
  ACL_ENTRY_WARN_THRESHOLD,
  ACL_EFFECTS,
  ACL_SUBJECT_TYPES,
  VIEW_PREREQUISITE_ACTIONS,
  isDefaultOffAction,
} from '@/utils/enterprise/aclModel'
import { describeAclError } from '@/utils/enterprise/aclErrors'
import { trackEnterprise } from '@/utils/enterprise/tracking'
import {
  createAclEntry,
  deleteAclEntry,
  listAclEntries,
} from '@/api/enterprise/acl'
import type {
  AclAction,
  AclEffect,
  AclEntry,
  AclResourceRef,
  AclSubjectType,
} from '@/api/enterprise/types'

const props = defineProps<{
  /** 资源引用（稳定 ID，文件夹移动后仍绑定该 ID）。 */
  resource: AclResourceRef
  /** 资源所属知识库。 */
  kbId: string
  /** 当前用户是否有 manage 权限（由外层判定）。 */
  canManage: boolean
}>()

const emit = defineEmits<{
  /** 授权变更后触发，外层可据此刷新版本围栏。 */
  (e: 'changed', aclVersion: number): void
}>()

const entries = ref<AclEntry[]>([])
const aclVersion = ref(0)
const loading = ref(false)
const submitting = ref(false)
const errorMessage = ref('')

// 撤销确认
const revokeDialogVisible = ref(false)
const pendingRevoke = ref<AclEntry | null>(null)

// 新增表单
const draft = ref<{
  subject_type: AclSubjectType
  subject_id: string
  action: AclAction
  effect: AclEffect
}>({
  subject_type: 'user',
  subject_id: '',
  action: 'view',
  effect: 'allow',
})

// --- 选项 ---

const subjectTypeOptions = ACL_SUBJECT_TYPES.map((t) => ({
  label: subjectTypeLabel(t),
  value: t,
}))

const actionOptions = ACL_ACTIONS.map((a) => ({
  label: actionLabel(a),
  value: a,
}))

const effectOptions = ACL_EFFECTS.map((e) => ({
  label: e === 'deny' ? '拒绝' : '允许',
  value: e,
}))

// --- 计算属性 ---

const resourceLabel = computed(() => `${props.resource.type}:${props.resource.id}`)

/** 条目数告警（AC-31）：150 起告警，200 硬上限。 */
const entryCountWarning = computed(() => {
  const n = entries.value.length
  if (n >= ACL_ENTRY_HARD_LIMIT) {
    return `已达授权条目上限 ${ACL_ENTRY_HARD_LIMIT}，无法继续添加。请改用用户组。`
  }
  if (n >= ACL_ENTRY_WARN_THRESHOLD) {
    return `已有 ${n} 条授权条目，接近上限 ${ACL_ENTRY_HARD_LIMIT}。建议改用用户组以避免条目爆炸。`
  }
  return ''
})

/** 前置动作提示（AC-18）。 */
const prerequisiteHint = computed(() => {
  const needsView = VIEW_PREREQUISITE_ACTIONS.includes(draft.value.action)
  if (!needsView) return ''
  const hasView = entries.value.some(
    (e) =>
      e.subject_type === draft.value.subject_type &&
      e.subject_id === draft.value.subject_id &&
      e.action === 'view' &&
      e.effect === 'allow',
  )
  if (hasView) return ''
  return `授予「${actionLabel(draft.value.action)}」前需先授予「查看」。否则后端会拒绝（422）。`
})

const draftValid = computed(() => {
  if (draft.value.subject_type !== 'tenant_all' && !draft.value.subject_id.trim()) {
    return false
  }
  // BR-21：禁止 tenant_all deny（界面层前置拦截，后端也会校验）
  if (draft.value.subject_type === 'tenant_all' && draft.value.effect === 'deny') {
    return false
  }
  return true
})

// --- 方法 ---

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

function subjectLabel(e: AclEntry): string {
  return `${subjectTypeLabel(e.subject_type)} ${e.subject_name || e.subject_id}`
}

async function reload(): Promise<void> {
  loading.value = true
  errorMessage.value = ''
  try {
    const res = await listAclEntries({
      resource: props.resource,
      kb_id: props.kbId,
    })
    entries.value = res.items ?? []
    aclVersion.value = res.acl_version ?? 0
    trackEnterprise('acl_config_view', {
      resource_type: props.resource.type,
      entry_count: entries.value.length,
    })
  } catch (err) {
    const d = describeAclError(err)
    errorMessage.value = d.message
  } finally {
    loading.value = false
  }
}

async function submitCreate(): Promise<void> {
  if (!draftValid.value) return
  submitting.value = true
  errorMessage.value = ''
  try {
    const res = await createAclEntry({
      resource: props.resource,
      kb_id: props.kbId,
      subject_type: draft.value.subject_type,
      subject_id: draft.value.subject_id,
      action: draft.value.action,
      effect: draft.value.effect,
    })
    aclVersion.value = res.acl_version ?? aclVersion.value
    trackEnterprise('acl_entry_add', {
      resource_type: props.resource.type,
      subject_type: draft.value.subject_type,
      action: draft.value.action,
      effect: draft.value.effect,
    })
    // 重置主体 ID，保留类型与动作（连续添加更顺手）
    draft.value.subject_id = ''
    await reload()
    emit('changed', aclVersion.value)
  } catch (err) {
    const d = describeAclError(err)
    errorMessage.value = d.message
    // 条目超限时后端会拒绝（AC-31）
    if (d.code === 'ACL_ENTRY_LIMIT_EXCEEDED') {
      trackEnterprise('acl_entry_limit_hit', {
        resource_type: props.resource.type,
      })
    }
  } finally {
    submitting.value = false
  }
}

function confirmRevoke(entry: AclEntry): void {
  pendingRevoke.value = entry
  revokeDialogVisible.value = true
}

async function executeRevoke(): Promise<void> {
  const target = pendingRevoke.value
  revokeDialogVisible.value = false
  if (!target) return

  submitting.value = true
  errorMessage.value = ''
  try {
    const res = await deleteAclEntry(target.id, {
      kb_id: props.kbId,
      resource: props.resource,
    })
    aclVersion.value = res.acl_version ?? aclVersion.value
    await reload()
    emit('changed', aclVersion.value)
  } catch (err) {
    const d = describeAclError(err)
    errorMessage.value = d.message
    // 最后一个 manage 主体保护（AC-32）
    if (d.code === 'ACL_LAST_MANAGE_PROTECTED') {
      trackEnterprise('acl_last_manage_blocked', {
        resource_type: props.resource.type,
        resource_id: props.resource.id,
      })
    }
  } finally {
    submitting.value = false
    pendingRevoke.value = null
  }
}

// 资源切换时重新加载
watch(
  () => [props.resource.type, props.resource.id, props.kbId],
  () => {
    void reload()
  },
)

onMounted(() => {
  void reload()
})
</script>

<style scoped>
.acl-panel {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.acl-panel__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.acl-panel__title {
  display: flex;
  align-items: baseline;
  gap: 8px;
}

.acl-panel__title h3 {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
}

.acl-panel__resource {
  color: var(--td-text-color-secondary, #6b7280);
  font-size: 12px;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
}

.acl-panel__meta {
  display: flex;
  align-items: center;
  gap: 8px;
}

.acl-panel__version {
  color: var(--td-text-color-secondary, #6b7280);
  font-size: 12px;
}

.acl-panel__alert {
  margin: 0;
}

.acl-table {
  width: 100%;
  border-collapse: collapse;
  font-size: 14px;
}

.acl-table th,
.acl-table td {
  padding: 8px 12px;
  text-align: left;
  border-bottom: 1px solid var(--td-component-stroke, #e5e7eb);
}

.acl-table th {
  font-weight: 600;
  color: var(--td-text-color-secondary, #6b7280);
  font-size: 12px;
}

.acl-subject {
  display: flex;
  align-items: baseline;
  gap: 6px;
}

.acl-subject__type {
  font-size: 12px;
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--td-bg-color-component, #f3f4f6);
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-badge {
  margin-left: 6px;
  font-size: 11px;
  padding: 1px 5px;
  border-radius: 3px;
}

/* 敏感动作标记：配文字而非仅靠颜色（NFR-27） */
.acl-badge--sensitive {
  background: var(--td-warning-color-light, #fef3c7);
  color: var(--td-warning-color, #92400e);
  border: 1px solid var(--td-warning-color, #f59e0b);
}

.acl-effect {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: 13px;
}

/* allow/deny：图标 + 文字 + 颜色三重区分 */
.acl-effect--allow {
  color: var(--td-success-color, #059669);
}

.acl-effect--deny {
  color: var(--td-error-color, #dc2626);
  font-weight: 600;
}

.acl-source {
  font-size: 12px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-source--inherit {
  font-style: italic;
}

.acl-source__hint {
  font-size: 12px;
  color: var(--td-text-color-placeholder, #9ca3af);
}

.acl-panel__empty {
  padding: 24px 0;
  text-align: center;
  color: var(--td-text-color-secondary, #6b7280);
  font-size: 14px;
}

.acl-panel__form {
  border-top: 1px solid var(--td-component-stroke, #e5e7eb);
  padding-top: 16px;
}

.acl-panel__form h4 {
  margin: 0 0 12px;
  font-size: 14px;
  font-weight: 600;
}

.acl-form {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(160px, 1fr));
  gap: 12px;
}

.acl-form__field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-form__hint {
  margin: 8px 0 0;
  font-size: 12px;
}

.acl-form__hint--warn {
  color: var(--td-warning-color, #92400e);
}

.acl-form__hint--deny {
  color: var(--td-error-color, #b91c1c);
}

.acl-form__actions {
  margin-top: 12px;
}

.acl-panel__readonly {
  font-size: 13px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-dialog__warn {
  font-size: 13px;
  color: var(--td-warning-color, #92400e);
}

/* 读屏专用 */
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
