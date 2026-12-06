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
- `internal/router/files.go` 列出认证代理、知识库和消息代理、匿名签名链接及短期资源链接。`newFileServeHandler` 主要校验资源或路径的 Tenant，当前代码使用 `public, max-age=86400`；`presignedFileHandler` 验证 HMAC 和有效期后直接读取文件，同样使用公共缓存。受限内容不能仅依赖这些原生检查；历史链接与缓存隔离、资源到文档的关联仍需实测。
- `internal/middleware/auth.go` 的 `resolveAPIPrincipal` 含 direct 和 signed-token 分支，现有 `auth_api_principal_test.go` 覆盖成功和错误条件；扩展能否安全保留实际主体及代理凭据约束尚待验证。

## 数据库最小实验（2026-12-06）

在独立 `paradedb/paradedb:v0.25.11-pg17` 临时容器中执行 `tests/w00/postgres_predicate.sql`，PostgreSQL 的 vector 和 BM25 两条查询均返回授权文档；不加 ACL 时受限文档在样例中排名第一。脚本也检查空授权集合，事务回滚样例表。同时模拟受限文档独立保护标记与策略丢失，执行结果为四个 `DO` 和 `ROLLBACK`，退出码为 0。

这是三条测试数据的独立 SQL 实验，未接入原生检索服务、真实 ACL 模型、原生生命周期或 HNSW 索引，不能代替下列门禁。仅在一次性测试数据库执行此脚本；脚本可能创建所需扩展。

## 检索注册表装配实验

使用 Go overlay 将 `tests/w00/registry_overlay_test.go` 注入干净上游测试包，在 `golang:1.26-bookworm` 中执行 `go test -overlay=/project/tests/w00/overlay.json -run '^TestW00RegistryDecoratorWiring$' -count=1 -v ./internal/application/service/retriever`，通过。测试显式包装默认服务及动态工厂，并验证默认、动态加载和缓存读取均调用测试守卫。

这不是生产容器装配测试：测试主动包装工厂，尚未覆盖 `RegisterWithStoreID` 的所有调用点、真实 PostgreSQL 引擎、身份和查询过滤。守卫仅计数，不实现授权。

## Handler 与服务装饰实验

`tests/w00/handler_overlay_test.go` 使用独立的 dig 容器注入测试策略和装饰后的 `KnowledgeService`，调用上游 `KnowledgeHandler.GetKnowledge` 的 Gin 路由。允许时返回 200，测试守卫拒绝时返回 404，守卫调用次数为 2。使用补齐 `libsqlite3-dev` 的 Go 1.26 镜像、`-p 2` 执行并通过。

该实验使用假的服务和策略，且只覆盖一个读取方法，未接入生产容器，也未证明所有访问路径受保护；原生 Handler 在受控方法前还会调用 `GetKnowledgeByIDOnly`，正式方案需审视该路径。

## 原生外部主体基线

`go test -p 1 -run '^TestResolveAPIPrincipal' -count=1 -v ./internal/middleware` 通过 8 项上游测试，包括 direct、signed token、跨 Tenant、过期和过长有效期。该结果验证上游认证函数，不代表扩展已经复用该主体，也不代表已验证代理 Key 的交集权限。

## 文件访问基线

上游 `TestPresignedFile_GET_ReturnsContent`、`TestPresignedFile_InvalidSig_403`、`TestResourceGrantServesShortPublicURL`、`TestServeFilesRejectsCrossTenantPath` 在干净源码上通过。有效签名和短期链接可以读取对应测试文件；这些测试没有文档 ACL 或撤权断言。

## 复现

运行 `./scripts/w00-check.sh`。脚本核验子模块 SHA 和干净状态、构建测试镜像、在自动清理的一次性 ParadeDB 容器中执行 SQL、编译上游服务并运行上列选定测试。2026-12-06 已完整运行，退出码 0。Docker 镜像与 Go 缓存会保留以便后续复用。

## 必须完成的验证

- [x] 固定官方 main 完整 SHA 并记录版本文件。
- [ ] 干净源码基线编译和测试：已在 `golang:1.26-bookworm` 中运行 `go test ./internal/application/repository/retriever/postgres`，通过（0.500s）；另在一次性 ParadeDB 容器上显式运行 `TestKeywordsRetrieveWithQuestionGenerationOff` 并通过；已在按上游 Dockerfile 安装 `libsqlite3-dev` 的 Go 1.26 镜像中运行 `go build -p 2 -o /tmp/weknora-server ./cmd/server`，退出码 0。首次裸镜像构建因缺少 `sqlite3.h` 和编译进程被终止而失败。全量测试及服务启动尚未完成。
- [ ] DI、Service Decorator 和默认及动态 Retriever Decorator 实际装配与调用。
- [ ] PostgreSQL 向量和 BM25 ACL predicate 在 Top-K 前执行，未授权内容不进入候选；检查 HNSW 计划和召回。
- [ ] 策略丢失时保护标记仍可靠拒绝；验证原生新增、删除、解析生命周期。
- [ ] 文件代理、签名链接及历史链接的安全闭环。
- [ ] 复用可信 External Principal，并保留调用者身份域及资源属主 Tenant。
- [ ] 从干净上游自动装配、编译和运行；输出原生修改文件、函数、行数及原因。

定稿要求上述门禁通过后才进入 W01 及后续正式编码。没有证据的项不标记通过。
