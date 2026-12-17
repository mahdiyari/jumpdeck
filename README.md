# jumpdeck
The best SSH workspace

Self-hosted, single-user web workspace for your own servers: host list, terminals that survive reloads, SFTP file browser, tunnels (L/R/SOCKS), live stats with 30 days of history, processes and alerts.

Terminals also survive Jumpdeck restarts and dropped connections: Jumpdeck copies a small agent to `~/.jumpdeck` on Linux hosts, or uses tmux. Pick per host ("Keep terminals alive").

## Run

```sh
docker compose -f deploy/compose.yaml up -d --build
```

Open http://127.0.0.1:8080 and set the password. It is published on localhost only; for remote access use Tailscale/WireGuard or an HTTPS reverse proxy (set `JUMPDECK_TRUSTED_PROXY`; uploads come in pieces of up to 8 MB, so allow request bodies of 10 MB, e.g. nginx `client_max_body_size 10m;`). Data lives in the `jumpdeck-data` volume (`/data/jumpdeck.db`); back up that file.

Without Docker: `cd web && npm ci && npm run build && cd .. && go generate ./internal/term && go build ./cmd/jumpdeck && ./jumpdeck` (systemd unit in `deploy/`). `go generate` builds the host agent with Rust; it needs `rustup target add x86_64-unknown-linux-musl aarch64-unknown-linux-musl arm-unknown-linux-musleabihf`.

| Env var | Default | Purpose |
|---|---|---|
| `JUMPDECK_ADDR` | `127.0.0.1:8080` | Listen address |
| `JUMPDECK_DATA` | `./data` | SQLite directory |
| `JUMPDECK_KEY_FILE` | unset | Unattended vault unlock after restart (written at next login; anyone who can read it can read your secrets) |
| `JUMPDECK_TRUSTED_PROXY` | unset | Reverse-proxy CIDR, for real client IPs and `Secure` cookies |

ssh-agent auth uses `SSH_AUTH_SOCK` (mount the socket into the container to use it there).
