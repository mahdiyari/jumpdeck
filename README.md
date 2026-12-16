# jumpdeck
The best SSH workspace

Self-hosted, single-user web workspace for your own servers: host list, terminals that survive reloads, SFTP file browser, tunnels (L/R/SOCKS), live stats. See [PLAN.md](PLAN.md).

## Run

```sh
docker compose -f deploy/compose.yaml up -d --build
```

Open http://127.0.0.1:8080 and set the password. It is published on localhost only; for remote access use Tailscale/WireGuard or an HTTPS reverse proxy (set `JUMPDECK_TRUSTED_PROXY`). Data lives in the `jumpdeck-data` volume (`/data/jumpdeck.db`); back up that file.

Without Docker: `cd web && npm ci && npm run build && cd .. && go build ./cmd/jumpdeck && ./jumpdeck` (systemd unit in `deploy/`).

| Env var | Default | Purpose |
|---|---|---|
| `JUMPDECK_ADDR` | `127.0.0.1:8080` | Listen address |
| `JUMPDECK_DATA` | `./data` | SQLite directory |
| `JUMPDECK_KEY_FILE` | unset | Unattended vault unlock after restart (written at next login; anyone who can read it can read your secrets) |
| `JUMPDECK_TRUSTED_PROXY` | unset | Reverse-proxy CIDR, for real client IPs and `Secure` cookies |

ssh-agent auth uses `SSH_AUTH_SOCK` (mount the socket into the container to use it there).
