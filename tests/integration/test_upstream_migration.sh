#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
upstream="$root/upstream/WeKnora"
expected="$(sed -n 's/^commit=//p' "$root/upstream.lock")"
if [[ "$(git -C "$upstream" rev-parse HEAD)" != "$expected" ]] || [[ -n "$(git -C "$upstream" status --porcelain)" ]]; then
  echo 'The upstream checkout must be clean and match upstream.lock' >&2; exit 1
fi
docker build -t weknora-w00-go:1.26 "$root/tests/w00" >/dev/null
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
docker run --rm --network "container:$pg_id" -e GOMAXPROCS=2 \
  -e 'WEKNORA_ACL_UPSTREAM_DSN=postgres://postgres:acl-test-only@127.0.0.1:5432/postgres?sslmode=disable&options=-c%20app.skip_embedding=false' \
  -v "$root:/project:ro" -v "$upstream:/src:ro" -v weknora-w00-gomod:/go/pkg/mod -v weknora-w00-gocache:/root/.cache/go-build \
  -w /src weknora-w00-go:1.26 go test -p 2 -overlay=/project/tests/w00/overlay.json -run '^TestDocumentACLUpstreamSchemaFixture$' -count=1 ./internal/database
psql=(docker exec -i "$pg_id" psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres)
"${psql[@]}" < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
"${psql[@]}" < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
"${psql[@]}" <<'SQL'
DO $$ BEGIN
 IF NOT EXISTS (SELECT 1 FROM schema_migrations WHERE version=142 AND dirty=false) THEN RAISE EXCEPTION 'upstream migration baseline is not 142'; END IF;
END $$;
INSERT INTO knowledges (id,tenant_id,knowledge_base_id,type,title,source) VALUES ('w00-acl-doc',1,'w00-kb','file','fixture','local');
INSERT INTO acl_document_policies (tenant_id,knowledge_id,mode,status) VALUES (1,'w00-acl-doc','restricted','active');
DO $$ BEGIN
 IF (SELECT acl_protected FROM knowledges WHERE id='w00-acl-doc') IS DISTINCT FROM true THEN RAISE EXCEPTION 'upstream document not protected'; END IF;
END $$;
SQL
