"""Build a desktop package in a fresh source tree without installing anything."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import string
import subprocess
import tempfile

from linux_runtime import stage_runtime


ROOT = Path(__file__).resolve().parents[1]
DIST = ROOT / "dist"
TARGETS = {
    "linux-arm64": ("linux/arm64", "appimage", "linux-arm64.AppImage"),
    "linux-amd64": ("linux/amd64", "appimage", "linux-amd64.AppImage"),
    "macos": ("darwin/universal", "dmg", "macos-universal.dmg"),
    "windows": ("windows/amd64", "nsis", "windows-amd64.exe"),
}


def sha256(path, prefix=b""):
    digest = hashlib.sha256(prefix)
    with path.open("rb") as f:
        for block in iter(lambda: f.read(1024 * 1024), b""):
            digest.update(block)
    return digest.hexdigest()


def go_notices(platform):
    root = Path(subprocess.check_output(["go", "env", "GOROOT"], text=True).strip())
    for filename in ("LICENSE", "PATENTS"):
        path = root / filename
        if not path.is_file():
            path = root.parent / filename
        yield "Go " + filename, path
    system, arch = platform.split("/")
    env = dict(os.environ, GOOS=system, GOARCH="arm64" if arch == "universal" else arch, CGO_ENABLED="0")
    modules = subprocess.check_output(
        ["go", "list", "-deps", "-buildvcs=false", "-mod=readonly", "-tags=production,purego",
         "-f", "{{if and .Module (not .Module.Main)}}{{.Module.Path}} {{.Module.Dir}}{{end}}",
         "./cmd/consortium-viewer"], cwd=ROOT, env=env, text=True,
    )
    for entry in sorted(set(modules.splitlines())):
        if not entry:
            continue
        name, directory = entry.split(" ", 1)
        folder = Path(directory)
        for filename in ("LICENSE", "LICENSE.txt", "LICENSE.md"):
            if (folder / filename).is_file():
                yield name, folder / filename
                break
        else:
            raise ValueError(f"Missing license for {name}")
        if system == "windows" and name == "github.com/wailsapp/wails/v3":
            for path in ("internal/webview2/webviewloader/LICENSE", "internal/go-common-file-dialog/LICENSE"):
                yield name + "/" + path, folder / path


def prepare(stage, version, platform, runtime):
    for name in ("go.mod", "go.sum"):
        shutil.copy2(ROOT / name, stage)
    for name in ("cmd", "internal", "web", "scripts/desktop"):
        shutil.copytree(ROOT / name, stage / name)
    config = (stage / "scripts/desktop/wails.yaml.in").read_text(encoding="utf-8")
    (stage / "wails.yaml").write_text(string.Template(config).substitute(version=version), encoding="utf-8")
    notes = {}
    for name, license_file in [*go_notices(platform), *runtime]:
        notes[name] = license_file.read_text(encoding="utf-8")
    (stage / "web/static/notices.json").write_text(json.dumps(notes, ensure_ascii=False), encoding="utf-8")


def package(target, version, linux_root):
    platform, fmt, suffix = TARGETS[target]
    name = f"consortium-viewer-{version}-{suffix}"
    DIST.mkdir(exist_ok=True)
    if (DIST / name).exists():
        raise SystemExit(f"{name} already exists in dist")
    module = json.loads(subprocess.check_output(["go", "mod", "edit", "-json"], cwd=ROOT))
    pinned = next(dep["Version"] for dep in module["Require"] if dep["Path"] == "github.com/wailsapp/wails/v3")
    cli = subprocess.check_output(["wails3", "version"], stderr=subprocess.STDOUT, text=True).strip()
    if cli != pinned:
        raise SystemExit(f"Use wails3 {pinned} to match go.mod (found {cli})")
    with tempfile.TemporaryDirectory(prefix="viewer-package-") as temp:
        stage = Path(temp)
        runtime = ()
        if fmt == "appimage":
            arch = platform.split("/")[1]
            runtime = stage_runtime(stage / "linux-runtime", arch, linux_root)
        prepare(stage, version, platform, runtime)
        env = dict(os.environ, WAILS_EXP_USE_WAKE="1", CGO_ENABLED="0")
        subprocess.run(["wails3", "build", target], env=env, cwd=stage, check=True)
        # The receipt names the final artifact, not a cached intermediate.
        receipt = json.loads((stage / ".wails/artifacts/receipt.json").read_text(encoding="utf-8"))
        [artifact] = receipt["artifacts"]
        src = stage / artifact["path"]
        # Wails receipts also hash the file mode. Published SHA256SUMS and
        # package managers must use the plain file bytes instead.
        mode = f"{src.stat().st_mode & 0o777:o}\0".encode("ascii")
        if (artifact["target"], artifact["format"], artifact["digest"]) != (platform, fmt, "sha256:" + sha256(src, mode)):
            raise SystemExit("Unexpected package target, format or checksum")
        shutil.copy2(src, DIST / name)
        print(f"{sha256(DIST / name)}  {name}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version", help="vX.Y.Z")
    parser.add_argument("target", choices=TARGETS)
    parser.add_argument("--linux-root", type=Path, default=Path("/"), help="clean directory of unpacked Ubuntu runtime packages for the target CPU")
    args = parser.parse_args()
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", args.version):
        parser.error("version must be vX.Y.Z")
    package(args.target, args.version[1:], args.linux_root.resolve())
