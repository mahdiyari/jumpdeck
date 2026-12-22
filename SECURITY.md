# Security

Jumpdeck holds the logins to your servers. This page says what it stores, what it puts on servers, and what it can't protect you from.

## Reporting a problem

Please don't open a public issue. Use [Report a vulnerability](https://github.com/mahdiyari/jumpdeck/security/advisories/new) on GitHub, which only the maintainer can read. Only the latest release gets fixes.

## How it was made

Jumpdeck is made by one person, with most of the code written by AI tools. AI reviewers have checked it too. No independent security professional has audited it, and it has no automated tests yet. Weigh that before you give it access to servers that matter.

## What it stores

Everything is in one SQLite database in the data directory.

| Encrypted | Not encrypted |
|---|---|
| Passwords and private keys | Host names, addresses, ports and usernames |
| The two-factor secret | Public keys and trusted host keys |
| Snippets and saved command history | Tunnels, workspaces and stats |

- Secrets are encrypted with XChaCha20-Poly1305 and a random key. That key is encrypted with one derived from your login password (Argon2id), and is otherwise only in memory. After a restart, nothing can be decrypted until you log in.
- **The exception is `JUMPDECK_KEY_FILE`.** It writes the key to a file, so tunnels and stats work after a restart without a login. Anyone who can read that file and the database can read your secrets.
- Backups made in the app are encrypted with your login password. Copies of the database are not: the right column above is readable in them.
- After an update, the database from before it stays in the data directory until the next update. It opens with the password you had then.

## Logging in

- One password of at least 8 characters, and optional two-factor codes. The first password needs a code from the log.
- Five wrong attempts per minute from one address, or 30 in total, block further attempts for up to a minute.
- Logins last 7 days, or until Jumpdeck restarts. Settings → Security lists them and signs them out.
- Two-factor protects the login page, not the database: someone with the database and the password doesn't need the code.
- Over plain HTTP, others on the network can read your password and terminals. Use [HTTPS](MANUAL.md#https).

## What it puts on your servers

- Terminals install a small agent, shell integration and a tmux configuration in `~/.jumpdeck`, as the user you log in as. Nothing runs as root unless you log in as root, and no port is opened. The agent listens on a Unix socket only that user can reach.
- With **Keep terminals alive** set to **Off**, terminals install nothing.
- Stats and file operations run ordinary commands over SSH. Opening files as root uses `sudo`; the sudo password is kept in memory only.
- [Removing Jumpdeck from a server](MANUAL.md#removing-jumpdeck-from-a-server) explains the cleanup.

## What it can't protect you from

- **Someone in an unlocked Jumpdeck.** A signed-in browser can open a shell on every host and read or change its files. Jumpdeck never shows stored passwords and private keys, but whoever controls the session can use them.
- **Someone with root on the machine Jumpdeck runs on.** They can read the key from memory, or replace the program.
- **A server that was already compromised when you first trusted it.** Jumpdeck shows the host key's fingerprint the first time and refuses to connect if it changes later. Checking the first one is up to you.

## What it contacts

Your servers, and GitHub once a day to look for a new release. You can turn that off in Settings → Updates. There is no telemetry.

Updates are installed only when you click, and only if they are signed with the maintainer's release key, which isn't kept on GitHub. The Docker image is built by GitHub and is not signed with that key.
