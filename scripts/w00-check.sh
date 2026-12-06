#!/usr/bin/env bash
# W00 experiments only; success does not mean the ACL extension is complete.
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
python3 -m unittest discover -s "$root/tests/assembly" -v
upstream="$root/upstream/WeKnora"
expected="$(sed -n 's/^commit=//p' "$root/upstream.lock")"
actual="$(git -C "$upstream" rev-parse HEAD)"
if [[ ! "$expected" =~ ^[0-9a-f]{40}$ || "$actual" != "$expected" ]]; then
  echo 'Upstream commit differs from upstream.lock' >&2
  exit 1
fi
if [[ -n "$(git -C "$upstream" status --porcelain)" ]]; then
  echo 'Upstream checkout must be clean' >&2
  exit 1
fi
image=weknora-w00-go:1.26
docker build -t "$image" "$root/tests/w00"
tmp_dir="$(mktemp -d)"
pg_id=""
trap 'if [[ -n "$pg_id" ]]; then docker rm -f "$pg_id" >/dev/null 2>&1 || true; fi; rm -rf -- "$tmp_dir"' EXIT
pg_id="$(docker run -d --rm -e POSTGRES_PASSWORD=w00-only paradedb/paradedb:v0.25.11-pg17)"
ready=false
for _ in {1..60}; do
  if docker logs "$pg_id" 2>&1 | grep -Fq 'PostgreSQL init process complete; ready for start up.'; then
    if docker exec "$pg_id" pg_isready -U postgres >/dev/null 2>&1; then ready=true; break; fi
  fi
  sleep 1
done
if [[ "$ready" != true ]]; then echo 'Temporary PostgreSQL failed to start' >&2; exit 1; fi
common=(-e GOMAXPROCS=2 -v "$root:/project:ro" -v "$upstream:/src:ro" -v weknora-w00-gomod:/go/pkg/mod -v weknora-w00-gocache:/root/.cache/go-build -w /src)
docker exec -i "$pg_id" psql -U postgres -d postgres < "$root/tests/w00/postgres_predicate.sql"
docker exec -i "$pg_id" psql -U postgres -d postgres < "$root/tests/w00/postgres_owner_scope.sql"
docker exec -i "$pg_id" psql -U postgres -d postgres < "$root/tests/w00/postgres_resource_origins.sql"
docker exec -i "$pg_id" psql -U postgres -d postgres < "$root/tests/w00/postgres_hnsw.sql"
docker run --rm "${common[@]}" "$image" go build -p 2 -o /tmp/weknora-server ./cmd/server
docker run --rm "${common[@]}" "$image" go test -p 2 -overlay=/project/tests/w00/overlay.json -run '^TestW00(HandlerDecoratedService|RegistryDecoratorWiring)$' -count=1 ./internal/handler ./internal/application/service/retriever
docker run --rm "${common[@]}" "$image" go test -p 2 -overlay=/project/tests/w00/overlay.json -run '^(TestResolveAPIPrincipal|TestW00ExternalPrincipalContext)' -count=1 ./internal/middleware
docker run --rm "${common[@]}" "$image" go test -p 2 -run '^(TestPresignedFile_(GET_ReturnsContent|InvalidSig_403)|TestResourceGrantServesShortPublicURL|TestServeFilesRejectsCrossTenantPath)$' -count=1 ./internal/router
docker run --rm --network "container:$pg_id" "${common[@]}" -e 'WEKNORA_W00_POSTGRES_DSN=host=127.0.0.1 user=postgres password=w00-only dbname=postgres sslmode=disable' "$image" go test -p 2 -overlay=/project/tests/w00/overlay.json -run '^TestW00NativeLifecycleKeepsProtectedMarker$' -count=1 ./internal/application/repository
docker run --rm --network "container:$pg_id" "${common[@]}" -e 'WEKNORA_W00_POSTGRES_DSN=host=127.0.0.1 user=postgres password=w00-only dbname=postgres sslmode=disable' "$image" go test -p 2 -overlay=/project/tests/w00/overlay.json -run '^TestW00ParseKeepsProtectedMarker$' -count=1 ./internal/application/service
docker run --rm --network "container:$pg_id" "${common[@]}" -e 'WEKNORA_RETRIEVER_TEST_PARADEDB_DSN=host=127.0.0.1 user=postgres password=w00-only dbname=postgres sslmode=disable' "$image" go test -p 2 -run '^TestKeywordsRetrieveWithQuestionGenerationOff$' -count=1 ./internal/application/repository/retriever/postgres
python3 "$root/tests/w00/build_driver_overlay.py" "$root" "$tmp_dir"
docker run --rm --network "container:$pg_id" "${common[@]}" -v "$tmp_dir:/w00:ro" -e 'WEKNORA_W00_POSTGRES_DSN=host=127.0.0.1 user=postgres password=w00-only dbname=postgres sslmode=disable' "$image" go test -p 2 -overlay=/w00/overlay.json -run '^TestW00DriverPredicateBeforeTopK$' -count=1 ./internal/application/repository/retriever/postgres
python3 "$root/tests/w00/build_file_overlay.py" "$root" "$tmp_dir"
docker run --rm "${common[@]}" -v "$tmp_dir:/w00:ro" "$image" go test -p 2 -overlay=/w00/overlay.json -run '^TestW00(RestrictedFileRoutes|ScopedFileRoutes|EmbedFileRoute)$' -count=1 ./internal/router
mkdir -p "$tmp_dir/probe/backend" "$tmp_dir/probe/frontend" "$tmp_dir/probe/migrations" \
  "$tmp_dir/probe-patches" "$tmp_dir/reference/internal/container"
cp "$root/tests/w00/assembly/probe.go" "$root/tests/w00/assembly/probe_test.go" "$tmp_dir/probe/backend/"
cp -R "$root/extensions/document-acl/backend/policy" "$root/extensions/document-acl/backend/store" "$tmp_dir/probe/backend/"
cp "$root/extensions/document-acl/backend/go.mod" "$root/extensions/document-acl/backend/go.sum" "$tmp_dir/probe/backend/"
cp "$upstream/internal/container/container.go" "$tmp_dir/reference/internal/container/container.go"
python3 "$root/tests/w00/build_assembly.py" "$root" "$tmp_dir/reference"
python3 - "$tmp_dir/reference/internal/container/container.go" <<'PY_ASSEMBLY'
import pathlib
import sys
path = pathlib.Path(sys.argv[1])
source = path.read_text()
old = '"github.com/Tencent/WeKnora/internal/documentaclprobe"'
new = 'documentaclprobe "github.com/Tencent/WeKnora/internal/documentacl"'
if source.count(old) != 1:
    raise SystemExit("W00 probe import changed")
path.write_text(source.replace(old, new, 1))
PY_ASSEMBLY
if diff -u --label a/internal/container/container.go --label b/internal/container/container.go \
  "$upstream/internal/container/container.go" "$tmp_dir/reference/internal/container/container.go" > "$tmp_dir/probe-patches/001-probe.patch"; then
  echo 'W00 probe patch is unexpectedly empty' >&2; exit 1
else
  result=$?
  if [[ "$result" -ne 1 ]]; then echo 'Could not generate W00 probe patch' >&2; exit "$result"; fi
fi
python3 "$root/scripts/assemble.py" --extension "$tmp_dir/probe" --patches "$tmp_dir/probe-patches" --output "$tmp_dir/assembled"
assembled=(-e GOMAXPROCS=2 -v "$tmp_dir/assembled:/src:ro" -v weknora-w00-gomod:/go/pkg/mod -v weknora-w00-gocache:/root/.cache/go-build -w /src)
docker run --rm "${assembled[@]}" "$image" go test -p 2 -count=1 ./internal/documentacl/...
docker run --rm "${assembled[@]}" "$image" go build -p 2 -o /tmp/weknora-w00-server ./cmd/server
