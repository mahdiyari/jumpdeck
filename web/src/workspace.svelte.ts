// Workspaces are the tab bar's tabs; each holds a tiling layout of panes (terminals, file browsers, stats). The state is
// saved on the server, so another browser or device reopens the same workspaces on the same live sessions.
import { api, ApiError, fail, ui, termStatus, hostName, ask, askOk, toast } from './state.svelte'
import { untrack } from 'svelte'
import { SvelteSet } from 'svelte/reactivity'
import { viewport, visit, trackPlaces } from './viewport.svelte'
import { workspaceSave } from './workspace-save'
import { uid } from './util'
import { leaves, split, remove, replace, prune, swap, arrange, rects, neighbor, presets, type Node, type Preset, type Split, type Dir } from './layout'

// n: per-host terminal number, stable for the pane's lifetime (absent = 1). name: user-chosen, overrides the shell title.
// range: a stats pane's time range. An overview pane shows every host; its hostId is 0. path: an edit pane's file.
export type Pane = {
  key: string
  type: 'term' | 'files' | 'stats' | 'overview' | 'edit'
  hostId: number
  sessionId?: string
  cwd?: string
  n?: number
  name?: string
  range?: '1h' | '24h' | '7d' | '30d'
  path?: string
  sort?: 'name' | 'size' | 'mtime'
  desc?: boolean
  hideDot?: boolean
  sudo?: boolean // files and edit panes: as root, through sudo
  link?: string // a files pane following this terminal pane's folder
}
export type Space = { key: string; name?: string; layout: Node; focus: string; zoom?: boolean; preset?: Preset }
// A saved layout: a workspace's arrangement and what each pane opens, reopened in one go.
export type Template = Omit<Space, 'name' | 'focus'> & {
  name: string
  focus?: string // absent on older layouts
  panes: Record<string, Omit<Pane, 'key' | 'sessionId' | 'n'>>
}

export type DragItem =
  | { kind: 'pane'; key: string }
  | { kind: 'space'; key: string }
  | { kind: 'host'; id: number; type?: Pane['type'] } // a new pane on the host: a terminal unless type says
  | { kind: 'session'; id: string; hostId: number }
export type Zone = Dir | 'center'

// quick: hosts opened with Quick connect, kept out of the host list and forgotten once unused (forgetUnused).
export const ws = $state({ panes: [] as Pane[], spaces: [] as Space[], active: '', templates: [] as Template[], quick: [] as number[] })

// Width / height of the pane area, for splitting along a pane's longer side. Kept current by Workspace.svelte.
export const view = { aspect: 1.6 }

export const paneOf = (key: string) => ws.panes.find((p) => p.key === key)
export const spaceOf = (pane: string) => ws.spaces.find((s) => leaves(s.layout).includes(pane))
export const paneLabel = (p: Pane) =>
  p.type === 'overview' ? 'All hosts' : p.type === 'edit' ? p.path!.split('/').pop()! : (p.n ?? 1) > 1 ? `${hostName(p.hostId)} (${p.n})` : hostName(p.hostId)
export const paneName = (p: Pane) => p.name || paneLabel(p)
export function spaceName(s: Space) {
  const p = paneOf(s.focus)
  return s.name || (p ? paneName(p) : '')
}

export function focusPane(key: string) {
  const s = spaceOf(key)
  if (!s) return
  s.focus = key
  ws.active = s.key
}

export function newPane(type: Pane['type'], hostId: number, extra: Partial<Pane> = {}): string {
  const key = uid()
  let n: number | undefined
  if (type === 'term') {
    const used = new Set(ws.panes.filter((p) => p.type === 'term' && p.hostId === hostId).map((p) => p.n ?? 1))
    for (n = 1; used.has(n); n++);
  }
  const pane = { key, type, hostId, n, ...extra }
  ws.panes.push(pane)
  desktop?.panes.set(key, presentation(pane))
  return key
}

function addSpace(layout: Node, extra: Partial<Space> = {}, at = ws.spaces.length): string {
  const key = uid()
  const space = { key, name: extra.name, preset: extra.preset, layout, focus: extra.focus ?? leaves(layout)[0], zoom: extra.zoom }
  ws.spaces.splice(at, 0, space)
  desktop?.spaces.set(key, navigation(space))
  return key
}

// Opens a new pane in a workspace of its own and shows it.
export function open(type: Pane['type'], hostId: number, extra: Partial<Pane> = {}) {
  ws.active = addSpace({ tab: newPane(type, hostId, extra) })
}

// Takes a pane out of its workspace, dropping the workspace once empty. The pane itself stays.
function take(key: string) {
  const s = spaceOf(key)
  if (!s) return
  const layout = remove(s.layout, key)
  if (layout) {
    // The saved desktop focus moves the way the desktop's own would.
    const nav = desktop?.spaces.get(s.key)
    if (s.focus === key || nav?.focus === key) {
      const next = (['left', 'up', 'right', 'down'] as Dir[]).map((d) => neighbor(s.layout, key, d)).find(Boolean) ?? leaves(layout)[0]
      if (s.focus === key) s.focus = next
      if (nav?.focus === key) nav.focus = next
    }
    s.layout = layout
    if (leaves(layout).length < 2) s.zoom = false
    return
  }
  const i = ws.spaces.indexOf(s)
  ws.spaces.splice(i, 1)
  desktop?.spaces.delete(s.key)
  const after = (ws.spaces[i] ?? ws.spaces[i - 1])?.key ?? ''
  if (ws.active === s.key) ws.active = after
  if (desktop?.active === s.key) desktop.active = after
}

// Puts `node` next to pane `at` of workspace s (along its longer side by default), focuses it and shows s.
function place(s: Space, at: string, node: Node, dir?: Split['dir'], before = false) {
  if (!dir) {
    const r = rects(s.layout).leaves.find((l) => l.tab === at)
    dir = !r || r.w * view.aspect >= r.h ? 'row' : 'col'
  }
  s.layout = split(s.layout, at, node, dir, before)
  s.focus = leaves(node)[0]
  s.zoom = false
  ws.active = s.key
}

// Opens a new pane next to pane `at`, on its host or on extra.hostId (needed next to the overview, which has none).
export function splitPane(at: string, dir?: Split['dir'], type: Pane['type'] = 'term', extra: Partial<Pane> = {}) {
  const s = spaceOf(at)
  const p = paneOf(at)
  const hostId = extra.hostId ?? p?.hostId
  if (!s || !p || (type !== 'overview' && !ui.hosts.some((h) => h.id === hostId))) return
  if (type === 'term' && hostId === p.hostId && !extra.cwd) {
    const cwd = termStatus[at]?.cwd ?? p.cwd
    if (cwd) extra = { ...extra, cwd }
  }
  const key = newPane(type, hostId!, extra)
  place(s, at, { tab: key }, dir)
  return key
}

// Opens `path` (absolute) of pane `from`'s host in an editor pane next to `from`, or focuses the one already open on that file.
// An editor opened from a root Files pane edits as root too.
export function editFile(from: string, path: string) {
  const f = paneOf(from)
  const sudo = !!f?.sudo
  const sameFile = (x: Pane) => x.type === 'edit' && x.hostId === f?.hostId && x.path === path
  // A terminal link can return to a file already elevated in the editor. Files keeps its explicit privilege.
  const p = ws.panes.find((x) => sameFile(x) && !!x.sudo === sudo)
    ?? (viewport.mobile && f?.type === 'term' && path.startsWith('/') ? ws.panes.find(sameFile) : undefined)
  const s = p && spaceOf(p.key)
  if (!p || !s) return splitPane(from, undefined, 'edit', { path, sudo: sudo || undefined })
  focusPane(p.key)
  return p.key
}

// Editor panes with unsaved changes (kept by Editor.svelte): closing one asks first, leaving the page warns.
export const dirty = new SvelteSet<string>()
addEventListener('beforeunload', (e) => dirty.size && e.preventDefault())

export async function discard(keys: string[]) {
  const d = keys.filter((k) => dirty.has(k)).map((k) => paneOf(k)!.path!)
  return !d.length || askOk('Discard unsaved changes?', d.length > 1 ? 'These files have unsaved changes:' : `${d[0]} has unsaved changes.`, 'Discard', true, d.length > 1 ? d : undefined)
}

const recent: string[] = []

export function detachPane(key: string) {
  const p = paneOf(key)
  if (!p) return
  if (p.sessionId) {
    recent.push(p.sessionId)
    if (recent.length > 50) recent.shift()
  }
  delete termStatus[key]
  desktop?.panes.delete(key)
  take(key)
  ws.panes = ws.panes.filter((x) => x.key !== key)
  release(p.hostId)
}

// Quick-connect hosts left without panes in this window, forgotten once their sessions are gone too. Only this
// window's own closes count: another window's workspaces can be stale (no live sync) and miss the host's panes.
const unused = new Set<number>()
export const release = (hostId: number) => ws.quick.includes(hostId) && unused.add(hostId)

export async function forgetUnused() {
  for (const id of unused) {
    if (!ws.quick.includes(id) || ws.panes.some((p) => p.hostId === id)) {
      unused.delete(id)
      continue
    }
    if (ui.sessions.some((s) => s.hostId === id)) continue
    unused.delete(id)
    try {
      await api('DELETE', `/api/hosts/${id}`)
      ui.hosts = ui.hosts.filter((h) => h.id !== id)
      ws.quick = ws.quick.filter((x) => x !== id)
      pruneTemplates()
    } catch (e) {
      fail(e)
    }
  }
}

export function reopen() {
  while (recent.length) {
    const id = recent.pop()
    const session = ui.sessions.find((s) => s.id === id)
    if (session && !ws.panes.some((p) => p.sessionId === id)) return open('term', session.hostId, { sessionId: id })
  }
  toast('No recently detached terminals')
}

export async function endSession(id: string) {
  try {
    await api('DELETE', `/api/sessions/${id}`)
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 404)) throw e
  }
  ui.sessions = ui.sessions.filter((s) => s.id !== id)
}

async function closePanes(keys: string[]) {
  if (!(await discard(keys))) return
  const terminals = keys.map(paneOf).filter((p): p is Pane => !!p?.sessionId)
  const sessions = terminals.map((p) => p.sessionId!)
  if (sessions.length) {
    const plain = terminals.some((p) => (termStatus[p.key]?.kind ?? ui.sessions.find((s) => s.id === p.sessionId)?.kind) === 'plain')
    const result = await ask({
      title: sessions.length === 1 ? 'Close terminal?' : `Close ${sessions.length} terminals?`,
      message: 'Detach to keep working later from Detached sessions.' +
        (plain ? ' Plain shells expire 30 minutes after the last window detaches.' : '') +
        ' Ending a session stops the shell and its jobs for everyone.',
      list: terminals.map((p) => paneLabel(p)),
      buttons: [{ label: 'Cancel', value: '' }, { label: sessions.length === 1 ? 'End session' : 'End sessions', value: 'end', danger: true }, { label: 'Detach', value: 'detach', primary: true }],
    })
    if (!result) return
    if (result.button === 'end') {
      try {
        await Promise.all(sessions.map(endSession))
      } catch (e) {
        return fail(e)
      }
    }
  }
  for (const key of keys) detachPane(key)
  forgetUnused()
}

export const closePane = (key: string) => closePanes([key])
export const closeSpace = (s: Space) => closePanes(leaves(s.layout))

// Moves a pane into a new workspace right after its own; the view stays where it is.
export function breakOut(key: string) {
  const s = spaceOf(key)
  if (!s || leaves(s.layout).length < 2) return
  take(key)
  addSpace({ tab: key }, {}, ws.spaces.indexOf(s) + 1)
}

// Moves a pane into another workspace, next to that workspace's focused pane.
export function moveTo(key: string, target: string) {
  const t = ws.spaces.find((s) => s.key === target)
  if (!t || spaceOf(key) === t) return
  take(key)
  place(t, t.focus, { tab: key })
}

// Swaps two panes, also across workspaces; focus follows the moved pane a.
export function swapPanes(a: string, b: string) {
  const sa = spaceOf(a)
  const sb = spaceOf(b)
  if (!sa || !sb || a === b) return
  if (sa === sb) sa.layout = swap(sa.layout, a, b)
  else {
    sa.layout = replace(sa.layout, a, { tab: b })
    if (sa.focus === a) sa.focus = b
    sb.layout = replace(sb.layout, b, { tab: a })
  }
  sb.focus = a
  ws.active = sb.key
}

export function applyPreset(p: Preset, s: Space) {
  const tabs = leaves(s.layout)
  if (p === 'main') tabs.sort((a, b) => +(b === s.focus) - +(a === s.focus)) // the focused pane becomes the main one
  s.layout = arrange(tabs, p)
  s.preset = p
  s.zoom = false
}

export const cyclePreset = (s: Space) => applyPreset(presets[(presets.indexOf(s.preset!) + 1) % presets.length], s)

// --- drag and drop ---

export const canDrop = (item: DragItem, target: string) =>
  item.kind === 'pane' ? item.key !== target : item.kind !== 'space' || spaceOf(target)?.key !== item.key

// What a dragged item puts into a layout: an existing pane (taken from its workspace), a whole workspace (taken
// off the tab bar), or a new pane.
function materialize(item: DragItem): Node {
  if (item.kind === 'pane') {
    take(item.key)
    return { tab: item.key }
  }
  if (item.kind === 'space') {
    desktop?.spaces.delete(item.key)
    return ws.spaces.splice(ws.spaces.findIndex((s) => s.key === item.key), 1)[0].layout
  }
  if (item.kind === 'host') return { tab: newPane(item.type ?? 'term', item.id) }
  return { tab: newPane('term', item.hostId, { sessionId: item.id }) }
}

// Drops on a pane: an edge splits it; the center swaps panes, or for anything else takes the pane's place while the
// pane moves to a workspace of its own.
export function drop(item: DragItem, target: string, zone: Zone) {
  const s = spaceOf(target)
  if (!s || !canDrop(item, target)) return
  if (item.kind === 'pane' && zone === 'center') return swapPanes(item.key, target)
  const node = materialize(item)
  if (zone !== 'center') return place(s, target, node, zone === 'left' || zone === 'right' ? 'row' : 'col', zone === 'left' || zone === 'up')
  s.layout = replace(s.layout, target, node)
  s.focus = leaves(node)[0]
  s.zoom = false
  addSpace({ tab: target }, {}, ws.spaces.indexOf(s) + 1)
  ws.active = s.key
}

// Drops on a workspace tab: a workspace moves next to it; anything else joins it.
export function dropOnTab(item: DragItem, key: string, after: boolean) {
  const t = ws.spaces.find((s) => s.key === key)
  if (!t || (item.kind === 'space' && item.key === key) || (item.kind === 'pane' && spaceOf(item.key) === t)) return
  if (item.kind !== 'space') return place(t, t.focus, materialize(item))
  const [s] = ws.spaces.splice(ws.spaces.findIndex((x) => x.key === item.key), 1)
  ws.spaces.splice(ws.spaces.indexOf(t) + +after, 0, s)
}

// Drops on the empty end of the tab bar: a new workspace (a dragged workspace just moves to the end).
export function dropOnStrip(item: DragItem) {
  if (item.kind !== 'space') return void (ws.active = addSpace(materialize(item)))
  const [s] = ws.spaces.splice(ws.spaces.findIndex((x) => x.key === item.key), 1)
  ws.spaces.push(s)
}

// --- saved layouts ---

export function saveTemplate(s: Space, name: string) {
  const panes: Template['panes'] = {}
  for (const k of leaves(s.layout)) {
    const { key, sessionId, n, ...spec } = paneOf(k)!
    spec.cwd = termStatus[k]?.cwd ?? spec.cwd
    panes[k] = spec
  }
  const t = { ...s, key: uid(), name, layout: $state.snapshot(s.layout), panes }
  ws.templates = [...ws.templates.filter((x) => x.name !== name), t]
}

// A deleted host leaves a gap in mixed layouts; remove layouts with no panes left.
export function pruneTemplates() {
  let changed = false
  for (const t of ws.templates) {
    for (const [k, p] of Object.entries(t.panes)) {
      if (p.type === 'overview' || ui.hosts.some((h) => h.id === p.hostId)) continue
      delete t.panes[k]
      changed = true
    }
  }
  if (changed) {
    ws.templates = ws.templates.filter((t) => {
      const layout = prune(t.layout, new Set(Object.keys(t.panes)))
      if (!layout) return false
      t.layout = layout
      return true
    })
  }
  return changed
}

// Opens a saved layout as a new workspace with new sessions; panes on deleted hosts are left out.
export function openTemplate(t: Template) {
  let layout: Node | null = t.layout
  const keys = new Map<string, string>()
  for (const k of leaves(t.layout)) {
    const spec = t.panes[k]
    if (!layout) break
    if (!spec || (spec.type !== 'overview' && !ui.hosts.some((h) => h.id === spec.hostId))) {
      layout = remove(layout, k)
      continue
    }
    const key = newPane(spec.type, spec.hostId, spec)
    keys.set(k, key)
    layout = replace(layout, k, { tab: key })
  }
  if (!layout) return fail(new Error(`The hosts of "${t.name}" no longer exist`))
  // A Files pane can precede its terminal. Never follow a pane outside this copy of the layout.
  for (const key of keys.values()) {
    const p = paneOf(key)!
    if (p.link) p.link = keys.get(p.link)
  }
  const focus = keys.get(t.focus ?? '') ?? leaves(layout)[0]
  ws.active = addSpace(layout, { name: t.name, focus, zoom: t.zoom && keys.size > 1, preset: t.preset })
}

// --- persistence ---

// ws drives the live UI. Keep desktop navigation out of mobile edits, including flush and pagehide.
const navigation = ({ focus, zoom }: Space) => ({ focus, zoom })
const presentation = ({ cwd, sort, desc, hideDot, range }: Pane) => ({ cwd, sort, desc, hideDot, range })
type Desktop = {
  active: string
  spaces: Map<string, Pick<Space, 'focus' | 'zoom'>>
  panes: Map<string, Pick<Pane, 'cwd' | 'sort' | 'desc' | 'hideDot' | 'range'>>
}
function rememberDesktop(): Desktop {
  return {
    active: ws.active,
    spaces: new Map(ws.spaces.map((s) => [s.key, navigation(s)])),
    panes: new Map(ws.panes.map((p) => [p.key, presentation(p)])),
  }
}
let desktop: Desktop | undefined
// A phone's own navigation (workspace, focused panes), kept in this browser.
const NAV = 'jd.handheldNav'

// A desktop window can enter the phone layout temporarily. Restore its selection before resuming saves.
function useLocalNavigation(local: boolean) {
  if (local) {
    desktop ??= rememberDesktop()
  } else if (desktop) {
    const state = shared()
    ws.active = state.active
    for (const [i, s] of ws.spaces.entries()) Object.assign(s, navigation(state.spaces[i]))
    for (const p of ws.panes) {
      if (p.type === 'files' || p.type === 'stats') Object.assign(p, desktop.panes.get(p.key))
    }
    desktop = undefined
  }
}

function shared() {
  const saved = desktop
  if (!saved) return ws
  const spaces = ws.spaces.map(({ key, name, preset, layout }) => {
    const nav = saved.spaces.get(key)!
    const keys = leaves(layout)
    const focus = keys.includes(nav.focus) ? nav.focus : keys[0]
    return { key, name, preset, layout, focus, zoom: nav.zoom && keys.length > 1 }
  })
  const active = spaces.some((s) => s.key === saved.active) ? saved.active : spaces[0]?.key ?? ''
  const panes = ws.panes.map((p) => p.type === 'files' || p.type === 'stats' ? { ...p, ...saved.panes.get(p.key) } : p)
  return { panes, spaces, active, templates: ws.templates, quick: ws.quick }
}

const persistence = workspaceSave(shared)
export const flushWorkspace = persistence.flush

// Before workspaces, this browser kept {tabs, layout, focus, zoom} (or older {tabs, active, right}) in localStorage.
function fromLocal() {
  try {
    const o = JSON.parse(localStorage.getItem('jd.tabs') || '{}')
    const layout: Node | null =
      o.layout ?? (o.active ? (o.right ? { dir: 'row', kids: [{ tab: o.active }, { tab: o.right }], sizes: [0.5, 0.5] } : { tab: o.active }) : null)
    return { panes: o.tabs ?? [], spaces: layout ? [{ key: uid(), layout, focus: o.focus, zoom: o.zoom }] : [] }
  } catch {
    return {}
  }
}

// Loads the saved workspaces, keeping only panes whose host and session still exist. Call after ui.hosts and
// ui.sessions are fresh.
export async function load() {
  let st = await persistence.load()
  if (!st.spaces) st = fromLocal()
  const panes = (st.panes ?? []).filter(
    (p) => p.type === 'overview' || (ui.hosts.some((h) => h.id === p.hostId) && (p.type !== 'term' || ui.sessions.some((s) => s.id === p.sessionId))),
  )
  const keep = new Set(panes.map((p) => p.key))
  const spaces: Space[] = []
  for (const s of st.spaces ?? []) {
    const layout = prune(s.layout, keep)
    if (!layout) continue
    const ls = leaves(layout)
    spaces.push({ key: s.key, name: s.name, preset: s.preset, layout, focus: ls.includes(s.focus) ? s.focus : ls[0], zoom: !!s.zoom && ls.length > 1 })
  }
  // A pane in no workspace (a save cut short) gets one of its own.
  for (const p of panes) if (!spaces.some((s) => leaves(s.layout).includes(p.key))) spaces.push({ key: uid(), layout: { tab: p.key }, focus: p.key })
  ws.panes = panes
  ws.spaces = spaces
  ws.templates = st.templates ?? []
  ws.quick = (st.quick ?? []).filter((id) => ui.hosts.some((h) => h.id === id))
  ws.active = spaces.some((s) => s.key === st.active) ? st.active! : (spaces[0]?.key ?? '')
  desktop = viewport.handheld ? rememberDesktop() : undefined
  // A reload on a phone comes back to the phone's own place, not the desktop's.
  if (desktop) {
    let nav: { active?: string; focus?: Record<string, string> } = {}
    try {
      nav = JSON.parse(localStorage.getItem(NAV) || '{}')
    } catch {}
    for (const s of ws.spaces) {
      const f = nav.focus?.[s.key]
      if (f && leaves(s.layout).includes(f)) s.focus = f
    }
    if (ws.spaces.some((s) => s.key === nav.active)) ws.active = nav.active!
  }
  persistence.ready(pruneTemplates())
}

// On a phone, Back walks back through the panes shown (and a Files pane's folders). A place is a history entry.
type Place = { pane: string; cwd?: string }
let shown: Place | undefined
trackPlaces((state) => {
  const place = state as Place | null
  const p = place?.pane ? paneOf(place.pane) : undefined
  if (!p || !spaceOf(p.key)) return history.back() // closed since: the place before it
  focusPane(p.key)
  if (place!.cwd && p.type === 'files') p.cwd = place!.cwd
})

$effect.root(() => {
  $effect(() => {
    if (ui.view !== 'main' || !viewport.handheld) return
    const s = ws.spaces.find((x) => x.key === ws.active)
    const p = s && paneOf(s.focus)
    const place: Place = { pane: p?.key ?? '', cwd: p?.type === 'files' ? p.cwd : undefined }
    untrack(() => {
      // Replaced, not added: the first place, a Files pane learning its folder, and a move away from a closed pane.
      const replace = !shown || (shown.pane === place.pane && !shown.cwd) || !paneOf(shown.pane)
      shown = place
      visit(place, replace)
    })
  })
  $effect(() => {
    if (ui.view !== 'main' || !viewport.handheld || !ws.spaces.length) return
    localStorage.setItem(NAV, JSON.stringify({ active: ws.active, focus: Object.fromEntries(ws.spaces.map((s) => [s.key, s.focus])) }))
  })
  $effect(() => {
    if (ui.view !== 'main') return
    const local = viewport.handheld
    untrack(() => useLocalNavigation(local))
    persistence.changed(JSON.stringify(shared()))
  })
})
