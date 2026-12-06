/**
 * 企业级权限管理 API 统一出口。
 *
 * 目录约定与既有 `src/api/<domain>/index.ts` 一致：外部只从 `@/api/enterprise` 导入。
 */

export * from './types'
export * as acl from './acl'
export * as folders from './folders'
export * as preview from './preview'

export type {
  AffectedSubjects,
  CreateFolderRequest,
  EnterpriseFolder,
  ListFoldersParams,
  ListFoldersResponse,
  PatchFolderRequest,
  PatchFolderResponse,
} from './folders'

export type {
  IssuePreviewTokenRequest,
  IssuePreviewTokenResponse,
  PreviewWatermark,
  RenderPreviewPageParams,
} from './preview'
