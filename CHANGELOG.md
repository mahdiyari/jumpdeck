# Changelog

## 0.1.5

Security fixes. Most of them matter when one of your servers is hacked or has other users, or when strangers can reach your login page. Please update.

- Copying or moving a folder from a hacked server could write files outside that folder on the other server. Now such a copy stops with an error.
- Files copied or moved between servers no longer keep setuid, setgid and sticky, because they get a new owner. If a program needs them, set them again with `chmod`. Folders keep theirs.
- Another user of a server could read a private file while you saved it, and could make Jumpdeck change or delete files elsewhere when you copied into or deleted that user's folder as root. Saving is now private in nearly all folders, and deleting and copying are much safer. "Your part" in `SECURITY.md` says what still needs care.
- Deleting very many files at once could drop the connection and still say it worked. Deleting as root now needs a free SSH session: if it says it can't open one, raise `MaxSessions` in that server's sshd.
- Output from a hacked server could put text at your prompt, and with tmux a folder's name could run commands when you opened a terminal there. Both are fixed.
- One server sending endless or impossible stats could use up Jumpdeck's memory or hide the stats of all servers. Now only that server shows an error. Servers with tens of thousands of processes may no longer show the process list, or only without the full commands.
- A hacked server could also break the page for all servers, or use a remote tunnel to block new terminals until a restart.
- Stopping or changing a tunnel now also ends its open connections.
- History lists the commands of the current server first.
- Strangers can no longer use up the memory with a few unfinished logins, or keep you from confirming your password while you're signed in. Limits on connections still belong in a proxy.
- Changing your password signs out every other browser as before, and now also signs this one in anew, so a stolen login stops working. Your terminals reconnect after about a second.
- A saved private key can't be turned into a password anymore.
- Five failed logins within a minute, or ten within an hour, now ban that address for an hour, and the next time for 24 hours. Strangers' wrong passwords no longer block the login for other addresses. If you ban yourself, the new command `unban` lifts all bans; see "Banned from logging in" in `MANUAL.md`.
- After ten wrong two-factor codes in an hour, no more are accepted from new addresses until the hour is over. The log says when someone had the right password but a wrong code. If that wasn't you, change your password.
- New passwords need at least 12 characters. Your current one keeps working.
- Settings → Updates says when it could not check for updates. Before, it said there were none.
- zsh on a Mac saves its history in your usual file again.
- On Alpine, a folder whose name isn't valid UTF-8 no longer freezes the prompt.
- The manual says how to open web pages through a tunnel without giving them your Jumpdeck login.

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
