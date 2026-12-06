import assert from 'node:assert/strict'
import test from 'node:test'

import type { DecisionTraceStep } from '@/api/enterprise/types'
import {
  PERMISSION_DENIAL_REASONS,
  capCoversAction,
  denialReasonMeta,
  deriveReasonFromTrace,
  isDenialReason,
  resolveDenialReason,
  shouldSuggestRequestingAccess,
} from './permissionReason.ts'

const step = (
  layer: string,
  result: string,
  detail: string,
  step_no = 1,
): DecisionTraceStep => ({ step: step_no, layer, result, detail })

test('五类原因枚举完整且无重复（US-P2-13）', () => {
  assert.deepEqual(
    [...PERMISSION_DENIAL_REASONS].sort(),
    ['default_off', 'deny_hit', 'inherit_broken', 'no_grant', 'role_cap'],
  )
  assert.equal(new Set(PERMISSION_DENIAL_REASONS).size, 5)
})

test('isDenialReason 只接受五类值', () => {
  for (const reason of PERMISSION_DENIAL_REASONS) {
    assert.equal(isDenialReason(reason), true)
  }
  assert.equal(isDenialReason('unknown_reason'), false)
  assert.equal(isDenialReason(null), false)
  assert.equal(isDenialReason(42), false)
})

test('服务端显式 reason 优先于 trace 推导', () => {
  const reason = resolveDenialReason(
    {
      effect: 'deny',
      reason: 'role_cap',
      trace: [step('L2', 'view=deny', '命中 deny 条目')],
    },
    'view',
  )
  assert.equal(reason, 'role_cap')
})

test('effect 为 allow 时不产生拒绝原因', () => {
  assert.equal(
    resolveDenialReason({ effect: 'allow', reason: null, trace: [] }, 'view'),
    null,
  )
})

test('reason 缺失或非法时回退到 trace 推导', () => {
  const reason = resolveDenialReason(
    {
      effect: 'deny',
      reason: 'garbage' as never,
      trace: [step('L2', 'view=deny', '显式拒绝条目命中')],
    },
    'view',
  )
  assert.equal(reason, 'deny_hit')
})

test('命中 deny 推导为 deny_hit', () => {
  assert.equal(
    deriveReasonFromTrace([step('L2', 'view=deny', '显式拒绝条目命中')], 'view'),
    'deny_hit',
  )
})

test('继承已断开推导为 inherit_broken', () => {
  assert.equal(
    deriveReasonFromTrace(
      [step('L2', 'view=deny', '父级 folder:f-2 的 inherit_acl=false，继承已断开')],
      'view',
    ),
    'inherit_broken',
  )
})

test('角色上限不足推导为 role_cap', () => {
  assert.equal(
    deriveReasonFromTrace(
      [step('L1', 'cap=view', 'tenant_members.role=viewer，角色上限为 view')],
      'edit',
    ),
    'role_cap',
  )
})

test('默认关闭动作且无显式授权推导为 default_off', () => {
  assert.equal(
    deriveReasonFromTrace(
      [step('L2', 'download=deny', '无授权条目，按默认关闭处理')],
      'download',
    ),
    'default_off',
  )
})

test('无任何命中时兜底为 no_grant', () => {
  assert.equal(deriveReasonFromTrace([], 'view'), 'no_grant')
  assert.equal(
    deriveReasonFromTrace([step('L2', 'view=deny', '未找到任何授权条目')], 'view'),
    'no_grant',
  )
})

test('deny 命中优先于继承断开——deny 是全局否决（BR-01）', () => {
  assert.equal(
    deriveReasonFromTrace(
      [
        step('L2', 'view=deny', '父级 inherit_acl=false，继承已断开', 1),
        step('L2', 'view=deny', '显式 deny 条目命中', 2),
      ],
      'view',
    ),
    'deny_hit',
  )
})

test('role_cap 字段低于所请求动作时推导为 role_cap', () => {
  assert.equal(deriveReasonFromTrace([], 'manage', 'view'), 'role_cap')
  assert.equal(deriveReasonFromTrace([], 'view', 'view'), 'no_grant')
})

test('capCoversAction 按等级比较，未知 cap 保守视为不覆盖', () => {
  assert.equal(capCoversAction('edit', 'view'), true)
  assert.equal(capCoversAction('edit', 'edit'), true)
  assert.equal(capCoversAction('view', 'edit'), false)
  assert.equal(capCoversAction('unknown', 'view'), false)
})

test('断开继承与 deny 命中两类可辨识：图标、语义色与建议动作都不同', () => {
  const broken = denialReasonMeta('inherit_broken')
  const deny = denialReasonMeta('deny_hit')
  assert.notEqual(broken.icon, deny.icon)
  assert.notEqual(broken.tone, deny.tone)
  assert.notEqual(broken.advice, deny.advice)
})

test('仅 deny_hit 不引导"申请权限"——那是显式拒绝（US-P1-11）', () => {
  assert.equal(shouldSuggestRequestingAccess('deny_hit'), false)
  for (const reason of ['no_grant', 'inherit_broken', 'role_cap', 'default_off'] as const) {
    assert.equal(shouldSuggestRequestingAccess(reason), true, `${reason} 应引导申请`)
  }
})

test('每类原因都有独立图标——授权状态不得仅靠颜色区分（NFR-27）', () => {
  const icons = PERMISSION_DENIAL_REASONS.map(r => denialReasonMeta(r).icon)
  assert.equal(new Set(icons).size, 5, `图标必须互不相同，实际：${icons.join(', ')}`)
})
