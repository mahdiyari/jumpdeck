# Jumpdeck — Plan

> Working name. `jumpdeck.dev` was unregistered when checked (2026-12-15); `.com` and GitHub org `jumpdeck` are taken.

A self-hosted web workspace for reaching your own servers: host list, terminal, files, tunnels, live stats. One user, one binary, one data file. SSH first; VNC and RDP later.

## 1. Why build it

Every existing tool tried (Termix, Casvisor, WebSSH, Nexterm) fails on the same axis: too much. What we saw:

| Tool | Observed problem |
|---|---|
| Termix | Everything is a plugin (terminal, files, tunnels…); TS/Node; patches its own `ssh2` dependency at build time |
| Casvisor | Enterprise bastion: permissions, recording, command review, DB consoles, Kubernetes, Ansible, patch management |
| WebSSH | Compose file is a wall of ~40 env vars; workflows, notes, SMB, OIDC, passkeys, audit export |
| Nexterm | 130 MiB idle, every release `-BETA`, separate engine process, organizations, Proxmox, AI assistant |

Jumpdeck's answer: fewer features, each one finished.

## 2. Principles

1. **One layout.** Hosts in a sidebar, tabs on the right. Every tab is a terminal or a file browser for one host. Anything that doesn't fit that model doesn't ship.
2. **Zero-config start.** `./jumpdeck` runs. At most a handful of env vars; no settings maze.
3. **Sessions outlive the browser.** Reload or close the tab and the shell keeps running; reattach replays scrollback.
4. **Never trust an unknown host key.** Trust-on-first-use with explicit confirm; hard refuse on change.
5. **Agentless.** Nothing installed on target servers. Stats come from `/proc` over the existing SSH connection.
6. **No plugin system.** Features are code in this repo. A new capability = a package + a tab type.
7. **Small.** Target idle RSS under 30 MiB (Casvisor, also Go: 31.6 MiB measured).

## 3. Non-goals

Multi-user, roles, sharing, organizations, SSO/OIDC/LDAP, session recording, command auditing, plugins, Docker/Proxmox management, AI assistant, database consoles, mobile app, i18n. Revisit only after M6 is in daily use, and only for things used weekly.

## 4. Stack

| Layer | Choice | Why |
|---|---|---|
| Backend | Go | Mature `x/crypto/ssh` + `pkg/sftp`; goroutine per stream; single static binary with embedded frontend; lowest RAM of the realistic options (Node runtime alone: 45.9 MiB measured) |
| Frontend | TypeScript, Svelte 5, Vite (plain SPA, no SvelteKit) | Less code than React, compiles to small bundles; one layout means no router or SSR needed. xterm.js, uPlot, CodeMirror are framework-agnostic |
| DB | SQLite via `modernc.org/sqlite` | Pure Go, no cgo, keeps the binary static |
| WebSocket | `coder/websocket` | Small, context-aware |
| HTTP | stdlib `net/http` | No framework needed |
| Crypto | `x/crypto/argon2`, `chacha20poly1305` | Password hashing and secret sealing |
| Terminal | `@xterm/xterm` + fit, webgl, search, web-links addons | Standard |
| Charts | uPlot | Tiny and fast |
| Editor (later) | CodeMirror 6 | Framework-agnostic |

Rejected: Rust (`russh-sftp` young, async cost, no gain for an I/O relay), Node (runtime RAM, dependency sprawl, `ssh2` needs patching per Termix), Python (packaging, weak types for a long-lived server).

## 5. Architecture

```mermaid
flowchart LR
  B["Browser: Svelte + xterm.js"] -->|HTTPS REST| API
  B -->|WebSocket per terminal| WS
  subgraph S["jumpdeck binary"]
    API["HTTP API + auth"]
    WS["Terminal sessions + scrollback"]
    POOL["SSH pool: keepalive, jump hosts, known_hosts"]
    VAULT["Vault: sealed keys and passwords"]
    TUN["Tunnel supervisor"]
    MET["Metrics poller + in-memory ring"]
    DB[("SQLite")]
    API --> POOL
    WS --> POOL
    TUN --> POOL
    MET --> POOL
    API --> DB
    POOL --> VAULT
    VAULT --> DB
  end
  POOL -->|SSH| H["Your servers"]
```

The browser cannot speak SSH, so the server does. One SSH connection per host, multiplexed: terminal channels, SFTP subsystem, forwards and the metrics exec all share it.

### Layout

```
cmd/jumpdeck/main.go
internal/
  store/     SQLite + embedded migrations
  vault/     argon2id KEK, DEK wrap, seal/open
  sshpool/   connections, keepalive, jump hosts, known_hosts
  term/      sessions, scrollback ring, WS bridge
  files/     SFTP HTTP handlers
  tunnel/    supervisor
  metrics/   poller, /proc + df parsers, ring buffer
  web/       routes, auth, middleware, embedded SPA
web/         Vite + Svelte 5 + TS
deploy/      Dockerfile, compose.yaml, systemd unit
```

## 6. Data model

```
user        (id=1, password_hash, kdf_salt, wrapped_dek, totp_secret_enc NULL)
credentials (id, name, kind[key|password], public_key, secret_enc)
hosts       (id, name, hostname, port, username, auth[agent|credential], credential_id,
             jump_host_id NULL, group_name, tags, sort, metrics_enabled)
known_hosts (host, port, key_type, key_b64, fingerprint_sha256, first_seen)
tunnels     (id, host_id, kind[L|R|D], bind_addr DEFAULT '127.0.0.1', bind_port,
             dest_host, dest_port, autostart)
```

- Hosts are protocol-neutral (address + credential); tabs carry the type (`term`, `files`, later `vnc`, `rdp`). Password credentials already serve RDP/VNC.
- Metrics are not persisted: in-memory ring per host.

### Vault

- Random data-encryption key (DEK) seals every secret.
- DEK is wrapped by a key derived from the login password (argon2id).
- Login unwraps the DEK into memory only. Restart = locked until next login.
- **Tradeoff:** autostart tunnels can't start while locked. Optional `JUMPDECK_KEY_FILE` allows unattended unlock; off by default, weaker (file reader = secret reader).

## 7. Features

### Connection pool
- Lazy connect, shared per host, keepalive 15s, idle close after 5 min unless a tunnel or session holds it.
- Jump hosts: `client.Dial` to target through the jump host, then `ssh.NewClientConn` over that.
- Unknown or changed host key → API returns `409` with fingerprint → UI confirm → retry. Changed key is a hard warning, never auto-accepted.
- States: `disconnected → connecting → (hostkey prompt) → connected → reconnecting`, shown as the sidebar dot.

### Terminal
- `POST /api/sessions {hostId, cols, rows}` → `{id}`; attach via `WS /ws/sessions/{id}`.
- Frames: binary = raw PTY bytes both ways; text = JSON control (`resize`, `exit`, `ping`).
- Server-side session lives on detach: 1 MB scrollback ring, 30 min detached TTL (configurable). Reattach replays the ring.
- Backpressure: bounded per-socket send buffer server-side; xterm write callback watermarks client-side. `cat` of a 500 MB file must not freeze the tab.
- Browser eats Ctrl+W/Ctrl+T: ship as an installable PWA; standalone window passes most shortcuts through.

### Files
- `GET /api/hosts/{id}/fs?path=` list; stat, download (streamed; folders as zip), upload (streamed), mkdir, rename, delete, chmod.
- Upload pipes the multipart reader straight into the remote file. Never buffer a whole file. 3 GB must work with flat server memory.
- "Open terminal here" starts a session and `cd`s. Split view terminal + files.
- Later: CodeMirror editing for text files.

### Tunnels
- Tunnels listen on the **Jumpdeck server**, not the user's laptop. UI says so.
- Kinds: `L` (local forward), `R` (remote forward), `D` (SOCKS).
- Supervisor per tunnel, exponential backoff 1s → 60s; status `up | retrying(reason) | stopped`.
- Default bind `127.0.0.1`; `0.0.0.0` needs an explicit toggle with a warning.

### Stats
- Every 10s per enabled host, one exec: `cat /proc/stat /proc/meminfo /proc/loadavg /proc/net/dev; df -P`.
- Parse in Go; CPU% and net rate from deltas between samples.
- Reachability: TCP dial to port 22 every 30s for hosts with no open connection.
- Sidebar sparklines + per-host panel. Non-Linux hosts show "unsupported".

### Auth and security
This app is one password away from root on every server. Treat it that way.
- Single account, argon2id, login rate limit, `HttpOnly` + `SameSite=Strict` session cookie.
- WebSocket upgrades require `Origin` matching the serving host.
- Strict CSP, no third-party scripts, no telemetry.
- Binds `127.0.0.1` by default. Docs push Tailscale/WireGuard or HTTPS reverse proxy. TOTP in M6.

### Config (complete list, target)
| Env var | Default | Purpose |
|---|---|---|
| `JUMPDECK_ADDR` | `127.0.0.1:8080` | Listen address |
| `JUMPDECK_DATA` | `./data` | SQLite file + nothing else |
| `JUMPDECK_KEY_FILE` | unset | Optional unattended vault unlock |
| `JUMPDECK_TRUSTED_PROXY` | unset | CIDR of a reverse proxy, for real client IPs |

Anything else is a setting in the UI or doesn't exist.

## 8. Milestones

| # | Milestone | Done when |
|---|---|---|
| M0 | Skeleton: binary serves embedded SPA, first-run password, login, migrations | `./jumpdeck` starts; set password; log in; empty layout shows |
| M1 | Hosts + terminal: host CRUD, vault keys, ssh-agent, TOFU host keys, jump hosts, xterm tabs | `vim`, `htop`, `tmux` render right; resize correct; 100 KB paste; unicode/emoji; changed host key refused |
| M2 | Persistent sessions: scrollback ring, reattach, reconnect, backpressure | Reload mid-`top` → same session; `cat` huge file doesn't freeze the tab |
| M3 | Files: browse, streamed up/download, rename, delete, mkdir, chmod, drag-drop, split view | 3 GB upload with flat server memory; "open terminal here" works |
| M4 | Tunnels: L/R/D, supervisor, status, autostart | Kill remote sshd → `retrying` → recovers alone |
| M5 | Stats: poller, sparklines, host panel, up/down dots | Within a few % of `htop`; down host red within 30s |
| M6 | Hardening + ship: TOTP, CSP, Docker image, compose, systemd unit, backup docs | Fresh VPS/TrueNAS to working in under 5 minutes; idle RSS < 30 MiB |
| M7 | VNC: noVNC + Go WS↔TCP relay | Usable desktop at a reasonable frame rate |
| M8 | RDP: `casvisor/gordp` (pure Go, Apache-2.0) + canvas viewer; fallback optional `guacd` sidecar | Windows 11 + Server 2019 with NLA, clipboard, resize |
| M9+ | Only what gets used weekly or keeps being requested | — |

### RDP notes (from 2026-12-15 survey)
- `casvisor/gordp`: NLA (NTLMv2 only — no Kerberos listed, AD with NTLM disabled may fail), GFX pipeline, RemoteFX, ClearCodec, clipboard, resize, drive redirection. No H.264. Created 2026-10, one maintainer, used in production by Casvisor.
- `gen2brain/rdp` (fork): adds H.264 + audio. Watch it.
- Avoid GPL-3.0 libs (`tomatome/grdp`, `kulaginds/rdp-html5`).
- Teleport uses IronRDP (Rust) via cgo; viable only if we give up the static binary.
- Pure-Go libs decode to bitmaps; we must re-encode tiles (JPEG/WebP) to the browser. That viewer is the real M8 work.
- Old Windows (Server 2008) certs need `godebug x509negativeserial=1`.

## 9. Testing

- Integration against a real `openssh-server` container: connect, PTY, SFTP ops, L/R/D forwards, host-key mismatch refusal.
- Unit: `/proc` + `df` parsers on captured fixtures (many cores, NFS mounts); vault round-trip, wrong password, tampered ciphertext.
- Load checks: 500 MB `cat` through a terminal; 3 GB upload under a memory ceiling.
- One Playwright smoke: login → open terminal → `echo hi` → see `hi`.

## 10. Risks (ranked)

1. **Internet exposure.** One password = root everywhere. Localhost default, TOTP, VPN-first docs.
2. **Terminal feel.** Where web terminals feel wrong. Spend M1–M2 on fonts, copy/paste, WebGL renderer, key handling before going wide.
3. **Large files.** Any full read into memory kills the box. Streaming is mandatory; the 3 GB test enforces it.
4. **WebSockets behind proxies.** Idle timeouts and buffering. 20s ping; ship nginx/Caddy snippets.
5. **Scope creep.** Section 3 is the guard. Nothing outside M0–M5 before M5 ships.

## 11. Reference measurements

| App | Idle RSS | Stack |
|---|---|---|
| Node runtime alone | 45.9 MiB | Node 24, empty script |
| Casvisor 2.1.0 | 31.6 MiB | Go |
| WebSSH 3.5.12 | 40.7 MiB | Go |
| Nexterm 1.2.3-BETA | 129.6 MiB | Node + Rust engine |
| **Jumpdeck target** | **< 30 MiB** | Go |
