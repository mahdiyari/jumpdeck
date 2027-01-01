# Security

Found a problem? [Report it privately](https://github.com/mahdiyari/jumpdeck/security/advisories/new), please, not in a public issue.

## How your logins are protected

- **Encrypted at rest.** Passwords, private keys, the two-factor secret, snippets and saved history use XChaCha20-Poly1305. The key is locked with your login password (Argon2id) and otherwise kept only in memory, so a stolen database doesn't give up your secrets without the password. Everything else is not encrypted: names and addresses of hosts, usernames, groups and tags, names and public keys of credentials, trusted host keys, tunnels, stats, and your workspaces with the folders open in them.
- **Never shown again.** Jumpdeck uses saved passwords and private keys, but never sends them back to the browser.
- **Guarded login.** Addresses with too many failed logins are [banned](MANUAL.md#banned-from-logging-in), optional two-factor, and a list of signed-in browsers you can sign out. A new installation can only be claimed with the code from its log.
- **Checked servers.** You confirm a server's key the first time. If it changes, Jumpdeck refuses to connect.
- **Signed updates.** The Update button only installs releases signed with a key that isn't kept on GitHub. The first install and newer Docker images don't check that signature: there you trust GitHub.
- **No telemetry.** Jumpdeck contacts your servers, and GitHub once a day for updates, which you can turn off.

## On your servers

Terminals add a small agent and shell files to `~/.jumpdeck`. It runs as your user and opens no ports. Set **Keep terminals alive** to **Off** to install nothing, or [remove it](MANUAL.md#removing-jumpdeck-from-a-server) anytime.

## Your part

- Use [HTTPS](MANUAL.md#https) outside a network you trust.
- Use a strong password, and two-factor if the login page is on the internet.
- A new password doesn't change old copies: earlier backups, and the database kept for going back until the next update, still open with the old one. If someone had your password and your data, also replace the keys and passwords stored in Jumpdeck.
- Sign out browsers you don't use. A signed-in browser can reach all your servers. On devices that others use, untick **Keep me signed in** and log out when you're done: some browsers stay signed in after closing.
- In a shared folder that gives its files a group you aren't in (setgid), other users of that server can still read a private file while you save it.
- Be careful with Files as root in a folder that belongs to another user. That user can swap files and links while you work there, so a delete, copy, move, upload or permission change can hit another file. Commands like `cp` and `chmod`, run as root there, have the same problem.
- `JUMPDECK_KEY_FILE` is optional and unlocks Jumpdeck after a restart without a login. Keep that file private: with the database, it opens your secrets.
