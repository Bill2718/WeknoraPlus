//go:build enterprise

package store

import (
	"context"
	"fmt"
)

// ---------------------------------------------------------------------------
// 存量回填（FR-01）
//
// 目标：为上游 knowledges 的每一行补齐 ent_knowledge_meta 侧表行。
//
// 为什么必须在应用层分批做，而不是写在迁移 SQL 里：
//   1. 10 万级文档的一次性 INSERT ... SELECT 会长时间持有锁，
//      迁移事务失败时回滚代价高。
//   2. 分批可中断、可重跑、可观测（processed 计数），适合灰度上线。
//   3. 迁移 SQL 只负责建结构；数据回填属于可重试的运维动作。
//
// 幂等性：NOT EXISTS + ON CONFLICT DO NOTHING，重跑不会产生重复行，
// 也不会覆盖已认领的 creator_id（OP-01）。
// ---------------------------------------------------------------------------

// backfillInsertSQL 为缺失侧表行的文档补齐元数据。
//
// creator_id 取所属知识库的 creator_id（上游只有 knowledge_bases.creator_id，
// 见 migrations/versioned/000043_tenant_rbac.up.sql:82）。
// KB 无 creator_id 时置 '' 并标记 claim_pending，由管理员认领。
//
// 注意 deleted_at 同步：侧表的 deleted_at 是上游 knowledges.deleted_at 的镜像
// （见 900001 迁移设计要点 3）。此处一并写入。
const backfillInsertSQL = `
INSERT INTO ent_knowledge_meta
    (knowledge_id, tenant_id, kb_id, creator_id, claim_pending,
     acl_version, inherit_acl, folder_id, published_revision_id, generation,
     deleted_at)
SELECT k.id,
       k.tenant_id,
       k.knowledge_base_id,
       COALESCE(kb.creator_id, ''),
       (kb.creator_id IS NULL OR kb.creator_id = ''),
       1,
       TRUE,
       '',
       '',
       0,
       k.deleted_at
FROM knowledges k
LEFT JOIN knowledge_bases kb ON kb.id = k.knowledge_base_id
WHERE NOT EXISTS (
        SELECT 1 FROM ent_knowledge_meta m WHERE m.knowledge_id = k.id
      )
ORDER BY k.id
LIMIT @batch
ON CONFLICT (knowledge_id) DO NOTHING
RETURNING knowledge_id`

// backfillSyncDeletedSQL 同步上游软删除状态到侧表。
//
// 侧表的 deleted_at 是镜像值：授权计数在侧表内完成（VP-3 约束），
// 若不同步软删除，已删除文档仍会被计入 total_count 与可见集。
const backfillSyncDeletedSQL = `
UPDATE ent_knowledge_meta m
SET deleted_at = k.deleted_at,
    updated_at = CURRENT_TIMESTAMP
FROM knowledges k
WHERE k.id = m.knowledge_id
  AND m.deleted_at IS DISTINCT FROM k.deleted_at`

// defaultBackfillBatch 是单批默认大小。
const defaultBackfillBatch = 1000

// BackfillCreator 为存量文档补齐 ent_knowledge_meta 行（FR-01）。
//
// 返回本次新插入的行数。幂等：全部回填完成后再次调用返回 0。
// batchSize <= 0 时使用 defaultBackfillBatch。
func (s *pgStore) BackfillCreator(ctx context.Context, batchSize int) (int, error) {
	if batchSize <= 0 {
		batchSize = defaultBackfillBatch
	}

	total := 0
	for {
		// 每批独立提交：单批失败不影响已完成的批次，且便于断点续跑。
		var inserted []string
		if err := s.db.WithContext(ctx).Raw(backfillInsertSQL,
			sqlNamed("batch", batchSize),
		).Scan(&inserted).Error; err != nil {
			return total, fmt.Errorf("backfill insert: %w", err)
		}

		total += len(inserted)
		if len(inserted) < batchSize {
			// 不足一批 → 已无缺失行。
			break
		}

		// 防止空转：若一批全部因 ON CONFLICT 被丢弃（理论上不会，
		// 因为 NOT EXISTS 已过滤），插入数为 0 时必须退出，否则死循环。
		if len(inserted) == 0 {
			break
		}
	}

	// 同步软删除镜像。放在插入之后：刚插入的行已带正确的 deleted_at，
	// 这里只修正「侧表行存在但上游状态已变」的存量差异。
	if err := s.db.WithContext(ctx).Exec(backfillSyncDeletedSQL).Error; err != nil {
		return total, fmt.Errorf("backfill sync deleted_at: %w", err)
	}

	return total, nil
}
