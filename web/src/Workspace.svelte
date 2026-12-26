<script lang="ts">
  import { onMount, tick, untrack } from 'svelte'
  import { ui, api, fail, toast, hostName, hostColor, termStatus, dirOf, prefs, askOk, askText, ApiError, type Host, type HostMetrics, type Session, type TermStatus } from './state.svelte'
  import { workspaceConflict, workspaceSaveError, resolveConflict } from './workspace-save'
  import { wallpaper } from './wallpaper.svelte'
  import { hint, shortcut } from './term/shortcuts'
  import { terms } from './term/registry'
  import { forgetWindow } from './term/history'
  import Modal from './Modal.svelte'
  import { install, promptInstall } from './install.svelte'
  import { poll, viewport } from './viewport.svelte'
  import WorkspaceSwitcher from './mobile/WorkspaceSwitcher.svelte'
  import { leaves, rects, resize, equalize, equalizeAll, neighbor, nudge, swap, presets, presetNames, type Divider, type Dir, type Rect } from './layout'
  import {
    ws, view, load, paneOf, spaceOf, paneLabel, paneName, spaceName, open, splitPane, closePane, closeSpace, breakOut, moveTo, dirty, swapPanes,
    applyPreset, cyclePreset, canDrop, drop, dropOnTab, dropOnStrip, saveTemplate, openTemplate, pruneTemplates, discard, detachPane, reopen, focusPane, endSession, release, readWorkspace, flushWorkspace,
    type Pane, type Space, type Template, type DragItem, type Zone,
  } from './workspace.svelte'
  import Terminal from './Terminal.svelte'
  import Files from './Files.svelte'
  import Editor from './Editor.svelte'
  import Spark from './Spark.svelte'
  import Stats from './Stats.svelte'
  import Overview from './Overview.svelte'
  import { checkAlerts } from './alerts'
  import HostForm from './HostForm.svelte'
  import ImportHosts from './ImportHosts.svelte'
  import Transfers from './Transfers.svelte'
  import { transferState, clearTransfers } from './transfers.svelte'
  import Tunnels from './Tunnels.svelte'
  import Settings from './Settings.svelte'
  import { checkUpdate, update } from './update.svelte'
  import Menu, { type MenuItem } from './Menu.svelte'
  import Icon, { type IconName } from './Icon.svelte'
  import Palette, { type Command } from './Palette.svelte'

  const mobile = $derived(viewport.mobile)
  let sheet = $state<'hosts' | 'spaces' | null>(null)
  let paneWidth = $state(0)
  let paneHeight = $state(0)
  let choosing = $state(false)
  let selected = $state<string[]>([])
  let targets = $state<string[]>([])
  let panesEl = $state<HTMLDivElement>()
  let resizing = $state<string | null>(null) // divider being dragged
  let renaming = $state<string | null>(null) // workspace or pane key
  let menu = $state<{ x: number; y: number; label: string; items: MenuItem[] } | null>(null)
  let modal = $state<
    null | { kind: 'host'; host: Host | null; from?: Partial<Host>; quick?: boolean } | { kind: 'tunnels' | 'settings' | 'updates' | 'import' | 'transfers' }
  >(null)
  let palette = $state(false)
  let arranging = $state(false)
  // Drag and drop: what is dragged, the label following the pointer, and where it would land (a pane's zone, a
  // workspace tab, or the end of the tab bar = a new workspace).
  type Target = { kind: 'pane'; pane: string; zone: Zone } | { kind: 'tab'; key: string; after: boolean } | { kind: 'end' }
  let drag = $state<DragItem | null>(null)
  let ghost = $state<{ label: string; x: number; y: number } | null>(null)
  let target = $state<Target | null>(null)
  let hoverKey: string | null = null
  let hoverTimer: ReturnType<typeof setTimeout> | undefined

  let initialized = $state(false)
  let loggingOut = $state(false)
  let loadError = $state('')
  let loading = false

  async function refresh() {
    if (loading || ui.view !== 'main') return
    loading = true
    loadError = ''
    try {
      // Never prune a newly saved layout against an older list of hosts.
      const saved = initialized ? null : await readWorkspace()
      const [h, m, s] = await Promise.all([
        api<Host[]>('GET', '/api/hosts'),
        api<Record<string, HostMetrics>>('GET', '/api/metrics'),
        api<Session[]>('GET', '/api/sessions'),
      ])
      ui.hosts = h
      ui.metrics = m
      const previous = ui.sessions
      ui.sessions = s
      if (saved) {
        load(saved)
        initialized = true
        moveColors().catch(fail)
      } else if (h.some((x) => x.temporary)) {
        // A detached plain shell may have expired since the last poll.
        const active = new Set(s.map((x) => x.id))
        for (const old of previous) if (!active.has(old.id)) release(old.hostId)
      }
      checkAlerts(h, m)
    } catch (e) {
      if (initialized) fail(e)
      else loadError = e instanceof Error ? e.message : String(e)
    } finally {
      loading = false
    }
  }

  // Up to 0.1.1, each browser kept its own host colors. A color already on the server wins.
  async function moveColors() {
    if (!prefs.hostColors) return
    for (const h of ui.hosts) {
      const color = prefs.hostColors[h.id]
      if (color && !h.color && !h.temporary) h.color = (await api<Host>('PUT', `/api/hosts/${h.id}`, { ...h, color })).color
    }
    delete prefs.hostColors
  }

  $effect(() => {
    if (ui.view !== 'main') return
    return untrack(() => poll(refresh, 10000))
  })

  $effect(() => {
    if (ui.view !== 'main') return
    return untrack(() => poll(() => checkUpdate().catch(() => {}), 24 * 3600 * 1000)) // Settings shows errors
  })

  onMount(() => () => {
    forgetWindow()
    if (document.fullscreenElement) document.exitFullscreen().catch(fail)
  })

  $effect(() => {
    if (paneHeight) view.aspect = paneWidth / paneHeight
  })

  const space = $derived(ws.spaces.find((s) => s.key === ws.active))
  const focus = $derived(space?.focus ?? null)
  const shown = $derived(space ? leaves(space.layout) : [])
  const current = $derived(focus ? paneOf(focus) : undefined)
  const layout = $derived(rects(space?.layout ?? null))
  // A phone or crowded tablet shows a single leaf, never a rewritten split tree.
  const narrow = $derived(mobile && (viewport.compact || paneWidth < paneHeight ||
    layout.leaves.some((r) => r.w * paneWidth < 340 || r.h * paneHeight < 240)))
  const geo = $derived(space && (space.zoom || narrow) ? rects({ tab: space.focus }) : layout)
  const multi = $derived(geo.leaves.length > 1)
  // Handhelds keep a few recent viewers warm. Writers and newly created sessions stay mounted;
  // a plain shell also needs an attachment to keep its 30-minute expiry from starting.
  let warm = $state.raw<string[]>([])
  const plain = $derived(new Set(ui.sessions.filter((s) => s.kind === 'plain').map((s) => s.id)))
  $effect(() => {
    if (!viewport.handheld) return
    const visible = geo.leaves.map((l) => l.tab).filter((k) => paneOf(k)?.type === 'term')
    if (visible.length) warm = [...visible, ...untrack(() => warm).filter((k) => !visible.includes(k))].slice(0, 4)
  })

  function mountTerminal(p: Pane, visible: boolean) {
    if (!viewport.handheld || visible || !p.sessionId || plain.has(p.sessionId) || warm.includes(p.key)) return true
    const st = termStatus[p.key]
    return st && (!st.viewOnly || st.keep)
  }
  const candidates = $derived(geo.leaves.map((l) => paneOf(l.tab)!).filter((p) => p.type === 'term'))
  const available = $derived(candidates.filter((p) => termStatus[p.key]?.ready).map((p) => p.key))
  const broadcasting = $derived(targets.length > 1 && targets.every((k) => available.includes(k)))

  $effect(() => {
    if (targets.length && !broadcasting) {
      targets = []
      toast('Broadcast stopped: a target is hidden or disconnected')
    }
  })

  function toggleBroadcast() {
    sheet = null
    if (targets.length) targets = []
    else if (available.length > 1) {
      selected = [...available]
      choosing = true
    } else toast('Show at least two connected terminals to broadcast')
  }

  function arm() {
    if (selected.length < 2 || !selected.every((k) => available.includes(k))) return
    targets = [...selected]
    choosing = false
    if (!focus || !targets.includes(focus)) focusPane(targets[0])
    tick().then(() => terms.get(space!.focus)?.term.focus())
  }

  $effect(() => {
    if (!mobile || focus) sheet = null
  })

  function switchTo(key: string) {
    sheet = null
    focusPane(key)
  }

  let swipe: { id: number; x: number; y: number } | undefined
  let swiped = false
  function startSwipe(e: PointerEvent & { currentTarget: HTMLButtonElement }) {
    swiped = false
    if (e.pointerType !== 'touch' || !e.isPrimary || shown.length < 2) return
    swipe = { id: e.pointerId, x: e.clientX, y: e.clientY }
    e.currentTarget.setPointerCapture(e.pointerId)
  }
  function endSwipe(e: PointerEvent) {
    if (!swipe || swipe.id !== e.pointerId || !focus) return
    const dx = e.clientX - swipe.x, dy = e.clientY - swipe.y
    swipe = undefined
    swiped = Math.abs(dx) >= 40 && Math.abs(dx) > Math.abs(dy) * 1.5
    if (swiped && shown.length > 1) switchTo(shown[(shown.indexOf(focus) + (dx < 0 ? 1 : -1) + shown.length) % shown.length])
  }

  $effect(() => {
    if (shown.length < 2) arranging = false
    if (available.length < 2) choosing = false
  })

  let fullscreen = $state(false)
  const fullscreenLabel = $derived(fullscreen ? 'Exit fullscreen' : 'Enter fullscreen')

  async function toggleFullscreen() {
    try {
      if (document.fullscreenElement) await document.exitFullscreen()
      else await document.documentElement.requestFullscreen()
      if (focus) terms.get(focus)?.term.focus()
    } catch (e) {
      fail(e)
    }
  }

  // Browser-reserved shortcuts can only be captured in app-requested fullscreen, not F11.
  $effect(() => {
    if (!fullscreen) return
    const { keyboard } = navigator as Navigator & { keyboard?: { lock(keys: string[]): Promise<void>; unlock(): void } }
    function unavailable() {
      if (!document.fullscreenElement) return
      const key = hint('sendCtrlW')
      toast(`Browser shortcuts not captured${isSecureContext ? '' : ': this needs HTTPS'}.${key ? ` Use ${key} for Ctrl+W.` : ''}`)
    }
    if (!keyboard?.lock) return untrack(unavailable)
    keyboard.lock(['KeyW', 'KeyT', 'KeyN']).catch(unavailable)
    return () => keyboard.unlock()
  })

  // Chrome reserves Ctrl+W/T/N in a browser tab (the page can't cancel them), so ask before a stray Ctrl+W closes it.
  // A phone has no Ctrl+W; sessions outlive the page, so only transfers need the prompt there.
  $effect(() => {
    if (!transferState.active && (viewport.handheld || !ws.panes.some((p) => p.type === 'term'))) return
    const stop = (e: BeforeUnloadEvent) => e.preventDefault()
    addEventListener('beforeunload', stop)
    return () => removeEventListener('beforeunload', stop)
  })

  let search = $state('')
  const groups = $derived.by(() => {
    const query = search.trim().toLowerCase().split(/\s+/)
    // Keys: undefined = Quick connect, null = Favorites, else the group name.
    const m = new Map<string | null | undefined, Host[]>()
    const favorites: Host[] = []
    const quick: Host[] = []
    for (const h of ui.hosts) {
      if (query[0]) {
        const text = `${h.name} ${h.username}@${h.hostname}:${h.port} ${h.group} ${h.tags.join(' ')}`.toLowerCase()
        if (!query.every((t) => text.includes(t))) continue
      }
      if (h.temporary) quick.push(h)
      else if (h.favorite) favorites.push(h)
      else {
        const group = m.get(h.group)
        if (group) group.push(h)
        else m.set(h.group, [h])
      }
    }
    const result = [...m]
    if (favorites.length) result.unshift([null, favorites])
    if (quick.length) result.unshift([undefined, quick])
    return result
  })

  // user@host:port, user@[v6]:port or a bare host, as typed into the host search.
  function address(s: string) {
    const m = /^(?:([^@\s]+)@)?(\[[0-9a-fA-F:.]+\]|[^\s:@[\]]+)(?::(\d{1,5}))?$/.exec(s.trim())
    return m && { username: m[1] ?? '', hostname: m[2].replace(/^\[|\]$/g, ''), port: Number(m[3] ?? 22) }
  }

  const quickConnect = (text = '') => (modal = { kind: 'host', host: null, from: { ...address(text), metricsEnabled: false }, quick: true })

  function hostSaved(h: Host) {
    ui.hosts = [...ui.hosts.filter((x) => x.id !== h.id), h]
    if (h.temporary) {
      search = ''
      open('term', h.id)
    }
    refresh()
  }

  let starring = $state<number[]>([])
  async function favorite(h: Host) {
    const favorite = !h.favorite
    starring.push(h.id)
    try {
      await api('PUT', `/api/hosts/${h.id}/favorite`, { favorite })
      const current = ui.hosts.find((x) => x.id === h.id)
      if (current) {
        current.favorite = favorite
        if (favorite) current.temporary = false
      }
    } catch (e) {
      fail(e)
    } finally {
      starring = starring.filter((id) => id !== h.id)
    }
  }
  const detached = $derived(ui.sessions.filter((s) => !ws.panes.some((p) => p.sessionId === s.id)))

  const dot = (h: Host) =>
    h.state === 'connected' ? 'ok' : h.state === 'connecting' ? 'warn' : h.reach === 'down' ? 'bad' : ''

  const icons: Record<Pane['type'], IconName> = { term: 'terminal', files: 'folder', stats: 'activity', overview: 'gauge', edit: 'file' }
  const icon = (p?: Pane): IconName => icons[p?.type ?? 'term']
  const shellTitle = (p: Pane) => (p.name ? '' : (termStatus[p.key]?.title ?? ''))
  const fullName = (p: Pane) => (shellTitle(p) ? `${paneName(p)}: ${shellTitle(p)}` : paneName(p))
  const statusText = (s?: TermStatus) =>
    [s?.done && (s.done.ok ? 'command succeeded' : 'command failed'), s?.bell && 'bell', s?.activity && 'new output'].filter(Boolean).join(', ')

  // A workspace's badges: any pane's bell or new output; a finished command, failed if any failed.
  function spaceStatus(s: Space): TermStatus {
    const st = leaves(s.layout).flatMap((k) => termStatus[k] ?? [])
    const done = st.flatMap((x) => x.done ?? [])
    return { activity: st.some((x) => x.activity), bell: st.some((x) => x.bell), done: done.length ? { ok: done.every((d) => d.ok) } : undefined }
  }

  function finishRename(item: { name?: string }, key: string, value: string | null, refocus: boolean) {
    if (renaming !== key) return
    renaming = null
    if (value !== null) item.name = value.trim() || undefined
    if (refocus) tick().then(() => document.getElementById(`tab-${key}`)?.focus())
  }

  async function promptRename(item: { name?: string }, what: string) {
    const v = await askText(`Rename ${what.toLowerCase()}`, item.name ?? '', 'Rename', undefined, 'Leave blank to use the default name.')
    if (v !== null) item.name = v.trim() || undefined
  }

  function newSpace() {
    const hostId = (focus ? paneOf(focus)?.hostId : undefined) || ui.hosts[0]?.id // the overview's 0 is no host
    if (hostId !== undefined) open('term', hostId)
  }


  async function saveAs(s: Space) {
    const name = (await askText('Save workspace as layout', s.name ?? spaceName(s), 'Save'))?.trim()
    if (!name) return
    saveTemplate(s, name)
    toast(`Saved layout "${name}"`)
  }

  function moveFocus(dir: Dir) {
    const next = space && neighbor(space.layout, space.focus, dir)
    if (next) (space!.focus = next), (space!.zoom = false)
  }

  // Divider drag: sizes follow the pointer from where the drag started, so clamping never makes it drift.
  function startResize(e: PointerEvent, d: Divider) {
    const s = space
    if (!s || !panesEl) return
    const el = e.currentTarget as HTMLElement
    el.setPointerCapture(e.pointerId)
    const box = panesEl.getBoundingClientRect()
    const span = d.dir === 'row' ? d.extent.w * box.width : d.extent.h * box.height
    const from = d.dir === 'row' ? e.clientX : e.clientY
    const base = $state.snapshot(s.layout)
    resizing = `${d.path}-${d.i}`
    const move = (ev: PointerEvent) => (s.layout = resize(base, d.path, d.i, ((d.dir === 'row' ? ev.clientX : ev.clientY) - from) / span))
    const end = () => {
      resizing = null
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
    if (!step || !space) return
    e.preventDefault()
    space.layout = resize(space.layout, d.path, d.i, step * 0.02)
  }

  const arrows: Record<string, Dir> = { ArrowLeft: 'left', ArrowRight: 'right', ArrowUp: 'up', ArrowDown: 'down' }

  // Arrange mode (Alt+Shift+R): arrows resize, Shift+arrows swap, Alt+arrows focus, Space cycles layouts, = evens out.
  // Any other key ends it and is swallowed, so nothing stray reaches the shell.
  function arrangeKey(e: KeyboardEvent) {
    if (['Shift', 'Control', 'Alt', 'Meta'].includes(e.key)) return
    e.preventDefault()
    e.stopPropagation()
    const s = space
    const dir = arrows[e.code]
    if (!s) arranging = false
    else if (dir && e.altKey) moveFocus(dir)
    else if (dir && e.shiftKey) {
      const n = neighbor(s.layout, s.focus, dir)
      if (n) s.layout = swap(s.layout, s.focus, n)
    } else if (dir) s.layout = nudge(s.layout, s.focus, dir)
    else if (e.code === 'Space') cyclePreset(s)
    else if (e.code === 'Equal') s.layout = equalizeAll(s.layout)
    else arranging = false
  }

  // Capture before xterm; workspace switching stays in bubble so readline can claim Alt+digits.
  function paneKeys(e: KeyboardEvent) {
    if (!initialized || loggingOut || ui.view !== 'main' || (e.target instanceof Element && e.target.closest('dialog'))) return
    if (arranging) return arrangeKey(e)
    if (palette || e.isComposing) return
    const action = shortcut(e)
    const s = space
    const n = +e.code[5] - 1
    if (action === 'palette') palette = true
    else if (action === 'newSpace') newSpace()
    else if (action === 'reopen') reopen()
    else if (!s) return
    else if (action?.startsWith('focus')) moveFocus(action.slice(5).toLowerCase() as Dir)
    else if (action === 'splitRight') splitPane(s.focus, 'row')
    else if (action === 'splitDown') splitPane(s.focus, 'col')
    else if (action === 'zoom') s.zoom = !s.zoom && shown.length > 1
    else if (action === 'breakOut') breakOut(s.focus)
    else if (action === 'arrange') arranging = shown.length > 1
    else if (action === 'sync') toggleBroadcast()
    else if (action === 'detach' && paneOf(s.focus)?.sessionId) detachPane(s.focus)
    else if (action === 'moveTo' && ws.spaces[n]) moveTo(s.focus, ws.spaces[n].key)
    else return
    e.preventDefault()
    e.stopPropagation()
  }
  onMount(() => {
    const end = () => { if (!mobile) arranging = false }
    addEventListener('keydown', paneKeys, true)
    addEventListener('pointerdown', end, true)
    return () => (removeEventListener('keydown', paneKeys, true), removeEventListener('pointerdown', end, true))
  })

  function onkeydown(e: KeyboardEvent) {
    if (!initialized || loggingOut || ui.view !== 'main' || e.defaultPrevented || !ws.spaces.length || (e.target instanceof Element && e.target.closest('dialog'))) return
    const action = shortcut(e)
    const cur = ws.spaces.findIndex((s) => s.key === ws.active)
    const n = ws.spaces.length
    let i: number
    if (action === 'switchTo') i = +e.code[5] - 1
    else if (action === 'prevSpace') i = (cur - 1 + n) % n
    else if (action === 'nextSpace') i = (cur + 1) % n
    else return
    if (!ws.spaces[i]) return
    e.preventDefault()
    ws.active = ws.spaces[i].key
  }

  $effect(() => {
    if (ws.active) document.getElementById(`tab-${ws.active}`)?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
  })

  function hostMenu(h: Host, x = 0, y = 0) {
    menu = { x, y, label: `${h.name} actions`, items: [
      { label: 'Terminal', icon: 'terminal', run: () => open('term', h.id) },
      { label: 'Files', icon: 'folder', run: () => open('files', h.id) },
      { label: 'Stats', icon: 'activity', run: () => open('stats', h.id) },
      ...(focus ? [{ label: 'Add terminal to current workspace', run: () => focus && splitPane(focus, undefined, 'term', { hostId: h.id }) }] : []),
      '-',
      { label: h.favorite ? 'Remove from favorites' : 'Add to favorites', icon: 'star', disabled: starring.includes(h.id), run: () => favorite(h) },
      { label: h.temporary ? 'Save host…' : 'Edit host', icon: 'pencil', run: () => (modal = { kind: 'host', host: h }) },
      { label: 'Duplicate…', icon: 'copy', run: () => (modal = { kind: 'host', host: null, from: { ...h, name: `${h.name} (copy)` } }) },
      '-',
      { label: 'Delete host…', icon: 'trash-2', danger: true, run: () => delHost(h) },
    ] }
  }
  async function deleteLayout(t: Template) {
    if (await askOk(`Delete layout "${t.name}"?`, 'Open workspaces will not be affected.', 'Delete', true)) {
      ws.templates = ws.templates.filter((x) => x !== t)
      for (const p of Object.values(t.panes)) release(p.hostId)
    }
  }

  function layoutItems(s: Space): MenuItem[] {
    if (leaves(s.layout).length < 2) return []
    return [
      ...presets.map((p) => ({ label: `Layout: ${presetNames[p]}`, checked: s.preset === p, run: () => applyPreset(p, s) })),
      { label: 'Even out panes', run: () => (s.layout = equalizeAll(s.layout)) },
      { label: 'Arrange (resize, swap)…', hint: hint('arrange'), run: () => (switchTo(s.focus), (arranging = true)) },
      '-',
    ]
  }

  // What can open next to a pane, on its host and in its folder.
  function openItems(p: Pane): MenuItem[] {
    if (!p.hostId) return []
    const items: MenuItem[] = []
    const dir = p.type === 'term' ? termStatus[p.key]?.cwd : p.type === 'files' ? p.cwd : p.type === 'edit' ? dirOf(p.path!) : undefined
    if (p.type !== 'term') items.push({ label: dir ? `Terminal in ${dir}` : 'Terminal', icon: 'terminal', run: () => splitPane(p.key, undefined, 'term', dir ? { cwd: dir } : {}) })
    if (p.type === 'term') {
      items.push(
        { label: 'Duplicate terminal', icon: 'terminal', run: () => splitPane(p.key) },
        { label: dir ? `Files in ${dir}` : 'Files here (directory unknown)', icon: 'folder', disabled: !dir, run: () => splitPane(p.key, undefined, 'files', { cwd: dir, link: p.key }) },
        { label: 'Detach', disabled: !p.sessionId, hint: hint('detach'), run: () => detachPane(p.key) },
        { label: 'Restart session…', disabled: !termStatus[p.key]?.ready, run: () => terms.get(p.key)?.restart() },
      )
    }
    else if (p.type !== 'files') items.push({ label: dir ? `Files in ${dir}` : 'Files', icon: 'folder', run: () => splitPane(p.key, undefined, 'files', dir ? { cwd: dir } : {}) })
    if (p.type !== 'stats') items.push({ label: `Stats for ${hostName(p.hostId)}`, icon: 'activity', run: () => splitPane(p.key, undefined, 'stats') })
    return [...items, '-']
  }

  function tabMenu(s: Space, x: number, y: number) {
    const n = leaves(s.layout).length
    // A lone pane has no header of its own: its actions are here.
    const only = !mobile && n === 1 ? paneOf(s.focus) : undefined
    const i = ws.spaces.indexOf(s)
    menu = {
      x,
      y,
      label: `${spaceName(s)} actions`,
      items: [
        ...(only ? openItems(only) : []),
        { label: 'Rename workspace', hint: 'F2', run: () => mobile ? promptRename(s, 'Workspace') : (renaming = s.key) },
        ...(mobile ? [
          { label: 'Move workspace earlier', disabled: !i, run: () => dropOnTab({ kind: 'space', key: s.key }, ws.spaces[i - 1].key, false) },
          { label: 'Move workspace later', disabled: i === ws.spaces.length - 1, run: () => dropOnTab({ kind: 'space', key: s.key }, ws.spaces[i + 1].key, true) },
        ] : []),
        { label: broadcasting ? 'Stop broadcast' : 'Broadcast input…', hint: hint('sync'), disabled: s !== space || (!broadcasting && available.length < 2), run: toggleBroadcast },
        ...(only ? ws.spaces.filter((t) => t !== s).map((t): MenuItem => ({ label: `Move to ${spaceName(t)}`, run: () => moveTo(only.key, t.key) })) : []),
        '-',
        ...layoutItems(s),
        { label: 'Save as layout…', run: () => saveAs(s) },
        '-',
        { label: n > 1 ? `Close workspace (${n} panes)` : 'Close', danger: true, run: () => closeSpace(s) },
      ],
    }
  }

  function splitActions(p: Pane): (Command & { icon: IconName })[] {
    if (!p.hostId) return []
    return [
      { label: 'Split right', icon: 'columns-2', hint: hint('splitRight'), run: () => splitPane(p.key, 'row') },
      { label: 'Split down', icon: 'rows-2', hint: hint('splitDown'), run: () => splitPane(p.key, 'col') },
    ]
  }

  function paneMenu(p: Pane, x: number, y: number) {
    const s = spaceOf(p.key)
    if (!s) return
    const others = ws.spaces.filter((t) => t !== s)
    const items: MenuItem[] = []
    if (mobile) {
      if (p.type === 'term') items.push({ label: 'Terminal actions…', icon: 'terminal', run: () => terms.get(p.key)?.actions() })
      items.push(...splitActions(p))
      if (!narrow && shown.length > 1) items.push({ label: s.zoom ? 'Unzoom pane' : 'Zoom pane', run: () => (s.zoom = !s.zoom) })
    }
    items.push(...openItems(p), { label: 'Rename pane', run: () => mobile ? promptRename(p, 'Pane') : (renaming = p.key) })
    if (leaves(s.layout).length > 1) items.push({ label: 'Move to a new workspace', hint: hint('breakOut'), run: () => breakOut(p.key) })
    items.push(
      ...others.map((t) => ({ label: `Move to ${spaceName(t)}`, run: () => moveTo(p.key, t.key) })),
      '-',
      ...(mobile ? [] : layoutItems(s)),
      { label: 'Close pane', danger: true, run: () => closePane(p.key) },
    )
    menu = { x, y, label: `${paneName(p)} actions`, items }
  }

  function listMenu(e: MouseEvent) {
    const r = (e.currentTarget as HTMLElement).getBoundingClientRect()
    const items: MenuItem[] = ws.spaces.flatMap((s) => {
      const ks = leaves(s.layout)
      const head: MenuItem = { label: spaceName(s), icon: ks.length > 1 ? 'layout-grid' : icon(paneOf(ks[0])), checked: s.key === ws.active, run: () => (ws.active = s.key) }
      if (ks.length < 2) return [head]
      return [
        head,
        ...ks.map((k) => {
          const p = paneOf(k)!
          return { label: fullName(p), icon: icon(p), indent: true, run: () => ((s.focus = k), (ws.active = s.key)) }
        }),
      ]
    })
    menu = { x: r.right, y: r.bottom + 2, label: 'All workspaces', items }
  }

  function commands(): Command[] {
    const c: Command[] = []
    const add = (label: string, run: () => void, hint?: string) => c.push({ label, run, hint })
    const s = space
    const p = s && paneOf(s.focus)
    if (s && p) {
      c.push(...splitActions(p))
      if (p.type === 'term') {
        add('Duplicate terminal in current directory', () => splitPane(p.key))
        add('Find in terminals', () => terms.get(p.key)?.find(), hint('find'))
        add('History and snippets', () => terms.get(p.key)?.history(), hint('history'))
        if (p.sessionId) add('Detach terminal', () => detachPane(p.key), hint('detach'))
        if (termStatus[p.key]?.ready) add('Restart session…', () => terms.get(p.key)?.restart())
      }
      if (shown.length > 1) {
        if (!narrow) add(s.zoom ? 'Unzoom pane' : 'Zoom pane', () => (s.zoom = !s.zoom), hint('zoom'))
        add('Arrange panes (resize, swap)', () => (arranging = true), hint('arrange'))
        for (const pr of presets) add(`Layout: ${presetNames[pr]}`, () => applyPreset(pr, s))
        add('Even out panes', () => (s.layout = equalizeAll(s.layout)))
        add('Move pane to a new workspace', () => breakOut(s.focus), hint('breakOut'))
      }
      ws.spaces.forEach((t, i) => t !== s && add(`Move pane to: ${spaceName(t)}`, () => moveTo(s.focus, t.key), i < 9 ? hint('moveTo', i + 1) : undefined))
      if (available.length > 1) add(broadcasting ? 'Stop broadcast' : 'Broadcast input…', toggleBroadcast, hint('sync'))
      add('Rename pane', () => promptRename(p, 'Pane'))
      add('Rename workspace', () => promptRename(s, 'Workspace'))
      add('Save workspace as a layout…', () => saveAs(s))
      add('Close pane', () => closePane(s.focus))
      add('Close workspace', () => closeSpace(s))
    }
    add('New workspace', mobile ? () => (sheet = 'hosts') : newSpace, hint('newSpace'))
    if (document.fullscreenEnabled) add(fullscreenLabel, toggleFullscreen)
    add('Reopen last detached terminal', reopen, hint('reopen'))
    ws.spaces.forEach((t, i) => add(`Go to: ${spaceName(t)}`, () => (ws.active = t.key), i < 9 ? hint('switchTo', i + 1) : undefined))
    for (const pane of ws.panes) {
      const st = termStatus[pane.key]
      const label = [...new Set([paneName(pane), paneLabel(pane), st?.title, st?.cwd ?? pane.cwd, pane.path].filter(Boolean))].join(' · ')
      add(`Focus ${pane.type}: ${label}`, () => focusPane(pane.key))
    }
    for (const t of ws.templates) add(`Open layout: ${t.name}`, () => openTemplate(t))
    for (const h of ui.hosts) {
      add(`Terminal: ${h.name}`, () => open('term', h.id))
      add(`Files: ${h.name}`, () => open('files', h.id))
      add(`Stats: ${h.name}`, () => open('stats', h.id))
    }
    for (const d of detached) add(`Reattach: ${hostName(d.hostId)} · ${d.title}`, () => open('term', d.hostId, { sessionId: d.id }))
    add('All hosts overview', () => open('overview', 0))
    add('Add host', () => (modal = { kind: 'host', host: null }))
    add('Quick connect…', () => quickConnect())
    add('Import SSH config', () => (modal = { kind: 'import' }))
    add('Transfers', () => (modal = { kind: 'transfers' }))
    add('Tunnels', () => (modal = { kind: 'tunnels' }))
    add('Settings', () => (modal = { kind: 'settings' }))
    add('Check for updates', () => (modal = { kind: 'updates' }))
    return c
  }

  // --- drag and drop ---
  // Pointer events, not HTML5 drag and drop (which failed in Firefox): the same code path in every browser.

  // Starts tracking a press on a drag source; it becomes a drag once the pointer moves 6px. Escape cancels.
  function dragStart(e: PointerEvent, item: DragItem, label: string) {
    // A button inside a drag source clicks; one that is a drag source itself (sidebar pane icons) drags too.
    const inner = (e.target as Element).closest('input, .icon')
    if (e.button !== 0 || (inner && inner !== e.currentTarget) || (mobile && e.pointerType === 'touch')) return
    const el = e.currentTarget as HTMLElement
    const id = e.pointerId
    const move = (ev: PointerEvent) => {
      if (ev.pointerId !== id) return
      if (!drag) {
        if (Math.hypot(ev.clientX - e.clientX, ev.clientY - e.clientY) < 6) return
        drag = item
        el.setPointerCapture(id) // terminals under the pointer (mouse-reporting apps) never see the moves
      }
      ghost = { label, x: ev.clientX, y: ev.clientY }
      aim(ev.clientX, ev.clientY)
    }
    const stop = (land: boolean) => {
      removeEventListener('pointermove', move, true)
      removeEventListener('pointerup', up, true)
      removeEventListener('pointercancel', cancel, true)
      removeEventListener('keydown', esc, true)
      if (!drag) return
      if (land) dropAt(drag)
      // The release would also click the dragged tab or host button.
      const eat = (c: MouseEvent) => (c.preventDefault(), c.stopPropagation())
      addEventListener('click', eat, true)
      setTimeout(() => removeEventListener('click', eat, true))
      dragEnd()
    }
    const up = (ev: PointerEvent) => ev.pointerId === id && stop(true)
    const cancel = (ev: PointerEvent) => ev.pointerId === id && stop(false)
    const esc = (k: KeyboardEvent) => k.key === 'Escape' && drag && (k.preventDefault(), k.stopPropagation(), stop(false))
    addEventListener('pointermove', move, true)
    addEventListener('pointerup', up, true)
    addEventListener('pointercancel', cancel, true)
    addEventListener('keydown', esc, true)
  }

  function dragEnd() {
    clearTimeout(hoverTimer)
    hoverKey = null
    drag = ghost = target = null
  }

  // What is under the pointer. A workspace tab: a dragged workspace goes before or after it, anything else joins it,
  // and hovering a moment switches to it so the drop can pick a spot there. A pane: the nearest edge within a quarter
  // of the pane splits it, else the center.
  function aim(cx: number, cy: number) {
    const el = document.elementFromPoint(cx, cy)
    const tab = el?.closest<HTMLElement>('.tab')
    const s = tab && ws.spaces.find((x) => x.key === tab.dataset.key)
    let t: Target | null = null
    if (s && drag && !(drag.kind === 'space' && drag.key === s.key) && !(drag.kind === 'pane' && spaceOf(drag.key) === s)) {
      const r = tab!.getBoundingClientRect()
      t = { kind: 'tab', key: s.key, after: cx > r.left + r.width / 2 }
    } else if (!tab && el?.closest('.tabs')) t = { kind: 'end' }
    else if (panesEl && el && panesEl.contains(el)) {
      const box = panesEl.getBoundingClientRect()
      const x = (cx - box.left) / box.width
      const y = (cy - box.top) / box.height
      const r = geo.leaves.find((l) => x >= l.x && x < l.x + l.w && y >= l.y && y < l.y + l.h)
      if (!space) t = { kind: 'end' } // nothing open: dropping opens a workspace
      else if (r && drag && canDrop(drag, r.tab)) {
        const u = (x - r.x) / r.w
        const v = (y - r.y) / r.h
        const [zone, dist] = ([['left', u], ['right', 1 - u], ['up', v], ['down', 1 - v]] as [Zone, number][]).reduce((a, b) => (b[1] < a[1] ? b : a))
        t = { kind: 'pane', pane: r.tab, zone: dist < 0.25 ? zone : 'center' }
      }
    }
    const k = t?.kind === 'tab' ? t.key : null
    if (k !== hoverKey) {
      clearTimeout(hoverTimer)
      hoverKey = k
      if (k && drag?.kind !== 'space') hoverTimer = setTimeout(() => (ws.active = k), 600)
    }
    target = t
  }

  function dropAt(item: DragItem) {
    if (target?.kind === 'end') dropOnStrip(item)
    else if (target?.kind === 'tab') dropOnTab(item, target.key, target.after)
    else if (target?.kind === 'pane') drop(item, target.pane, target.zone)
  }

  function zoneRect(t: { pane: string; zone: Zone }): Rect | undefined {
    const r = geo.leaves.find((l) => l.tab === t.pane)
    if (!r) return
    const { x, y, w, h } = r
    return { left: { x, y, w: w / 2, h }, right: { x: x + w / 2, y, w: w / 2, h }, up: { x, y, w, h: h / 2 }, down: { x, y: y + h / 2, w, h: h / 2 }, center: r }[t.zone]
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

  async function delHost(h: Host) {
    const path = `/api/hosts/${h.id}?confirm=${h.temporary ? 'temporary' : 'saved'}`
    if (!await askOk(`Delete host "${h.name}"?`, 'This ends its sessions and removes its tunnels, snippets, history and panes from saved layouts.', 'Delete', true)) return
    const keys = ws.panes.filter((p) => p.hostId === h.id).map((p) => p.key)
    if (!await discard(keys)) return
    try {
      try {
        await api('DELETE', path)
      } catch (e) {
        // 502: the host can't be reached to end its sessions
        if (!(e instanceof ApiError && e.status === 502)) throw e
        if (!(await askOk(`Delete ${h.name} anyway?`, `${e.message}. They keep running on the host, out of Jumpdeck's sight.`, 'Delete', true))) return
        await api('DELETE', `${path}&force=1`)
      }
      ui.hosts = ui.hosts.filter((x) => x.id !== h.id)
      for (const k of keys) detachPane(k)
      pruneTemplates()
      await refresh()
    } catch (e) {
      fail(e)
    }
  }

  async function killSession(s: Session) {
    if (!await askOk(`End session on ${hostName(s.hostId)}?`, 'This stops the shell and its jobs.', 'End session', true)) return
    try {
      await endSession(s.id)
      release(s.hostId)
      refresh()
    } catch (e) {
      fail(e)
    }
  }

  async function logout() {
    if (!await discard(ws.panes.map((p) => p.key))) return
    if (transferState.active && !await askOk('Cancel active transfers?', 'Logging out cancels the transfers in this window.', 'Cancel transfers and log out', true)) return
    loggingOut = true
    try {
      try {
        await flushWorkspace(AbortSignal.timeout(5000))
      } catch {
        const reason = $workspaceConflict
          ? 'Workspaces changed elsewhere. Logging out will discard this window’s layout changes.'
          : 'Could not confirm the workspace save. Recent layout changes may be lost.'
        if (!await askOk('Log out without saving?', reason, 'Log out anyway', true)) return
      }
      await api('POST', '/api/auth/logout', undefined, undefined, AbortSignal.timeout(10000))
    } catch (e) {
      toast(`Could not confirm logout: ${e instanceof Error ? e.message : String(e)}. Try again.`)
      return
    } finally {
      loggingOut = false
    }
    clearTransfers()
    ui.view = 'login'
  }
</script>

<svelte:window {onkeydown} />
<svelte:document onfullscreenchange={() => (fullscreen = !!document.fullscreenElement)} />

{#snippet connection(p: Pane)}
  {@const st = termStatus[p.key]}
  {#if p.type === 'term' && !st}
    <span class="kind">Not loaded</span>
  {:else if p.type === 'term' && st}
    {@const fallback = st.kind === 'plain' && ui.hosts.find((h) => h.id === p.hostId)?.persist !== 'off'}
    {@const note = ui.sessions.find((s) => s.id === p.sessionId)?.note}
    <span class="kind" class:warn={fallback || !st.ready}
      title={[st.connection, st.kind === 'plain' ? 'Ends on SSH drop or Jumpdeck restart' : st.kind ? 'Survives SSH drops and Jumpdeck restarts' : '', note, st.latency ? `Echo ${st.latency} ms` : ''].filter(Boolean).join(' · ')}>
      {st.ready ? st.kind : st.connection}
    </span>
  {/if}
{/snippet}

{#snippet paneText(p: Pane)}
  <span class="ticon"><Icon name={icon(p)} size={14} /></span><span class="tname">{paneName(p)}</span>
  {#if shellTitle(p)}<span class="ttitle">{shellTitle(p)}</span>{/if}
  {@render connection(p)}
{/snippet}

{#snippet badges(s?: TermStatus)}
  {#if s?.done}<span class="badge {s.done.ok ? 'ok' : 'bad'}"><Icon name={s.done.ok ? 'check' : 'x'} size={13} /></span>{/if}
  {#if s?.bell}<span class="badge warn"><Icon name="bell" size={13} /></span>{/if}
  {#if s?.activity}<span class="badge act"></span>{/if}
{/snippet}

{#snippet summary(p: Pane)}
  {@const st = termStatus[p.key]}
  {@render paneText(p)}
  {@render badges(st)}
  {#if statusText(st)}<span class="sr">{statusText(st)}</span>{/if}
{/snippet}

{#snippet renameInput(item: { name?: string }, key: string, placeholder: string)}
  <!-- focus a frame later: a terminal made visible by the dblclick's first click focuses itself in a rAF -->
  <input
    class="tab-rename"
    aria-label="Name"
    value={item.name ?? ''}
    {placeholder}
    {@attach (n: HTMLInputElement) => void requestAnimationFrame(() => (n.focus(), n.select()))}
    onkeydown={(e) => {
      e.stopPropagation()
      if (e.key === 'Enter') finishRename(item, key, e.currentTarget.value, true)
      else if (e.key === 'Escape') finishRename(item, key, null, true)
    }}
    onblur={(e) => finishRename(item, key, e.currentTarget.value, false)}
  />
{/snippet}

{#if !initialized}
  <div class="center">
    {#if loadError}
      <div class="card">
        <p class="error" role="alert">Couldn’t load workspaces: {loadError}. Retrying automatically.</p>
        <button onclick={refresh}>Retry now</button>
      </div>
    {:else}
      <p class="muted" role="status">Loading workspaces…</p>
    {/if}
  </div>
{:else}
<div class="layout" style:--pane-opacity={wallpaper.url ? `${prefs.paneOpacity}%` : null}>
  {#if wallpaper.url}
    <div class="wallpaper" style:background-image="url({wallpaper.url})" style:--blur="{prefs.wallpaperBlur}px"></div>
  {/if}
  {#snippet hostBrowser()}
  <aside class="sidebar" class:mobile-hosts={mobile} inert={loggingOut}>
    {#if !mobile}
      <div class="brand">
        Jumpdeck
        <button class="icon" title="All hosts overview" aria-label="All hosts overview" onclick={() => open('overview', 0)}><Icon name="gauge" /></button>
      </div>
    {/if}
    <div class="host-filter">
      <input class="host-search" type="search" placeholder={mobile ? 'Search hosts, tags, groups' : 'Search hosts'} aria-label="Search hosts" title="Search by name, address, user, group or tag"
        bind:value={search} onkeydown={(e) => {
          if (e.key === 'Escape' && search) { e.preventDefault(); search = '' }
          else if (e.key === 'Enter' && !groups.length && address(search)) quickConnect(search)
        }} />
      {#if mobile}<button class="primary" aria-label="Add host" onclick={() => (modal = { kind: 'host', host: null })}>+ Add</button>{/if}
    </div>
    <nav class="hosts" aria-label="Hosts">
      {#each groups as [g, hs] (g)}
        {#if g === undefined}<div class="group" title="Kept while panes, sessions or saved items use it">Quick connect</div>
        {:else if g === null}<div class="group">Favorites</div>
        {:else if g || groups[0][0] !== ''}<div class="group">{g || 'Ungrouped'}</div>{/if}
        {#each hs as h (h.id)}
          <div class="host" role="presentation" onpointerdown={(e) => dragStart(e, { kind: 'host', id: h.id }, h.name)}
            oncontextmenu={(e) => { if (!mobile) { e.preventDefault(); hostMenu(h, e.clientX, e.clientY) } }}>
            {#if mobile}
              <button class="host-main" onclick={() => open('term', h.id)}>
                <span class="dot {dot(h)}" role="img" aria-label="{h.state}, reach {h.reach}"></span>
                <span class="name" style:color={h.color || undefined}>
                  {h.name}
                  <span class="address muted">{h.username}@{h.hostname}{h.port !== 22 ? `:${h.port}` : ''}</span>
                </span>
                {#if dot(h) === 'bad'}<span class="error">Down</span>
                {:else}<Spark values={ui.metrics[h.id]?.samples.map((s) => s.cpu) ?? []} />{/if}
              </button>
              <button class="icon" aria-label="Actions for {h.name}" aria-haspopup="dialog" onclick={() => hostMenu(h)}><Icon name="ellipsis" size={20} /></button>
            {:else}
            <button class="icon favorite" class:starred={h.favorite} title={h.favorite ? 'Remove from favorites' : 'Add to favorites'}
              aria-pressed={h.favorite} aria-label="Favorite {h.name}" disabled={starring.includes(h.id)} onclick={() => favorite(h)}><Icon name="star" size={14} /></button>
            <button class="host-main" onclick={() => open('term', h.id)} title="{h.username}@{h.hostname}:{h.port} (drag onto a pane to split it)">
              <span class="dot {dot(h)}" title="{h.state}, reach {h.reach}"></span>
              <span class="name" style:color={h.color || undefined}>{h.name}</span>
              <Spark values={ui.metrics[h.id]?.samples.map((s) => s.cpu) ?? []} />
            </button>
            <span class="actions">
              {#each [['term', 'terminal', 'Terminal', 'Terminal on'], ['files', 'folder', 'Files', 'Files on'], ['stats', 'activity', 'Stats', 'Stats for']] as const as [type, ic, title, aria] (type)}
                <button
                  class="icon"
                  title="{title} (drag onto a pane to split it)"
                  aria-label="{aria} {h.name}"
                  onclick={() => open(type, h.id)}
                  onpointerdown={(e) => (e.stopPropagation(), dragStart(e, { kind: 'host', id: h.id, type }, `${title}: ${h.name}`))}><Icon name={ic} /></button
                >
              {/each}
              <button class="icon" title={h.temporary ? 'Save host' : 'Edit'} aria-label="{h.temporary ? 'Save' : 'Edit'} {h.name}" onclick={() => (modal = { kind: 'host', host: h })}><Icon name="pencil" /></button>
              <button class="icon danger" title="Delete" aria-label="Delete {h.name}" onclick={() => delHost(h)}><Icon name="trash-2" /></button>
            </span>
            {/if}
          </div>
        {/each}
      {:else}
        <p class="muted pad">{ui.hosts.length ? 'No matching hosts.' : 'No hosts yet.'}</p>
        {#if address(search)}<button class="primary quick-connect" onclick={() => quickConnect(search)}>Connect to {search.trim()}</button>{/if}
      {/each}
    </nav>
    {#if !mobile && ws.templates.length}
      <div class="detached">
        <div class="group">Layouts</div>
        {#each ws.templates as t (t.key)}
          <div class="host">
            <button class="host-main" onclick={() => openTemplate(t)} title="Open as a new workspace">
              <span class="ticon"><Icon name="layout-template" size={14} /></span>
              <span class="name">{t.name}</span>
              <span class="muted">{leaves(t.layout).length}</span>
            </button>
            <span class="actions">
              <button
                class="icon danger"
                title="Delete layout"
                aria-label="Delete layout {t.name}"
                onclick={() => deleteLayout(t)}><Icon name="trash-2" /></button
              >
            </span>
          </div>
        {/each}
      </div>
    {/if}
    {#if !mobile && detached.length}
      <div class="detached">
        <div class="group">Detached sessions</div>
        {#each detached as s (s.id)}
          <div class="host" role="presentation" onpointerdown={(e) => dragStart(e, { kind: 'session', id: s.id, hostId: s.hostId }, s.title)}>
            <button class="host-main" onclick={() => open('term', s.hostId, { sessionId: s.id })} title="Reopen (or drag onto a pane)">
              <span class="ticon"><Icon name="terminal" size={14} /></span>
              <span class="name">{hostName(s.hostId)} · {s.title}{s.attached ? ' (attached elsewhere)' : ''}</span>
              {#if s.kind !== 'plain'}
                <span class="persist" role="img" aria-label="Survives Jumpdeck restarts ({s.kind})" title="Survives Jumpdeck restarts ({s.kind})"><Icon name="infinity" size={14} /></span>
              {/if}
            </button>
            <span class="actions">
              <button class="icon danger" title="Kill session" aria-label="Kill session {s.title}" onclick={() => killSession(s)}><Icon name="x" /></button>
            </span>
          </div>
        {/each}
      </div>
    {/if}
    <div class="side-buttons">
      {#if update.status?.latest}
        <button class="install" onclick={() => (modal = { kind: 'updates' })}>Update to {update.status.latest.version}</button>
      {/if}
      {#if install.prompt && !viewport.standalone}
        <button class="install" title="Installed app windows pass Ctrl+W/T/N to the terminal" onclick={promptInstall}>Install app</button>
      {/if}
      {#if mobile}
        <button onclick={() => open('overview', 0)}>Overview</button>
      {:else}
        <button class="wide" onclick={() => (modal = { kind: 'host', host: null })}>+ Add host</button>
      {/if}
      <button onclick={() => (modal = { kind: 'transfers' })}>Transfers{#if transferState.active}<span class="count">{transferState.active}</span>{/if}{#if transferState.failed}<span class="count error" title="Failed transfers">{transferState.failed} failed</span>{/if}</button>
      <button onclick={() => (modal = { kind: 'tunnels' })}>Tunnels</button>
      <button onclick={() => (modal = { kind: 'settings' })}>Settings</button>
      <button onclick={logout}>{loggingOut ? 'Logging out…' : 'Log out'}</button>
      {#if update.status}
        <button class="version" title="Version and updates" onclick={() => (modal = { kind: 'updates' })}>Jumpdeck {update.status.version}</button>
      {/if}
    </div>
  </aside>
  {/snippet}
  {#if !mobile}
    {@render hostBrowser()}
  {:else if sheet === 'hosts'}
    <Modal title="Hosts" full onclose={() => (sheet = null)}>{@render hostBrowser()}</Modal>
  {/if}

  <main class="main" inert={loggingOut}>
    {#if $workspaceConflict}<button class="warning" onclick={resolveConflict}>Workspace changed elsewhere · Resolve</button>{/if}
    {#if $workspaceSaveError}<p class="warning" role="alert">Workspace changes not saved: {$workspaceSaveError}. Retrying automatically.</p>{/if}
    {#if mobile}
      <div class="mobile-bar">
        <button class="icon" aria-label="Hosts" aria-haspopup="dialog" onclick={() => (sheet = 'hosts')}><Icon name="list" size={22} /></button>
        <button class="switch" aria-haspopup="dialog" aria-label="Workspaces{current ? `, ${paneName(current)}, ${shown.indexOf(current.key) + 1} of ${shown.length}` : ''}"
          onpointerdown={startSwipe} onpointerup={endSwipe} onpointercancel={() => (swipe = undefined)}
          onclick={(e) => { if (!swiped || !e.detail) sheet = 'spaces'; swiped = false }}>
          {#if current}
            {@const st = termStatus[current.key]}
            {#if current.type === 'term'}<span class="dot" class:ok={st?.ready} class:warn={st?.viewOnly} class:bad={!st?.ready && !st?.viewOnly}></span>
            {:else}<Icon name={icon(current)} />{/if}
            <strong class="tname" style:--host={hostColor(current.hostId)}>{paneName(current)}</strong>
            {#if dirty.has(current.key)}<span class="badge warn">Unsaved</span>{/if}
            {#if shown.length > 1}<span class="muted">{shown.indexOf(current.key) + 1} of {shown.length}</span>{/if}
            {@render connection(current)}
          {:else}
            <strong>Workspaces</strong>
          {/if}
          <Icon name="chevron-down" size={15} />
        </button>
        <button class="icon" aria-label="Search and commands" aria-haspopup="dialog" onclick={() => (palette = true)}><Icon name="search" size={21} /></button>
        {#if current}
          <button class="icon" aria-label="Pane actions" aria-haspopup="dialog" onclick={() => current && paneMenu(current, 0, 0)}><Icon name="ellipsis" size={22} /></button>
        {/if}
      </div>
    {:else}
    <div class="tabbar">
      <div class="tabs" class:drop-end={target?.kind === 'end'} role="tablist" {@attach wheelScroll}>
        {#each ws.spaces as s (s.key)}
          {@const ks = leaves(s.layout)}
          {@const fp = paneOf(s.focus)}
          {@const st = spaceStatus(s)}
          {@const label = s.name || (fp ? fullName(fp) : '')}
          {@const tt = target?.kind === 'tab' && target.key === s.key ? target : null}
          <div
            class="tab"
            class:active={s.key === ws.active}
            class:bc={broadcasting && s === space}
            style:--host={fp && hostColor(fp.hostId)}
            class:drop-into={tt && drag?.kind !== 'space'}
            class:drop-before={tt && drag?.kind === 'space' && !tt.after}
            class:drop-after={tt && drag?.kind === 'space' && tt.after}
            data-key={s.key}
            role="presentation"
            onpointerdown={(e) => dragStart(e, { kind: 'space', key: s.key }, spaceName(s))}
            oncontextmenu={(e) => (e.preventDefault(), tabMenu(s, e.clientX, e.clientY))}
          >
            {#if renaming === s.key}
              {@render renameInput(s, s.key, fp ? paneName(fp) : '')}
            {:else}
              <button
                role="tab"
                id="tab-{s.key}"
                aria-selected={s.key === ws.active}
                aria-label="{label}{ks.length > 1 ? `, ${ks.length} panes` : ''}{statusText(st) ? ` (${statusText(st)})` : ''}"
                title="{label} (double-click or F2 to rename, right-click for more, drag to move)"
                onclick={() => (ws.active = s.key)}
                ondblclick={() => (renaming = s.key)}
                onkeydown={(e) => {
                  if (e.key === 'F2') renaming = s.key
                  else if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
                    e.preventDefault()
                    const r = e.currentTarget.getBoundingClientRect()
                    tabMenu(s, r.left, r.bottom + 2)
                  }
                }}
                onauxclick={(e) => e.button === 1 && closeSpace(s)}
              >
                <span class="ticon"><Icon name={ks.length > 1 ? 'layout-grid' : icon(fp)} size={14} /></span>
                {#if s.name}<span class="tname">{s.name}</span>{:else if fp}<span class="tname">{paneName(fp)}</span>{#if shellTitle(fp)}<span class="ttitle">{shellTitle(fp)}</span>{/if}{/if}
                {#if ks.length > 1}<span class="count">{ks.length}</span>{/if}
                {#if fp && (ks.length === 1 || s.zoom || narrow)}{@render connection(fp)}{/if}
                {@render badges(st)}
              </button>
            {/if}
            <button class="icon tclose" title="Close workspace" aria-label="Close {spaceName(s)}" onclick={() => closeSpace(s)}><Icon name="x" size={14} /></button>
          </div>
        {/each}
      </div>
      <div class="tools">
        <button class="icon tool" title="Commands {hint('palette')}" aria-label="Commands" aria-haspopup="dialog" onclick={() => (palette = true)}><Icon name="command" /></button>
        <button class="icon tool" disabled={!ws.spaces.length} title="All workspaces" aria-label="All workspaces" aria-haspopup="menu" onclick={listMenu}><Icon name="list" /></button>
        <button
          class="icon tool bc-all"
          aria-pressed={broadcasting}
          disabled={available.length < 2}
          title="Broadcast input {hint('sync')}"
          aria-label={broadcasting ? 'Stop broadcast' : 'Broadcast input'}
          onclick={toggleBroadcast}><Icon name="radio" /></button
        >
        <button class="icon tool" disabled={shown.length < 2} title="Next layout: grid, main and stack, side by side, stacked" aria-label="Next layout" onclick={() => space && cyclePreset(space)}><Icon name="layout-dashboard" /></button>
        <button class="icon tool" disabled={!focus || !paneOf(focus)?.hostId} title="Split right {hint('splitRight')}" aria-label="Split right" onclick={() => focus && splitPane(focus, 'row')}><Icon name="columns-2" /></button>
        <button class="icon tool" disabled={!focus || !paneOf(focus)?.hostId} title="Split down {hint('splitDown')}" aria-label="Split down" onclick={() => focus && splitPane(focus, 'col')}><Icon name="rows-2" /></button>
        {#if shown.length > 1 && !narrow}
          <button class="icon tool" aria-pressed={!!space?.zoom} title="Show only the focused pane {hint('zoom')}" aria-label="Zoom pane" onclick={() => space && (space.zoom = !space.zoom)}><Icon name="maximize-2" /></button>
        {/if}
        {#if document.fullscreenEnabled}
          <button class="icon tool" aria-label={fullscreenLabel} title={fullscreen ? fullscreenLabel : 'Enter fullscreen to capture Ctrl+W, Ctrl+T and Ctrl+N where supported'} onclick={toggleFullscreen}>
            <Icon name={fullscreen ? 'minimize' : 'maximize'} />
          </button>
        {/if}
      </div>
    </div>
    {/if}
    {#if broadcasting}
      <div class="broadcast" role="status">
        <strong>Broadcasting to {targets.length}</strong>
        <span>{targets.map((k) => paneLabel(paneOf(k)!)).join(' · ')}</span>
        <button onclick={toggleBroadcast}>Stop broadcast</button>
      </div>
    {/if}
    <div class="panes" bind:this={panesEl} bind:clientWidth={paneWidth} bind:clientHeight={paneHeight}>
      {#each ws.panes as p, i (p.key)}
        {@const r = geo.leaves.find((l) => l.tab === p.key)}
        <!-- Keep pane identity across layout changes, including when a viewer is deferred. -->
        <div
          class="pane"
          class:on={!!r}
          class:focused={multi && p.key === focus}
          style:left="{(r?.x ?? 0) * 100}%"
          style:top="{(r?.y ?? 0) * 100}%"
          style:width="{(r?.w ?? 1) * 100}%"
          style:height="{(r?.h ?? 1) * 100}%"
          onpointerdowncapture={() => r && space && (space.focus = p.key)}
        >
          {#if r && multi}
            <div
              class="pane-head"
              style:--host={hostColor(p.hostId)}
              role="presentation"
              title="{fullName(p)} (drag to move, double-click to rename, right-click for more)"
              onpointerdown={(e) => dragStart(e, { kind: 'pane', key: p.key }, paneName(p))}
              ondblclick={(e) => !(e.target as HTMLElement).closest('button, input') && (renaming = p.key)}
              oncontextmenu={(e) => (e.preventDefault(), paneMenu(p, e.clientX, e.clientY))}
            >
              {#if renaming === p.key}
                {@render renameInput(p, p.key, paneLabel(p))}
              {:else}
                <span class="pane-name">{@render paneText(p)}{@render badges(termStatus[p.key])}</span>
              {/if}
              {#if mobile}
                <button class="icon more" aria-label="Actions for {paneName(p)}" onclick={() => paneMenu(p, 0, 0)}><Icon name="ellipsis" size={20} /></button>
              {:else}
              {#if p.hostId}
                <button class="icon" title="Split right {hint('splitRight')}" aria-label="Split {paneName(p)} right" onclick={() => splitPane(p.key, 'row')}><Icon name="columns-2" size={14} /></button>
                <button class="icon" title="Split down {hint('splitDown')}" aria-label="Split {paneName(p)} down" onclick={() => splitPane(p.key, 'col')}><Icon name="rows-2" size={14} /></button>
              {/if}
              <button class="icon" title="Zoom {hint('zoom')}" aria-label="Zoom {paneName(p)}" onclick={() => space && ((space.focus = p.key), (space.zoom = true))}><Icon name="maximize-2" size={14} /></button>
              <button class="icon" title="Move to a new workspace {hint('breakOut')}" aria-label="Move {paneName(p)} to a new workspace" onclick={() => breakOut(p.key)}><Icon name="square-arrow-out-up-right" size={14} /></button>
              <button class="icon danger" title="Close pane" aria-label="Close pane {paneName(p)}" onclick={() => closePane(p.key)}><Icon name="x" size={14} /></button>
              {/if}
            </div>
          {/if}
          {#if p.type === 'term'}
            {#if mountTerminal(p, !!r)}
              <Terminal bind:pane={ws.panes[i]} visible={!!r} focused={p.key === focus} peers={broadcasting && targets.includes(p.key) ? targets : null} onpanes={() => (sheet = 'spaces')} />
            {/if}
          {:else if p.type === 'files'}
            <Files bind:pane={ws.panes[i]} visible={!!r} onterminal={(cwd) => splitPane(p.key, undefined, 'term', { cwd })} />
          {:else if p.type === 'stats'}
            <Stats bind:pane={ws.panes[i]} visible={!!r} />
          {:else if p.type === 'edit'}
            <Editor bind:pane={ws.panes[i]} visible={!!r} focused={p.key === focus} />
          {:else}
            <Overview pane={p} />
          {/if}
        </div>
      {/each}
      {#each geo.dividers as d (`${d.path}-${d.i}`)}
        {@const pct = Math.round((d.dir === 'row' ? (d.x - d.extent.x) / d.extent.w : (d.y - d.extent.y) / d.extent.h) * 100)}
        <!-- A focusable separator is an ARIA widget (keyboard-resizable); Svelte's check treats every separator as static. -->
        <!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
        <div
          class="divider {d.dir}"
          class:dragging={resizing === `${d.path}-${d.i}`}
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
          onpointerdown={(e) => startResize(e, d)}
          ondblclick={() => space && (space.layout = equalize(space.layout, d.path))}
          onkeydown={(e) => dividerKey(e, d)}
        ></div>
      {/each}
      {#if target?.kind === 'pane'}
        {@const zr = zoneRect(target)}
        {#if zr}
          <div class="drop-zone" style:left="{zr.x * 100}%" style:top="{zr.y * 100}%" style:width="{zr.w * 100}%" style:height="{zr.h * 100}%"></div>
        {/if}
      {/if}
      {#if arranging && !mobile}
        <div class="arrange-hint" role="status">
          <b>Arrange</b> ←↑↓→ resize · Shift+arrows swap · Alt+arrows focus · Space next layout · = even out · Esc done
        </div>
      {/if}
      {#if !ws.spaces.length}
        <div class="empty muted">
          {#if mobile}
            <div>
              <p>{ui.hosts.length ? 'Nothing open. Pick a host to open a terminal.' : 'No hosts yet.'}</p>
              <button class="primary" onclick={() => (sheet = 'hosts')}>{ui.hosts.length ? 'Browse hosts' : 'Add your first host'}</button>
            </div>
          {:else}
            Pick a host to open a terminal{hint('palette') ? `, or press ${hint('palette')} for commands` : ''}.
          {/if}
        </div>
      {/if}
    </div>
  </main>
</div>
{/if}

{#if sheet === 'spaces'}
  <WorkspaceSwitcher {detached} {summary} onselect={switchTo} onnew={() => (sheet = 'hosts')} onactions={(s) => tabMenu(s, 0, 0)}
    onkill={killSession} ondelete={deleteLayout} onclose={() => (sheet = null)} />
{/if}

{#if mobile && arranging && space}
  {@const s = space}
  <Modal title="Arrange {spaceName(s)}" onclose={() => (arranging = false)}>
    <div class="arrange-map layout-map">
      {#each layout.leaves as r, i (r.tab)}
        <span class:chosen={r.tab === focus} style:left="{r.x * 100}%" style:top="{r.y * 100}%" style:width="{r.w * 100}%" style:height="{r.h * 100}%">{i + 1}</span>
      {/each}
    </div>
    <div class="form">
      <label>Pane
        <select value={s.focus} onchange={(e) => focusPane(e.currentTarget.value)}>
          {#each shown as key, i (key)}<option value={key}>{i + 1} · {paneName(paneOf(key)!)}</option>{/each}
        </select>
      </label>
      {#each ['Resize', 'Swap'] as action}
        <div class="row adjust">
          <span class="grow">{action}</span>
          {#each ['left', 'up', 'down', 'right'] as dir, i}
            {@const direction = dir as Dir}
            {@const next = neighbor(s.layout, s.focus, direction)}
            <button aria-label="{action} {dir}" disabled={action === 'Swap' ? !next : nudge(s.layout, s.focus, direction) === s.layout}
              onclick={() => action === 'Swap' ? swapPanes(s.focus, next!) : (s.layout = nudge(s.layout, s.focus, direction))}>{['←', '↑', '↓', '→'][i]}</button>
          {/each}
        </div>
      {/each}
      <div class="row end">
        <button onclick={() => (s.layout = equalizeAll(s.layout))}>Even out</button>
        <button onclick={() => cyclePreset(s)}>Next layout</button>
        <button class="primary" onclick={() => (arranging = false)}>Done</button>
      </div>
    </div>
  </Modal>
{/if}

{#if choosing}
  <Modal title="Broadcast input" onclose={() => (choosing = false)}>
    <div class="form">
      <p>Every keystroke and paste goes to the selected terminals, including passwords. Hiding a target stops broadcasting.</p>
      {#each candidates as p (p.key)}
        <label class="check"><input type="checkbox" value={p.key} bind:group={selected} disabled={!available.includes(p.key)} />{paneLabel(p)} · {termStatus[p.key]?.cwd ?? termStatus[p.key]?.connection}</label>
      {/each}
      <div class="row end">
        <button onclick={() => (choosing = false)}>Cancel</button>
        <button class="primary" disabled={selected.length < 2 || !selected.every((k) => available.includes(k))} onclick={arm}>Broadcast to {selected.length}</button>
      </div>
    </div>
  </Modal>
{/if}

{#if modal?.kind === 'host'}
  {@const { host, from, quick } = modal}
  <HostForm {host} {from} {quick} title={host?.temporary ? `Save ${host.name}` : undefined}
    onclose={() => (modal = null)} onsaved={hostSaved} onimport={host || from ? undefined : () => (modal = { kind: 'import' })} />
{:else if modal?.kind === 'import'}
  <ImportHosts onclose={() => (modal = null)} onsaved={refresh} />
{:else if modal?.kind === 'transfers'}
  <Transfers onclose={() => (modal = null)} />
{:else if modal?.kind === 'tunnels'}
  <Tunnels onclose={() => (modal = null)} />
{:else if modal?.kind === 'settings' || modal?.kind === 'updates'}
  <Settings start={modal.kind === 'updates' ? 'updates' : undefined} onclose={() => (modal = null)} />
{/if}

{#if menu}
  <Menu {...menu} onclose={() => (menu = null)} />
{/if}

{#if ghost}
  <div class="drag-ghost" style:left="{ghost.x + 12}px" style:top="{ghost.y + 12}px">{ghost.label}</div>
{/if}

{#if palette}
  <Palette commands={commands()} onclose={() => (palette = false)} />
{/if}
