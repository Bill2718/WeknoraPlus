# 文档 ACL 数据结构

PostgreSQL 扩展迁移位于 `extensions/document-acl/migrations/`。迁移已针对固定上游数据库结构进行本地验证；它尚未接入应用启动流程，也没有提供 ACL API 或访问过滤。

## 表与保护标记

- `acl_document_policies` 以文档属主 Tenant 和 Knowledge ID 为主键，保存 `inherit`、`restricted`、`external` 模式、同步状态、版本及外部同步时间。复合外键保证策略的 Tenant 与原生文档一致。
- `acl_document_grants` 保存用户、外部用户、外部群组、外部组织、API Key 和 MCP Endpoint 授权；主体组合唯一，外部主体必须指定身份命名空间。授权依赖对应策略。
- `acl_external_identities` 保存原生用户与外部用户、群组或组织的映射，包含命名空间、状态和有效期；映射是否可信、有效以及调用者是否属于该 Tenant 仍由后续服务校验。
- 原生 `knowledges` 增加 `acl_protected` 布尔标记，已有文档默认 `false`。插入或更新为 `restricted`、`external` 的策略时，数据库触发器在同一事务中设置标记；重复执行迁移会修复已存在受限策略但标记为 `false` 的情况。

策略删除不会清除标记；切回 `inherit` 也不会由触发器自动清除。后续权限管理服务必须在完成转换检查后，以事务方式更新策略、授权、版本、标记和审计。将“标记为真但策略不存在或不一致”判为拒绝的决策逻辑尚未实现。

迁移在一个事务中执行，并检测已存在的保护列及关键约束；不兼容时失败并回滚。重复执行同一迁移不会重复创建对象。自动 down 迁移会拒绝执行；回退需要先完成受控的数据转换并确保目标版本仍能执行文档 ACL。

## 本地验证

需要 Docker，以及第二项测试需要的 Git、Python 3.9+。两个脚本均创建并清理一次性 PostgreSQL 容器：

```bash
./tests/integration/test_migration.sh
./tests/integration/test_upstream_migration.sh
```

第一项覆盖约束、重复执行、保护标记、事务回滚、不同数据库 schema 和拒绝自动降级；第二项先执行锁定 WeKnora 的原生迁移，再验证扩展迁移。测试通过不代表应用已经调用这些迁移或实施权限控制。
