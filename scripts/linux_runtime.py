"""Stage a Debian/Ubuntu GTK runtime for the AppImage packager."""

import os
from pathlib import Path
import re
import shutil
import subprocess


def runtime_notices(base, sources, triplet):
    docs = base / "usr/share/doc"
    if base == Path("/"):
        # dpkg may record either /lib or /usr/lib on a merged-/usr system.
        # Query both trees once. One wildcard per library makes dpkg scan
        # its entire database hundreds of times.
        listing = subprocess.check_output(
            ["dpkg-query", "-S", f"*/lib/{triplet}/*", "/usr/share/glib-2.0/schemas/*"], text=True
        )
        owners = {}
        for line in listing.splitlines():
            package, _, path = line.partition(": ")
            owners[path.removeprefix("/usr")] = package.split(":", 1)[0]
        packages = {owners[str(p).removeprefix("/usr")] for p in sources}
    else:
        # An unpacked runtime has no dpkg database. --linux-root is a clean
        # directory containing only the target runtime's extracted packages.
        packages = {p.name for p in docs.iterdir() if p.is_dir()}
    if not packages:
        raise ValueError("No runtime package notices found")
    for name in sorted(packages):
        path = docs / name / "copyright"
        if not path.resolve().is_relative_to(docs):
            raise ValueError(f"Unexpected runtime notice location for {name}")
        yield name, path
    # Ubuntu copyright files can refer to these texts by path.
    for path in sorted(Path("/usr/share/common-licenses").iterdir()):
        if path.is_file() and not path.is_symlink():
            yield str(path), path


def stage_runtime(destination, arch, base=Path("/")):
    # Keep the same /usr/lib paths that WebKit compiled in. Searching through
    # /lib first on merged-/usr hosts would relocate only a suffix of the
    # helper path, leaving WebKit looking for /usr././webkitgtk-6.0/...
    triplet = {"amd64": "x86_64-linux-gnu", "arm64": "aarch64-linux-gnu"}[arch]
    lib = Path("usr/lib") / triplet
    src, out = base / lib, destination / lib
    out.mkdir(parents=True)
    schemas = Path("usr/share/glib-2.0/schemas")
    if base == Path("/"):
        paths = subprocess.check_output(
            ["dpkg-query", "-L", "libgtk-4-common", "gsettings-desktop-schemas"], text=True
        )
        files = [Path(p) for p in paths.splitlines() if Path(p).parent == base / schemas]
    else:
        files = list((base / schemas).iterdir())
    sources = [p for p in files if p.name.endswith((".xml", ".gschema.override"))]
    (destination / schemas).mkdir(parents=True)
    for source in sources:
        shutil.copy2(source, destination / schemas)
    subprocess.run(["glib-compile-schemas", "--strict", destination / schemas], check=True)

    # Only include modules the viewer uses, not arbitrary plugins installed
    # on the build machine. GIO uses this module for TLS.
    helpers = Path("webkitgtk-6.0")
    shutil.copytree(src / helpers, out / helpers)
    tls = Path("gio/modules/libgiognutls.so")
    (out / tls.parent).mkdir(parents=True)
    shutil.copy2(src / tls, out / tls)
    (out / tls.parent / "giomodule.cache").write_text("libgiognutls.so: gio-tls-backend\n")

    # Inspect ELF metadata without running the target binaries. This also
    # permits a foreign-architecture runtime prepared from distro packages.
    pending = [Path(name) for name in (
        "libglib-2.0.so.0", "libgobject-2.0.so.0", "libgio-2.0.so.0", "libsoup-3.0.so.0",
        "libgtk-4.so.1", "libwebkitgtk-6.0.so.4", "libjavascriptcoregtk-6.0.so.1", "libX11.so.6",
    )]
    pending.extend(p.relative_to(out) for p in (out / helpers).rglob("*") if p.is_file())
    pending.append(tls)
    seen = set()
    while pending:
        name = pending.pop()
        if name in seen:
            continue
        seen.add(name)
        source = src / name
        if name.parent == Path("."):
            # Some unpacked packages still install under /lib.
            if not source.exists():
                source = base / "lib" / triplet / name
            shutil.copy2(source, out / name)
        sources.append(source)
        dynamic = subprocess.check_output(
            ["readelf", "-d", out / name], env=dict(os.environ, LC_ALL="C"), text=True
        )
        for dep in re.findall(r"\(NEEDED\).*?\[([^]]+)\]", dynamic):
            if "/" in dep or dep in (".", ".."):
                raise ValueError(f"Invalid library name in {name}")
            pending.append(Path(dep))
    return runtime_notices(base, sources, triplet)
