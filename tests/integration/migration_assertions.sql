\set ON_ERROR_STOP on
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-a') IS DISTINCT FROM false THEN RAISE EXCEPTION 'existing document must default to unprotected'; END IF;
END $$;
BEGIN;
INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status,version) VALUES (1,'doc-a','restricted','active',1);
ROLLBACK;
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-a') IS DISTINCT FROM false THEN RAISE EXCEPTION 'rolled-back policy left marker set'; END IF;
 IF EXISTS (SELECT 1 FROM acl_document_policies WHERE knowledge_id='doc-a') THEN RAISE EXCEPTION 'rolled-back policy persisted'; END IF;
END $$;
INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status,version) VALUES (1,'doc-a','restricted','active',1);
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-a') IS DISTINCT FROM true THEN RAISE EXCEPTION 'restricted policy did not set protection marker'; END IF;
END $$;
INSERT INTO acl_document_grants (tenant_id,knowledge_id,subject_type,subject_id,identity_namespace) VALUES
 (1,'doc-a','user','user-a',''), (1,'doc-a','api_key','key-1',''),
 (1,'doc-a','mcp_endpoint','endpoint-1',''), (1,'doc-a','external_user','ext-1','demo:one'),
 (1,'doc-a','external_group','group-1','demo:one'), (1,'doc-a','external_org','org-1','demo:one');
INSERT INTO acl_external_identities (tenant_id,user_id,identity_namespace,external_subject_type,external_subject_id,status) VALUES (1,'user-a','demo:one','user','external-a','active');
DO $$ BEGIN
 BEGIN
  INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status) VALUES (2,'doc-a','restricted','active');
  RAISE EXCEPTION 'cross-tenant document policy accepted';
 EXCEPTION WHEN foreign_key_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status) VALUES (2,'doc-b','invalid','active');
  RAISE EXCEPTION 'invalid mode accepted';
 EXCEPTION WHEN check_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_document_grants (tenant_id,knowledge_id,subject_type,subject_id,identity_namespace) VALUES (1,'doc-a','user','user-a','');
  RAISE EXCEPTION 'duplicate grant accepted';
 EXCEPTION WHEN unique_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_document_grants (tenant_id,knowledge_id,subject_type,subject_id,identity_namespace) VALUES (1,'doc-a','unknown','id','');
  RAISE EXCEPTION 'unknown subject type accepted';
 EXCEPTION WHEN check_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status) VALUES (2,'doc-b','external','invalid');
  RAISE EXCEPTION 'invalid policy status accepted';
 EXCEPTION WHEN check_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_external_identities (tenant_id,user_id,identity_namespace,external_subject_type,external_subject_id,status) VALUES (1,'user-a','demo:one','user','external-a','active');
  RAISE EXCEPTION 'duplicate external identity accepted';
 EXCEPTION WHEN unique_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_external_identities (tenant_id,user_id,identity_namespace,external_subject_type,external_subject_id,status) VALUES (1,'missing-user','demo:one','user','external-b','active');
  RAISE EXCEPTION 'mapping to nonexistent user accepted';
 EXCEPTION WHEN foreign_key_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_document_grants (tenant_id,knowledge_id,subject_type,subject_id,identity_namespace) VALUES (1,'doc-a','external_user','foreign','');
  RAISE EXCEPTION 'external grant without namespace accepted';
 EXCEPTION WHEN check_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_document_grants (tenant_id,knowledge_id,subject_type,subject_id,identity_namespace) VALUES (2,'doc-b','user','user-a','');
  RAISE EXCEPTION 'grant without policy accepted';
 EXCEPTION WHEN foreign_key_violation THEN NULL; END;
 BEGIN
  INSERT INTO acl_external_identities (tenant_id,user_id,identity_namespace,external_subject_type,external_subject_id,status) VALUES (1,'user-a','','group','g','active');
  RAISE EXCEPTION 'identity without namespace accepted';
 EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
DELETE FROM acl_document_policies WHERE tenant_id=1 AND knowledge_id='doc-a';
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-a') IS DISTINCT FROM true THEN RAISE EXCEPTION 'policy deletion removed protection marker'; END IF;
 IF EXISTS (SELECT 1 FROM acl_document_grants WHERE tenant_id=1 AND knowledge_id='doc-a') THEN RAISE EXCEPTION 'orphan grant remains'; END IF;
END $$;

-- Transitioning from inherit to an external policy also sets the marker.
INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status) VALUES (2,'doc-b','inherit','active');
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-b') IS DISTINCT FROM false THEN RAISE EXCEPTION 'inherit policy unexpectedly protected document'; END IF;
END $$;
UPDATE acl_document_policies SET mode='external', status='pending', source_id='connector-1' WHERE tenant_id=2 AND knowledge_id='doc-b';
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-b') IS DISTINCT FROM true THEN RAISE EXCEPTION 'external policy did not protect document'; END IF;
END $$;
UPDATE acl_document_policies SET mode='inherit', status='active' WHERE tenant_id=2 AND knowledge_id='doc-b';
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-b') IS DISTINCT FROM true THEN RAISE EXCEPTION 'inherit transition cleared marker implicitly'; END IF;
END $$;
