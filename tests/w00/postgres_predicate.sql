\set ON_ERROR_STOP on
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_search;
BEGIN;
CREATE SCHEMA w00_acl_predicate;
SET LOCAL search_path = w00_acl_predicate, public;
CREATE TABLE embeddings (id serial PRIMARY KEY, tenant_id int NOT NULL, knowledge_id text NOT NULL, content text NOT NULL, embedding halfvec(3) NOT NULL);
CREATE TABLE grants (tenant_id int NOT NULL, knowledge_id text NOT NULL, subject text NOT NULL, PRIMARY KEY (tenant_id, knowledge_id, subject));
CREATE INDEX embeddings_bm25_idx ON embeddings USING bm25 (id, content, knowledge_id) WITH (key_field='id');
INSERT INTO embeddings (tenant_id,knowledge_id,content,embedding) VALUES
 (1,'secret','ubuntu ubuntu ubuntu ubuntu','[1,0,0]'),
 (1,'allowed','ubuntu guide','[0.9,0.1,0]'),
 (2,'allowed','ubuntu ubuntu ubuntu ubuntu ubuntu','[1,0,0]');
INSERT INTO grants VALUES (1,'allowed','user-a'),(2,'allowed','other');
-- The closest row is forbidden: LIMIT must still return the authorized row.
DO $$ DECLARE hit text; BEGIN
 SELECT e.knowledge_id INTO hit FROM embeddings e WHERE e.tenant_id=1 AND EXISTS (SELECT 1 FROM grants g WHERE g.tenant_id=e.tenant_id AND g.knowledge_id=e.knowledge_id AND g.subject='user-a') ORDER BY e.embedding <=> '[1,0,0]'::halfvec LIMIT 1;
 IF hit IS DISTINCT FROM 'allowed' THEN RAISE EXCEPTION 'vector ACL failed: %',hit; END IF;
END $$;
DO $$ DECLARE hit text; BEGIN
 SELECT e.knowledge_id INTO hit FROM embeddings e WHERE e.tenant_id=1 AND e.content ||| 'ubuntu' AND EXISTS (SELECT 1 FROM grants g WHERE g.tenant_id=e.tenant_id AND g.knowledge_id=e.knowledge_id AND g.subject='user-a') ORDER BY paradedb.score(e.id) DESC LIMIT 1;
 IF hit IS DISTINCT FROM 'allowed' THEN RAISE EXCEPTION 'BM25 ACL failed: %',hit; END IF;
END $$;
-- Verify the fixture actually places the forbidden document first without ACL.
DO $$ DECLARE hit text; BEGIN
 SELECT e.knowledge_id INTO hit FROM embeddings e WHERE e.tenant_id=1 ORDER BY e.embedding <=> '[1,0,0]'::halfvec LIMIT 1;
 IF hit IS DISTINCT FROM 'secret' THEN RAISE EXCEPTION 'invalid vector fixture: %',hit; END IF;
 SELECT e.knowledge_id INTO hit FROM embeddings e WHERE e.tenant_id=1 AND e.content ||| 'ubuntu' ORDER BY paradedb.score(e.id) DESC LIMIT 1;
 IF hit IS DISTINCT FROM 'secret' THEN RAISE EXCEPTION 'invalid BM25 fixture: %',hit; END IF;
 IF EXISTS (SELECT 1 FROM embeddings e WHERE e.tenant_id=1 AND EXISTS (SELECT 1 FROM grants g WHERE g.tenant_id=e.tenant_id AND g.knowledge_id=e.knowledge_id AND g.subject='nobody')) THEN RAISE EXCEPTION 'empty scope leaked'; END IF;
END $$;
-- Separate marker experiment: policy loss must not turn a protected row public.
CREATE TABLE knowledge_fixture (id text PRIMARY KEY, acl_protected boolean NOT NULL DEFAULT false);
CREATE TABLE policy_fixture (knowledge_id text PRIMARY KEY REFERENCES knowledge_fixture(id), mode text NOT NULL);
INSERT INTO knowledge_fixture VALUES ('ordinary', false), ('restricted', true);
INSERT INTO policy_fixture VALUES ('restricted', 'restricted');
DELETE FROM policy_fixture WHERE knowledge_id = 'restricted';
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM knowledge_fixture k LEFT JOIN policy_fixture p ON p.knowledge_id=k.id WHERE k.id='restricted' AND (NOT k.acl_protected OR p.mode='inherit')) THEN
   RAISE EXCEPTION 'missing policy exposed a protected document';
 END IF;
 IF NOT EXISTS (SELECT 1 FROM knowledge_fixture k LEFT JOIN policy_fixture p ON p.knowledge_id=k.id WHERE k.id='ordinary' AND (NOT k.acl_protected OR p.mode='inherit')) THEN
   RAISE EXCEPTION 'ordinary inherit document was denied';
 END IF;
END $$;
ROLLBACK;
