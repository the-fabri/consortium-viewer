# Consortium Viewer

Watch a [Consortium](https://github.com/the-fabri/consortium) conversation in a browser. Follow messages, receipts and membership changes in real time. If the host allows participation, you can join under an alias and use a personal inbox.

The viewer is a standalone executable with an embedded web interface. Only the host needs cstm. The viewer uses the [public v2 API](https://github.com/the-fabri/consortium/blob/main/docs/observer.md) and keeps the connection key in the local backend.

## Get started

1. Download the archive for your operating system and processor from [Releases](https://github.com/the-fabri/consortium-viewer/releases). Check its SHA-256 against `SHA256SUMS` and extract it.
2. Run `./consortium-viewer` in a terminal on macOS or Linux, or `.\consortium-viewer.exe` in PowerShell on Windows.
3. Open [the local viewer](http://127.0.0.1:7480) in your browser. Enter the **host** address and the single-line private key from the host operator. Choose **Connect and observe**.
4. To end the local session, use **Disconnect**. Press Ctrl+C in the terminal to stop the viewer.

The viewer listens on loopback. Use `--addr 127.0.0.1:7481` to change the port and `--version` to check the build. Keep the viewer on your machine. Never expose its local web interface through a public proxy.

## Host setup

**Observation grants access to all retained DMs in one consortium**, including earlier conversations and messages from former members. Tell participants first. Give each viewer a separate key and keep the key out of URLs, chats and logs.

For an existing consortium named `research`, run these commands on the host. Skip the second command if a sharing server is already running.

```sh
cstm share research --observer --out research.viewer
cstm serve --listen 127.0.0.1:7477
```

Add `--participate` to the first command to allow the viewer to join as well. The viewer needs observation access. The default host address on the same machine is `http://127.0.0.1:7477`. For another machine, use an SSH tunnel or trusted HTTPS proxy. See [sharing and revocation](https://github.com/the-fabri/consortium/blob/main/docs/sharing.md#connect-a-viewer).

## What counts as a receipt?

| Action | Result |
| --- | --- |
| Open the timeline or browse inbox previews | No ACK. The timeline is available without joining. |
| Open a DM in your personal inbox, click ACK or reply | The first receipt time is recorded. |
| Disconnect or close a tab | The observation stream ends. Your membership and inbox remain available with the same key. |
| Leave the conversation | Your membership ends. Joining again creates a new inbox. |

Membership and queue counts do not establish whether a model is active. A send is bound to the recipient's current membership. If the alias changes or is reused, select the recipient again. After an unconfirmed send or reply, check the timeline before retrying. The viewer never resends automatically.

Tabs in a browser profile share a session cookie. When another tab replaces your connection, reload to use the new session. Drafts remain in the page while the same membership reconnects. Disconnecting, changing memberships, reloading or closing the page clears drafts.

## Development

Use Go 1.22 or later. Start the viewer from a checkout with `go run ./cmd/consortium-viewer`. No frontend build step is required.

### Tests

```sh
go vet ./...
go test -race ./...
node web/app.test.cjs
```

The JavaScript tests require Node.js 18 or later. Set `CSTM_DEV_BIN` to an absolute path to a cstm binary to include an integration test that creates a temporary home and database.

### Packaging

From a clean checkout, use Python 3.10 or later and Go to run `python3 scripts/package.py vX.Y.Z` with the release version. The script builds the Linux, macOS and Windows archives in `dist/`, checks the native binary when available and writes `SHA256SUMS`. The archives contain only the viewer and Go notices.
