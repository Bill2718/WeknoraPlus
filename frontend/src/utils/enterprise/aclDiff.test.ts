import assert from 'node:assert/strict'
import test from 'node:test'

import {
  computeAclDiff,
  diffSummary,
  entryIdentity,
  requiresExplicitConfirmation,
  type AclDiffItem,
} from './aclDiff.ts'

const entry = (
  subject_id: string,
  action: AclDiffItem['action'],
  effect: AclDiffItem['effect'] = 'allow',
  subject_type: AclDiffItem['subject_type'] = 'user',
): AclDiffItem => ({ subject_type, subject_id, action, effect })

const MANAGE = entry('u-admin', 'manage')
const VIEW_A = entry('u-a', 'view')
const VIEW_B = entry('u-b', 'view')

test('条目身份键不含 effect——同主体同动作视为同一条目', () => {
  assert.equal(entryIdentity(entry('u-1', 'view', 'allow')), 'user:u-1#view')
  assert.equal(
    entryIdentity(entry('u-1', 'view', 'deny')),
    entryIdentity(entry('u-1', 'view', 'allow')),
  )
})

test('全量替换遗漏既有条目时，遗漏项进入 removed（DR-10 静默删权）', () => {
  const diff = computeAclDiff([MANAGE, VIEW_A, VIEW_B], [MANAGE, VIEW_A])
  assert.deepEqual(diff.removed.map(entryIdentity), ['user:u-b#view'])
  assert.equal(diff.added.length, 0)
  assert.equal(diff.kept.length, 2)
  assert.equal(diff.hasRemovals, true)
})

test('存在移除项时必须显式确认（AC-34）', () => {
  const withRemoval = computeAclDiff([MANAGE, VIEW_A], [MANAGE])
  assert.equal(requiresExplicitConfirmation(withRemoval), true)

  const additiveOnly = computeAclDiff([MANAGE], [MANAGE, VIEW_A])
  assert.equal(additiveOnly.hasRemovals, false)
  assert.equal(requiresExplicitConfirmation(additiveOnly), false)
})

test('纯新增时 removed 为空，不会误报删权', () => {
  const diff = computeAclDiff([MANAGE], [MANAGE, VIEW_A, VIEW_B])
  assert.equal(diff.removed.length, 0)
  assert.deepEqual(diff.added.map(entryIdentity).sort(), ['user:u-a#view', 'user:u-b#view'])
  assert.equal(diff.blocked, false)
})

test('effect 翻转表现为"移除旧 + 新增新"，两条都要可见', () => {
  const diff = computeAclDiff(
    [MANAGE, entry('u-a', 'view', 'allow')],
    [MANAGE, entry('u-a', 'view', 'deny')],
  )
  assert.deepEqual(diff.removed.map(entryIdentity), ['user:u-a#view'])
  assert.deepEqual(diff.added.map(entryIdentity), ['user:u-a#view'])
  assert.equal(diff.removed[0].effect, 'allow')
  assert.equal(diff.added[0].effect, 'deny')
})

test('替换后失去最后一个 manage 主体时被前端拦截（BR-14）', () => {
  const diff = computeAclDiff([MANAGE, VIEW_A], [VIEW_A])
  assert.equal(diff.blocked, true)
  assert.ok(diff.blockReasons.includes('last_manage_removed'))
})

test('原本就没有 manage 主体时，拦截原因区分于"删掉了最后一个"', () => {
  const diff = computeAclDiff([VIEW_A], [VIEW_A])
  assert.equal(diff.blocked, true)
  assert.ok(diff.blockReasons.includes('no_manage_subject'))
  assert.equal(diff.blockReasons.includes('last_manage_removed'), false)
})

test('保留至少一个 manage 主体时不被拦截', () => {
  const diff = computeAclDiff([MANAGE, VIEW_A, VIEW_B], [MANAGE, VIEW_A])
  assert.equal(diff.blocked, false)
  assert.deepEqual(diff.blockReasons, [])
})

test('提交列表含 allow+deny 冲突时被拦截（AC-36）', () => {
  const diff = computeAclDiff(
    [MANAGE],
    [MANAGE, entry('u-a', 'view', 'allow'), entry('u-a', 'view', 'deny')],
  )
  assert.equal(diff.blocked, true)
  assert.ok(diff.blockReasons.includes('effect_conflict'))
})

test('差异摘要给出 added / removed / kept 三个计数（埋点 acl_diff_preview）', () => {
  const diff = computeAclDiff([MANAGE, VIEW_A, VIEW_B], [MANAGE, entry('u-c', 'view')])
  assert.deepEqual(diffSummary(diff), { added: 1, removed: 2, kept: 1 })
})

test('空当前列表 + 空提交列表不产生任何差异', () => {
  const diff = computeAclDiff([], [])
  assert.equal(diff.added.length, 0)
  assert.equal(diff.removed.length, 0)
  assert.equal(diff.kept.length, 0)
  assert.equal(diff.hasRemovals, false)
})

test('不同主体类型的同名 subject_id 视为不同条目', () => {
  const diff = computeAclDiff(
    [MANAGE, entry('x', 'view', 'allow', 'user')],
    [MANAGE, entry('x', 'view', 'allow', 'group')],
  )
  assert.equal(diff.added.length, 1)
  assert.equal(diff.added[0].subject_type, 'group')
  assert.equal(diff.removed.length, 1)
  assert.equal(diff.removed[0].subject_type, 'user')
})
