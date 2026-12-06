# W00：源码基线与技术验证

状态：进行中。以下源码观察不是运行验证，也不是发布验收。

## 基线

- 官方仓库：<https://github.com/Tencent/WeKnora>
- 锁定提交：`2bb781eb6a25bc48c0d5b52d1d7ee259d8996a90`（2026-12-05）。锁定时该提交为官方 main。
- `VERSION` 内容为 `0.9.1`；不能据此将当前源码当作 v0.9.1 release。
- 上游 Go 模块声明 Go 1.26.0；原生 Docker 构建使用 `golang:1.26-bookworm`。

## 已确认的源码接入点

- `internal/container/container.go` 的 `initRetrieveEngineRegistry` 构建默认检索引擎；`internal/container/engine_factory.go` 另行构建动态存储引擎。
- `internal/application/service/retriever/registry.go` 的 `GetOrLoadByStoreID` 可在缓存缺失时重新构建动态引擎；仅检查 `GetByStoreID` 不足以覆盖该路径。
- `internal/application/service/knowledgebase_search.go` 包含 `HybridSearch`。PostgreSQL 驱动位于 `internal/application/repository/retriever/postgres/repository.go`，向量查询在内层排序并 LIMIT；ACL 必须在该截断前生效。关键词查询也需要独立核验。
- `internal/application/repository/retriever/postgres/structs.go` 的索引行不含 `tenant_id`。样例 SQL 自建该字段只是实验便利；正式 predicate 必须通过可信文档关联确定属主 Tenant，不能照搬样例。动态 PostgreSQL 当前仅支持默认数据库连接（`engine_factory.go`）。
- `internal/router/files.go` 列出认证代理、知识库和消息代理、匿名签名链接及短期资源链接。来源关联和撤权需要逐条验证。

## 数据库最小实验（2026-12-06）

在独立 `paradedb/paradedb:v0.25.11-pg17` 临时容器中执行 `tests/w00/postgres_predicate.sql`，PostgreSQL 的 vector 和 BM25 两条查询均返回授权文档；不加 ACL 时受限文档在样例中排名第一。脚本也检查空授权集合，事务回滚样例表。执行结果为三个 `DO` 和 `ROLLBACK`，退出码为 0。

这是三条测试数据的独立 SQL 实验，未接入原生检索服务、真实 ACL 模型、保护标记或 HNSW 索引，不能代替下列门禁。仅在一次性测试数据库执行此脚本；脚本可能创建所需扩展。

## 必须完成的验证

- [x] 固定官方 main 完整 SHA 并记录版本文件。
- [ ] 干净源码基线编译和测试：已在 `golang:1.26-bookworm` 中运行 `go test ./internal/application/repository/retriever/postgres`，通过（0.500s）；另在一次性 ParadeDB 容器上显式运行 `TestKeywordsRetrieveWithQuestionGenerationOff` 并通过；未运行全量构建和全量测试。
- [ ] DI、Service Decorator 和默认及动态 Retriever Decorator 实际装配与调用。
- [ ] PostgreSQL 向量和 BM25 ACL predicate 在 Top-K 前执行，未授权内容不进入候选；检查 HNSW 计划和召回。
- [ ] 策略丢失时保护标记仍可靠拒绝；验证原生新增、删除、解析生命周期。
- [ ] 文件代理、签名链接及历史链接的安全闭环。
- [ ] 复用可信 External Principal，并保留调用者身份域及资源属主 Tenant。
- [ ] 从干净上游自动装配、编译和运行；输出原生修改文件、函数、行数及原因。

定稿要求上述门禁通过后才进入 W01 及后续正式编码。没有证据的项不标记通过。
