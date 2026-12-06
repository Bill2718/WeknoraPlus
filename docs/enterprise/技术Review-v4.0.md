# 技术 Review：WK-ENT-ACL-001 v4.0

| 项 | 内容 |
|---|---|
| Review 对象 | `docs/企业级权限管理升级方案.md` v4.0 |
| Review 视角 | 高级开发工程师（实现可行性、代码改动量、技术风险） |
| 日期 | 2026-12-06 |
| 核实方式 | 本地源码 v0.9.1（`2bb781eb`）逐条核对 |
| 结论 | **架构方向正确，8 处技术细节须修正后方可排期** |

---

## 一、总体评价

v4.0 相比 v3.0 有实质性进步，三个判断在技术上站得住：

1. **排除法 → 正向授权的转向正确**。排除集为空的语义歧义是真实缺陷，`WITH allowed AS (...)` + `EXISTS` 能消除它。
2. **检索前授权 + 输出前复核的双阶段设计合理**，符合长事务快照的现实约束。
3. **版本发布状态机补齐了关键缺口**，企业场景下这是硬需求。

但作为研发评审，我认为有 **8 处技术细节会导致返工或线上故障**，其中 3 处是 P0。逐条说明。

---

## 二、P0 修正项（会导致返工或故障）

### P0-1：BM25 关键词检索的 TopK 截断会与 ACL 过滤产生致命交互

**v4.0 的遗漏**：方案只讨论了向量检索的选择率问题（6.4.6），完全没提关键词检索。

**源码事实**（`postgres/repository.go:298-311`）：

```go
err = g.db.WithContext(ctx).Clauses(conds...).
    Select([]string{scoreFunction + "(id) as score", ...}).
    Limit(int(params.TopK)).   // ← 直接 LIMIT TopK，无候选扩展
    Find(&embeddingDBList).Error
```

BM25 路径是 `WHERE ... ORDER BY score DESC LIMIT TopK`，**没有向量路径那样的 `expandedTopK` 候选扩展机制**。

**后果**：加入 ACL 过滤后，`WHERE` 里多了一个高选择率条件。PostgreSQL 会先按 BM25 分数取 TopK（如 10 条），**再**应用 ACL 过滤——如果这 10 条里只有 2 条有权限，用户就只看到 2 条。

这不是"少返回几条"，而是**召回质量随 ACL 严格度急剧劣化**：高敏库（可见率 1%）下 BM25 可能返回 0 条，用户会认为"搜不到"，而实际是有权限的内容被截断掉了。

**修正方案**：

```go
// BM25 路径必须与向量路径对齐候选扩展策略
expandedTopK := clamp(params.TopK * authzExpandFactor, 100, 200)
// authzExpandFactor 按可见率动态调整：
//   可见率 ≥ 50% → 2
//   可见率 10%~50% → 4
//   可见率 < 10% → 8（配合 authorized 预过滤，避免空召回）
```

但仅扩大 TopK 不够——极端低可见率下扩大 8 倍仍可能截断。**根治办法是在授权范围内做 BM25**，即把 ACL 条件下推到 `embeddings_search_idx` 的扫描阶段，而非 `LIMIT` 之后：

```sql
-- 关键：ACL 条件必须在 LIMIT 之前生效
SELECT id, content, chunk_id, knowledge_id, bm25_score(id) AS score
FROM embeddings
WHERE is_enabled
  AND knowledge_base_id = ANY($1)
  AND EXISTS (SELECT 1 FROM allowed a WHERE a.document_id = embeddings.knowledge_id ...)
ORDER BY score DESC
LIMIT $2          -- ← TopK 在 ACL 过滤之后
```

**结论**：v4.0 的 6.4.6 节须补充 BM25 路径的同等分析；DP-01 验证范围要从"向量召回"扩展到"向量 + BM25 双路召回"。这是 v4.0 最大的技术盲区。

---

### P0-2：`authorized_document_versions` 的 EXISTS 子查询在 200 万行规模下有性能陷阱

**v4.0 的表述**（7.1、6.4.2）：

```sql
WHERE EXISTS (
    SELECT 1 FROM allowed a
    WHERE (a.tenant_id, a.kb_id, a.document_id, a.revision_id, a.generation)
        = (i.tenant_id, i.kb_id, i.document_id, i.revision_id, i.generation)
)
```

**问题**：这是**相关子查询**。当 `allowed` 是 CTE（物化或内联）时，PostgreSQL 对 `embeddings` 的每一行都要探测一次 `allowed`。在 HNSW 候选集 200 行 + BM25 候选集 200 行的场景下，探测次数可控（400 次）；但若 `allowed` 未物化或统计信息缺失导致规划器选错 Nested Loop，10 万文档规模下会退化成灾难。

更关键的是：**`(a.tenant_id, a.kb_id, ...)` 这种多列行比较无法有效利用单列索引**。PostgreSQL 对行比较（row constructor comparison）的索引支持有限，通常只能用到第一列。

**修正方案**：

```sql
-- 方案 A（推荐）：预物化为临时表 + 复合索引
CREATE TEMP TABLE tmp_allowed ON COMMIT DROP AS
SELECT tenant_id, kb_id, document_id, revision_id, generation
FROM authorized_document_versions WHERE ...;
CREATE INDEX ON tmp_allowed (kb_id, document_id);   -- 单列复合，避免行比较
ANALYZE tmp_allowed;                                 -- 关键：给规划器统计信息

-- 方案 B：改写为 JOIN（规划器更易优化）
FROM embeddings i
JOIN tmp_allowed a
  ON a.kb_id = i.knowledge_base_id
 AND a.document_id = i.knowledge_id
 AND a.revision_id = i.revision_id
```

**必须验证**：在 200 万片段、1%/10%/50%/100% 四种可见率下，`EXPLAIN (ANALYZE, BUFFERS)` 确认规划器选了 Index Scan 而非 Seq Scan。**这一项必须进 DP-01 的验收证据**，不能只测"查询语义正确"。

---

### P0-3：触发器方案在批量授权时会成为性能瓶颈，且与 GORM 软删除冲突

**v4.0 的设计**（7.2.5）：用 `AFTER INSERT OR UPDATE OR DELETE ON acl_entries` 触发器递增 `acl_version`。

**三个具体问题**：

**(a) 批量授权的写放大**。全量替换 200 条 ACL（API-04）会产生 200 次触发器调用，每次都执行一次 `resolve_kb_for_acl()` 回查 + 一次 `INSERT ... ON CONFLICT`。单次请求 200 次往返，延迟不可接受。

**(b) GORM 软删除不触发 DELETE 触发器**。`acl_entries` 有 `deleted_at` 字段，删除走 `UPDATE SET deleted_at = NOW()`。虽然 `UPDATE` 也能触发，但方案没说明 `NEW`/`OLD` 的语义——`resolve_kb_for_acl(NEW.resource_type, ...)` 在 DELETE 时 `NEW` 为 NULL，会直接报错。**这是会导致线上 panic 的 bug**。

**(c) 触发器在事务内的锁竞争**。高并发授权变更时，`acl_versions` 的行锁会成为串行化点。

**修正方案**：

```sql
-- 改为 FOR EACH STATEMENT 触发器 + 显式收集，一次事务只递增一次
CREATE OR REPLACE FUNCTION bump_acl_version_stmt() RETURNS TRIGGER AS $$
BEGIN
    -- 用 STATEMENT 级触发器，避免逐行开销
    INSERT INTO acl_versions (tenant_id, kb_id, version, updated_at)
    SELECT DISTINCT tenant_id, resolve_kb_id(resource_type, resource_id), 1, CURRENT_TIMESTAMP
    FROM affected_acl_entries()   -- 需自行实现，返回本次语句影响的所有行
    ON CONFLICT (tenant_id, kb_id)
    DO UPDATE SET version = acl_versions.version + 1, updated_at = CURRENT_TIMESTAMP;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER trg_acl_bump_version_stmt
    AFTER INSERT OR UPDATE OR DELETE ON acl_entries
    FOR EACH STATEMENT EXECUTE FUNCTION bump_acl_version_stmt();
```

但 STATEMENT 级触发器拿不到受影响行，需配合**过渡表**（transition tables，PG 10+）：

```sql
CREATE TRIGGER trg_acl_bump
    AFTER INSERT OR UPDATE OR DELETE ON acl_entries
    REFERENCING NEW TABLE AS new_rows OLD TABLE AS old_rows
    FOR EACH STATEMENT EXECUTE FUNCTION bump_acl_version_stmt();
```

**更简单的替代方案（我更推荐）**：**放弃触发器，改为应用层显式递增 + 事务保证**。

```go
func (r *aclRepo) ReplaceEntries(ctx context.Context, tx *gorm.DB, req ReplaceReq) error {
    // 1. 校验 expected_version（乐观锁）
    // 2. 软删除旧条目
    // 3. 插入新条目
    // 4. 显式递增版本（同一事务）
    // 5. 写审计 outbox
    return tx.Transaction(func(tx *gorm.DB) error { ... })
}
```

理由：触发器的"防遗漏"价值可以用**集成测试 + 单一 Repository 封装**保证——所有 ACL 写操作必须经过 `aclRepo`，Code Review 时检查这一点即可。触发器带来的性能与语义复杂度不值得。

**结论**：v4.0 的 7.2.5 须重写。

---

## 三、P1 修正项

### P1-1：Roaring Bitmap 表述与正向授权方案自相矛盾

**问题**：v4.0 全文仍有 5 处提到 Roaring Bitmap（如 10.1 性能设计要点"可见集与排除集用 Roaring Bitmap"），但：
- 已改为正向授权，**不再需要计算可见集/排除集**
- `go.mod` 中**无 Roaring 依赖**（已核实）

**修正**：删除所有 Bitmap 相关表述。改为"授权关系物化为临时表 + 复合索引"。

---

### P1-2：预览会话句柄 2 分钟对大文档是体验灾难

**问题**：v4.0 的 PV-01 要求句柄有效期 2 分钟，且"每次取页、HEAD、Range、分段流均须验证"。用户打开一份 200 页 PDF，逐页阅读必然超过 2 分钟——句柄过期后每页都要重新走完整鉴权流程（`Authorize` + 审计落盘 + 签发）。

**修正**：区分**会话句柄**与**页级校验**：

| 机制 | 有效期 | 校验时机 | 说明 |
|---|---|---|---|
| 预览会话句柄 | 30 分钟（可配置） | 签发时校验一次 | 绑定 session + user + doc + version + audience + authz_watermark |
| 页级请求 | 随句柄 | **校验句柄有效性 + 当前 authz_watermark** | 不重走完整授权决策 |
| 撤权失效 | 立即 | `authz_watermark` 变更即失效 | 保证 G-06 ≤ 5 秒 |

关键点：**页级请求只校验句柄与授权水位，不重新执行 `Authorize`**。这样既保证撤权实时失效，又避免每页一次的授权开销。

---

### P1-3：审计 outbox 会在每次预览时引入同步写库

**问题**：v4.0 的 12.1.3 要求"高敏原件交付：访问事件已持久化后才交付"。但预览是高频操作（每次打开文档 + 每次取页），同步写审计会给 P95 延迟增加一次 DB 往返。

**修正**：分级处理：

| 场景 | 策略 |
|---|---|
| 原件下载 / 导出 | **同步持久化后交付**（低频高敏，值得） |
| 预览会话签发 | 同步（每文档一次，可接受） |
| **页级请求** | **异步**（本地缓冲 + 批量落盘），监控积压 |
| 检索命中 | 异步批量 |

页级审计若同步写，会成为预览性能瓶颈。

---

### P1-4：`embeddings.knowledge_id` 索引缺失的量级估算缺失

**已核实**：`embeddings` 表有 `is_enabled`、`knowledge_base_id`、`tag_id` 索引，**唯独没有 `knowledge_id` 索引**。v4.0 指出要补（正确），但没估算成本。

**估算**（200 万行）：
- 建索引耗时：约 2–5 分钟（`CREATE INDEX CONCURRENTLY` 不阻塞写）
- 索引空间：`VARCHAR(64)` 约 64 字节/行 + 开销 ≈ **150–200 MB**
- 对 4.1GB 裸向量而言可接受

**补充建议**：考虑 `(knowledge_base_id, knowledge_id)` 复合索引而非单列，因为 ACL 过滤总是两者同时出现。

---

### P1-5：图谱检索的授权方案仍缺可执行细节

**v4.0 的表述**（6.4）："NameSpace 拆分到文档级"。

**问题**：`search_entity.go` 现有逻辑是整库目标构造 `NameSpace{KnowledgeBase: kbID}`（`Knowledge` 为空）。"拆分到文档级"意味着要把整库查询拆成 N 个文档级查询——**如果库内有 10,000 篇文档，这就是 10,000 次 Neo4j 查询**。

**修正**：分两档处理

| 场景 | 策略 |
|---|---|
| 可见文档数 ≤ 100 | 拆分为文档级 `NameSpace`（现有并行度 `group.SetLimit(4)` 需上调） |
| 可见文档数 > 100 | **图谱查询后置过滤**：按 `knowledge_id` 过滤返回的节点与关系，并剔除以无权节点为端点的关系 |
| 关系泄露 | 关系两端任一节点无权 → 整条关系剔除（避免通过关系推断内容） |

后置过滤有侧信道风险（图谱召回数量差异），但相比 10,000 次查询是更现实的折中。**须在 DP-01 中一并验证。**

---

## 四、P2 修正项

### P2-1：工期 14–16 周偏乐观

v4.0 的 15.3 规划 W3–W5 完成"企业身份、BG 与组、资源树、ACL、策略水位、目录迁移；Web 读治理主框架"。

按我的估算，仅"资源树 + ACL + 继承 + 授权 SQL + 三个检索驱动改造"这一项，3 人 3 周做不完——因为：
- 授权 SQL 需要在 4 种可见率下反复调优执行计划
- 10 个驱动类别的语义一致性测试
- 继承链展开的边界情况（循环引用、深度超限、跨 KB 移动）

**建议**：把 W3–W5 拆为"W3–W4 身份与资源树（可并行）"+"W5–W7 ACL 与授权 SQL"，总工期调整为 **16–18 周**。

---

### P2-2：验收标准 AC-19 的性能口径与 G-07/G-08 不一致

AC-19 写"ACL 计算 P95 ≤ 50ms，检索延迟增幅 ≤ 15%"，但 G-08 已改为"授权 SQL + 主体处理 P95 ≤ 100 ms"。**两处口径冲突**，须统一为 G-08 的 100ms。

---

### P2-3：`acl_entries` 表缺少 `kb_id` 冗余字段

v4.0 的 `acl_entries` 只有 `resource_type` + `resource_id`，授权查询需 JOIN 到 `folders` / `knowledges` 才能拿到 `kb_id`。

**建议**：加 `kb_id` 冗余列 + 复合索引 `(tenant_id, kb_id, resource_type, resource_id)`。授权决策是高频路径，省一次 JOIN 值得。

---

## 五、方案做得好的地方

为避免只列问题，以下几点在技术上判断准确，应保留：

| 项 | 评价 |
|---|---|
| 正向授权方向 | 判断正确，消除了排除法的语义歧义 |
| 检索前 + 输出前双阶段 | 符合长事务快照现实，比单点校验更可靠 |
| `search.denied` 不记录被拦文档 ID | 避免"为审计而越权"，这个自我修正是对的 |
| 关闭 4 个文件泄露面 | 源码核实到位，特别是 `files.go:605+` 无会话入口 |
| `wiki_folders` 范式复用 | 降低二期设计风险，避免重复发明 |
| 预览改为服务端渲染不暴露原件 | 比"原件 + 令牌"方案安全得多 |
| 恢复顺序防旧授权复活 | 细节考虑到位，多数方案会漏 |

---

## 六、修正优先级汇总

| 编号 | 问题 | 严重度 | 修正工作量 | 建议 |
|---|---|---|---|---|
| P0-1 | BM25 路径 TopK 截断与 ACL 交互 | **P0** | 2–3 人日 | 立即补入 DP-01 验证范围 |
| P0-2 | EXISTS 相关子查询性能陷阱 | **P0** | 3–5 人日 | 改临时表 + JOIN；进 DP-01 证据 |
| P0-3 | 触发器方案 bug 与写放大 | **P0** | 2 人日 | 改应用层显式递增 |
| P1-1 | Roaring Bitmap 表述矛盾 | P1 | 0.5 人日 | 删除相关表述 |
| P1-2 | 预览句柄 2 分钟体验问题 | P1 | 1 人日 | 改 30 分钟 + 页级只校验水位 |
| P1-3 | 页级审计同步写库 | P1 | 1 人日 | 改异步批量 |
| P1-4 | 索引成本估算缺失 | P1 | 0.5 人日 | 补充估算与复合索引建议 |
| P1-5 | 图谱授权缺可执行细节 | P1 | 2 人日 | 补两档策略 |
| P2-1 | 工期偏乐观 | P2 | — | 调整为 16–18 周 |
| P2-2 | AC-19 与 G-08 口径冲突 | P2 | 0.5 人日 | 统一为 100ms |
| P2-3 | `acl_entries` 缺 `kb_id` 冗余 | P2 | 0.5 人日 | 加冗余列 |

**总修正工作量**：约 13–17 人日，不影响架构方向。

---

## 七、给产品经理的建议

1. **DP-01 的验证范围必须扩展**。v4.0 只写了"向量召回"，实际要验证三条链路：向量（HNSW + iterative_scan）、BM25（无候选扩展）、图谱（Neo4j）。三者的 ACL 过滤行为完全不同。

2. **触发器方案建议放弃**。"防遗漏"可以用"单一 Repository 封装 + 集成测试"替代，性能与语义复杂度不划算。DELETE 时 `NEW` 为 NULL 的 bug 说明这类方案容易出隐蔽问题。

3. **工期留出执行计划调优的时间**。授权 SQL 的性能不是一次写对的，需要在真实数据规模下反复 `EXPLAIN ANALYZE`。这是 W3–W5 估时的主要风险。

4. **预览句柄的 2 分钟需要放宽**。安全目标（撤权 ≤ 5 秒）由 `authz_watermark` 保证，不需要靠缩短句柄有效期实现。

---

> Review 结论：**架构方向正确，8 处技术细节须修正后方可排期**。P0-1（BM25 截断）是 v4.0 最大的技术盲区，建议优先补充验证。
