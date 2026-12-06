#!/usr/bin/env python3
"""Generate a disposable, hard-coded W00 predicate; never use in production."""
import json
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
out = pathlib.Path(sys.argv[2])
source = root / "upstream/WeKnora/internal/application/repository/retriever/postgres/repository.go"
text = source.read_text()
predicate = "EXISTS (SELECT 1 FROM w00_grants WHERE w00_grants.knowledge_id = embeddings.knowledge_id)"
changes = {
    "\tconds := make([]clause.Expression, 0)": "\tconds := make([]clause.Expression, 0)\n\tconds = append(conds, clause.Expr{SQL: \"" + predicate + "\"})",
    "\twhereParts := make([]string, 0)": "\twhereParts := make([]string, 0)\n\twhereParts = append(whereParts, \"" + predicate + "\")",
}
for old, new in changes.items():
    if text.count(old) != 1:
        raise SystemExit("upstream driver changed: cannot apply W00 overlay")
    text = text.replace(old, new, 1)
out.mkdir(parents=True, exist_ok=True)
(out / "repository.go").write_text(text)
overlay = json.loads((root / "tests/w00/overlay.json").read_text())
overlay["Replace"]["/src/internal/application/repository/retriever/postgres/repository.go"] = "/w00/repository.go"
(out / "overlay.json").write_text(json.dumps(overlay, indent=2) + "\n")
