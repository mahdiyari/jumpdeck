# Changelog

## 0.1.2

- Turning off stats for a host now stops every check. Before, Jumpdeck still connected to its SSH port every 30 seconds to see if it was up, which left lines in the server's log. Such a host no longer shows as down or alerts when it is unreachable.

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
