<script lang="ts">
  import { onMount, tick } from 'svelte'
  import { ui, api, fail, hostName, termStatus, broadcast, type Host, type HostMetrics, type Session, type Tab, type TermStatus } from './state.svelte'
  import { install, promptInstall } from './install.svelte'
  import { uid } from './util'
  import { leaves, split, remove, replace, prune, rects, resize, equalize, neighbor, type Node, type Divider, type Dir } from './layout'
  import Terminal from './Terminal.svelte'
  import Files from './Files.svelte'
  import Spark from './Spark.svelte'
  import HostForm from './HostForm.svelte'
  import Stats from './Stats.svelte'
  import Tunnels from './Tunnels.svelte'
  import Settings from './Settings.svelte'
  import Menu, { type MenuItem } from './Menu.svelte'

  let tabs = $state<Tab[]>([])
  // Tiling: the layout's leaves are the tabs on screen; `focus` is the pane that typing, tab clicks and splits act on.
  let layout = $state.raw<Node | null>(null)
  let focus = $state<string | null>(null)
  let zoom = $state(false)
  let narrow = $state(false)
  let panesEl = $state<HTMLDivElement>()
  let dragging = $state<string | null>(null)
  let renaming = $state<string | null>(null)
  let menu = $state<{ x: number; y: number; label: string; items: MenuItem[] } | null>(null)
  let modal = $state<
    null | { kind: 'host'; host: Host | null } | { kind: 'stats'; host: Host } | { kind: 'tunnels' } | { kind: 'settings' }
  >(null)
  let ready = false

  async function refresh() {
    try {
      const [h, m, s] = await Promise.all([
        api<Host[]>('GET', '/api/hosts'),
        api<Record<string, HostMetrics>>('GET', '/api/metrics'),
        api<Session[]>('GET', '/api/sessions'),
      ])
      ui.hosts = h
      ui.metrics = m
      ui.sessions = s
      return true
    } catch (e) {
      fail(e)
      return false
    }
  }

  onMount(() => {
    refresh().then((ok) => {
      if (ok) {
        try {
          const saved = JSON.parse(localStorage.getItem('jd.tabs') || '{}')
          tabs = (saved.tabs ?? []).filter(
            (t: Tab) => ui.hosts.some((h) => h.id === t.hostId) && (t.type === 'files' || ui.sessions.some((s) => s.id === t.sessionId)),
          )
          // Before tiling, the saved state was {active, right}.
          const old: Node | null = saved.active
            ? saved.right ? { dir: 'row', kids: [{ tab: saved.active }, { tab: saved.right }], sizes: [0.5, 0.5] } : { tab: saved.active }
            : null
          layout = prune(saved.layout ?? old, new Set(tabs.map((t) => t.key))) ?? (tabs[0] ? { tab: tabs[0].key } : null)
          const shownNow = leaves(layout)
          focus = shownNow.includes(saved.focus) ? saved.focus : (shownNow[0] ?? null)
          zoom = !!saved.zoom && shownNow.length > 1
        } catch {}
      }
      ready = true
    })
    const iv = setInterval(refresh, 10000)
    const mq = matchMedia('(max-width: 700px)')
    const onMq = () => (narrow = mq.matches)
    onMq()
    mq.addEventListener('change', onMq)
    return () => (clearInterval(iv), mq.removeEventListener('change', onMq))
  })

  $effect(() => {
    const s = JSON.stringify({ tabs, layout, focus, zoom })
    if (ready) localStorage.setItem('jd.tabs', s)
  })

  const shown = $derived(leaves(layout))
  // Zoomed or on a narrow screen, only the focused pane is drawn.
  const geo = $derived(rects((zoom || narrow) && focus ? { tab: focus } : layout))
  const multi = $derived(geo.leaves.length > 1)

  // Chrome reserves Ctrl+W/T/N in a browser tab (the page can't cancel them), so ask before a stray Ctrl+W closes it.
  $effect(() => {
    if (!tabs.some((t) => t.type === 'term')) return
    const stop = (e: BeforeUnloadEvent) => e.preventDefault()
    addEventListener('beforeunload', stop)
    return () => removeEventListener('beforeunload', stop)
  })

  const groups = $derived.by(() => {
    const m = new Map<string, Host[]>()
    for (const h of ui.hosts) m.set(h.group, [...(m.get(h.group) ?? []), h])
    return [...m]
  })
  const detached = $derived(ui.sessions.filter((s) => !tabs.some((t) => t.sessionId === s.id)))

  const dot = (h: Host) =>
    h.state === 'connected' ? 'ok' : h.state === 'connecting' ? 'warn' : h.reach === 'down' ? 'bad' : ''

  function addTab(type: Tab['type'], hostId: number, extra: Partial<Tab> = {}) {
    const key = uid()
    let n: number | undefined
    if (type === 'term') {
      const used = new Set(tabs.filter((t) => t.type === 'term' && t.hostId === hostId).map((t) => t.n ?? 1))
      for (n = 1; used.has(n); n++);
    }
    tabs.push({ key, type, hostId, n, ...extra })
    return key
  }

  const open = (type: Tab['type'], hostId: number, extra: Partial<Tab> = {}) => show(addTab(type, hostId, extra))

  // Focuses the tab's pane, or shows the tab in the focused pane if it's not on screen.
  function show(key: string) {
    if (!shown.includes(key)) layout = layout && focus ? replace(layout, focus, key) : { tab: key }
    focus = key
  }

  // Splits the focused pane. Without a tab, opens a new terminal on the focused tab's host; a tab already on screen moves.
  function splitPane(dir: 'row' | 'col', key?: string) {
    if (!layout || !focus || key === focus) return
    key ??= addTab('term', tabs.find((t) => t.key === focus)!.hostId)
    if (shown.includes(key)) layout = remove(layout, key)!
    layout = split(layout, focus, key, dir)
    focus = key
    zoom = false
  }

  // Takes the pane off screen; its tab stays open in the tab bar.
  function closePane(key = focus) {
    if (!layout || !key || shown.length < 2) return
    if (key === focus) focus = (['left', 'up', 'right', 'down'] as Dir[]).map((d) => neighbor(layout, key, d)).find(Boolean) ?? null
    layout = remove(layout, key)
    if (shown.length < 2) zoom = false
  }

  function moveFocus(dir: Dir) {
    const next = focus && neighbor(layout, focus, dir)
    if (next) (focus = next), (zoom = false)
  }

  // Divider drag: sizes follow the pointer from where the drag started, so clamping never makes it drift.
  function startDrag(e: PointerEvent, d: Divider) {
    if (!layout || !panesEl) return
    const el = e.currentTarget as HTMLElement
    el.setPointerCapture(e.pointerId)
    const box = panesEl.getBoundingClientRect()
    const span = d.dir === 'row' ? d.extent.w * box.width : d.extent.h * box.height
    const from = d.dir === 'row' ? e.clientX : e.clientY
    const base = layout
    dragging = `${d.path}-${d.i}`
    const move = (ev: PointerEvent) => (layout = resize(base, d.path, d.i, ((d.dir === 'row' ? ev.clientX : ev.clientY) - from) / span))
    const end = () => {
      dragging = null
      el.removeEventListener('pointermove', move)
      el.removeEventListener('pointerup', end)
      el.removeEventListener('pointercancel', end)
    }
    el.addEventListener('pointermove', move)
    el.addEventListener('pointerup', end)
    el.addEventListener('pointercancel', end)
  }

  function dividerKey(e: KeyboardEvent, d: Divider) {
    const step = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[e.key]
    if (!step || !layout) return
    e.preventDefault()
    layout = resize(layout, d.path, d.i, step * 0.02)
  }

  // Pane commands use Alt+Shift chords (as Windows Terminal does), caught in the capture phase so the terminal never sees them.
  function paneKeys(e: KeyboardEvent) {
    if (!e.altKey || !e.shiftKey || e.ctrlKey || e.metaKey || !layout) return
    const dir = ({ ArrowLeft: 'left', ArrowRight: 'right', ArrowUp: 'up', ArrowDown: 'down' } as Record<string, Dir>)[e.code]
    if (dir) moveFocus(dir)
    else if (e.code === 'Equal') splitPane('row')
    else if (e.code === 'Minus') splitPane('col')
    else if (e.code === 'KeyZ') zoom = !zoom && shown.length > 1
    else if (e.code === 'KeyX') closePane()
    else return
    e.preventDefault()
    e.stopPropagation()
  }
  onMount(() => (addEventListener('keydown', paneKeys, true), () => removeEventListener('keydown', paneKeys, true)))

  const label = (t: Tab) => ((t.n ?? 1) > 1 ? `${hostName(t.hostId)} (${t.n})` : hostName(t.hostId))
  const name = (t: Tab) => t.name || label(t)
  const shellTitle = (t: Tab) => (t.name ? '' : (termStatus[t.key]?.title ?? ''))
  const fullName = (t: Tab) => (shellTitle(t) ? `${name(t)}: ${shellTitle(t)}` : name(t))
  const statusText = (s?: TermStatus) =>
    [s?.done && (s.done.ok ? 'command succeeded' : 'command failed'), s?.bell && 'bell', s?.activity && 'new output'].filter(Boolean).join(', ')

  function finishRename(t: Tab, value: string | null, refocus: boolean) {
    if (renaming !== t.key) return
    renaming = null
    if (value !== null) t.name = value.trim() || undefined
    if (refocus) tick().then(() => document.getElementById(`tab-${t.key}`)?.focus())
  }

  const termKeys = $derived(tabs.filter((t) => t.type === 'term').map((t) => t.key))
  const allBroadcast = $derived(termKeys.length > 0 && termKeys.every((k) => broadcast.keys.includes(k)))
  const toggleBroadcast = (key: string) =>
    (broadcast.keys = broadcast.keys.includes(key) ? broadcast.keys.filter((k) => k !== key) : [...broadcast.keys, key])

  // Per-tab actions live in a context menu (right-click, Menu key or Shift+F10) so tabs stay narrow.
  function tabMenu(t: Tab, x: number, y: number) {
    const cwd = termStatus[t.key]?.cwd
    const items: MenuItem[] = [{ label: 'Rename', hint: 'F2', run: () => (renaming = t.key) }]
    if (t.type === 'term')
      items.push(
        { label: 'Broadcast input', checked: broadcast.keys.includes(t.key), run: () => toggleBroadcast(t.key) },
        { label: cwd ? `Files in ${cwd}` : 'Files here (directory unknown)', disabled: !cwd, run: () => open('files', t.hostId, { cwd }) },
      )
    items.push({ label: 'Show next to the focused pane', disabled: !focus || t.key === focus, run: () => splitPane('row', t.key) })
    if (shown.includes(t.key) && shown.length > 1) items.push({ label: 'Close pane, keep the tab', hint: 'Alt+Shift+X', run: () => closePane(t.key) })
    items.push('-', { label: 'Close tab', run: () => close(t) })
    menu = { x, y, label: `${name(t)} actions`, items }
  }

  function listMenu(e: MouseEvent) {
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect()
    const items = tabs.map((t) => ({ label: `${t.type === 'term' ? '>_' : '▤'}  ${fullName(t)}`, checked: shown.includes(t.key), run: () => show(t.key) }))
    menu = { x: r.right, y: r.bottom + 2, label: 'All tabs', items }
  }

  // The tab strip scrolls sideways; a plain mouse wheel scrolls it too.
  function wheelScroll(node: HTMLElement) {
    const onwheel = (e: WheelEvent) => {
      if (Math.abs(e.deltaY) <= Math.abs(e.deltaX)) return
      node.scrollLeft += e.deltaY
      e.preventDefault()
    }
    node.addEventListener('wheel', onwheel, { passive: false })
    return () => node.removeEventListener('wheel', onwheel)
  }

  $effect(() => {
    if (focus) document.getElementById(`tab-${focus}`)?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  })

  // Alt+1…9 / Alt+Shift+[ ] switch tabs. Bubble phase, skipping defaultPrevented: xterm cancels every key it sends to the
  // shell (readline uses Alt+digit), so inside a terminal these never steal keys and only work where nothing else used them.
  function onkeydown(e: KeyboardEvent) {
    if (e.defaultPrevented || !e.altKey || e.ctrlKey || e.metaKey || !tabs.length) return
    const cur = tabs.findIndex((t) => t.key === focus)
    let i: number
    if (!e.shiftKey && /^Digit[1-9]$/.test(e.code)) i = +e.code[5] - 1
    else if (e.shiftKey && e.code === 'BracketLeft') i = (cur - 1 + tabs.length) % tabs.length
    else if (e.shiftKey && e.code === 'BracketRight') i = (cur + 1) % tabs.length
    else return
    if (!tabs[i]) return
    e.preventDefault()
    show(tabs[i].key)
  }

  function close(t: Tab) {
    if (t.type === 'term' && t.sessionId) api('DELETE', `/api/sessions/${t.sessionId}`).catch(() => {})
    delete termStatus[t.key]
    broadcast.keys = broadcast.keys.filter((k) => k !== t.key)
    const i = tabs.findIndex((x) => x.key === t.key)
    tabs = tabs.filter((x) => x.key !== t.key)
    if (!shown.includes(t.key)) return
    if (shown.length > 1) return closePane(t.key)
    // The last pane shows the tab that took the closed one's place in the bar.
    const next = tabs[Math.min(i, tabs.length - 1)]?.key
    layout = next ? replace(layout!, t.key, next) : null
    focus = next ?? null
  }

  async function delHost(h: Host) {
    if (!confirm(`Delete host "${h.name}"? Its sessions and tunnels are closed.`)) return
    try {
      await api('DELETE', `/api/hosts/${h.id}`)
      for (const t of tabs.filter((t) => t.hostId === h.id)) close(t)
      await refresh()
    } catch (e) {
      fail(e)
    }
  }

  async function killSession(s: Session) {
    if (!confirm(`Kill session "${s.title}" on ${hostName(s.hostId)}?`)) return
    await api('DELETE', `/api/sessions/${s.id}`).catch(fail)
    refresh()
  }

  async function logout() {
    await api('POST', '/api/auth/logout').catch(() => {})
    ui.view = 'login'
  }
</script>

<svelte:window {onkeydown} />

{#snippet tabText(t: Tab)}
  <span class="ticon">{t.type === 'term' ? '>_' : '▤'}</span><span class="tname">{name(t)}</span>
  {#if shellTitle(t)}<span class="ttitle">{shellTitle(t)}</span>{/if}
{/snippet}

<div class="layout">
  <aside class="sidebar">
    <div class="brand">Jumpdeck</div>
    <nav class="hosts" aria-label="Hosts">
      {#each groups as [g, hs] (g)}
        {#if g}<div class="group">{g}</div>{/if}
        {#each hs as h (h.id)}
          <div class="host">
            <button class="host-main" onclick={() => open('term', h.id)} title="{h.username}@{h.hostname}:{h.port}">
              <span class="dot {dot(h)}" title="{h.state}, reach {h.reach}"></span>
              <span class="name">{h.name}</span>
              <Spark values={ui.metrics[h.id]?.samples.map((s) => s.cpu) ?? []} />
            </button>
            <span class="actions">
              <button class="icon" title="Terminal" aria-label="Terminal on {h.name}" onclick={() => open('term', h.id)}>&gt;_</button>
              <button class="icon" title="Files" aria-label="Files on {h.name}" onclick={() => open('files', h.id)}>▤</button>
              <button class="icon" title="Stats" aria-label="Stats for {h.name}" onclick={() => (modal = { kind: 'stats', host: h })}>∿</button>
              <button class="icon" title="Edit" aria-label="Edit {h.name}" onclick={() => (modal = { kind: 'host', host: h })}>✎</button>
              <button class="icon" title="Delete" aria-label="Delete {h.name}" onclick={() => delHost(h)}>✕</button>
            </span>
          </div>
        {/each}
      {:else}
        <p class="muted pad">No hosts yet.</p>
      {/each}
    </nav>
    {#if detached.length}
      <div class="detached">
        <div class="group">Detached sessions</div>
        {#each detached as s (s.id)}
          <div class="host">
            <button class="host-main" onclick={() => open('term', s.hostId, { sessionId: s.id })} title="Reopen">
              <span class="ticon">&gt;_</span>
              <span class="name">{hostName(s.hostId)} · {s.title}{s.attached ? ' (attached elsewhere)' : ''}</span>
              {#if s.persistent}
                <span class="persist" role="img" aria-label="Survives Jumpdeck restarts (tmux)" title="Survives Jumpdeck restarts (tmux)">∞</span>
              {/if}
            </button>
            <span class="actions">
              <button class="icon" title="Kill session" aria-label="Kill session {s.title}" onclick={() => killSession(s)}>✕</button>
            </span>
          </div>
        {/each}
      </div>
    {/if}
    <div class="side-buttons">
      {#if install.prompt && !install.standalone}
        <button class="install" title="Installed app windows pass Ctrl+W/T/N to the terminal" onclick={promptInstall}>Install app</button>
      {/if}
      <button onclick={() => (modal = { kind: 'host', host: null })}>+ Add host</button>
      <button onclick={() => (modal = { kind: 'tunnels' })}>Tunnels</button>
      <button onclick={() => (modal = { kind: 'settings' })}>Settings</button>
      <button onclick={logout}>Log out</button>
    </div>
  </aside>

  <main class="main">
    <div class="tabbar">
      <div class="tabs" role="tablist" {@attach wheelScroll}>
        {#each tabs as t (t.key)}
          {@const s = termStatus[t.key]}
          {@const bc = broadcast.keys.includes(t.key)}
          {@const st = statusText(s)}
          <div
            class="tab"
            class:active={t.key === focus}
            class:shown={t.key !== focus && shown.includes(t.key)}
            class:bc
            role="presentation"
            oncontextmenu={(e) => (e.preventDefault(), tabMenu(t, e.clientX, e.clientY))}
          >
            {#if renaming === t.key}
              <!-- focus a frame later: a terminal made visible by the dblclick's first click focuses itself in a rAF -->
              <input
                class="tab-rename"
                aria-label="Tab name"
                value={t.name ?? ''}
                placeholder={label(t)}
                {@attach (n: HTMLInputElement) => void requestAnimationFrame(() => (n.focus(), n.select()))}
                onkeydown={(e) => {
                  if (e.key === 'Enter') finishRename(t, e.currentTarget.value, true)
                  else if (e.key === 'Escape') finishRename(t, null, true)
                }}
                onblur={(e) => finishRename(t, e.currentTarget.value, false)}
              />
            {:else}
              <button
                role="tab"
                id="tab-{t.key}"
                aria-selected={t.key === focus}
                aria-label={st ? `${fullName(t)} (${st})` : fullName(t)}
                title="{fullName(t)} (double-click or F2 to rename, right-click for more)"
                onclick={() => show(t.key)}
                ondblclick={() => (renaming = t.key)}
                onkeydown={(e) => {
                  if (e.key === 'F2') renaming = t.key
                  else if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
                    e.preventDefault()
                    const r = e.currentTarget.getBoundingClientRect()
                    tabMenu(t, r.left, r.bottom + 2)
                  }
                }}
                onauxclick={(e) => e.button === 1 && close(t)}
              >
                {@render tabText(t)}
                {#if s?.done}<span class="badge {s.done.ok ? 'ok' : 'bad'}">{s.done.ok ? '✓' : '✗'}</span>{/if}
                {#if s?.bell}<span class="badge warn">!</span>{/if}
                {#if s?.activity}<span class="badge act"></span>{/if}
              </button>
            {/if}
            <button class="icon tclose" title="Close tab" aria-label="Close {name(t)} tab" onclick={() => close(t)}>×</button>
          </div>
        {/each}
      </div>
      <div class="tools">
        <button class="icon tool" disabled={!tabs.length} title="All tabs" aria-label="All tabs" aria-haspopup="menu" onclick={listMenu}>☰</button>
        <button
          class="icon tool bc-all"
          aria-pressed={allBroadcast}
          disabled={termKeys.length < 2}
          title="Broadcast: type into all terminal tabs at once"
          aria-label="Broadcast to all terminals"
          onclick={() => (broadcast.keys = allBroadcast ? [] : [...termKeys])}>⇉</button
        >
        <button class="icon tool" disabled={!focus} title="Split right: new terminal on the same host (Alt+Shift+=)" aria-label="Split right" onclick={() => splitPane('row')}>◫</button>
        <button class="icon tool" disabled={!focus} title="Split down: new terminal on the same host (Alt+Shift+-)" aria-label="Split down" onclick={() => splitPane('col')}>⬓</button>
        {#if shown.length > 1 && !narrow}
          <button class="icon tool" aria-pressed={zoom} title="Show only the focused pane (Alt+Shift+Z)" aria-label="Zoom pane" onclick={() => (zoom = !zoom)}>⤢</button>
        {/if}
      </div>
    </div>
    <div class="panes" bind:this={panesEl}>
      {#each tabs as t, i (t.key)}
        {@const r = geo.leaves.find((l) => l.tab === t.key)}
        <!-- Every tab stays mounted and is only positioned, so moving panes around never reconnects a terminal. -->
        <div
          class="pane"
          class:on={!!r}
          class:focused={multi && t.key === focus}
          style:left="{(r?.x ?? 0) * 100}%"
          style:top="{(r?.y ?? 0) * 100}%"
          style:width="{(r?.w ?? 1) * 100}%"
          style:height="{(r?.h ?? 1) * 100}%"
          onpointerdowncapture={() => r && (focus = t.key)}
        >
          {#if r && multi}
            <div class="pane-head" title={fullName(t)}>
              <span class="pane-name">{@render tabText(t)}</span>
              <button class="icon" title="Split right (Alt+Shift+=)" aria-label="Split {name(t)} right" onclick={() => ((focus = t.key), splitPane('row'))}>◫</button>
              <button class="icon" title="Split down (Alt+Shift+-)" aria-label="Split {name(t)} down" onclick={() => ((focus = t.key), splitPane('col'))}>⬓</button>
              <button class="icon" title="Zoom (Alt+Shift+Z)" aria-label="Zoom {name(t)}" onclick={() => ((focus = t.key), (zoom = true))}>⤢</button>
              <button class="icon" title="Close pane, keep the tab (Alt+Shift+X)" aria-label="Close pane {name(t)}" onclick={() => closePane(t.key)}>✕</button>
            </div>
          {/if}
          {#if t.type === 'term'}
            <Terminal bind:tab={tabs[i]} visible={!!r} focused={t.key === focus} />
          {:else}
            <Files bind:tab={tabs[i]} onterminal={(cwd) => open('term', t.hostId, { cwd })} />
          {/if}
        </div>
      {/each}
      {#each geo.dividers as d (`${d.path}-${d.i}`)}
        {@const pct = Math.round((d.dir === 'row' ? (d.x - d.extent.x) / d.extent.w : (d.y - d.extent.y) / d.extent.h) * 100)}
        <!-- A focusable separator is an ARIA widget (keyboard-resizable); Svelte's check treats every separator as static. -->
        <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
        <div
          class="divider {d.dir}"
          class:dragging={dragging === `${d.path}-${d.i}`}
          role="separator"
          tabindex="0"
          aria-orientation={d.dir === 'row' ? 'vertical' : 'horizontal'}
          aria-valuenow={pct}
          aria-valuemin={0}
          aria-valuemax={100}
          aria-label="Resize panes (arrow keys, double-click to even out)"
          style:left="{d.x * 100}%"
          style:top="{d.y * 100}%"
          style:width={d.dir === 'col' ? `${d.w * 100}%` : null}
          style:height={d.dir === 'row' ? `${d.h * 100}%` : null}
          onpointerdown={(e) => startDrag(e, d)}
          ondblclick={() => layout && (layout = equalize(layout, d.path))}
          onkeydown={(e) => dividerKey(e, d)}
        ></div>
      {/each}
      {#if !tabs.length}
        <div class="empty muted">Pick a host on the left to open a terminal.</div>
      {/if}
    </div>
  </main>
</div>

{#if modal?.kind === 'host'}
  <HostForm host={modal.host} onclose={() => (modal = null)} onsaved={refresh} />
{:else if modal?.kind === 'stats'}
  <Stats host={modal.host} onclose={() => (modal = null)} />
{:else if modal?.kind === 'tunnels'}
  <Tunnels onclose={() => (modal = null)} />
{:else if modal?.kind === 'settings'}
  <Settings onclose={() => (modal = null)} />
{/if}

{#if menu}
  <Menu {...menu} onclose={() => (menu = null)} />
{/if}
