"""Collect exact Go and npm components, integrity records and third-party notices."""
import json
import os
from pathlib import Path
import subprocess as sp

out = Path(os.getenv("OUTPUT", "dist/production"))
fmt = "{{if .Module}}{{if not .Module.Main}}{{.Module.Path}} {{.Module.Version}} {{.Module.Dir}}{{end}}{{end}}"
modules = sp.check_output(["go", "list", "-deps", "-f", fmt, "./cmd/eac", "./cmd/worker"], text=True)
entries = []
notices = []
for row in sorted(set(modules.splitlines())):
    if not row:
        continue
    name, version, directory = row.split(" ", 2)
    content = next(Path(directory).glob("LICENSE*")).read_text()
    notices.append(f"{name} {version}\n{content}")
    entries.append({"type": "library", "name": name, "version": version,
                    "purl": f"pkg:golang/{name}@{version}"})
for base in ("web/apps/console", "sdk/typescript", "tests/standard"):
    lock = json.loads((Path(base) / "package-lock.json").read_text())
    for path, pkg in lock["packages"].items():
        if not path:
            continue
        name = path.split("node_modules/")[-1]
        if not pkg["integrity"].startswith("sha512-"):
            raise ValueError("missing npm integrity")
        license_id = pkg["license"]
        if license_id not in {"MIT", "ISC", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause"}:
            raise ValueError(f"review license for {name}")
        entries.append({"type": "library", "name": name, "version": pkg["version"],
                        "licenses": [{"license": {"id": license_id}}],
                        "properties": [{"name": "eac:source", "value": base},
                                       {"name": "eac:integrity", "value": pkg["integrity"]}]})
        if base == "web/apps/console":
            folder = Path(base) / path
            if folder.exists():
                if name.startswith("@esbuild/"):
                    folder = Path(base) / "node_modules/esbuild"
                license_file = next((file for file in folder.iterdir()
                                     if file.name.lower().startswith("license") and file.is_file()), None)
                if license_file:
                    notices.append(f"{name} {pkg['version']} {license_id}\n{license_file.read_text()}")
                else:
                    notices.append(f"{name} {pkg['version']} {license_id} — review upstream notice")
bom = {"bomFormat": "CycloneDX", "specVersion": "1.5", "version": 1, "components": entries}
(out / "dependencies.cdx.json").write_text(json.dumps(bom, indent=2) + "\n")
(out / "THIRD_PARTY.txt").write_text("\n\n".join(notices))
print(f"{len(entries)} dependency records")
