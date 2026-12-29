"""Create the five standalone viewer archives and SHA256SUMS with Go and Python."""

import argparse
import hashlib
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import zipfile

TARGETS = ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64", "windows-amd64")


def metadata(info):
    info.uid = info.gid = 0
    info.uname = info.gname = ""
    info.mode = 0o755 if info.name == "consortium-viewer" else 0o644
    return info


def package(version, target, host, notices):
    system, arch = target.split("-")
    env = dict(os.environ, GOOS=system, GOARCH=arch, CGO_ENABLED="0")
    windows = system == "windows"
    name = "consortium-viewer.exe" if windows else "consortium-viewer"
    suffix = ".zip" if windows else ".tar.gz"
    archive = Path("dist") / f"consortium-viewer-{target}{suffix}"
    with tempfile.TemporaryDirectory() as tmp:
        binary = Path(tmp) / name
        subprocess.run(
            [
                "go", "build", "-trimpath", "-buildvcs=false",
                "-ldflags", f"-s -w -X main.version={version}",
                "-o", str(binary), "./cmd/consortium-viewer",
            ],
            env=env,
            check=True,
        )
        info = subprocess.check_output(["go", "version", "-m", binary], text=True)
        for flag in ("-trimpath=true", "CGO_ENABLED=0", f"GOOS={system}", f"GOARCH={arch}"):
            if f"build\t{flag}\n" not in info:
                raise SystemExit(f"Expected {flag} for {target}")
        if host == target:
            actual = subprocess.check_output([binary, "--version"], text=True).strip()
            if actual != f"consortium-viewer {version}":
                raise SystemExit(f"Incorrect viewer version: {actual}")
            print(actual)
        files = {name: binary, **notices}
        if windows:
            with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as out:
                for label, file in files.items():
                    out.write(file, label)
        else:
            with tarfile.open(archive, "w:gz") as out:
                for label, file in files.items():
                    out.add(file, label, filter=metadata)
    print(archive)
    return f"{hashlib.sha256(archive.read_bytes()).hexdigest()}  {archive.name}\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version", help="Release tag such as v1.2.3")
    version = parser.parse_args().version
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", version):
        parser.error("Use a version of the form vX.Y.Z")
    system, arch, root = subprocess.check_output(
        ["go", "env", "GOHOSTOS", "GOHOSTARCH", "GOROOT"], text=True
    ).splitlines()
    notices = {}
    for notice in ("LICENSE", "PATENTS"):
        path = Path(root) / notice
        if not path.is_file():
            # Some package managers install notices next to the Go root.
            path = Path(root).parent / notice
        if not path.is_file():
            raise SystemExit(f"Missing Go {notice}")
        notices[f"GO-{notice}"] = path

    dest = Path("dist")
    dest.mkdir(exist_ok=True)
    if any(dest.iterdir()):
        raise SystemExit("Use an empty dist directory to avoid mixing releases")
    checksums = [package(version, target, f"{system}-{arch}", notices) for target in TARGETS]
    (dest / "SHA256SUMS").write_text("".join(checksums), encoding="ascii", newline="\n")


if __name__ == "__main__":
    main()
