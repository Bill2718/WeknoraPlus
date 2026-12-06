#!/usr/bin/env python3
"""Generate W00-only file guards. This is not an ACL implementation."""
import json
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
out = pathlib.Path(sys.argv[2])
source = root / "upstream/WeKnora/internal/router/files.go"
text = source.read_text()
anchors = {
    '\t\tbackendID, provider := parseStorageTarget(filePath)\n\t\tfileSvc, resolvedProvider, ok := filesvc.ResolveTenantFileServiceWithFallback(': 'filePath',
    '\t\ttenant, err := tenantService.GetTenantByID(ctx, resource.TenantID)': 'resource.PhysicalPath',
    '\t\ttenant, err := tenantService.GetTenantByID(ctx, tenantID)': 'filePath',
    '\tctx := types.WithExecutionTenant(c.Request.Context(), file.OwnerTenantID)': 'file.Path',
    "\t\t// EmbedAuth installed the channel's workspace; storage always runs as": "file.Path",
}
for anchor, argument in anchors.items():
    if text.count(anchor) != 1:
        raise SystemExit("upstream file route changed: cannot apply W00 overlay")
    condition = 'w00TestProtected(' + argument + ')'
    if 'ResolveTenantFileServiceWithFallback' in anchor or 'WithExecutionTenant' in anchor:
        condition += ' && !w00TestAllowed(c.Request.Context())'
    indent = '\t\t' if anchor.startswith('\t\t') else '\t'
    guard = indent + 'if ' + condition + ' { c.Status(http.StatusNotFound); return }\n'
    text = text.replace(anchor, guard + anchor, 1)
out.mkdir(parents=True, exist_ok=True)
(out / "files.go").write_text(text)
overlay = json.loads((root / "tests/w00/overlay.json").read_text())
overlay["Replace"]["/src/internal/router/files.go"] = "/w00/files.go"
(out / "overlay.json").write_text(json.dumps(overlay, indent=2) + "\n")
