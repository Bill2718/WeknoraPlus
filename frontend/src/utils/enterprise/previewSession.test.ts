import assert from 'node:assert/strict'
import test from 'node:test'

import {
  decidePreviewFailure,
  isHandleExpired,
  isHandleExpiring,
} from './previewSession.ts'

test('授权水位变更时自动重签一次（BR-16 / AC-49）', () => {
  const decision = decidePreviewFailure({ code: 'TOKEN_ACL_VERSION_MISMATCH' }, false)
  assert.equal(decision.action, 'reissue')
  assert.equal(decision.reason, 'acl_version_changed')
})

test('已重签过仍不匹配时不再自动重试，避免水位抖动导致无限重签', () => {
  const decision = decidePreviewFailure({ code: 'TOKEN_ACL_VERSION_MISMATCH' }, true)
  assert.equal(decision.action, 'prompt_refresh')
})

test('句柄自然到期不静默续期，提示刷新（AC-47）', () => {
  const decision = decidePreviewFailure({ code: 'TOKEN_EXPIRED' }, false)
  assert.equal(decision.action, 'prompt_refresh')
  assert.equal(decision.reason, 'expired')
})

test('句柄不属于当前用户时终止，不可重签', () => {
  const decision = decidePreviewFailure({ code: 'TOKEN_USER_MISMATCH' }, false)
  assert.equal(decision.action, 'abort')
})

test('重签时走完整 Authorize 得到的 403 必须透出——那是真撤权，不是失效', () => {
  const decision = decidePreviewFailure({ code: 'ACL_FORBIDDEN', status: 403 }, false)
  assert.equal(decision.action, 'surface')
  assert.equal(decision.messageKey, 'forbidden')
})

test('未知错误透出为 generic', () => {
  assert.equal(decidePreviewFailure({ code: 'BOOM' }, false).action, 'surface')
  assert.equal(decidePreviewFailure(new Error('network'), false).action, 'surface')
})

test('句柄临期判定：默认提前 2 分钟提示', () => {
  const now = Date.parse('2026-12-06T00:00:00Z')
  assert.equal(isHandleExpiring('2026-12-06T00:01:30Z', now), true)
  assert.equal(isHandleExpiring('2026-12-06T00:10:00Z', now), false)
  assert.equal(isHandleExpiring(null, now), false)
  assert.equal(isHandleExpiring('not-a-date', now), false)
})

test('句柄过期判定', () => {
  const now = Date.parse('2026-12-06T00:00:00Z')
  assert.equal(isHandleExpired('2026-12-06T00:00:00Z', now), true)
  assert.equal(isHandleExpired('2026-12-05T23:59:59Z', now), true)
  assert.equal(isHandleExpired('2026-12-06T00:00:01Z', now), false)
  assert.equal(isHandleExpired(undefined, now), false)
})
