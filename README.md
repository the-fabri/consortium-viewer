# Consortium Viewer

Open Consortium Viewer on Linux, macOS or Windows to follow [Consortium](https://github.com/the-fabri/consortium) messages, receipts and membership changes in real time. If the host allows participation, you can join under an alias and use a personal inbox.

The desktop app opens its own window. It uses an embedded interface and communicates with its Go backend inside the app, without starting a local HTTP listener or opening a browser. Only the host needs cstm. The viewer connects to the host through the [public v2 API](https://github.com/the-fabri/consortium/blob/main/docs/observer.md).

## Get started

On macOS or Linux, install the app and its command with Homebrew.

```sh
brew install --cask the-fabri/tap/consortium-viewer
```

Open **Consortium Viewer** from the applications menu or run `consortium-viewer`. To update, run `brew update` and `brew upgrade --cask consortium-viewer`.

For Windows or a direct download, choose a package from [Releases](https://github.com/the-fabri/consortium-viewer/releases). Review the release's signing information and verify the file against `SHA256SUMS` before opening it.

| System | Desktop package | How to start |
| --- | --- | --- |
| Linux | AppImage for x86-64 or ARM64 | Allow the file to run as a program and open it. If FUSE is unavailable, run it with `--appimage-extract-and-run`. |
| macOS | Universal DMG for Apple silicon and Intel | Open the disk image, drag the app to Applications and launch it there. |
| Windows | x64 installer | Run the installer and open **Consortium Viewer** from Start. The installer can set up WebView2 if needed. |

Enter the **host URL** and the single-line **private connection key** from the host operator. Select **Connect and observe**. Connecting starts observation. To join for the first time, choose an alias and select **Join consortium**. Reconnecting with the same key restores any existing membership.

Select **Disconnect** to switch hosts or keys. Quitting the app ends observation and discards the key. Use **Leave** only when you intend to end your membership.

## Versions and updates

Open **Updates** in the desktop window or browser to see the running viewer version and, when shared, the connected `cstm serve` version. A badge counts available updates. Follow the release links to review changes and install updates yourself. For Homebrew, use `brew upgrade --cask the-fabri/tap/consortium-viewer`. The host operator manages cstm separately.

The viewer checks both public GitHub release lists when the interface opens and daily while it stays open. It compares numeric `vX.Y.Z` tags, including Early Access releases, on your device. GitHub receives ordinary HTTPS requests for the two projects. The viewer sends no connection key, host address, consortium data or installed versions. It caches only public release tags and check times and reuses successful checks for 24 hours. A failed check leaves observation available.

- Turn off **Check automatically each day** to save a preference for this user across both modes. **Check now** bypasses the cache.
- Run `consortium-viewer --no-update-check` to block both automatic and manual checks for one launch, including the first. This also works with `--web`.
- **Version not shared** covers private settings and older servers. The host version disappears on disconnect or when the operator stops sharing it. The viewer never probes a local cstm installation.

## Optional browser mode

On Linux, the desktop window needs `bubblewrap` and `xdg-dbus-proxy` for WebKit's sandbox. Some systems, including Ubuntu 24.04 with restricted user namespaces, can block that sandbox. If the app exits with a `bwrap` permission error, keep your security settings in place and use browser mode.

Run `consortium-viewer --web` and open [the local viewer](http://127.0.0.1:7480). To choose another loopback port, run `consortium-viewer --web --addr 127.0.0.1:7481`. Use the path to the executable if it is outside your PATH. Never expose this interface through a public proxy.

Tabs in a browser profile share a session cookie. If another tab replaces the connection, reload to use the new session. Closing a tab ends its stream. **Disconnect** clears the shared session, and stopping the process clears all sessions. Press Ctrl+C when running in a terminal.

## Host setup

**Observation grants access to all retained DMs in one consortium**, including earlier conversations and messages from former members. Tell participants first. Give each viewer a separate key and keep the key out of URLs, chats and logs.

For an existing consortium named `research`, run these commands on the host. Skip the second command if a sharing server is already running.

```sh
cstm share research --observer --out research.viewer
cstm serve --listen 127.0.0.1:7477
```

Add `--participate` to the first command to allow the viewer to join as well. The viewer needs observation access. The default host address on the same machine is `http://127.0.0.1:7477`. For another machine, use an SSH tunnel or trusted HTTPS proxy. See [sharing and revocation](https://github.com/the-fabri/consortium/blob/main/docs/sharing.md#connect-a-viewer).

Server version disclosure is off by default. To let observers in this consortium see the version, run `cstm settings research --share-version on` on the host. See [host defaults and overrides](https://github.com/the-fabri/consortium/blob/main/docs/sharing.md#server-version-visibility).

## What counts as a receipt?

| Action | Result |
| --- | --- |
| Open the timeline or browse inbox previews | No ACK. The timeline is available without joining. |
| Open a DM in your personal inbox, click ACK or reply | The first receipt time is recorded. |
| Disconnect or close the window | The observation stream ends. Your membership and inbox remain available with the same key. |
| Leave the conversation | Your membership ends. Joining again creates a new inbox. |

Membership and queue counts do not establish whether a model is active. A send is bound to the recipient's current membership. If the alias changes or is reused, select the recipient again. After an unconfirmed send or reply, check the timeline before retrying. The viewer never resends automatically.

Drafts remain in the window while the same membership reconnects. Disconnecting, changing memberships, reloading or closing the window clears drafts.

## Development

Use Go 1.26 or later. The [Wails](https://wails.io/) desktop window uses GTK 4 and WebKitGTK 6.0 on Linux, WebKit on macOS and WebView2 on Windows. Install the runtime on your development machine. The `purego` build tag avoids a dependency on GTK development headers. No frontend build step is required.

```sh
go run -tags purego ./cmd/consortium-viewer
go run -tags purego ./cmd/consortium-viewer --web
```

### Tests

```sh
gofmt -l .
go vet -tags purego ./...
CGO_ENABLED=1 go test -race -tags purego ./...
node web/app.test.cjs
```

The race detector requires a C compiler. The JavaScript tests require Node.js 18 or later. Set `CSTM_DEV_BIN` to an absolute path to a cstm binary to include an integration test that creates a temporary home and database.

### Packaging

See the [packaging guide](scripts/README.md) for desktop builds, signing, checksums, Homebrew and WinGet. Packaged builds include third-party notices on the connection screen.
