import assert from 'node:assert/strict'
import test from 'node:test'

import {
  ACL_ACTIONS,
  ACL_ENTRY_HARD_LIMIT,
  ACL_ENTRY_WARN_THRESHOLD,
  DEFAULT_OFF_ACTIONS,
  canAddEntry,
  defaultSelectedActions,
  entryCountLevel,
  findEffectConflicts,
  findMissingViewPrerequisite,
  hasManageSubject,
  isDefaultOffAction,
  isTenantAllDenyForbidden,
  requiresViewPrerequisite,
  wouldOrphanManage,
} from './aclModel.ts'

test('download / print / share 默认关闭，其余动作不默认关闭', () => {
  assert.deepEqual([...DEFAULT_OFF_ACTIONS].sort(), ['download', 'print', 'share'])
  for (const action of ACL_ACTIONS) {
    const expected = action === 'download' || action === 'print' || action === 'share'
    assert.equal(isDefaultOffAction(action), expected, `${action} 默认关闭判定不符`)
  }
})

test('新增授权表单默认只勾选 view，不预勾任何默认关闭动作', () => {
  const defaults = defaultSelectedActions()
  assert.deepEqual(defaults, ['view'])
  for (const action of defaults) {
    assert.equal(isDefaultOffAction(action), false, `${action} 不应被预勾`)
  }
})

test('高阶动作需要 view 前置，view 本身不需要', () => {
  assert.equal(requiresViewPrerequisite('view'), false)
  for (const action of ['download', 'print', 'edit', 'manage', 'share', 'retrieve'] as const) {
    assert.equal(requiresViewPrerequisite(action), true, `${action} 应需要 view 前置`)
  }
})

test('授予 download 但主体无 view 时提示补 view（AC：422 前置拦截）', () => {
  assert.deepEqual(findMissingViewPrerequisite(['download']), ['download'])
  assert.deepEqual(findMissingViewPrerequisite(['download', 'print']), ['download', 'print'])
})

test('同时授予 view 时不提示补 view', () => {
  assert.deepEqual(findMissingViewPrerequisite(['view', 'download']), [])
})

test('主体已有 view 时不提示补 view', () => {
  assert.deepEqual(findMissingViewPrerequisite(['download'], ['view']), [])
})

test('仅授予 view 时不提示补 view', () => {
  assert.deepEqual(findMissingViewPrerequisite(['view']), [])
})

test('条目数阈值：150 起告警，201 起硬拒绝（BR-13 / AC-31）', () => {
  assert.equal(ACL_ENTRY_WARN_THRESHOLD, 150)
  assert.equal(ACL_ENTRY_HARD_LIMIT, 200)

  assert.equal(entryCountLevel(0), 'ok')
  assert.equal(entryCountLevel(149), 'ok')
  assert.equal(entryCountLevel(150), 'warning')
  assert.equal(entryCountLevel(200), 'warning')
  assert.equal(entryCountLevel(201), 'blocked')
})

test('条目数阈值按"当前 + 拟新增"计算', () => {
  // 已有 199 条，新增 1 条 = 200，仍可提交
  assert.equal(entryCountLevel(199, 1), 'warning')
  assert.equal(canAddEntry(199, 1), true)
  // 已有 200 条，再新增 1 条 = 201，硬拒绝
  assert.equal(entryCountLevel(200, 1), 'blocked')
  assert.equal(canAddEntry(200, 1), false)
})

test('撤销最后一个 manage 主体会被识别（BR-14 / AC-32）', () => {
  const entries = [
    { action: 'manage' as const, effect: 'allow' as const },
    { action: 'view' as const, effect: 'allow' as const },
  ]
  assert.equal(hasManageSubject(entries), true)
  assert.equal(
    wouldOrphanManage(entries, [{ action: 'manage', effect: 'allow' }]),
    true,
  )
  // 移除非 manage 条目不影响
  assert.equal(wouldOrphanManage(entries, [{ action: 'view', effect: 'allow' }]), false)
})

test('存在第二个 manage 主体时移除一个不算孤儿化', () => {
  const entries = [
    { action: 'manage' as const, effect: 'allow' as const },
    { action: 'manage' as const, effect: 'allow' as const },
  ]
  assert.equal(
    wouldOrphanManage(entries, [{ action: 'manage', effect: 'allow' }]),
    false,
  )
})

test('manage 的 deny 条目不算可管理主体', () => {
  assert.equal(hasManageSubject([{ action: 'manage', effect: 'deny' }]), false)
})

test('禁止对 tenant_all 写 deny（BR-21）', () => {
  assert.equal(isTenantAllDenyForbidden('tenant_all', 'deny'), true)
  assert.equal(isTenantAllDenyForbidden('tenant_all', 'allow'), false)
  assert.equal(isTenantAllDenyForbidden('user', 'deny'), false)
})

test('同主体同动作的 allow+deny 冲突被检出（AC-36 / BR-10）', () => {
  const conflicts = findEffectConflicts([
    { subject_type: 'user', subject_id: 'u-1', action: 'view', effect: 'allow' },
    { subject_type: 'user', subject_id: 'u-1', action: 'view', effect: 'deny' },
    { subject_type: 'user', subject_id: 'u-2', action: 'view', effect: 'allow' },
  ])
  assert.deepEqual(conflicts, ['user:u-1#view'])
})

test('同主体不同动作、或不同主体同动作，都不算冲突', () => {
  assert.deepEqual(
    findEffectConflicts([
      { subject_type: 'user', subject_id: 'u-1', action: 'view', effect: 'allow' },
      { subject_type: 'user', subject_id: 'u-1', action: 'download', effect: 'deny' },
      { subject_type: 'group', subject_id: 'u-1', action: 'view', effect: 'deny' },
    ]),
    [],
  )
})
