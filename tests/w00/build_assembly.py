#!/usr/bin/env python3
"""Add a disposable W00-only provider to a clean archived upstream tree."""
import pathlib
import shutil
import sys

root = pathlib.Path(sys.argv[1])
tree = pathlib.Path(sys.argv[2])
target = tree / "internal/documentaclprobe"
target.mkdir(parents=True)
for name in ("probe.go", "probe_test.go"):
    shutil.copyfile(root / "tests/w00/assembly" / name, target / name)
container = tree / "internal/container/container.go"
text = container.read_text()
changes = {
    '\tmodelruntime "github.com/Tencent/WeKnora/internal/models/runtime"': '\t"github.com/Tencent/WeKnora/internal/documentaclprobe"\n\tmodelruntime "github.com/Tencent/WeKnora/internal/models/runtime"',
    '\tlogger.Debugf(ctx, "[Container] Starting container initialization...")': '\tlogger.Debugf(ctx, "[Container] Starting container initialization...")\n\tmust(container.Provide(documentaclprobe.NewProvider))\n\tmust(container.Invoke(func(p *documentaclprobe.Provider) { if !p.Ready() { panic("W00 probe not ready") } }))',
}
for old, new in changes.items():
    if text.count(old) != 1:
        raise SystemExit("upstream container changed: cannot assemble W00 probe")
    text = text.replace(old, new, 1)
container.write_text(text)
