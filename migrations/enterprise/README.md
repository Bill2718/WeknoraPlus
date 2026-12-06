# 企业发行版迁移（已迁移）

> **本目录不再存放 SQL 副本。**

## 权威副本位置

```
packages/enterprise/migrations/sql/900001_*.sql … 900006_*.sql
```

由 `packages/enterprise/migrations/runner.go` 通过 `//go:embed sql/*.sql` 加载，
用注入的 `*gorm.DB` + 自有版本表 `ent_schema_migrations` 执行。

## 为什么不在这里放 SQL

1. **go:embed 不能跨包**。SQL 必须与执行它的 Go 代码在同一包内，
   否则无法嵌入二进制，运行时也就找不到迁移文件。
2. **双份 SQL 必然漂移**。DBA 查阅用的副本一旦与权威副本不一致，
   排查「线上表结构到底是什么」时会得出错误结论——这类错误在
   权限系统里等价于隐蔽的越权或漏权。

## 编号段约定

企业迁移使用 `900001`+ 编号段，与上游 `migrations/versioned/` 的
`000143`+ 隔离，上游升级不会与本段冲突。

| 版本 | 内容 |
|------|------|
| 900001 | `ent_knowledge_meta` — 文档企业侧表（与上游 `knowledges` 1:1） |
| 900002 | `ent_acl_entries` — ACL 授权条目（含物化继承条目） |
| 900003 | `ent_folders` + `ent_knowledge_folder_map` — 文件夹实体与迁移映射 |
| 900004 | `ent_groups` / `ent_group_members` / `ent_group_closure` — 用户组与嵌套闭包 |
| 900005 | `ent_revisions` — 版本与发布状态机 |
| 900006 | `ent_derived_from` — 派生关系 |

## 侧表原则（架构决策 D-06）

企业迁移**不执行任何 `ALTER TABLE` 上游表**。所有企业字段一律落在
`ent_` 前缀的侧表上：

- FR-01 文档 `creator_id` → `ent_knowledge_meta.creator_id`
  （上游 `knowledges` 没有该列，只有 `knowledge_bases.creator_id`，
  见 `migrations/versioned/000043_tenant_rbac.up.sql:82`）
- FR-12 `acl_version` → `ent_knowledge_meta.acl_version`（应用层显式递增，无触发器）
- FR-21 文件夹实体 → `ent_folders` + `ent_knowledge_folder_map`
  （上游 `knowledges.folder_path` 保留双写）

因此本目录（以及 `packages/enterprise/migrations/sql/`）中的任何 `.sql` 文件里
都**不应出现** `ALTER TABLE knowledges` / `ALTER TABLE knowledge_bases` 等语句。
若出现，说明违反了 D-06。

## DBA 查阅方式

```bash
# 查看全部企业迁移
ls packages/enterprise/migrations/sql/

# 查看已应用版本（需连接目标库）
SELECT version, name, applied_at, execution_ms
FROM ent_schema_migrations
ORDER BY version;
```

## 迁移执行方式

企业迁移**不由** `internal/database/migration.go`（golang-migrate）执行，
而是由企业包在启动时调用：

```go
runner := entmigrations.NewRunner(db) // db 必须是主库连接
applied, err := runner.Up(ctx)        // 幂等：已应用的版本跳过
```

执行过程持有 `pg_advisory_lock`，多副本同时启动时只有一个实例执行迁移。

## 回滚

```bash
# 由 Go 侧调用，不建议手工执行 SQL
runner.DownTo(ctx, "900001")  # 回滚 900006 → 900002，保留 900001
```

各 `.down.sql` 内含安全检查：若仍有 ACL 条目指向即将被删除的资源，
回滚会 `RAISE EXCEPTION` 拒绝执行——避免留下孤儿条目导致授权判定
静默丢失某一层级的 allow / deny（fail-open 风险）。
