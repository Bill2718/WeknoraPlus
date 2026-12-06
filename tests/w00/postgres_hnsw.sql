\set ON_ERROR_STOP on
CREATE EXTENSION IF NOT EXISTS vector;
BEGIN;
CREATE SCHEMA w00_hnsw;
SET LOCAL search_path = w00_hnsw, public;
CREATE TABLE embeddings (id int PRIMARY KEY, knowledge_id text NOT NULL, embedding halfvec(3) NOT NULL);
CREATE TABLE grants (knowledge_id text PRIMARY KEY);
INSERT INTO embeddings
SELECT i, i::text, ('[1,' || (i::float / 2000)::text || ',0.5]')::halfvec
FROM generate_series(1,2000) AS i;
INSERT INTO grants SELECT i::text FROM generate_series(20,2000,20) AS i;
CREATE TEMP TABLE exact_hits AS
 SELECT e.id FROM embeddings e WHERE EXISTS (SELECT 1 FROM grants g WHERE g.knowledge_id=e.knowledge_id)
 ORDER BY e.embedding <=> '[1,0,0.5]'::halfvec LIMIT 10;
CREATE INDEX embeddings_hnsw_idx ON embeddings USING hnsw (embedding halfvec_cosine_ops);
SET LOCAL enable_seqscan = off;
SET LOCAL hnsw.ef_search = 40;
SET LOCAL hnsw.iterative_scan = 'strict_order';
EXPLAIN (ANALYZE, BUFFERS, COSTS OFF)
 SELECT e.id FROM embeddings e WHERE EXISTS (SELECT 1 FROM grants g WHERE g.knowledge_id=e.knowledge_id)
 ORDER BY e.embedding <=> '[1,0,0.5]'::halfvec LIMIT 10;
CREATE TEMP TABLE hnsw_hits AS
 SELECT e.id FROM embeddings e WHERE EXISTS (SELECT 1 FROM grants g WHERE g.knowledge_id=e.knowledge_id)
 ORDER BY e.embedding <=> '[1,0,0.5]'::halfvec LIMIT 10;
SELECT count(*) AS exact_matches, (SELECT count(*) FROM exact_hits) AS expected_count,
       round(count(*)::numeric / NULLIF((SELECT count(*) FROM exact_hits),0), 2) AS recall_at_10
FROM hnsw_hits h JOIN exact_hits e USING (id);
DO $$ BEGIN
 IF (SELECT count(*) FROM hnsw_hits) <> 10 THEN RAISE EXCEPTION 'unexpected HNSW result count'; END IF;
 IF EXISTS (SELECT 1 FROM hnsw_hits h JOIN embeddings e ON e.id=h.id WHERE NOT EXISTS (SELECT 1 FROM grants g WHERE g.knowledge_id=e.knowledge_id))
 THEN RAISE EXCEPTION 'HNSW returned unauthorized hit'; END IF;
END $$;
ROLLBACK;
