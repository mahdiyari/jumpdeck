# jumpdeck
The best SSH workspace

Self-hosted, single-user web workspace for your own servers: host list, terminals that survive reloads, SFTP file browser, tunnels (L/R/SOCKS), live stats with 30 days of history, processes and alerts.

Terminals also survive Jumpdeck restarts and dropped connections: Jumpdeck copies a small agent to `~/.jumpdeck` on Linux hosts, or uses tmux. Pick per host ("Keep terminals alive").

## Run

```sh
docker compose -f deploy/compose.yaml up -d --build
```

Open http://127.0.0.1:8080 and set the password. It is published on localhost only; for remote access use Tailscale/WireGuard or an HTTPS reverse proxy (set `JUMPDECK_TRUSTED_PROXY`; uploads come in pieces of up to 8 MB, so allow request bodies of 10 MB, e.g. nginx `client_max_body_size 10m;`). Data lives in the `jumpdeck-data` volume (see [Backup and restore](#backup-and-restore)).

Without Docker: `cd web && npm ci && npm run build && cd .. && go generate ./internal/term && go build ./cmd/jumpdeck && ./jumpdeck` (systemd unit in `deploy/`). `go generate` builds the host agent with Rust; it needs `rustup target add x86_64-unknown-linux-musl aarch64-unknown-linux-musl arm-unknown-linux-musleabihf`.

| Env var | Default | Purpose |
|---|---|---|
| `JUMPDECK_ADDR` | `127.0.0.1:8080` | Listen address |
| `JUMPDECK_DATA` | `./data` | SQLite directory |
| `JUMPDECK_KEY_FILE` | unset | Unattended vault unlock after restart (written at next login; anyone who can read it can read your secrets) |
| `JUMPDECK_TRUSTED_PROXY` | unset | Reverse-proxy CIDR, for real client IPs and `Secure` cookies |

ssh-agent auth uses `SSH_AUTH_SOCK` (mount the socket into the container to use it there).

## Managing hosts and transfers

- **Import SSH** reads a local `~/.ssh/config` or pasted text. Review concrete aliases, wildcard defaults, users, ports and jump hosts before importing. Existing names are skipped. Choose the SSH agent or a saved credential; `IdentityFile` is a hint, not a key upload. Include files and Match rules aren't evaluated. Use a single alias for `ProxyJump`; replace unsupported proxy commands with explicit jump hosts.
- **Test connection** in Add or Edit checks the proposed SSH login, including each jump, without saving the host or starting a shell. Verify new fingerprints before trusting them. Trust decisions are saved separately.
- Search by name, address, port, user, group or tag. Star a host to pin it above the groups across browsers.
- **Transfers** tracks uploads, downloads and copies or moves across workspaces in this window. You can close the originating pane. Keep the page open to finish, cancel or retry transfers; reloading or logging out clears the list. Check both folders if a move was interrupted after its destination appeared.

## History and snippets

Press **Alt+Shift+H** in a terminal or choose **History and snippets** from its menu. Search by command or snippet name, filter by host, then use ↑/↓ and Enter to insert at the cursor without running. **Save as snippet** also works from a command’s gutter menu. Snippets are encrypted on the server and can be shared across hosts or limited to one. Use unquoted `{{service}}` in `journalctl -fu {{service}}` to fill in an argument before inserting.

Jumpdeck remembers single-line commands from shell integration (Bash, Zsh and Fish) in this window until reload or logout. Start a line with a space to skip it. **Save history** opts this browser into saving future commands encrypted on the server (500 most recent across hosts). Commands can contain secrets. **Stop saving** leaves existing entries intact; **Clear history** removes them without changing your shell’s own history. Deleting a host removes its saved history and host-only snippets.

## Tunnels with Docker Compose

**Local (L)** and **SOCKS (D)** listen where Jumpdeck runs, not in your browser. With the default bridge network, a listener bound to `127.0.0.1` is reachable only inside the container. “Listening” means the socket is open, not that Docker published it or the destination is reachable.

To use a SOCKS proxy on the Docker host, for example:

1. Under `services.jumpdeck.ports` in `deploy/compose.yaml`, uncomment `- "127.0.0.1:1080:1080"`. Keep the web port. Recreate with `docker compose -f deploy/compose.yaml up -d` (ends plain shells).
2. In Tunnels, create a D tunnel on the desired SSH host, bind `0.0.0.0` port `1080`, save and click **Start**.
3. Point your SOCKS5 client on the Docker host at `127.0.0.1:1080`. For L, publish the chosen bind port the same way and enter the destination as seen by the SSH host.

The first port is on the Docker host, the second is inside Jumpdeck. Keep the host binding on loopback. The listener has no authentication; other containers on the same network can reach it. Don't enable all interfaces on a host-networked or native installation unless you intend to expose the tunnel.

**Remote (R)** listens on the SSH host and needs no Docker port mapping. The destination is reached from Jumpdeck: `127.0.0.1` means the container itself. Use a Compose service name for another container on the same network.

## Backup and restore

**In the app:** Settings → Backup & restore → Download backup. Enter your login password to download an encrypted `.jumpdeck` file. It includes hosts, credentials, trusted keys, tunnels, login and two-factor settings, persistent session references, saved workspaces and metrics. Keep the password and authenticator from the time of the backup. Browser preferences, unsaved edits, remote files, running processes and unattended unlock keys are not included.

To recover, use the same Jumpdeck version. On a fresh installation, set a temporary password first. Save open editors, finish transfers, close other Jumpdeck tabs and back up the current installation. Choose **Restore**, select a trusted `.jumpdeck` file and enter both passwords. Confirming replaces all server data and restarts Jumpdeck, ending plain shells and signing everyone out. Log in with the restored credentials. If the unattended key belongs to another vault, move it aside before logging in to recreate it.

Browser backups support up to 128 MiB encrypted and 1 GiB unpacked. Allow the backup size plus multipart overhead on `/api/restore` at your reverse proxy. For larger installations or recovery without the UI use the separate procedures below. Their archives are not `.jumpdeck` files.

### Offline and SQLite backups

Don't copy `jumpdeck.db` alone while Jumpdeck runs. Recent changes can still be in `jumpdeck.db-wal`. Keep backups private and keep the login password and authenticator from the time of the backup. Store any unattended unlock key separately. Backups don't include remote files or running shells.

**Docker Compose**, from the repository root. This stops Jumpdeck briefly, ending plain shells. The archive includes the database and any remaining write-ahead log, not `/data/key`.

```sh
dc() { docker compose -f deploy/compose.yaml "$@"; }
backup=$(mktemp ./jumpdeck-backup.XXXXXXXX)
cid=$(dc ps -q jumpdeck)
dc stop jumpdeck &&
  docker run --rm --volumes-from "$cid":ro alpine:3.22 sh -ec '
    cd /data
    set -- jumpdeck.db
    if test -f jumpdeck.db-wal; then set -- "$@" jumpdeck.db-wal; fi
    tar -cf - "$@"
  ' > "$backup" && tar -tf "$backup" && echo "Backup: $backup"
dc start jumpdeck
```

Restore into a **fresh** volume. Stop the original instance first so the port is free. Use the same image version or newer. This example uses a separate Compose project and leaves the original volume untouched. Set `backup` to the archive path.

```sh
restore() { docker compose -p jumpdeck-restore -f deploy/compose.yaml "$@"; }
restore create jumpdeck &&
  docker run --rm -i --volumes-from "$(restore ps -aq jumpdeck)" alpine:3.22 sh -ec '
    cd /data
    test -z "$(ls -A)" || { echo "Data directory is not empty" >&2; exit 1; }
    tar -xf -
    test -s jumpdeck.db
  ' < "$backup" &&
  restore start jumpdeck
```

Log in and verify hosts, credentials and layouts before retiring the old volume. Keep using `-p jumpdeck-restore` for the restored instance.

**Without Docker**, use SQLite's online backup while Jumpdeck runs: `sqlite3 /path/to/jumpdeck.db ".backup 'jumpdeck-backup.db'"`. Check that `sqlite3 jumpdeck-backup.db 'PRAGMA integrity_check'` returns `ok`. To restore, stop Jumpdeck and copy the backup as `jumpdeck.db` into an empty `JUMPDECK_DATA` directory writable by the service user, with that user as file owner. Start Jumpdeck and verify the restored data.
