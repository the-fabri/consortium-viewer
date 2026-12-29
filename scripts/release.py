"""Calculate checksums and local package-manager metadata from final release files."""

import argparse
import json
import re
from string import Template

from package import DIST, ROOT, TARGETS, sha256


def winget(version, installer, digest, license_name):
    package_id = "Fabri.ConsortiumViewer"
    project = "https://github.com/the-fabri/consortium-viewer"
    out = DIST / "winget" / package_id / version
    out.mkdir(parents=True, exist_ok=True)
    common = f"PackageIdentifier: {package_id}\nPackageVersion: {version}\n"
    for suffix, kind, fields in (
        ("", "version", "DefaultLocale: en-US"),
        (".locale.en-US", "defaultLocale", f"""PackageLocale: en-US
Publisher: Fabri
PublisherUrl: https://github.com/the-fabri
PackageName: Consortium Viewer
PackageUrl: {project}
License: {json.dumps(license_name, ensure_ascii=False)}
ShortDescription: Observe a consortium and optionally join its conversations."""),
        (".installer", "installer", f"""InstallerType: nullsoft
Scope: user
Installers:
  - Architecture: x64
    InstallerUrl: {project}/releases/download/v{version}/{installer}
    InstallerSha256: {digest.upper()}"""),
    ):
        text = common + fields + f"\nManifestType: {kind}\nManifestVersion: 1.12.0\n"
        (out / f"{package_id}{suffix}.yaml").write_text(text, encoding="utf-8", newline="\n")


def collect(version, license_name):
    names = {key: f"consortium-viewer-{version}-{v[2]}" for key, v in TARGETS.items()}
    hashes = {key: sha256(DIST / name) for key, name in names.items()}
    checksums = "".join(f"{hashes[k]}  {names[k]}\n" for k in sorted(names))
    (DIST / "SHA256SUMS").write_text(checksums, encoding="ascii", newline="\n")
    template = (ROOT / "scripts/desktop/consortium-viewer.rb.in").read_text(encoding="utf-8")
    cask = Template(template).substitute(
        version=version, macos=hashes["macos"], arm64=hashes["linux-arm64"], amd64=hashes["linux-amd64"]
    )
    (DIST / "consortium-viewer.rb").write_text(cask, encoding="utf-8", newline="\n")
    if license_name:
        winget(version, names["windows"], hashes["windows"], license_name)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version", help="vX.Y.Z")
    parser.add_argument("--winget-license", help="Also generate WinGet manifests with the publisher's license name")
    args = parser.parse_args()
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", args.version):
        parser.error("version must be vX.Y.Z")
    collect(args.version[1:], args.winget_license)
