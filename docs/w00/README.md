# W00：源码基线与技术验证

状态：本地 PoC 技术验证完成；正式扩展和产品级验收未完成。范围与后续事项见 [技术验证结论](decision.md)。以下源码观察与实验不等同于产品验收。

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
- 原生资源可按内容哈希在同一 Tenant 内复用（`internal/application/service/file/resource_catalog.go`），一个资源可能关联多个来源；`ResourceCatalog` 提供按 owner 列资源，但现有接口未直接提供资源到全部文档的反查。文档原文件也不一定走这些绑定。文件守卫必须验证完整来源并对未知来源拒绝，不能仅按资源 Tenant 或单个知识库判断。
- `internal/middleware/auth.go` 的 `resolveAPIPrincipal` 含 direct 和 signed-token 分支，现有 `auth_api_principal_test.go` 覆盖成功和错误条件；direct 模式未要求请求头时会回退 Tenant 机器主体；扩展必须避免把此回退误当成已验证外部用户。`internal/types/task_initiator_test.go` 还明确测试异步任务不会恢复 API Key Scope，只保留审计信息；不能将审计快照当作授权凭据。扩展能否安全保留实际主体及代理凭据约束尚待验证。

## 数据库最小实验（2026-12-06）

在独立 `paradedb/paradedb:v0.25.11-pg17` 临时容器中执行 `tests/w00/postgres_predicate.sql`，PostgreSQL 的 vector 和 BM25 两条查询均返回授权文档；不加 ACL 时受限文档在样例中排名第一。脚本也检查空授权集合，事务回滚样例表。同时模拟受限文档独立保护标记与策略丢失，执行结果为四个 `DO` 和 `ROLLBACK`，退出码为 0。

`tests/w00/postgres_owner_scope.sql` 的另一组独立样例按上游索引不含 Tenant 的事实，通过文档表关联属主，检验跨 Tenant、缺失策略及撤销策略后拒绝，以及向量和 BM25 的 Top-K。先用未过滤的视图观察断言失败，再应用样例谓词后通过。

这些是少量测试数据的独立 SQL 实验，未接入原生检索服务、真实 ACL 模型、原生生命周期或 HNSW 索引，不能代替下列门禁。仅在一次性测试数据库执行此脚本；脚本可能创建所需扩展。

## 上游 PostgreSQL 驱动查询实验

`tests/w00/postgres_driver_overlay_test.go` 在实际 `KeywordsRetrieve` 和 `VectorRetrieve` 上运行：原始驱动分别返回了排名第一的未授权样例，空授权样例也没有被限制；测试先按预期失败。`build_driver_overlay.py` 从锁定的干净源码生成临时 overlay，在关键词条件列表和向量内层 WHERE 各插入一条基于测试授权表的谓词；重新执行时，两种查询均返回授权样例，删除授权后结果为空。实际源码未改动。

这验证了两个具体插入位置及真实驱动 SQL 可执行，**不是生产 ACL**：谓词硬编码测试表，没有可信主体、Tenant、策略状态、保护标记、并发撤权或召回复核。生成器只用于测试，正式实现必须独立设计、接入并验证。

## HNSW 过滤实验

`tests/w00/postgres_hnsw.sql` 创建 2,000 条三维半精度向量，其中 100 条授权；将精确扫描的 Top-10 与 `ef_search=40`、`iterative_scan=strict_order` 的 HNSW 结果比较，并输出 `EXPLAIN (ANALYZE, BUFFERS)`。一次运行的计划使用 HNSW Index Scan，10 条最终结果均有授权，但只命中精确 Top-10 中的 8 条（recall@10 = 0.80）。缺失项距离各不相等，并非并列排名。另一轮 `ef_search=200` 也未满足完全重合的断言。

计划显示数据库可能先从 HNSW 扫描候选，再用授权关系过滤；过滤仍在 SQL 的 LIMIT 之前，未授权行没有作为最终结果返回应用。这是小规模合成数据、单次索引构建的观察，不能外推生产召回或延迟。测试只断言结果授权和条数并打印召回，**不把召回当成已达标**；需要实际数据、上游查询和明确指标下继续测量与调整。

同一脚本还测试了精确补召回：先以 `MATERIALIZED` CTE 形成授权集合，再对集合精确排序。该样例中与精确 Top-10 重合 10/10，结果均有授权；执行计划显示按授权集合连接并排序，而非移除过滤。样例只有 2,000 条向量，尚未验证大规模耗时，也未决定何时触发补召回。

## 检索注册表装配实验

使用 Go overlay 将 `tests/w00/registry_overlay_test.go` 注入干净上游测试包，在 `golang:1.26-bookworm` 中执行 `go test -overlay=/project/tests/w00/overlay.json -run '^TestW00RegistryDecoratorWiring$' -count=1 -v ./internal/application/service/retriever`，通过。测试显式包装默认服务及动态工厂，并验证默认、动态加载和缓存读取均调用测试守卫。

这不是生产容器装配测试：测试主动包装工厂，尚未覆盖 `RegisterWithStoreID` 的所有调用点、真实 PostgreSQL 引擎、身份和查询过滤。守卫仅计数，不实现授权。

## Handler 与服务装饰实验

`tests/w00/handler_overlay_test.go` 使用独立的 dig 容器注入测试策略和装饰后的 `KnowledgeService`，调用上游 `KnowledgeHandler.GetKnowledge` 的 Gin 路由。允许时返回 200，测试守卫拒绝时返回 404，守卫调用次数为 2。使用补齐 `libsqlite3-dev` 的 Go 1.26 镜像、`-p 2` 执行并通过。

该实验使用假的服务和策略，且只覆盖一个读取方法，未接入生产容器，也未证明所有访问路径受保护；原生 Handler 在受控方法前还会调用 `GetKnowledgeByIDOnly`，正式方案需审视该路径。

## 原生外部主体基线

`go test -p 1 -run '^TestResolveAPIPrincipal' -count=1 -v ./internal/middleware` 通过 8 项上游测试，包括 direct、signed token、跨 Tenant、过期和过长有效期。`tests/w00/principal_overlay_test.go` 进一步调用上游认证解析与上下文装配，再切换到另一资源 Tenant，验证签名外部主体、调用者 Tenant、资源 Tenant 和 Key 的知识库范围仍分别保留，且 Key 不允许的知识库被拒绝。该实验不代表正式扩展已经接入主体或实现文档 ACL 与代理 Key 权限交集。

## 保护标记生命周期实验

`tests/w00/lifecycle_overlay_test.go` 在临时 PostgreSQL 中使用上游 `KnowledgeRepository`、`ChunkRepository` 和原生模型；给 `knowledges` 增加实验性 `acl_protected` 列，创建文档并设置标记，然后调用原生文档更新、Chunk 新增与删除及文档软删除，确认标记仍为 true。未添加列时先观察到预期的缺列失败，添加后测试通过。

`tests/w00/parse_overlay_test.go` 在实际 PostgreSQL 仓储上调用原生 `processChunks` 两次，验证 Chunk 被替换、保护标记仍保留；实验关闭了索引并直接提供模拟解析结果，没有调用文档解析器或 Embedding。

这些实验不代表已经实现迁移、创建时原子保护、完整解析任务、并发更新、ACL 决策或文件链接撤销。生产实现必须继续验证上述路径。

## 文件访问基线

上游 `TestPresignedFile_GET_ReturnsContent`、`TestPresignedFile_InvalidSig_403`、`TestResourceGrantServesShortPublicURL`、`TestServeFilesRejectsCrossTenantPath` 在干净源码上通过。有效签名和短期链接可以读取对应测试文件；这些测试没有文档 ACL 或撤权断言。

## 复现

运行 `./scripts/w00-check.sh`。脚本核验子模块 SHA 和干净状态、构建测试镜像、在自动清理的一次性 ParadeDB 容器中执行 SQL、编译上游服务并运行上列选定测试。2026-12-06 已完整运行，退出码 0。Docker 镜像与 Go 缓存会保留以便后续复用。

## 本地文件来源实验

`tests/w00/postgres_resource_origins.sql` 用与上游相同的关键关联字段验证两类来源：文档 `file_path` 与资源绑定。样例覆盖一个资源被两个文档引用、原文件路径、已删除文档、跨 Tenant 绑定和没有来源的资源；事务回滚前断言通过。

此实验只证明已记录的关联可以被查询，不能证明上游尽力而为的绑定记录完整。正式文件访问必须对来源不明的情况采取明确处理，并覆盖旧文档、原文件与共享资源；该查询尚未接入产品。

## 本地文件入口实验

`tests/w00/file_access_overlay_test.go` 为本地测试文件生成签名和资源链接；原生 `/files`、`/api/v1/files/presigned`、`/r/:token` 在测试开关变为受限后仍返回内容，三项断言先失败。`build_file_overlay.py` 随后在这三个入口各加入测试守卫，重新运行时，切换前可读、切换后返回 404。

额外的正向测试先确认原测试守卫会误拒授权用户，再将模拟用户放行；因此 `/files` 在样例中同时覆盖允许和拒绝。守卫仍只针对硬编码路径和模拟身份，不实现真实身份或文件到文档关联；另在知识库代理、消息代理与 Embed 文件入口做了模拟权限切换测试；未加对应测试守卫时可读，加入后拒绝。实验仍未覆盖缓存、存储直链和完整来源映射，不能作为文件功能闭环的验收证据。

## 干净上游装配实验

复现脚本使用 `scripts/assemble.py` 从锁定提交导出干净源码，将 `tests/w00/assembly` 中的测试 Provider 放入上游 Go 模块，并应用临时补丁为 `internal/container/container.go` 添加 Provider 注册与调用。测试 Provider 的 dig 注入测试和装配后的 `go build -p 2 ./cmd/server` 均通过；临时副本及 Provider 在脚本退出时删除，原生子模块保持干净。

当前实验的原生改动仅为 `BuildContainer` 的一个文件、格式化后新增 7 行；PostgreSQL 查询实验另在 `KeywordsRetrieve` 和 `VectorRetrieve` 各插入一个测试谓词。这些是两组孤立的技术实验，尚未集成为一个可运行的 ACL 扩展，不能将其作为最终侵入统计或 W00 全部通过的证据。

另在本机隔离 Docker 网络中运行由干净源码装配的服务，使用独立 PostgreSQL 和 Redis，未映射宿主端口。`GET /health` 返回 `{"status":"ok"}`，数据库 `schema_migrations` 为 `142|false`。首次启动因运行容器缺少编译时 Go 模块中的 jieba 字典而失败；挂载对应依赖后启动成功。DuckDB Excel 扩展在隔离环境未下载成功，健康接口不证明该功能可用。测试 Provider 已由 `BuildContainer` 注册并调用，仍不执行真实 ACL。

新增的 `scripts/assemble.py` 已另外用相同上游提交、测试 Provider 和测试补丁执行装配；装配结果的 Provider 测试及服务编译通过。该装配结果也在独立的本地 PostgreSQL、Redis 和容器网络中启动，`GET /health` 返回 `{"status":"ok"}`，迁移版本为 `142|false`；测试容器随后已清理。该工具对版本不符、脏工作树、已有输出、扩展路径冲突和补丁失败等情况执行检查；正式后端逻辑及原生补丁仍未交付。

## 实验中的上游接入清单

以下是对同一锁定提交分别生成的临时实验补丁，经过 gofmt 后与上游比较；它们没有组合成正式补丁，不能视为最终改造规模。

| 文件 | 函数或位置 | 实验修改 | 目的 |
| --- | --- | --- | --- |
| `internal/container/container.go` | `BuildContainer` | 新增 7 行 | 注册并调用测试 Provider |
| `internal/application/repository/retriever/postgres/repository.go` | `KeywordsRetrieve`、`VectorRetrieve` | 各新增 1 行，共 2 行 | 在各自的 LIMIT 前加入测试过滤条件 |
| `internal/router/files.go` | `newFileServeHandler`、`serveResourceGrants`、`presignedFileHandler`、`serveAuthorizedFile`、`newEmbedFileServeHandler` | 新增 20 行 | 为本地样例的文件访问接入测试守卫 |

Handler 装饰和检索注册表实验通过测试注入假服务实现，未修改上游源码。保护标记实验仅在临时数据库执行 `ALTER TABLE knowledges`。正式补丁还需解决原生身份与 ACL 的组合、文档创建原子性、资源来源、真实查询和未认证驱动等问题，实际文件数及行数会不同。

## 必须完成的验证

- [x] 固定官方 main 完整 SHA 并记录版本文件。
- [ ] 干净源码基线编译和测试：已在 `golang:1.26-bookworm` 中运行 `go test ./internal/application/repository/retriever/postgres`，通过（0.500s）；另在一次性 ParadeDB 容器上显式运行 `TestKeywordsRetrieveWithQuestionGenerationOff` 并通过；已在按上游 Dockerfile 安装 `libsqlite3-dev` 的 Go 1.26 镜像中运行 `go build -p 2 -o /tmp/weknora-server ./cmd/server`，退出码 0。首次裸镜像构建因缺少 `sqlite3.h` 和编译进程被终止而失败。全量测试尚未运行；装配版的本地健康接口已验证，见上。
- [ ] DI、Service Decorator 和默认及动态 Retriever Decorator 实际装配与调用。
- [ ] PostgreSQL 向量和 BM25 ACL predicate 在 Top-K 前执行，未授权内容不进入候选；检查 HNSW 计划和召回。
- [ ] 策略丢失时保护标记仍可靠拒绝；验证原生新增、删除、解析生命周期。
- [ ] 文件代理、签名链接及历史链接的安全闭环。
- [ ] 复用可信 External Principal，并保留调用者身份域及资源属主 Tenant。
- [ ] 从干净上游自动装配、编译和运行；输出原生修改文件、函数、行数及原因。

上述未勾选项代表正式扩展的集成和产品级验证尚未完成；本地 PoC 的分项证据和范围见 [技术验证结论](decision.md)。没有证据的产品能力不标记通过。
