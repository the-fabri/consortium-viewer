# Packaging Consortium Viewer

Use a clean checkout at one commit. These scripts write local files under `dist/` and leave the tag, release, Homebrew tap and WinGet repository untouched.

## Manual release workflow

Select the reviewed commit on `main` and prepare its bilingual notes under `docs/releases/vX.Y.Z.md`. Dispatch [Package Viewer](../.github/workflows/package.yml) with the matching version including `v`. The workflow builds on Ubuntu, opens each AppImage in a virtual display, checks the DMG on Intel and Apple silicon runners and exercises the per-user installer on Windows. It uses read-only repository permissions and does not publish a release.

Check the run's head SHA, download both `packages-*` artifacts into a fresh `dist/` and restore the AppImages' executable bit for local testing. Review the logs, signing status and release files before following [distribution checks](#verify-and-prepare-distribution). For a local build, use the toolchain below.

## Toolchain

Use Python 3.10+, Go 1.26+ and the Wails CLI version selected by `go.mod`. The CLI and runtime must match because the packaging code uses Wails' build profiles and artifact receipt format.

```sh
version=$(go list -m -f '{{.Version}}' github.com/wailsapp/wails/v3)
CGO_ENABLED=0 go install -tags purego "github.com/wailsapp/wails/v3/cmd/wails3@$version"
wails3 version
```

Keep the Go bin directory on PATH. The first build may download modules, AppImage runtimes or the WebView2 bootstrapper. Build on a trusted machine and record the tool versions and runtime sources used for a release.

- For Linux, use a clean Ubuntu 24.04 build environment for the target architecture. Install `binutils`, `libgtk-4-1`, `libgtk-4-common`, `libwebkitgtk-6.0-4`, `libglib2.0-bin`, `glib-networking` and `gsettings-desktop-schemas` with their dependencies and copyright files. The script uses `readelf` to follow runtime dependencies and preserves WebKit's helper paths under `/usr/lib`.
- For a different Linux CPU, pass `--linux-root /path/to/runtime` after the target. Extract just the target runtime packages and dependencies from a trusted Ubuntu archive into an empty directory with `dpkg-deb -x`. Include the GTK and desktop schemas, transitive license files (including GCC base) and their symlink targets. The script includes the schemas and notices from this directory. Never use a home directory or an unrelated system image.
- For Windows, provide NSIS (`makensis` on PATH). The installer is per user and creates a Start menu shortcut. It includes the WebView2 bootstrapper.
- The macOS image contains a universal application. Use macOS to validate both slices, signing and opening the downloaded file.

## Build

Run each command in its matching environment, replacing `vX.Y.Z` with the same version. An existing package with that name stops the build. Keep a clean output directory for each release candidate.

```sh
python3 scripts/package.py vX.Y.Z linux-amd64
python3 scripts/package.py vX.Y.Z linux-arm64
python3 scripts/package.py vX.Y.Z macos
python3 scripts/package.py vX.Y.Z windows
```

Each command stages the embedded UI and notices in a temporary directory, enables Wails' experimental Wake builder, and checks the target, format and digest against the Wails receipt. The source icon is [icon.svg](../assets/icon.svg). If it changes, render a 1024×1024 PNG to `web/static/icon.png` before building.

These commands produce development packages. They do not sign with a publisher identity or notarize the macOS app. For public distribution, review the included components, notices and corresponding source availability. Complete platform signing and notarization as applicable, including the inner executable before the outer package. Verify the final packages on their target systems.

## Verify and prepare distribution

1. Install in an isolated profile. Start the app from the OS launcher and confirm it opens a window without a browser or local listener. Check **Third-party notices** and the version. Test a read-only key, explicit joining with a separate key, timeline and inbox previews, first ACK, closing the window and reconnecting to the same inbox. Use a disposable host. Test `--web` separately and check that removal cleans up launcher entries.
2. Collect the four final files in one `dist/` directory. Run `python3 scripts/release.py vX.Y.Z` to write `SHA256SUMS` and `consortium-viewer.rb`. This uses the exact file bytes after signing. Recompute both whenever a file changes.
3. For WinGet, supply the project's actual license name via `--winget-license "LICENSE NAME"` on that command. Review the candidate identifier, publisher, version, URL and silent install behavior, and run `winget validate --manifest dist/winget/Fabri.ConsortiumViewer/X.Y.Z` on Windows. The script leaves out WinGet generation when the license name is unspecified.
4. When publishing is authorized, verify the tag and commit, publish the four packages and checksums with the [release notes](../docs/releases/), download them and compare hashes. Only then update the tap's `Casks/consortium-viewer.rb` and submit reviewed WinGet manifests. Validate the installation commands after their respective channels have accepted the packages.

```sh
brew install --cask the-fabri/tap/consortium-viewer
winget install --id Fabri.ConsortiumViewer --exact
```

The Cask selects a universal DMG on macOS or an AppImage matching the Linux CPU. On Linux its desktop entry and command wrapper enable extraction for machines without FUSE. Test installing, launching and uninstalling from a separate prefix before changing the public tap.
