# Jumpdeck manual

Self-hosted, single-user web workspace for your own servers: host list, terminals that survive reloads, SFTP file browser, tunnels (L/R/SOCKS), live stats with 30 days of history, processes and alerts.

Terminals also survive Jumpdeck restarts and dropped connections: Jumpdeck copies a small agent to `~/.jumpdeck` on Linux hosts, or uses tmux. Pick per host ("Keep terminals alive"). **Off** installs nothing on the host.

## Run

On a server that is reachable from the internet, use the file in [HTTPS](#https) instead. Otherwise save this as `compose.yaml` in a folder of its own:

```yaml
services:
  jumpdeck:
    image: ghcr.io/mahdiyari/jumpdeck
    restart: unless-stopped
    ports:
      - "8080:8080"
    volumes:
      - jumpdeck-data:/data

volumes:
  jumpdeck-data:
```

```sh
docker compose up -d
docker compose logs
```

Open `http://your-server:8080`, enter the setup code from the log and choose a password. The code makes sure that only someone with access to the server can claim a new installation. It changes on every start until the password is set, so use the last one in the log. Data lives in the `jumpdeck-data` volume (see [Backup and restore](#backup-and-restore)).

To change ports or settings later, edit `compose.yaml` and run `docker compose up -d` again. This restarts Jumpdeck, which ends plain shells.

Without a file: `docker run -d --name jumpdeck --restart unless-stopped -p 8080:8080 -v jumpdeck-data:/data ghcr.io/mahdiyari/jumpdeck`, then `docker logs jumpdeck`. Compose puts the folder's name before the volume's, so switching to Compose later starts empty; move your data with a backup.

### Without Docker

On Linux with systemd (amd64 or arm64):

```sh
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
sudo curl -fL -o /usr/local/bin/jumpdeck https://github.com/mahdiyari/jumpdeck/releases/latest/download/jumpdeck-linux-$arch
sudo chmod +x /usr/local/bin/jumpdeck
sudo curl -fL -o /etc/systemd/system/jumpdeck.service https://raw.githubusercontent.com/mahdiyari/jumpdeck/master/deploy/jumpdeck.service
sudo systemctl enable --now jumpdeck
sudo journalctl -u jumpdeck   # has your setup code
```

It listens on `localhost:8080` only. To open it to the network, run `sudo systemctl edit jumpdeck`, add these lines and run `sudo systemctl restart jumpdeck`:

```ini
[Service]
Environment=JUMPDECK_ADDR=0.0.0.0:8080
```

Data lives in `/var/lib/jumpdeck`.

### From source

With Docker: `docker compose -f deploy/compose.yaml up -d --build` in a clone of this repository; add the same `-f deploy/compose.yaml` to the Compose commands below. Without Docker: `cd web && npm ci && npm run build && cd .. && go generate ./internal/term && go build ./cmd/jumpdeck && ./jumpdeck` (systemd unit in `deploy/`). `go generate` builds the host agent with Rust; it needs `rustup target add x86_64-unknown-linux-musl aarch64-unknown-linux-musl arm-unknown-linux-musleabihf`.

### Settings

| Env var | Default | Purpose |
|---|---|---|
| `JUMPDECK_ADDR` | `127.0.0.1:8080` | Listen address |
| `JUMPDECK_DATA` | `./data` | SQLite directory |
| `JUMPDECK_KEY_FILE` | unset | Unattended vault unlock after restart (written at next login; anyone who can read it can read your secrets) |
| `JUMPDECK_TRUSTED_PROXY` | unset | Reverse-proxy CIDR, for real client IPs and `Secure` cookies |

ssh-agent auth uses `SSH_AUTH_SOCK` (mount the socket into the container to use it there).

## HTTPS

Over plain HTTP, your password and everything in your terminals cross the network unencrypted. Browsers also allow notifications, app install, one-tap paste and capturing Ctrl+W only over HTTPS or on `localhost`. On a home network you trust, HTTP may be fine. Anywhere else, use one of these. All of them keep port 8080 off the network. If a server is public, don't rely on `ufw` to block the port: Docker's published ports bypass it.

### With a domain

Point the domain at your server and open ports 80 and 443. Use this `compose.yaml` with your domain in place of `jump.example.com`. [Caddy](https://caddyserver.com) gets the certificate and renews it.

```yaml
services:
  jumpdeck:
    image: ghcr.io/mahdiyari/jumpdeck
    restart: unless-stopped
    environment:
      JUMPDECK_TRUSTED_PROXY: 172.16.0.0/12
    volumes:
      - jumpdeck-data:/data

  caddy:
    image: caddy:2
    restart: unless-stopped
    command: caddy reverse-proxy --from jump.example.com --to jumpdeck:8080
    ports:
      - "80:80"
      - "443:443"
    volumes:
      - caddy-data:/data

volumes:
  jumpdeck-data:
  caddy-data:
```

Your login page is then on the internet: turn on two-factor in **Settings → Security**.

### With a proxy you already have

Change the port to `"127.0.0.1:8080:8080"` and set `JUMPDECK_TRUSTED_PROXY` to the address range Jumpdeck sees the proxy at: `172.16.0.0/12` when Jumpdeck runs in Docker, `127.0.0.1/32` when it doesn't. The proxy must pass WebSockets and the `Host` header, and allow request bodies of 10 MB, because uploads come in pieces of up to 8 MB. For nginx:

```nginx
location / {
    proxy_pass http://127.0.0.1:8080;
    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection upgrade;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_read_timeout 1h;
    client_max_body_size 10m;
}
```

A login proxy such as Authelia or Cloudflare Access can protect all of Jumpdeck, with no paths left open. You then log in twice: to the proxy and to Jumpdeck. When the proxy's login runs out, Jumpdeck says so; open Jumpdeck in another tab and sign in there, and the first tab carries on.

### Without a domain or open ports

Change the port to `"127.0.0.1:8080:8080"`, then use either:

- **An SSH tunnel**, which needs nothing new. On your computer, run `ssh -N -L 8080:127.0.0.1:8080 you@your-server`, keep it running and open `http://localhost:8080`. SSH encrypts the connection, and browsers treat `localhost` like HTTPS. This is awkward on a phone.
- **Tailscale**, if you use it already. On the server, set `JUMPDECK_TRUSTED_PROXY` as [above](#with-a-proxy-you-already-have), run `tailscale serve --bg 8080` and open the address it prints on any of your devices, phones included.

## Updates

Jumpdeck asks GitHub once a day, while it is open in a browser, whether there is a new release. Turn that off in **Settings → Updates**. When there is one, **Update** downloads it, checks its signature and restarts Jumpdeck. You log in again. Plain shells end; agent and tmux sessions keep running.

If the new version doesn't start, Jumpdeck goes back to the previous one, with the database as it was before the update. After a crash that takes a restart, which Docker's restart policy and the systemd unit do by themselves.

### Going back to the previous version

If an update starts but something else is broken, you can go back in **Settings → Updates**. Jumpdeck keeps the version before the last update, and its database from that moment, until the next update. You choose which data to use:

- **Keep my current data.** Only what the older version has no place for is lost. If Jumpdeck can't convert your data for it, it says so and changes nothing.
- **Use the data from before the update**, for when the update damaged your data. Everything you changed in Jumpdeck since then is lost, such as new hosts and credentials, and the login password is the one from before. Agent and tmux terminals opened since then keep running on their hosts, but Jumpdeck no longer lists them, so end them first.

Going back from 0.1.2 to 0.1.1 loses all host colors either way.

If you can't open the settings, use the command on the machine Jumpdeck runs on. `rollback` keeps your current data; `rollback old-data` uses the data from before the update.

```sh
# Docker Compose
docker compose run --rm jumpdeck rollback && docker compose restart jumpdeck

# docker run
docker exec jumpdeck /jumpdeck rollback && docker restart jumpdeck

# systemd
sudo JUMPDECK_DATA=/var/lib/jumpdeck /usr/local/bin/jumpdeck rollback && sudo systemctl restart jumpdeck
```

This needs Jumpdeck 0.1.2 or later; 0.1.1 only has the command, and always uses the data from before the update. It works for updates installed with **Update**. If you pulled a newer image instead, there is nothing to go back to: restore a backup into the older image.

### Where updates are kept

Updates are kept in `update/` in the data directory, and the installed binary or image starts them from there, so that directory must allow running programs. The systemd unit needs its `ExecPaths` line for this; add it if yours is older. Pulling a newer image works too: the newer of the two runs. Builds from source don't update themselves.

## Banned from logging in

Five wrong passwords or two-factor codes within a minute, or ten within an hour, ban that address for an hour, and for 24 hours if it happens again within 30 days. Other addresses and browsers that are already signed in aren't affected, and logging in clears the count. Private addresses, such as those in your home network, only wait a minute, or up to an hour after ten wrong two-factor codes.

There is one limit for everyone: after ten wrong two-factor codes in an hour, which takes your password, only addresses you have logged in from since Jumpdeck started can still log in, until the hour is over. Restarting Jumpdeck lifts it. Change your password if those codes weren't yours.

To lift all bans, run this on the machine Jumpdeck runs on. Jumpdeck keeps running. This needs Jumpdeck 0.1.5 or later.

```sh
# Docker Compose
docker compose run --rm jumpdeck unban

# docker run
docker exec jumpdeck /jumpdeck unban

# systemd
sudo JUMPDECK_DATA=/var/lib/jumpdeck /usr/local/bin/jumpdeck unban
```

Behind a proxy, set `JUMPDECK_TRUSTED_PROXY` as [above](#with-a-proxy-you-already-have). Without it, all visitors count as one address, so a stranger can keep you from logging in. Behind a CDN such as Cloudflare, your proxy must also pass on the visitor's own address (in nginx, `set_real_ip_from` with `real_ip_header`). Otherwise the CDN's servers get banned, and you with them.

## Lost authenticator

If two-factor login is on and you can't get a code, turn it off on the machine Jumpdeck runs on. Jumpdeck keeps running, and you still need your password. This needs Jumpdeck 0.1.1 or later.

```sh
# Docker Compose
docker compose run --rm jumpdeck disable-two-factor

# docker run
docker exec jumpdeck /jumpdeck disable-two-factor

# systemd
sudo JUMPDECK_DATA=/var/lib/jumpdeck /usr/local/bin/jumpdeck disable-two-factor
```

Reload the login page, log in and set two-factor up again in **Settings → Security**. If someone else may have your authenticator, change your password too. There is no way back in without the password: it unlocks your stored keys.

## Managing hosts and transfers

- **Add host → Import its hosts…** reads a local `~/.ssh/config` or pasted text. Review concrete aliases, wildcard defaults, users, ports and jump hosts before importing. Existing names are skipped. Choose the SSH agent or a saved credential; `IdentityFile` is a hint, not a key upload. Include files and Match rules aren't evaluated. Use a single alias for `ProxyJump`; replace unsupported proxy commands with explicit jump hosts.
- **Test connection** in Add or Edit checks the proposed SSH login, including each jump, without saving the host or starting a shell. Verify new fingerprints before trusting them. Trust decisions are saved separately.
- Search by name, address, port, user, group or tag. Star a host to pin it above the groups across browsers.
- **Quick connect** opens a temporary host from search or the command palette. Save or star it to keep it. Closing its last pane forgets it unless a session or saved item (such as a tunnel, snippet, history entry or layout) still uses it. **Upgrading?** Older versions could mark a saved host as temporary, so existing Quick Connect entries are kept as saved hosts. Reload open windows before deleting any you no longer need.
- **Transfers** tracks uploads, downloads and copies or moves across workspaces in this window. You can close the originating pane. Keep the page open to finish, cancel or retry transfers; reloading or logging out clears the list. Check both folders if a move was interrupted after its destination appeared.

## Removing Jumpdeck from a server

Terminals put a few files in `~/.jumpdeck` on the server, in the home of the user Jumpdeck logs in as: the agent, shell integration and a tmux configuration. Nothing else is installed, and your own shell files aren't changed.

1. In Jumpdeck, end the host's sessions and delete the host. To keep it, set **Keep terminals alive** to **Off**, or the next terminal installs the files again.
2. Log in to the server with a normal SSH client, as the same user, and run:

```sh
pkill -f '[.]jumpdeck/jumpdeck-agent'
tmux -L jumpdeck kill-server
rm -rf ~/.jumpdeck
```

The first two lines end every terminal Jumpdeck still keeps running there; they complain if there are none. If you added a key for Jumpdeck to `~/.ssh/authorized_keys`, remove that line too.

## Viewing a session in another browser

Open a terminal that’s active in another window to follow its live output in **View only** mode. You can scroll, search and copy without sending input or resizing the shell. **Take over** moves control to this window; the previous window keeps watching.

When closing a pane, **Detach** leaves the shell running under **Detached sessions** in the sidebar. Plain shells expire 30 minutes after the last window detaches. **End session** stops the shell and its jobs for every window, even when chosen from a viewer.

## Working from a phone

Tap the title to switch panes or swipe across it to cycle through a workspace. Restored terminals open **View only**. **Take over** moves control to the phone; **Type** opens the keyboard. After a connection check fails, review the count of unsent keys and choose **Send** or **Discard**. Nothing already sent is retried.

**Commands** shows recent shell commands, failures, history and snippets. Use **Read output** to wrap and search a wide session without resizing it, or **Compose** to edit a draft locally before inserting it. Without command marks, use **Find** or long-press to select text. Search across terminals lists unloaded sessions separately.

Tap a `path:line` reference to open the editor. Choose **Edit** to type, **Save** to write the file, then use Android Back to return to the terminal. In Files, long-press or tap **Select** to copy or cut several items, then choose **Paste here** in the destination folder.

## Terminal shortcuts

Press **Ctrl+Alt+W** to send **Ctrl+W** without closing the browser tab (for example, to search in nano). Change it in **Settings → Shortcuts → Send Ctrl+W**.

To use **Ctrl+W**, **Ctrl+T** and **Ctrl+N** directly, choose **Enter fullscreen** in the toolbar or command palette, not the browser’s F11 shortcut. Jumpdeck requests those keys in browsers that support Keyboard Lock over HTTPS or localhost. If capture is unavailable, Jumpdeck warns you and the browser may still handle those shortcuts. Press **Esc** or choose **Exit fullscreen** to release them.

## History and snippets

Press **Alt+Shift+H** in a terminal or choose **History and snippets** from its menu. Search by command or snippet name, filter by host (this host’s commands come first), then use ↑/↓ and Enter to insert at the cursor without running. **Save as snippet** also works from a command’s gutter menu. Snippets are encrypted on the server and can be shared across hosts or limited to one. Use unquoted `{{service}}` in `journalctl -fu {{service}}` to fill in an argument before inserting.

Jumpdeck remembers single-line commands from shell integration (Bash, Zsh and Fish) in this window until reload or logout. Start a line with a space to skip it. **Save history** opts this browser into saving future commands encrypted on the server (500 most recent across hosts). Commands can contain secrets. **Stop saving** leaves existing entries intact; **Clear history** removes them without changing your shell’s own history. Deleting a host removes its saved history and host-only snippets.

## Tunnels

Open **Tunnels → + New tunnel**, select the SSH host and choose a kind. **Bind** is where your client connects. **Destination** is the service at the other end. Enter the address and port in separate fields. Click **Save**, then **Start**. “Listening” means the port is open, not that the destination is reachable.

These examples assume Jumpdeck runs directly on a machine. If you use Docker, apply the [Compose adjustments](#tunnels-with-docker-compose) below. Jumpdeck’s machine is not necessarily the device running your browser.

| Kind | Bind address : port | Destination host : port | Try it |
|---|---|---|---|
| **L · Local** — open a dashboard running on the SSH host | `127.0.0.1:13000` on Jumpdeck | `127.0.0.1:3000` on the SSH host | On Jumpdeck’s machine, open `http://127.0.0.1:13000`. |
| **R · Remote** — let the SSH host reach a development server running beside Jumpdeck | `127.0.0.1:9000` on the SSH host | `127.0.0.1:3000` on Jumpdeck’s machine | On the SSH host, run `curl http://127.0.0.1:9000`. |
| **D · Dynamic** — browse through the SSH host | `127.0.0.1:1080` on Jumpdeck | The SOCKS5 client chooses each destination | On Jumpdeck’s machine, run `curl --proxy socks5h://127.0.0.1:1080 https://example.com`. `socks5h` sends hostnames through SSH for lookup. |

Browsers send cookies to every port of a hostname. So a page opened through an L tunnel at the same name as Jumpdeck gets your Jumpdeck login, unless Jumpdeck uses HTTPS with `JUMPDECK_TRUSTED_PROXY` set and the page doesn’t use HTTPS. If you don’t fully trust the page, open it at another name: `127.0.0.1` when Jumpdeck is at `localhost`, or the server’s IP address when Jumpdeck is at a domain.

### Tunnels with Docker Compose

**L and D:** With the default bridge network, binding to `127.0.0.1` inside Jumpdeck makes the tunnel container-only. To use it from the Docker host:

1. In `compose.yaml`, keep the web port and add just the tunnel mappings you need under `services.jumpdeck.ports`:
   ```yaml
   ports:
     - "8080:8080"              # Jumpdeck web UI
     - "127.0.0.1:13000:13000"  # L: dashboard
     - "127.0.0.1:1080:1080"    # D: SOCKS5
   ```
2. Run `docker compose up -d`. Recreating Jumpdeck ends plain shells.
3. In **Tunnels**, set **Bind address** to `0.0.0.0` and **Bind port** to `13000` for L or `1080` for D. Keep the L destination unchanged. Save and start the tunnel, then try the table’s URL or command **on the Docker host**.

The first port is on the Docker host; the second must match the tunnel’s bind port. For example, `127.0.0.1:8081:13000` changes the dashboard URL to `http://127.0.0.1:8081`. Keep the host address on loopback. The tunnel itself has no authentication, and other containers on the same network can reach it. Don’t bind to `0.0.0.0` on a native or host-networked installation unless you intend to expose the tunnel.

**R:** Keep the SSH-side bind at `127.0.0.1:9000`. No Docker port mapping is needed. The destination is reached from inside Jumpdeck, so `127.0.0.1` means the Jumpdeck container, not the Docker host.

- **Another container:** For a Compose service named `app` on the same network, set **Destination host** to `app` and **Destination port** to `3000` (its container port).
- **Docker host:** Use `host.docker.internal` and port `3000`. On Linux Docker Engine, add `extra_hosts: ["host.docker.internal:host-gateway"]` under `services.jumpdeck` and recreate the container. The app must accept connections from the bridge network; a Linux service bound only to `127.0.0.1` won’t work.

In either case, run `curl http://127.0.0.1:9000` **on the SSH host**.

## Backup and restore

**In the app:** Settings → Backup & restore → Download backup. Enter your login password to download an encrypted `.jumpdeck` file. It includes hosts, credentials, trusted keys, tunnels, login and two-factor settings, persistent session references, saved workspaces and metrics. Keep the password and authenticator from the time of the backup. Browser preferences, unsaved edits, remote files, running processes and unattended unlock keys are not included.

Use the same Jumpdeck version or newer. Jumpdeck checks and upgrades older backups in isolation before replacing your data. If a backup is damaged or needs a newer database version, the restore stops without changing your installation.

On a fresh installation, set a temporary password first. Save open editors, finish transfers, close other Jumpdeck tabs and back up the current installation. Choose **Restore**, select a trusted `.jumpdeck` file and enter both passwords. Confirming replaces all server data and restarts Jumpdeck, ending plain shells and signing everyone out. Log in with the restored credentials. If the unattended key belongs to another vault, move it aside before logging in to recreate it.

Browser backups support up to 128 MiB encrypted and 1 GiB unpacked. Allow the backup size plus multipart overhead on `/api/restore` at your reverse proxy. For larger installations or recovery without the UI use the separate procedures below. Their archives are not `.jumpdeck` files.

### Offline and SQLite backups

Don't copy `jumpdeck.db` alone while Jumpdeck runs. Recent changes can still be in `jumpdeck.db-wal`. Keep backups private and keep the login password and authenticator from the time of the backup. Store any unattended unlock key separately. Backups don't include remote files or running shells.

**Docker Compose**, from the folder with `compose.yaml`. This stops Jumpdeck briefly, ending plain shells. The archive includes the database and any remaining write-ahead log, not `/data/key`.

```sh
dc() { docker compose "$@"; }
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
restore() { docker compose -p jumpdeck-restore "$@"; }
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
