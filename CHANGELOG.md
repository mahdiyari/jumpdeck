# Changelog

## 0.1.4

- Settings → Updates lists the changes of every version since yours, not only the newest. While you're still on 0.1.3 or older, the list goes back to the first release, so it includes changes you already have.

## 0.1.3

- The Docker image of 0.1.2 contained the old 0.1.1 code by mistake. This version has everything 0.1.2 promised; the list is in `CHANGELOG.md` on GitHub. If you got 0.1.2 with the **Update** button, you already have all of that.
- When a server's host key changed, you can trust the new key right in the warning, after five seconds to read it. Before, you had to remove the old key in Settings first.

## 0.1.2

- Turning off stats for a host now stops every check. Before, Jumpdeck still connected to its SSH port every 30 seconds to see if it was up, which left lines in the server's log. Such a host no longer shows as down or alerts when it is unreachable.
- **Keep me signed in** on the login page, ticked by default, keeps you signed in until you log out or Jumpdeck restarts. Without it, the login ends when the browser closes (some browsers restore it when they reopen) or after seven days without use. Before, every login ended after seven days, even while you were using it, along with its open terminals.
- Files and folders copied or moved between servers keep their dates.
- Host colors are the same in every browser. Colors you already set move over when you open Jumpdeck.
- Works behind a login proxy such as Authelia or Cloudflare Access: the app can be installed, and Jumpdeck says when the proxy signed you out.
- Go back to the version before the last update in Settings → Updates, with your current data or the data from before the update. The `rollback` command now keeps your current data; `rollback old-data` does what it did before. Going back to 0.1.1 loses all host colors.
- Restoring a backup with a very large command history no longer fails with "disk I/O error" in Docker.
- The sidebar shows the version. Click it for updates.
- Terminals no longer go blank for a moment while you drag a divider or resize the window.
- Importing hosts from an SSH config is now in Add host.

## 0.1.1

- See which browsers are signed in, and sign out one or all others, in Settings → Security.
- Files as root asks for the sudo password on Ubuntu 26.04 and on servers that aren't in English.
- Files copied between servers can't be read by others on the destination while the copy runs.
- "Reconnect now" asks about a server's new host key instead of failing again.
- A server that stops answering no longer holds up terminals and files forever, and its stats say so.
- Ending a tmux session says when it couldn't be ended.
- Turning on two-factor login asks for your password.
- "Keep terminals alive: Off" now installs nothing on the server. Hosts already set to Off lose command marks, command alerts and Files following the terminal; the host form says so.
- A command turns off two-factor login if you lose your authenticator. See the manual.
- The version before an update is kept until the next one, and a command goes back to it. See the manual.

## 0.1.0

The first release.

- Terminals that keep running when you close the tab, lose the network or restart Jumpdeck.
- Tiled panes in workspaces, the same layout in every browser.
- Files: browse, edit, upload, download, and copy between servers.
- Tunnels, live stats, snippets and command history.
- A phone interface that can watch or take over a running terminal.
- Encrypted backups, two-factor login.
- Updates with one click, undone by themselves if the new version doesn't start.
