\set ON_ERROR_STOP on
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_search;
BEGIN;
CREATE SCHEMA w00_owner_scope;
SET LOCAL search_path = w00_owner_scope, public;
-- Mirrors the important ownership distinction: embeddings has no tenant_id.
CREATE TABLE knowledges (id text PRIMARY KEY, tenant_id bigint NOT NULL, acl_protected boolean NOT NULL);
CREATE TABLE embeddings (id serial PRIMARY KEY, knowledge_id text NOT NULL, content text NOT NULL, embedding halfvec(3) NOT NULL);
CREATE TABLE policies (tenant_id bigint NOT NULL, knowledge_id text NOT NULL, mode text NOT NULL, status text NOT NULL, PRIMARY KEY (tenant_id, knowledge_id));
CREATE TABLE grants (tenant_id bigint NOT NULL, knowledge_id text NOT NULL, subject text NOT NULL, PRIMARY KEY (tenant_id, knowledge_id, subject));
CREATE INDEX embeddings_bm25_idx ON embeddings USING bm25 (id, content, knowledge_id) WITH (key_field='id');
INSERT INTO knowledges VALUES ('secret',1,true),('allowed',1,true),('missing',1,true),('plain',1,false),('foreign',2,true);
INSERT INTO policies VALUES (1,'secret','restricted','active'),(1,'allowed','restricted','active'),(2,'foreign','restricted','active');
INSERT INTO grants VALUES (1,'allowed','user-a'),(2,'foreign','user-a');
INSERT INTO embeddings (knowledge_id,content,embedding) VALUES
 ('secret','ubuntu ubuntu ubuntu ubuntu ubuntu','[1,0,0]'),
 ('allowed','ubuntu guide','[0.95,0.05,0]'),
 ('missing','ubuntu ubuntu ubuntu','[1,0,0]'),
 ('plain','different subject','[0,1,0]'),
 ('foreign','ubuntu ubuntu ubuntu ubuntu ubuntu ubuntu','[1,0,0]');
-- This is a fixture predicate, not the production authorization implementation.
CREATE VIEW visible_documents AS
SELECT k.id FROM knowledges k
LEFT JOIN policies p ON p.tenant_id=k.tenant_id AND p.knowledge_id=k.id
WHERE k.tenant_id=1 AND (
  (NOT k.acl_protected AND (p.knowledge_id IS NULL OR (p.mode='inherit' AND p.status='active')))
  OR (k.acl_protected AND p.mode='restricted' AND p.status='active' AND EXISTS
      (SELECT 1 FROM grants g WHERE g.tenant_id=k.tenant_id AND g.knowledge_id=k.id AND g.subject='user-a'))
);
DO $$ DECLARE hit text; BEGIN
 IF EXISTS (SELECT 1 FROM visible_documents WHERE id IN ('secret','missing','foreign')) THEN
   RAISE EXCEPTION 'scope leaked unauthorized or policy-missing knowledge';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM visible_documents WHERE id='plain') THEN RAISE EXCEPTION 'inherit lost'; END IF;
 SELECT e.knowledge_id INTO hit FROM embeddings e WHERE e.knowledge_id IN (SELECT id FROM visible_documents) ORDER BY e.embedding <=> '[1,0,0]'::halfvec LIMIT 1;
 IF hit IS DISTINCT FROM 'allowed' THEN RAISE EXCEPTION 'vector ACL top-k failed: %',hit; END IF;
 SELECT e.knowledge_id INTO hit FROM embeddings e WHERE e.knowledge_id IN (SELECT id FROM visible_documents) AND e.content ||| 'ubuntu' ORDER BY paradedb.score(e.id) DESC LIMIT 1;
 IF hit IS DISTINCT FROM 'allowed' THEN RAISE EXCEPTION 'BM25 ACL top-k failed: %',hit; END IF;
END $$;
DELETE FROM policies WHERE tenant_id=1 AND knowledge_id='allowed';
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM visible_documents WHERE id='allowed') THEN
   RAISE EXCEPTION 'policy deletion exposed a protected document';
 END IF;
 IF EXISTS (SELECT 1 FROM embeddings e WHERE e.knowledge_id IN (SELECT id FROM visible_documents) AND e.content ||| 'ubuntu') THEN
   RAISE EXCEPTION 'keyword search included a protected document after policy deletion';
 END IF;
END $$;
ROLLBACK;
