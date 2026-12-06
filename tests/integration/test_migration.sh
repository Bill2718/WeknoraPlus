#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
pg_id="$(docker run -d --rm -e POSTGRES_PASSWORD=acl-test-only paradedb/paradedb:v0.25.11-pg17)"
trap 'docker rm -f "$pg_id" >/dev/null 2>&1 || true' EXIT
ready=false
for _ in {1..60}; do
  if docker logs "$pg_id" 2>&1 | grep -Fq 'PostgreSQL init process complete; ready for start up.'; then
    if docker exec "$pg_id" pg_isready -U postgres >/dev/null 2>&1; then ready=true; break; fi
  fi
  sleep 1
done
if [[ "$ready" != true ]]; then echo 'Temporary PostgreSQL failed to start' >&2; exit 1; fi
psql=(docker exec -i "$pg_id" psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres)
expect_failure() {
  local expected="$1" output
  shift
  if output=$("$@" 2>&1); then
    echo "expected failure: $expected" >&2; exit 1
  fi
  if [[ "$output" != *"$expected"* ]]; then
    printf 'unexpected failure, expected %s:\n%s\n' "$expected" "$output" >&2; exit 1
  fi
  printf 'Observed expected refusal: %s\n' "$expected"
}
"${psql[@]}" < "$root/tests/integration/migration_fixture.sql"
"${psql[@]}" < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
"${psql[@]}" < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
# A previously inconsistent restrictive row must be repaired on reapply.
"${psql[@]}" <<'SQL'
INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status) VALUES (1,'doc-a','restricted','active');
UPDATE knowledges SET acl_protected=false WHERE id='doc-a';
SQL
"${psql[@]}" < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
"${psql[@]}" <<'SQL'
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-a') IS DISTINCT FROM true THEN RAISE EXCEPTION 'migration did not repair restrictive marker'; END IF;
END $$;
DELETE FROM acl_document_policies WHERE tenant_id=1 AND knowledge_id='doc-a';
UPDATE knowledges SET acl_protected=false WHERE id='doc-a';
SQL
"${psql[@]}" < "$root/tests/integration/migration_assertions.sql"
# A schema-qualified policy update must mark its own knowledge table, even
# when the caller's search_path points at a different schema.
"${psql[@]}" <<'SQL'
CREATE SCHEMA scoped_a;
CREATE SCHEMA scoped_b;
CREATE TABLE scoped_a.knowledges (id varchar(36) PRIMARY KEY, tenant_id integer NOT NULL);
CREATE TABLE scoped_a.users (id varchar(36) PRIMARY KEY);
CREATE TABLE scoped_b.knowledges (id varchar(36) PRIMARY KEY, tenant_id integer NOT NULL);
CREATE TABLE scoped_b.users (id varchar(36) PRIMARY KEY);
INSERT INTO scoped_a.knowledges VALUES ('shared-id',1);
INSERT INTO scoped_b.knowledges VALUES ('shared-id',1);
SQL
for schema in scoped_a scoped_b; do
  docker exec -i -e "PGOPTIONS=-c search_path=$schema,public" "$pg_id" psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
done
docker exec -i -e 'PGOPTIONS=-c search_path=scoped_b,public' "$pg_id" psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres <<'SQL'
INSERT INTO scoped_a.acl_document_policies (tenant_id,knowledge_id,mode,status) VALUES (1,'shared-id','restricted','active');
DO $$ BEGIN
 IF (SELECT acl_protected FROM scoped_a.knowledges WHERE id='shared-id') IS DISTINCT FROM true THEN RAISE EXCEPTION 'policy did not protect its own schema'; END IF;
 IF (SELECT acl_protected FROM scoped_b.knowledges WHERE id='shared-id') IS DISTINCT FROM false THEN RAISE EXCEPTION 'policy changed another schema'; END IF;
END $$;
SQL
# A pre-existing incompatible marker must not be silently accepted.
"${psql[@]}" -c 'CREATE SCHEMA bad_marker; CREATE TABLE bad_marker.knowledges (id varchar(36) PRIMARY KEY, tenant_id integer NOT NULL, acl_protected text); CREATE TABLE bad_marker.users (id varchar(36) PRIMARY KEY)'
expect_failure 'incompatible knowledges.acl_protected column' docker exec -i -e 'PGOPTIONS=-c search_path=bad_marker,public' "$pg_id" psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
# A table with matching names and a primary key but missing ACL checks must fail.
"${psql[@]}" -c "CREATE SCHEMA bad_policy; CREATE TABLE bad_policy.knowledges (id varchar(36) PRIMARY KEY, tenant_id integer NOT NULL); CREATE TABLE bad_policy.users (id varchar(36) PRIMARY KEY); CREATE TABLE bad_policy.acl_document_policies (tenant_id integer NOT NULL, knowledge_id varchar(36) NOT NULL, mode varchar(16) NOT NULL, status varchar(16) NOT NULL, source_id text, source_revision text, version bigint NOT NULL, synced_at timestamptz, expires_at timestamptz, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(), CONSTRAINT pk_acl_document_policies PRIMARY KEY (tenant_id, knowledge_id))"
expect_failure 'incompatible ACL schema: missing constraint acl_document_policies.ck_acl_policy_tenant' docker exec -i -e 'PGOPTIONS=-c search_path=bad_policy,public' "$pg_id" psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
"${psql[@]}" <<'SQL'
DO $$ BEGIN
 IF to_regclass('bad_marker.acl_document_policies') IS NOT NULL THEN RAISE EXCEPTION 'failed marker migration left tables'; END IF;
 IF to_regclass('bad_policy.acl_document_grants') IS NOT NULL THEN RAISE EXCEPTION 'failed policy migration left tables'; END IF;
 IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema='bad_policy' AND table_name='knowledges' AND column_name='acl_protected') THEN RAISE EXCEPTION 'failed policy migration left marker'; END IF;
END $$;
SQL
expect_failure 'document ACL migration cannot be rolled back automatically' "${psql[@]}" < "$root/extensions/document-acl/migrations/000001_document_acl.down.sql"
"${psql[@]}" <<'SQL'
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='doc-b') IS DISTINCT FROM true THEN RAISE EXCEPTION 'refused rollback lost protection'; END IF;
 IF NOT EXISTS (SELECT 1 FROM acl_document_policies WHERE tenant_id=2 AND knowledge_id='doc-b') THEN RAISE EXCEPTION 'refused rollback lost policy'; END IF;
END $$;
SQL
