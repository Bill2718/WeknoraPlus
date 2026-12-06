import assert from 'node:assert/strict'
import test from 'node:test'

import {
  describeAclError,
  extractEntryCount,
  extractErrorCode,
  extractServerAclVersion,
  isReissuablePreviewError,
} from './aclErrors.ts'

test('从拦截器展开的错误体中提取 code（两种形状都支持）', () => {
  assert.equal(extractErrorCode({ code: 'ACL_FORBIDDEN' }), 'ACL_FORBIDDEN')
  assert.equal(
    extractErrorCode({ error: { code: 'ACL_VERSION_CONFLICT' } }),
    'ACL_VERSION_CONFLICT',
  )
  assert.equal(extractErrorCode({ message: 'boom' }), null)
  assert.equal(extractErrorCode(null), null)
  assert.equal(extractErrorCode('boom'), null)
})

test('422 前置缺失映射到"提示补 view"而非通用失败', () => {
  const d = describeAclError({ code: 'ACL_PREREQUISITE_NOT_MET', status: 422 })
  assert.equal(d.handling, 'prompt_prerequisite')
  assert.equal(d.retryable, false)
})

test('条目数超限映射到"禁用新增并引导改用用户组"', () => {
  const d = describeAclError({ code: 'ACL_ENTRY_LIMIT_EXCEEDED' })
  assert.equal(d.handling, 'entry_limit')
})

test('乐观锁冲突可重试，并读取服务端当前版本', () => {
  const error = {
    code: 'ACL_VERSION_CONFLICT',
    status: 409,
    acl_version: 13,
  }
  const d = describeAclError(error)
  assert.equal(d.handling, 'version_conflict')
  assert.equal(d.retryable, true)
  assert.equal(extractServerAclVersion(error), 13)
})

test('服务端版本号可从 error.details 读取', () => {
  assert.equal(
    extractServerAclVersion({ error: { details: { acl_version: 21 } } }),
    21,
  )
  assert.equal(extractServerAclVersion({ code: 'ACL_VERSION_CONFLICT' }), null)
})

test('条目数可从顶层或 details 读取（AC-31 要求返回当前条目数）', () => {
  assert.equal(extractEntryCount({ entry_count: 200 }), 200)
  assert.equal(extractEntryCount({ error: { details: { entry_count: 201 } } }), 201)
  assert.equal(extractEntryCount({}), null)
})

test('最后一个 manage 被保护时给出专用处置与埋点（BR-14）', () => {
  const d = describeAclError({ code: 'ACL_LAST_MANAGE_PROTECTED' })
  assert.equal(d.handling, 'last_manage_protected')
  assert.equal(d.trackingEvent, 'acl_last_manage_blocked')
})

test('仅 TOKEN_EXPIRED / TOKEN_ACL_VERSION_MISMATCH 可自动重签', () => {
  assert.equal(isReissuablePreviewError({ code: 'TOKEN_EXPIRED' }), true)
  assert.equal(isReissuablePreviewError({ code: 'TOKEN_ACL_VERSION_MISMATCH' }), true)
  // 句柄被串用：重签会掩盖异常，必须终止
  assert.equal(isReissuablePreviewError({ code: 'TOKEN_USER_MISMATCH' }), false)
  assert.equal(isReissuablePreviewError({ code: 'ACL_FORBIDDEN' }), false)
})

test('未知错误码兜底为 generic 且可重试', () => {
  const d = describeAclError({ code: 'SOMETHING_NEW', message: 'oops' })
  assert.equal(d.handling, 'generic')
  assert.equal(d.retryable, true)
  assert.equal(describeAclError(undefined).code, 'UNKNOWN')
})

test('文件夹重名与层级过深各有专用处置', () => {
  assert.equal(describeAclError({ code: 'FOLDER_NAME_CONFLICT' }).handling, 'folder_name_conflict')
  assert.equal(
    describeAclError({ code: 'FOLDER_DEPTH_EXCEEDED' }).handling,
    'folder_depth',
  )
  // 两个深度错误码都映射到同一处置
  assert.equal(
    describeAclError({ code: 'FOLDER_DEPTH_LIMIT_EXCEEDED' }).handling,
    'folder_depth',
  )
})
