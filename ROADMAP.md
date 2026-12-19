# Jumpdeck roadmap

**A self-hosted SSH workspace that remembers where you left off.** Start work on a laptop, check it from a phone, and return to the same running shells, scrollback and layout.

Research snapshot: 2026-12-19. Priorities are proposed build order, not release dates. Value and effort are relative estimates for Jumpdeck.

## How we got here

1. **Look for work people couldn't finish.** We screened 492 public GitHub issues, open and closed, across six Termix trackers: [core](https://github.com/Termix-SSH/Termix/issues?q=is%3Aissue) (293), [SSH Terminal](https://github.com/Termix-SSH/Plugin-SSH-Terminal/issues?q=is%3Aissue) (87), [Mobile](https://github.com/Termix-SSH/Mobile/issues?q=is%3Aissue) (53), [File Manager](https://github.com/Termix-SSH/Plugin-File-Manager/issues?q=is%3Aissue) (50), [Snippets](https://github.com/Termix-SSH/Plugin-Snippets/issues?q=is%3Aissue) (7) and [Workspaces](https://github.com/Termix-SSH/Plugin-Workspaces/issues?q=is%3Aissue) (2). We scanned titles and read selected reports in detail, including bugs and regressions rather than just feature requests.
2. **Cross-check the patterns.** Termix's main repo had GitHub Discussions disabled and just one thumbs-up across 61 feature-labelled issues. We compared recurring workflows with highly upvoted [Nexterm issues](https://github.com/gnmyt/Nexterm/issues?q=is%3Aissue+sort%3Areactions-%2B1-desc), [Tabby SSH issues](https://github.com/Eugeny/tabby/issues?q=is%3Aissue+ssh+in%3Atitle+sort%3Areactions-%2B1-desc), Nexterm Discussions and r/selfhosted accounts of switching tools.
3. **Compare with what Jumpdeck already does.** Persistent shells, scrollback replay, tiling, saved layouts, synchronized input, SSH config import, jump hosts, terminal-linked Files, cross-host transfers, monitoring and encrypted backups already address many requests. We prioritized the gaps in those workflows before adding new kinds of server management.
4. **Rank by consequence, frequency, fit and effort.** Losing a session or being unable to type during an incident comes before saving clicks. Repeated tasks that fit the single-user workspace come next. Expensive additions serving a different audience come last or stay out. This is a product judgment, not a vote-count formula.

The sample is not a survey. Reports can overlap, closed issues may already be fixed, and votes accumulate over time. Public trackers favor technical users and people experiencing problems. We did not review private Discord discussions. The evidence identifies workflows worth supporting, not current defect rates or market share.

## Roadmap

### P0 — Keep work accessible

| Priority item | What success looks like | Value | Effort |
|---|---|---|---|
| Mobile terminal and touch polish | Scroll history, position the cursor, select, paste and use special keys without fighting the on-screen keyboard. | Very high | Medium |
| Cross-device handoff and workspace consistency | Resume the same shell on another device without a reconnect loop. A stale window cannot silently overwrite a newer layout. | Very high | High |
| Terminal reliability and performance under load | Large output and busy panes stay responsive. A dropped connection is visible, scrollback stays readable, and reconnecting is distinct from shell exit. | Very high | Medium |

**Why first:** [Termix users reported devices fighting over a session](https://github.com/Termix-SSH/Termix/issues/1850), [lost sessions on phone-to-desktop handoff](https://github.com/Termix-SSH/Plugin-SSH-Terminal/issues/136) and [silent disconnects](https://github.com/Termix-SSH/Plugin-SSH-Terminal/issues/134). [Mobile users described basic editing and scrolling as reasons to switch](https://www.reddit.com/r/selfhosted/comments/1tlsyon/termius_self_hosted_alternative_sadly_termix_is/). [Nexterm mobile optimization](https://github.com/gnmyt/Nexterm/issues/4) drew 13 thumbs-up. Jumpdeck already offers explicit takeover, but workspace saves are last-write-wins across windows. Preserving the shell alone isn't enough.

### P1 — Make everyday SSH work faster

| Priority item | What success looks like | Value | Effort |
|---|---|---|---|
| Command snippets | Find named commands in the palette, fill parameters and choose whether to insert or run. Scope them globally, to a group or to a host. | High | Medium |
| Quick connect and Connect as | Open `user@host:port` without saving, or use another login on a saved host without changing its defaults. | High | Low |
| Nested groups, duplication and bulk editing | Organize or update many hosts without editing them one by one. | High | Medium |
| Host notes, links and colors | Recognize production hosts and find their runbooks without leaving the workspace. | High | Low |
| Passkeys and active login management | Sign in with a passkey, see signed-in browsers and revoke access remotely. | High | Medium |

**Why next:** [Nexterm users wanted reusable commands](https://github.com/gnmyt/Nexterm/issues/193), including a choice as simple as inserting text. [Termix users wanted snippets on phones](https://github.com/Termix-SSH/Mobile/issues/88) and [one host with many usernames](https://github.com/Termix-SSH/Termix/issues/1805). [Tabby nested groups](https://github.com/Eugeny/tabby/issues/411) and [Termix compact host lists](https://github.com/Termix-SSH/Termix/issues/1614) point to navigation costs as inventories grow. [Mobile WebAuthn requests](https://github.com/Termix-SSH/Mobile/issues/83) support easier secure sign-in. Notes, colors and remote logout are our proposed solutions, not independently top-voted requests.

### P2 — Extend existing workflows across servers

| Priority item | What success looks like | Value | Effort |
|---|---|---|---|
| Multi-host commands with individual results | Review explicit targets, run a saved command and see output, failures and completion per host, rather than broadcasting keystrokes blindly. | High | Medium |
| Resumable transfers and file bookmarks | Resume interrupted transfers after a browser reload and return quickly to frequently used directories. | High | Medium |
| Scheduled encrypted backups | Keep recoverable off-device backups without remembering to export manually. | High | Medium |
| CSV inventory import and export | Preview groups, invalid rows and conflicts before importing a large inventory. Export host metadata without secrets. | Medium | Low |

**Why here:** [Multi-host snippet use](https://github.com/Termix-SSH/Termix/issues/1591) builds on P1. Requests for [Files to follow the shell](https://github.com/Termix-SSH/Plugin-File-Manager/issues/7) and [cross-host transfers](https://github.com/Termix-SSH/Plugin-File-Manager/issues/63) validate our existing direction. Jumpdeck transfers survive closing a pane but not reloading the page. [Stalled transfer reports](https://github.com/Termix-SSH/Plugin-File-Manager/issues/22), [off-device backup requests](https://github.com/Termix-SSH/Termix/issues/1838) and [bulk CSV onboarding](https://github.com/gnmyt/Nexterm/discussions/1522) suggest where to extend today's tools.

### P3 — Add remote desktops after SSH is solid

| Priority item | What success looks like | Value | Effort |
|---|---|---|---|
| RDP and VNC | Open graphical sessions in the same workspace, with fullscreen and clipboard support. | High | High |

**Why later:** [Fullscreen RDP](https://github.com/gnmyt/Nexterm/issues/18) and [clipboard support](https://github.com/gnmyt/Nexterm/issues/51) matter to mixed fleets. They bring a separate set of input, display and reconnect problems. Finish the SSH experience first.

## What we chose not to pursue

- **Teams, RBAC, SSO and enterprise auditing:** real demand — [Nexterm OIDC](https://github.com/gnmyt/Nexterm/issues/15) drew 19 thumbs-up — but a different audience from a single operator managing their own servers.
- **Plugin marketplace, AI assistant, full Docker or Kubernetes management, database clients and provider-specific integrations:** keep the workspace focused. Prefer reusable commands and portable inventory formats where they solve the job.
- **Native apps:** first make the browser experience excellent on desktop and mobile. Revisit only for a specific workflow the browser cannot support.

Keep the terminal central. [Operators cited connection loss and distracting UI when looking for alternatives](https://www.reddit.com/r/selfhosted/comments/1uobd34/guacamoletermixnexterm_alternative/). A new feature should make a recurring task easier without getting in the way of opening a shell.