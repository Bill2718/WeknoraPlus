\set ON_ERROR_STOP on
BEGIN;
CREATE SCHEMA w00_origins;
SET LOCAL search_path = w00_origins, public;
-- Simplified columns mirror upstream resource and knowledge relationships.
CREATE TABLE knowledges (id text PRIMARY KEY, tenant_id bigint NOT NULL, file_path text, deleted_at timestamptz);
CREATE TABLE resources (id text PRIMARY KEY, tenant_id bigint NOT NULL, handle text NOT NULL, physical_path text NOT NULL, state text NOT NULL, deleted_at timestamptz);
CREATE TABLE resource_bindings (resource_id text NOT NULL, tenant_id bigint NOT NULL, owner_type text NOT NULL, owner_id text NOT NULL);
INSERT INTO knowledges VALUES
 ('doc-a',1,'resource://shared',NULL), ('doc-b',1,NULL,NULL),
 ('doc-raw',1,'local://1/original.pdf',NULL), ('deleted',1,NULL,now()),
 ('other-tenant',2,NULL,NULL);
INSERT INTO resources VALUES
 ('shared',1,'shared','local://1/shared.png','active',NULL),
 ('raw',1,'raw','local://1/original.pdf','active',NULL),
 ('unknown',1,'unknown','local://1/unknown.png','active',NULL);
INSERT INTO resource_bindings VALUES
 ('shared',1,'knowledge','doc-a'), ('shared',1,'knowledge','doc-b'),
 ('shared',1,'knowledge','deleted'), ('shared',2,'knowledge','other-tenant');
CREATE VIEW known_origins AS
 SELECT r.id AS resource_id, k.id AS knowledge_id
 FROM resources r JOIN knowledges k ON k.tenant_id=r.tenant_id
   AND (k.file_path = 'resource://' || r.handle OR k.file_path = r.physical_path)
 WHERE r.state='active' AND r.deleted_at IS NULL AND k.deleted_at IS NULL
 UNION
 SELECT r.id, k.id
 FROM resources r JOIN resource_bindings b ON b.resource_id=r.id AND b.tenant_id=r.tenant_id AND b.owner_type='knowledge'
 JOIN knowledges k ON k.id=b.owner_id AND k.tenant_id=r.tenant_id
 WHERE r.state='active' AND r.deleted_at IS NULL AND k.deleted_at IS NULL;
DO $$ BEGIN
 IF (SELECT array_agg(knowledge_id ORDER BY knowledge_id) FROM known_origins WHERE resource_id='shared')
    IS DISTINCT FROM ARRAY['doc-a','doc-b'] THEN RAISE EXCEPTION 'shared origins are incomplete or cross tenant'; END IF;
 IF (SELECT array_agg(knowledge_id) FROM known_origins WHERE resource_id='raw')
    IS DISTINCT FROM ARRAY['doc-raw'] THEN RAISE EXCEPTION 'raw source origin missing'; END IF;
 IF EXISTS (SELECT 1 FROM known_origins WHERE resource_id='unknown') THEN RAISE EXCEPTION 'unknown origin was inferred'; END IF;
END $$;
ROLLBACK;
