<script lang="ts" module>
  export function commandError(command: string) {
    if (command.length > 8192 || /[\x00-\x1f\x7f-\x9f]/.test(command)) {
      return 'Use one line without control characters, up to 8192 characters.'
    }
  }
</script>

<script lang="ts">
  import { onMount, tick } from 'svelte'
  import Modal from '../Modal.svelte'
  import Icon from '../Icon.svelte'
  import { api, askOk, hostName, prefs, ui } from '../state.svelte'
  import { copyText } from '../util'
  import { viewport } from '../viewport.svelte'
  import { forget, history, type Entry } from './history'

  type Snippet = { id: number; hostId: number; name: string; command: string }
  type Item = Entry | Snippet
  let { hostId, initial = '', embedded = false, composing = false, insert, onclose }: {
    hostId: number
    initial?: string
    embedded?: boolean
    composing?: boolean
    insert: (command: string) => string | undefined
    onclose: () => void
  } = $props()

  const id = $props.id()
  const destination = $derived(composing ? 'Insert into draft' : `Insert into ${hostName(hostId)}`)
  let snippets = $state.raw<Snippet[]>([])
  let entries = $state.raw<Entry[]>([])
  let draft = $state<Snippet>()
  let filling = $state.raw<Snippet>()
  let values = $state<string[]>([])
  let busy = $state(false)
  let error = $state('')
  let search = $state<HTMLInputElement>()!
  let list = $state<HTMLUListElement>()!
  let query = $state('')
  let kind = $state('All')
  let scope = $state(0)
  let index = $state(0)
  const shown = $derived.by(() => {
    const words = query.toLowerCase().split(/\s+/).filter(Boolean)
    const items: Item[] = []
    if (kind !== 'History') items.push(...snippets.filter((s) => !s.hostId || s.hostId === hostId))
    // This host's first: output of a hacked host can put commands into its history.
    if (kind !== 'Snippets') items.push(...entries.toSorted((a, b) => +(b.hostId === hostId) - +(a.hostId === hostId)))
    return items.filter((item) => {
      if (scope && item.hostId && item.hostId !== scope) return false
      if (!words.length) return true
      const s = `${'name' in item ? item.name : ''} ${item.command}`.toLowerCase()
      return words.every((w) => s.includes(w))
    })
  })
  const current = $derived(shown[index])
  const date = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
  const placeholder = /\{\{([a-zA-Z_][\w-]*)\}\}/g
  const fields = $derived([...new Set(Array.from((filling?.command ?? '').matchAll(placeholder), (m) => m[1]))])
  const preview = $derived(filling?.command.replace(placeholder, (token, key) => {
    const value = values[fields.indexOf(key)]
    if (!value) return token
    return /^[\w./:@%+=,-]+$/.test(value) ? value : `'${value.replace(/['\\]/g, "'\\$&'")}'` // as ShellQuote in term.go
  }) ?? current?.command)

  async function request(run: () => Promise<void>) {
    error = ''
    busy = true
    try { await run() }
    catch (e) { error = e instanceof Error ? e.message : String(e) }
    finally { busy = false }
  }

  onMount(() => {
    if (initial) edit(initial)
    void request(async () => {
      const [saved, recent] = await Promise.all([api<Snippet[]>('GET', '/api/snippets'), history()])
      snippets = saved
      entries = recent
    })
  })

  function focus(el: HTMLInputElement, i = 0) {
    if (!i && (draft || filling || !viewport.handheld)) tick().then(() => el.focus())
  }

  function focusSearch() {
    if (!viewport.handheld) search?.focus()
  }

  function select(i: number) {
    index = i
    error = ''
    tick().then(() => list?.children[i]?.scrollIntoView({ block: 'nearest' }))
  }

  function back() {
    draft = filling = undefined
    values = []
    select(index)
  }

  function edit(command: string, snippet?: Snippet) {
    error = ''
    draft = snippet ? { ...snippet } : { id: 0, hostId: 0, name: '', command }
  }

  function save() {
    const s = draft!
    void request(async () => {
      const saved = await api<Snippet>(s.id ? 'PUT' : 'POST', `/api/snippets${s.id ? `/${s.id}` : ''}`, s)
      snippets = [saved, ...snippets.filter((item) => item.id !== saved.id)]
      query = ''
      kind = 'Snippets'
      scope = index = 0
      back()
    })
  }

  async function remove(item: Item) {
    if ('name' in item && !await askOk('Delete snippet?', item.name, 'Delete', true)) return
    await request(async () => {
      if ('name' in item) {
        await api('DELETE', `/api/snippets/${item.id}`)
        snippets = snippets.filter((s) => s !== item)
      } else {
        await forget(item.id)
        entries = entries.filter((e) => e !== item)
      }
      select(Math.max(0, Math.min(index, shown.length - 1)))
      focusSearch()
    })
  }

  async function clear() {
    if (!await askOk('Clear command history?', 'Delete history for all hosts in this window and on the server. Snippets and remote shell history are not affected.', 'Clear history', true)) return
    await request(async () => {
      await forget()
      entries = []
      select(0)
      focusSearch()
    })
  }

  async function toggleHistory() {
    if (!prefs.saveHistory && !await askOk('Save future commands?', 'Commands can contain secrets. Jumpdeck will save the last 500 commands from this browser encrypted on the server. Start a line with a space to skip it.', 'Enable saving')) return
    prefs.saveHistory = !prefs.saveHistory
  }

  function useCommand() {
    if (busy || !current || !preview) return
    if (!filling && 'name' in current && current.command.search(placeholder) >= 0) {
      filling = current
      error = ''
      return
    }
    error = commandError(preview) ?? insert(preview) ?? ''
    if (!error) onclose()
  }

  function keys(e: KeyboardEvent) {
    if (e.isComposing) return
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (step && shown.length) select((index + step + shown.length) % shown.length)
    else if (e.key === 'Enter') useCommand()
    else return
    e.preventDefault()
  }
</script>

{#if embedded && !draft && !filling}
  {@render picker()}
{:else}
  <Modal title={draft ? draft.id ? 'Edit snippet' : 'New snippet' : filling?.name ?? 'History and snippets'}
    onclose={embedded ? back : onclose} onback={viewport.mobile && (draft || filling) ? back : undefined}>
    {@render picker()}
  </Modal>
{/if}

{#snippet picker()}
  {#if draft}
    <form class="form" autocomplete="off" onsubmit={(e) => { e.preventDefault(); save() }}>
      <label>Name<input use:focus bind:value={draft.name} placeholder="Service logs" maxlength="100" required /></label>
      <label>Command<textarea bind:value={draft.command} placeholder={'journalctl -fu {{service}}'} rows="3" spellcheck="false" required></textarea></label>
      <span class="muted">One line. Use <code>{'{{name}}'}</code> for an argument, without quotes. You’ll fill it in before inserting.</span>
      <label>Available on<select bind:value={draft.hostId}><option value={0}>All hosts</option><option value={hostId}>Only {hostName(hostId)}</option></select></label>
      {#if draft.hostId}<span class="muted">Deleting this host also deletes the snippet.</span>{/if}
      <div class="row end">
        <button type="button" disabled={busy} onclick={back}>Cancel</button>
        <button class="primary" disabled={busy || !draft.name.trim() || !draft.command.trim()}>Save snippet</button>
      </div>
    </form>
  {:else if filling}
    <form class="form" autocomplete="off" onsubmit={(e) => { e.preventDefault(); useCommand() }}>
      {#each fields as field, i (field)}
        <label>{field}<input use:focus={i} bind:value={values[i]} required spellcheck="false" /></label>
      {/each}
      <pre>{preview}</pre>
      <div class="row end">
        <button type="button" onclick={back}>Back</button>
        <button class="primary">{destination}</button>
      </div>
    </form>
  {:else}
    <div class="bar">
      <input class="grow" use:focus bind:this={search} bind:value={query} oninput={() => select(0)} onkeydown={keys}
        placeholder="Search commands and snippets" aria-label="Search commands and snippets" autocomplete="off" spellcheck="false"
        role="combobox" aria-expanded="true" aria-controls={id} aria-activedescendant={current ? `${id}-${index}` : undefined} />
      <button onclick={() => edit('')}>+ New snippet</button>
    </div>
    <div class="bar filters">
      {#each ['All', 'History', 'Snippets'] as tab (tab)}
        <button aria-pressed={kind === tab} onclick={() => { kind = tab; if (tab === 'Snippets') scope = 0; select(0); focusSearch() }}>{tab}</button>
      {/each}
      {#if kind !== 'Snippets'}
        <select aria-label="History host" bind:value={scope} onchange={() => { select(0); focusSearch() }}>
          <option value={0}>All hosts</option>
          {#each ui.hosts as h (h.id)}<option value={h.id}>{h.name}</option>{/each}
        </select>
      {/if}
    </div>
    <!-- svelte-ignore a11y_click_events_have_key_events (the search field owns keyboard navigation) -->
    <ul bind:this={list} role="listbox" {id} aria-label="Commands" aria-busy={busy}>
      {#each shown as item, i (i)}
        <li id="{id}-{i}" role="option" aria-selected={index === i} onclick={() => { select(i); focusSearch() }} ondblclick={() => { if (!viewport.handheld) useCommand() }}>
          <Icon name={'name' in item ? 'star' : 'terminal'} size={14} />
          <span class="grow" class:mono={!('name' in item)}>{'name' in item ? item.name : item.command}</span>
          <span class="muted source">{item.hostId ? hostName(item.hostId) : 'All hosts'}</span>
        </li>
      {:else}
        <li role="option" aria-selected="false" aria-disabled="true" class="muted none">
          {busy ? 'Loading…' : query || scope ? 'No matching commands' : kind === 'Snippets' ? 'Save a command you use often with New snippet.' : 'Commands from Bash, Zsh and Fish appear here as you run them.'}
        </li>
      {/each}
    </ul>
    {#if current}
      <pre>{preview}</pre>
      {#if 'at' in current}
        <div class="stamp muted">{date.format(current.at)} · {current.id < 0 ? 'This window' : 'Saved'}</div>
      {/if}
      <div class="bar actions">
        <button class="icon" title="Copy command" aria-label="Copy command" onclick={() => copyText(current.command)}><Icon name="copy" /></button>
        <button class="icon danger" disabled={busy} title="Delete" aria-label="Delete" onclick={() => remove(current)}><Icon name="trash-2" /></button>
        {#if 'name' in current}
          {@const snippet = current}
          <button class="icon" onclick={() => edit(snippet.command, snippet)}><Icon name="pencil" size={14} />Edit</button>
        {:else}
          <button class="icon" onclick={() => edit(current.command)}><Icon name="star" size={14} />Save as snippet</button>
        {/if}
        <button class="primary" disabled={busy} onclick={useCommand}>{'name' in current && current.command.search(placeholder) >= 0 ? 'Fill in…' : destination}</button>
      </div>
    {/if}
    {#if kind !== 'Snippets'}
      <div class="bar retention muted">
        <button class="link" onclick={toggleHistory}>{prefs.saveHistory ? 'Stop saving' : 'Save history…'}</button>
        <span>{prefs.saveHistory ? 'Encrypted on server' : 'New commands stay in this window'}</span>
        {#if entries.length}<button class="link" disabled={busy} onclick={clear}>Clear history</button>{/if}
      </div>
    {/if}
  {/if}
  {#if error}<p class="error wrap" role="alert">{error}</p>{/if}
{/snippet}

<style>
  .bar { display: flex; align-items: center; gap: 6px; }
  .grow, select, .primary { min-width: 0; }
  .filters { margin: 8px 0; gap: 2px; }
  .filters button { color: var(--muted); border: none; background: none; }
  .filters button[aria-pressed='true'] { background: var(--bg3); color: var(--accent); }
  .filters select { margin-left: auto; max-width: 42%; }
  ul { list-style: none; padding: 0; margin: 0; height: clamp(100px, var(--usable-h) * 0.32, 300px); overflow: auto; }
  li { display: flex; gap: 8px; align-items: center; padding: 6px 8px; cursor: pointer; border-radius: 4px; }
  li[aria-selected='true'] { background: var(--bg3); box-shadow: inset 2px 0 var(--accent); }
  li:not(.none):hover { background: var(--hover); }
  li span, .primary { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
  .source { max-width: 32%; font-size: 12px; flex: none; }
  .none { justify-content: center; height: 100%; text-align: center; cursor: default; }
  pre { margin: 8px 0; background: var(--bg); border-radius: 4px; padding: 8px; max-height: calc(var(--usable-h) * 0.18); overflow: auto; white-space: pre-wrap; overflow-wrap: anywhere; font: 12px/1.5 var(--mono); }
  .stamp { font-size: 12px; margin-bottom: 6px; }
  .actions, .retention { flex-wrap: wrap; }
  .actions .primary, .retention button:last-child { margin-left: auto; }
  .retention { margin-top: 12px; padding-top: 10px; border-top: 1px solid var(--line); font-size: 12px; }
  .error { margin-bottom: 0; }
  :global([data-touch-ui]) li { min-height: 48px; }
  :global([data-compact]) .filters { flex-wrap: wrap; }
  :global([data-compact]) .primary { white-space: normal; }
</style>
