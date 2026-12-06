#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/../.." && pwd)"
pg_id="$(docker run -d --rm -e POSTGRES_PASSWORD=acl-test-only paradedb/paradedb:v0.25.11-pg17)"
trap 'docker rm -f "$pg_id" >/dev/null 2>&1 || true' EXIT
ready=false
for _ in {1..60}; do
  if docker logs "$pg_id" 2>&1 | grep -Fq 'PostgreSQL init process complete; ready for start up.' && docker exec "$pg_id" pg_isready -U postgres >/dev/null 2>&1; then ready=true; break; fi
  sleep 1
done
if [[ "$ready" != true ]]; then echo 'Temporary PostgreSQL failed to start' >&2; exit 1; fi
psql=(docker exec -i "$pg_id" psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres)
"${psql[@]}" < "$root/tests/integration/migration_fixture.sql"
"${psql[@]}" -c 'ALTER TABLE knowledges ADD COLUMN knowledge_base_id text'
"${psql[@]}" < "$root/extensions/document-acl/migrations/000001_document_acl.up.sql"
docker run --rm --network "container:$pg_id" -e WEKNORA_ACL_TEST_DSN='host=127.0.0.1 user=postgres password=acl-test-only dbname=postgres sslmode=disable' -v "$root/extensions/document-acl/backend:/module" -v weknora-w00-gomod:/go/pkg/mod -v weknora-w00-gocache:/root/.cache/go-build -w /module weknora-w00-go:1.26 go test -count=1 ./...
