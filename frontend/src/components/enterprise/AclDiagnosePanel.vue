<!--
  权限诊断视图。

  覆盖 US-P1-11（403 可解释）、US-P2-13（权限诊断）、API-08。

  解决 RK-10：继承链 KB → folder → 子 folder → knowledge 一旦加上
  inherit_acl 开关与 deny，决策路径无法人工穷举，用户不知道自己为什么看不到。

  关键要求：必须明确区分五类原因（产品评审 US-P2-13）：
    no_grant / inherit_broken / deny_hit / role_cap / default_off
  其中 deny_hit 与 inherit_broken 必须可辨识（AC-29 未覆盖的盲点）。

  决策链路（trace）逐层展示，让用户与管理员能自证配置正确。
-->
<template>
  <div class="acl-diagnose">
    <header class="acl-diagnose__header">
      <h3 id="acl-diagnose-heading">权限诊断</h3>
      <p class="acl-diagnose__subtitle">
        查看为什么某个主体对资源有或没有权限。
      </p>
    </header>

    <!-- 查询表单 -->
    <section class="acl-diagnose__form" aria-labelledby="acl-diagnose-heading">
      <div class="acl-diagnose__fields">
        <label class="acl-diagnose__field">
          <span>主体用户 ID</span>
          <t-input
            v-model="targetUserId"
            placeholder="留空则诊断当前用户"
          />
        </label>

        <label class="acl-diagnose__field">
          <span>动作</span>
          <t-select v-model="action" :options="actionOptions" />
        </label>

        <div class="acl-diagnose__field acl-diagnose__field--action">
          <t-button
            theme="primary"
            :loading="loading"
            :disabled="!resourceValid"
            @click="runDiagnose"
          >
            诊断
          </t-button>
        </div>
      </div>
    </section>

    <!-- 错误 -->
    <t-alert v-if="errorMessage" theme="error" :message="errorMessage" />

    <!-- 结果 -->
    <section v-if="result" class="acl-diagnose__result" aria-live="polite">
      <!-- 结论 -->
      <div
        class="acl-diagnose__verdict"
        :class="result.allowed ? 'is-allowed' : 'is-denied'"
      >
        <span class="acl-diagnose__verdict-icon" aria-hidden="true">
          {{ result.allowed ? '✓' : '✕' }}
        </span>
        <div class="acl-diagnose__verdict-body">
          <strong class="acl-diagnose__verdict-title">
            {{ result.allowed ? '有权限' : '无权限' }}
          </strong>
          <span class="acl-diagnose__verdict-reason">
            {{ reasonMeta.title }}
          </span>
        </div>
      </div>

      <!-- 原因说明与建议 -->
      <div class="acl-diagnose__explanation">
        <p class="acl-diagnose__explanation-text">{{ reasonMeta.explanation }}</p>
        <p v-if="reasonMeta.advice" class="acl-diagnose__advice">
          <strong>建议：</strong>{{ reasonMeta.advice }}
        </p>
      </div>

      <!-- 关键属性 -->
      <dl class="acl-diagnose__facts">
        <div class="acl-diagnose__fact">
          <dt>原因分类</dt>
          <dd>
            <code>{{ result.reason_code }}</code>
          </dd>
        </div>
        <div v-if="result.source" class="acl-diagnose__fact">
          <dt>判定来源</dt>
          <dd>{{ sourceLabel(result.source) }}</dd>
        </div>
        <div v-if="result.from" class="acl-diagnose__fact">
          <dt>授权来自</dt>
          <dd><code>{{ result.from }}</code></dd>
        </div>
        <div v-if="result.role_cap" class="acl-diagnose__fact">
          <dt>角色上限</dt>
          <dd>{{ actionLabel(result.role_cap) }}</dd>
        </div>
        <div class="acl-diagnose__fact">
          <dt>策略版本</dt>
          <dd>{{ result.version_fence }}</dd>
        </div>
      </dl>

      <!-- 决策链路 -->
      <section v-if="trace.length > 0" class="acl-diagnose__trace">
        <h4>决策链路</h4>
        <p class="acl-diagnose__trace-hint">
          按判定顺序逐层展示。任一层拒绝即整体拒绝。
        </p>
        <ol class="acl-diagnose__steps">
          <li v-for="step in trace" :key="step.step" class="acl-diagnose__step">
            <span class="acl-diagnose__step-num">{{ step.step }}</span>
            <div class="acl-diagnose__step-body">
              <div class="acl-diagnose__step-head">
                <span class="acl-diagnose__step-layer">{{ layerLabel(step.layer) }}</span>
                <span class="acl-diagnose__step-result">{{ step.result }}</span>
              </div>
              <p v-if="step.detail" class="acl-diagnose__step-detail">
                {{ step.detail }}
              </p>
            </div>
          </li>
        </ol>
      </section>
    </section>

    <!-- 空态 -->
    <p v-if="!result && !loading && !errorMessage" class="acl-diagnose__empty">
      输入主体与动作后点击「诊断」，查看完整决策链路。
    </p>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { ACL_ACTIONS } from '@/utils/enterprise/aclModel'
import {
  DENIAL_REASON_META,
  deriveReasonFromTrace,
  isDenialReason,
} from '@/utils/enterprise/permissionReason'
import { describeAclError } from '@/utils/enterprise/aclErrors'
import { trackEnterprise } from '@/utils/enterprise/tracking'
import { diagnoseAcl } from '@/api/enterprise/acl'
import type {
  AclAction,
  AclResourceRef,
  DiagnoseResponse,
} from '@/api/enterprise/types'

const props = defineProps<{
  resource: AclResourceRef
  kbId: string
}>()

const targetUserId = ref('')
const action = ref<AclAction>('view')
const loading = ref(false)
const errorMessage = ref('')
const result = ref<DiagnoseResponse | null>(null)

const actionOptions = ACL_ACTIONS.map((a) => ({
  label: actionLabel(a),
  value: a,
}))

const resourceValid = computed(
  () => Boolean(props.resource?.type && props.resource?.id && props.kbId),
)

const trace = computed(() => result.value?.trace ?? [])

/** 原因元信息：优先用后端 reason_code，回退到从 trace 推导。 */
const reasonMeta = computed(() => {
  const r = result.value
  if (!r) return { title: '', explanation: '', advice: '' }

  const code = r.reason_code
  if (isDenialReason(code)) {
    return DENIAL_REASON_META[code]
  }

  // 允许类原因（后端返回 explicit_allow 等）
  if (r.allowed) {
    return {
      title: allowedTitle(code),
      explanation: r.reason || '该主体对资源有访问权限。',
      advice: '',
    }
  }

  // 回退：从 trace 推导（防御后端未返回标准 reason_code）
  const derived = deriveReasonFromTrace(r.trace ?? [], r.role_cap, action.value)
  if (isDenialReason(derived)) {
    return DENIAL_REASON_META[derived]
  }
  return {
    title: '无权限',
    explanation: r.reason || '该主体对资源没有访问权限。',
    advice: '请联系管理员申请权限。',
  }
})

function allowedTitle(code: string): string {
  const map: Record<string, string> = {
    explicit_allow: '存在显式允许条目',
    inherited_allow: '继承自上级文件夹的允许',
    default_allow: '按默认规则允许（沿用知识库级权限）',
  }
  return map[code] ?? '有权限'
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

function sourceLabel(s: string): string {
  const map: Record<string, string> = {
    explicit: '显式条目',
    inherit: '继承',
    default: '默认规则',
    role_cap: '角色上限',
    prerequisite: '前置动作检查',
  }
  return map[s] ?? s
}

function layerLabel(layer: string): string {
  const map: Record<string, string> = {
    L1: '角色上限',
    L2: 'ACL 授权',
    L3: '属性策略',
    min: '最终裁决',
    role_cap: '角色上限',
    acl: 'ACL 授权',
    inherit: '继承链',
    abac: '属性策略',
    deny: '显式拒绝',
  }
  return map[layer] ?? layer
}

async function runDiagnose(): Promise<void> {
  if (!resourceValid.value) return
  loading.value = true
  errorMessage.value = ''
  try {
    const res = await diagnoseAcl({
      resource: props.resource,
      kb_id: props.kbId,
      action: action.value,
      target_user_id: targetUserId.value.trim() || undefined,
    })
    result.value = res
    trackEnterprise('permission_diagnose', {
      resource_type: props.resource.type,
      action: action.value,
      allowed: res.allowed,
      reason_code: res.reason_code,
    })
  } catch (err) {
    const d = describeAclError(err)
    errorMessage.value = d.message
    result.value = null
  } finally {
    loading.value = false
  }
}
</script>

<style scoped>
.acl-diagnose {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.acl-diagnose__header h3 {
  margin: 0;
  font-size: 16px;
  font-weight: 600;
}

.acl-diagnose__subtitle {
  margin: 4px 0 0;
  font-size: 13px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diagnose__fields {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  gap: 12px;
  align-items: end;
}

.acl-diagnose__field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diagnose__field--action {
  justify-content: flex-end;
}

.acl-diagnose__result {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

/* 结论：图标 + 文字 + 颜色三重区分（NFR-27） */
.acl-diagnose__verdict {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 12px 16px;
  border-radius: 6px;
  border: 1px solid;
}

.acl-diagnose__verdict.is-allowed {
  background: var(--td-success-color-light, #f0fdf4);
  border-color: var(--td-success-color, #86efac);
}

.acl-diagnose__verdict.is-denied {
  background: var(--td-error-color-light, #fef2f2);
  border-color: var(--td-error-color, #fca5a5);
}

.acl-diagnose__verdict-icon {
  font-size: 20px;
  font-weight: 700;
}

.is-allowed .acl-diagnose__verdict-icon {
  color: var(--td-success-color, #059669);
}

.is-denied .acl-diagnose__verdict-icon {
  color: var(--td-error-color, #dc2626);
}

.acl-diagnose__verdict-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.acl-diagnose__verdict-title {
  font-size: 15px;
}

.acl-diagnose__verdict-reason {
  font-size: 13px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diagnose__explanation {
  padding: 12px;
  background: var(--td-bg-color-component, #f9fafb);
  border-radius: 6px;
}

.acl-diagnose__explanation-text {
  margin: 0;
  font-size: 14px;
  line-height: 1.6;
}

.acl-diagnose__advice {
  margin: 8px 0 0;
  font-size: 13px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diagnose__facts {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(160px, 1fr));
  gap: 12px;
  margin: 0;
}

.acl-diagnose__fact {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.acl-diagnose__fact dt {
  font-size: 12px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diagnose__fact dd {
  margin: 0;
  font-size: 13px;
}

.acl-diagnose__fact code {
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 12px;
  padding: 1px 4px;
  background: var(--td-bg-color-component, #f3f4f6);
  border-radius: 3px;
}

.acl-diagnose__trace h4 {
  margin: 0 0 4px;
  font-size: 14px;
  font-weight: 600;
}

.acl-diagnose__trace-hint {
  margin: 0 0 12px;
  font-size: 12px;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diagnose__steps {
  margin: 0;
  padding: 0;
  list-style: none;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.acl-diagnose__step {
  display: flex;
  gap: 12px;
  padding: 10px 12px;
  border: 1px solid var(--td-component-stroke, #e5e7eb);
  border-radius: 6px;
}

.acl-diagnose__step-num {
  flex-shrink: 0;
  width: 24px;
  height: 24px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 50%;
  background: var(--td-bg-color-component, #f3f4f6);
  font-size: 12px;
  font-weight: 600;
  color: var(--td-text-color-secondary, #6b7280);
}

.acl-diagnose__step-body {
  flex: 1;
  min-width: 0;
}

.acl-diagnose__step-head {
  display: flex;
  align-items: baseline;
  gap: 8px;
  flex-wrap: wrap;
}

.acl-diagnose__step-layer {
  font-size: 12px;
  font-weight: 600;
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--td-bg-color-component, #f3f4f6);
}

.acl-diagnose__step-result {
  font-size: 13px;
}

.acl-diagnose__step-detail {
  margin: 4px 0 0;
  font-size: 12px;
  color: var(--td-text-color-secondary, #6b7280);
  word-break: break-all;
}

.acl-diagnose__empty {
  padding: 24px 0;
  text-align: center;
  color: var(--td-text-color-secondary, #6b7280);
  font-size: 14px;
}
</style>
