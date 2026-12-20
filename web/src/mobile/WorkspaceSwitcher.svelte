<script lang="ts">
  import type { Snippet } from 'svelte'
  import Icon from '../Icon.svelte'
  import Modal from '../Modal.svelte'
  import { rects } from '../layout'
  import { hostName, prefs, termStatus, type Session } from '../state.svelte'
  import { dirty, open, openTemplate, paneName, paneOf, spaceName, ws, type Pane, type Space, type Template } from '../workspace.svelte'

  let { detached, summary, onselect, onnew, onactions, onkill, ondelete, onclose }: {
    detached: Session[]
    summary: Snippet<[Pane]>
    onselect: (key: string) => void
    onnew: () => void
    onactions: (s: Space) => void
    onkill: (s: Session) => void
    ondelete: (t: Template) => void
    onclose: () => void
  } = $props()

  let query = $state('')
  const words = $derived(query.toLowerCase().split(/\s+/).filter(Boolean))
  function matches(...parts: (string | undefined)[]) {
    const text = parts.join(' ').toLowerCase()
    return words.every((word) => text.includes(word))
  }
  const cards = $derived(ws.spaces.map((space) => ({ space, cells: rects(space.layout).leaves })))
  const results = $derived(cards.map(({ space, cells }) => {
    const rows = cells.map(({ tab }, i) => ({ pane: paneOf(tab)!, number: i + 1 })).filter(({ pane: p }) => {
      if (!words.length) return true
      const st = termStatus[p.key]
      return matches(space.name, paneName(p), hostName(p.hostId), p.type, p.path, st?.cwd ?? p.cwd, st?.title, st?.connection)
    })
    return { space, cells, rows }
  }).filter((c) => c.rows.length))
  const sessions = $derived(detached.filter((s) => matches(hostName(s.hostId), s.title, s.kind)))
  const layouts = $derived(ws.templates.filter((t) => matches(t.name)))
</script>

<Modal title="Workspaces" full {onclose}>
  <div class="finder">
    <input type="search" aria-label="Find a pane or host" placeholder="Find a pane or host" spellcheck="false" bind:value={query}
      onkeydown={(e) => { if (e.key === 'Enter' && !e.isComposing && results.length) onselect(results[0].rows[0].pane.key) }} />
    <button class="primary" onclick={onnew}>+ New</button>
  </div>
  <div class="cards">
    {#each results as { space, cells, rows } (space.key)}
      {@const active = space.key === ws.active}
      <section class:active>
        <div class="heading">
          <button class="title" onclick={() => onselect(space.focus)}>
            <strong>{spaceName(space)}</strong><span class="muted">{cells.length} {cells.length === 1 ? 'pane' : 'panes'}</span>
          </button>
          <button class="icon" aria-label="Workspace actions: {spaceName(space)}" onclick={() => onactions(space)}><Icon name="ellipsis" size={20} /></button>
        </div>
        <div class="contents">
          <div class="layout-map" aria-hidden="true">
            {#each cells as r, i (r.tab)}
              <span class:chosen={r.tab === space.focus} style:left="{r.x * 100}%" style:top="{r.y * 100}%" style:width="{r.w * 100}%" style:height="{r.h * 100}%">{i + 1}</span>
            {/each}
          </div>
          <div>
            {#each rows as { pane, number } (pane.key)}
              {@const st = termStatus[pane.key]}
              <button class="entry" aria-current={active && space.focus === pane.key ? 'true' : undefined} style:--host={prefs.hostColors[pane.hostId]} onclick={() => onselect(pane.key)}>
                <span class="number">{number}</span>
                <span class="details">
                  <span class="line">{@render summary(pane)}</span>
                  {#if dirty.has(pane.key)}<span class="unsaved">Unsaved changes</span>{/if}
                  {#if pane.path || st?.cwd || pane.cwd}<span class="path muted">{pane.path ?? st?.cwd ?? pane.cwd}</span>{/if}
                </span>
              </button>
            {/each}
          </div>
        </div>
      </section>
    {/each}
    {#if sessions.length}
      <h3>Detached sessions · {sessions.length}</h3>
      {#each sessions as s (s.id)}
        <div class="line">
          <button class="entry" onclick={() => open('term', s.hostId, { sessionId: s.id })}>
            <Icon name="terminal" /><span class="details">{hostName(s.hostId)} · {s.title}{s.attached ? ' (attached elsewhere)' : ''}</span><span class="muted">{s.kind}</span>
          </button>
          <button class="icon danger" aria-label="End session {s.title}" onclick={() => onkill(s)}><Icon name="trash-2" /></button>
        </div>
      {/each}
    {/if}
    {#if layouts.length}
      <h3>Saved layouts</h3>
      {#each layouts as t (t.key)}
        <div class="line">
          <button class="entry" onclick={() => openTemplate(t)}><Icon name="layout-template" />{t.name}</button>
          <button class="icon danger" aria-label="Delete layout {t.name}" onclick={() => ondelete(t)}><Icon name="trash-2" /></button>
        </div>
      {/each}
    {/if}
    {#if !results.length && !sessions.length && !layouts.length}
      <p class="muted" role="status">{words.length ? 'No matching workspaces, panes or sessions.' : 'No workspaces yet. Choose + New to open a host.'}</p>
    {/if}
  </div>
</Modal>

<style>
  .finder, .cards { max-width: 720px; margin: auto; padding: 10px 12px; }
  .finder { display: flex; gap: 8px; position: sticky; top: 0; z-index: 1; background: var(--bg2); }
  input { min-width: 0; flex: 1; background: var(--bg); }
  button { min-width: 44px; min-height: 44px; }
  button:not(.primary) { background: none; border: 0; text-align: left; }
  .cards { padding-top: 0; }
  .cards section { padding: 0 4px 4px; border: 1px solid var(--line); border-radius: 10px; background: var(--bg); margin: 0 0 12px; }
  section.active { border-color: var(--accent); }
  .heading, .title, .entry, .line { display: flex; align-items: center; }
  .title, .entry { min-width: 0; flex: 1; gap: 8px; font-size: 14px; }
  .title strong, .path { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .title .muted { flex: none; font-size: 12px; }
  .contents { display: grid; grid-template-columns: clamp(58px, 22%, 112px) minmax(0, 1fr); gap: 6px; align-items: start; padding-left: 6px; }
  .layout-map { height: 100%; max-height: 90px; }
  .entry { width: 100%; min-height: 48px; white-space: normal; overflow-wrap: anywhere; }
  .entry[aria-current] { color: var(--accent); background: var(--bg3); }
  .details .line { white-space: nowrap; }
  .details :global(.kind) { max-width: 40%; }
  .number { font-size: 12px; font-variant-numeric: tabular-nums; }
  .details { min-width: 0; flex: 1; }
  .path, .unsaved { display: block; font-size: 12px; }
  .unsaved { color: var(--warn); }
  h3 { margin: 18px 4px 4px; }
  @container (max-height: 220px) { .finder { position: static; } }
</style>
