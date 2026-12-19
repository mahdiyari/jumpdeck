<script lang="ts" module>
  // What Cut / Copy put aside, for a paste in any Files pane, also one on another host.
  const clip = $state({ hostId: 0, root: false, paths: [] as string[], move: false })
  // A drag of rows, seen by every Files pane: target is the data-drop key under the pointer.
  const dnd = $state({ on: false, owner: '', hostId: 0, root: false, paths: [] as string[], label: '', x: 0, y: 0, target: '', copy: false })
  const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })
</script>

<script lang="ts">
  import { onMount, untrack, tick } from 'svelte'
  import { SvelteSet } from 'svelte/reactivity'
  import { api, fail, toast, askOk, askText, dropped, asUploads, uploadLabel, uploadInto, hostName, fsChanged, touched, dirOf, termStatus, type UploadItem } from './state.svelte'
  import { editFile, paneOf, spaceOf, type Pane } from './workspace.svelte'
  import { leaves } from './layout'
  import { fmtBytes, copyText } from './util'
  import Icon from './Icon.svelte'
  import Menu, { type MenuItem } from './Menu.svelte'
  import Modal from './Modal.svelte'

  type Entry = { name: string; size: number; mode: string; perm: string; isDir: boolean; isLink: boolean; target?: string; mtime: number; owner: string; group: string }
  type Task = { id: number; label: string; frac?: number; cancel?: () => void }

  let { pane = $bindable(), visible = true, onterminal }: { pane: Pane; visible?: boolean; onterminal: (cwd: string) => void } = $props()

  const base = $derived(`/api/hosts/${pane.hostId}/${pane.sudo ? 'rootfs' : 'fs'}`)
  const dateFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'short', timeStyle: 'short' })

  let path = $state('')
  let input = $state('')
  let entries = $state<Entry[]>([])
  let loading = $state(false)
  let err = $state('')
  const selected = new SvelteSet<string>()
  let cursor = $state('') // the row the keyboard is on
  let anchor = '' // where a Shift range starts
  let dragging = $state(false)
  let dropRow = $state('') // a folder row under a drag of files from the computer
  let tasks = $state<Task[]>([])
  let menu = $state<{ x: number; y: number; items: MenuItem[] } | null>(null)
  let chmodFor = $state<{ entries: Entry[]; mode: number } | null>(null)
  let picker: HTMLInputElement
  let grid: HTMLTableElement
  let taskId = 0
  let typed = ''
  let typedAt = 0

  const abs = (name: string) => (path.endsWith('/') ? path : path + '/') + name
  const parent = () => dirOf(path)
  const crumbs = $derived.by(() => {
    const out = [{ name: '/', path: '/' }]
    for (const s of path.split('/').filter(Boolean)) out.push({ name: s, path: (out.length > 1 ? out[out.length - 1].path : '') + '/' + s })
    return out
  })
  // shortcut: every row renders; virtualize if folders of 10k+ entries feel slow.
  const shown = $derived.by(() => {
    const list = pane.hideDot ? entries.filter((e) => !e.name.startsWith('.')) : entries
    const by = pane.sort ?? 'name'
    const dir = pane.desc ? -1 : 1
    const key = (a: Entry, b: Entry) => (by === 'size' ? a.size - b.size : by === 'mtime' ? a.mtime - b.mtime : 0)
    return list.toSorted((a, b) => (a.isDir !== b.isDir ? (a.isDir ? -1 : 1) : (key(a, b) || collator.compare(a.name, b.name)) * dir))
  })
  const chosen = $derived(shown.filter((e) => selected.has(e.name)))
  const hiddenCount = $derived(entries.length - shown.length)
  const cut = $derived(clip.move && clip.hostId === pane.hostId ? new Set(clip.paths) : new Set<string>())

  function toggleRoot() {
    pane.sudo = !pane.sudo || undefined
    load(path)
  }

  // Following a terminal: its cd's move this pane along. Offered for a terminal of this host in the same workspace.
  const linked = $derived(pane.link && paneOf(pane.link)?.type === 'term' ? pane.link : '')
  const linkable = $derived.by(() => {
    const s = spaceOf(pane.key)
    return s ? leaves(s.layout).find((k) => paneOf(k)?.type === 'term' && paneOf(k)?.hostId === pane.hostId) : undefined
  })
  $effect(() => {
    const cwd = linked && termStatus[linked]?.cwd
    if (cwd) untrack(() => cwd !== path && load(cwd))
  })

  async function load(p: string) {
    loading = true
    err = ''
    try {
      const r = await api<{ path: string; entries: Entry[] }>('GET', `${base}?path=${encodeURIComponent(p)}`)
      if (r.path !== path) {
        selected.clear()
        cursor = anchor = ''
        grid?.parentElement?.scrollTo(0, 0)
      }
      path = input = pane.cwd = r.path
      entries = r.entries
      const names = new Set(r.entries.map((e) => e.name))
      for (const n of selected) if (!names.has(n)) selected.delete(n)
    } catch (e) {
      err = (e as Error).message
      input = path
    } finally {
      loading = false
    }
  }
  onMount(() => void load(pane.cwd ?? ''))

  $effect(() => {
    void fsChanged.n
    untrack(() => fsChanged.hostId === pane.hostId && fsChanged.dirs.includes(path) && load(path))
  })
  // Things change on the host behind our back: a pane coming into view shows it as it is now.
  $effect(() => {
    if (visible) untrack(() => path && load(path))
  })

  // The entries an action works on: the clicked row with the rest of the selection when it is part of it.
  const targets = (e?: Entry) => (e && !selected.has(e.name) ? [e] : chosen.length ? chosen : e ? [e] : [])

  async function act(label: string, dirs: string[], fn: () => Promise<unknown>) {
    const t = { id: ++taskId, label }
    tasks.push(t)
    try {
      await fn()
    } catch (e) {
      fail(e)
    } finally {
      tasks = tasks.filter((x) => x.id !== t.id)
      touched(pane.hostId, dirs)
    }
  }

  function pick(name: string) {
    selected.clear()
    selected.add(name)
    cursor = anchor = name
    tick().then(() => grid?.querySelector('tr[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' }))
  }

  function open(e: Entry) {
    if (e.isDir) load(abs(e.name))
    else editFile(pane.key, abs(e.name))
  }

  // A dialog opened from the menu can't hand focus back (the menu is gone by then): the list takes it.
  const refocus = <T,>(v: T) => (grid?.focus(), v)

  async function mkdir() {
    const n = refocus(await askText('New folder', '', 'Create'))
    if (!n) return
    await act('Creating folder', [path], () => api('POST', `${base}/mkdir`, { path: abs(n) }))
    pick(n)
  }

  async function newFile() {
    const n = await askText('New file', '', 'Create and edit')
    if (!n) return
    if (n.includes('/') || n === '.' || n === '..') return fail(new Error('Enter a file name, not a path'))
    const file = abs(n)
    await act('Creating file', [path], async () => {
      await api('POST', `${base}/file`, { path: file })
      editFile(pane.key, file)
      pick(n)
    })
  }

  async function rename(e: Entry) {
    const dot = e.isDir ? -1 : e.name.lastIndexOf('.')
    const n = refocus(await askText(`Rename "${e.name}"`, e.name, 'Rename', [0, dot > 0 ? dot : e.name.length]))
    if (!n || n === e.name) return
    await act('Renaming', [path], () => api('POST', `${base}/rename`, { from: abs(e.name), to: n.startsWith('/') ? n : abs(n) }))
    if (!n.includes('/')) pick(n)
  }

  async function del(list: Entry[]) {
    if (!list.length) return
    const dirs = list.some((e) => e.isDir && !e.isLink)
    const ok = refocus(
      await askOk(
        list.length === 1 ? `Delete "${list[0].name}"?` : `Delete ${list.length} items?`,
        (dirs ? 'Folders go with everything in them. ' : '') + 'This cannot be undone.',
        'Delete',
        true,
        list.length > 1 ? list.map((e) => e.name + (e.isDir ? '/' : '')) : undefined,
      ),
    )
    if (ok) act(`Deleting ${list.length === 1 ? list[0].name : `${list.length} items`}`, [path], () => api('POST', `${base}/delete`, { paths: list.map((e) => abs(e.name)) }))
  }

  function download(list: Entry[]) {
    if (!list.length) return
    const a = document.createElement('a')
    a.href = `${base}/download?${list.map((e) => `path=${encodeURIComponent(abs(e.name))}`).join('&')}`
    a.download = ''
    a.click()
  }

  function toClip(list: Entry[], move: boolean) {
    if (!list.length) return
    clip.hostId = pane.hostId
    clip.root = !!pane.sudo
    clip.paths = list.map((e) => abs(e.name))
    clip.move = move
    toast(`${move ? 'Cut' : 'Copied'} ${list.length === 1 ? list[0].name : `${list.length} items`}: paste in any Files pane`)
  }

  async function paste(dir = path) {
    if (clip.paths.length && (await transfer(clip.hostId, clip.root, [...clip.paths], clip.move, pane.hostId, !!pane.sudo, dir)) && clip.move) clip.paths = []
  }

  // Copies or moves paths of one host (as root or not) into dir of another (or the same); true when it worked.
  async function transfer(from: number, fromRoot: boolean, paths: string[], move: boolean, to: number, toRoot: boolean, dir: string) {
    const what = paths.length === 1 ? paths[0].split('/').pop() : `${paths.length} items`
    const ctl = new AbortController()
    const t = $state<Task>({ id: ++taskId, label: `${move ? 'Moving' : 'Copying'} ${what}${from === to ? '' : ` from ${hostName(from)}`}`, cancel: () => ctl.abort() })
    tasks.push(t)
    try {
      const url = `/api/hosts/${to}/${toRoot ? 'rootfs' : 'fs'}/paste?path=${encodeURIComponent(dir)}`
      await api('POST', url, { from, fromRoot, paths, move }, (step) => (t.label = step), ctl.signal)
      return true
    } catch (e) {
      // what was copied before the cancel stays, as in other file managers
      if ((e as Error).name !== 'AbortError') fail(e)
      return false
    } finally {
      tasks = tasks.filter((x) => x.id !== t.id)
      touched(to, [dir])
      if (move) {
        await tick() // let destination panes observe the change before publishing the source folders
        touched(from, [...new Set(paths.map(dirOf))])
      }
    }
  }

  // Dragging rows (mouse or pen) onto a folder row, a crumb or any Files pane: a move within one host, a copy to
  // another host (or between root and not), or with Ctrl / Alt held.
  const dropKey = (dir: string) => `${pane.hostId}|${pane.sudo ? 1 : 0}|${dir}`
  let press: { x: number; y: number; e: Entry } | null = null
  let swallowClick = false

  function rowDown(e: Entry, ev: PointerEvent) {
    if (ev.button !== 0 || ev.pointerType === 'touch' || ev.shiftKey || ev.ctrlKey || ev.metaKey) return
    press = { x: ev.clientX, y: ev.clientY, e }
    addEventListener('pointermove', dragMove)
    addEventListener('pointerup', dragEnd)
    addEventListener('keydown', dragKey, true)
  }

  function dragMove(ev: PointerEvent) {
    if (!press) return
    if (!dnd.on) {
      if (Math.hypot(ev.clientX - press.x, ev.clientY - press.y) < 6) return
      if (!selected.has(press.e.name)) pick(press.e.name)
      const list = targets(press.e)
      Object.assign(dnd, { on: true, owner: pane.key, hostId: pane.hostId, root: !!pane.sudo, paths: list.map((x) => abs(x.name)), label: list.length === 1 ? list[0].name : `${list.length} items` })
      document.documentElement.classList.add('jd-dragging')
    }
    dnd.x = ev.clientX
    dnd.y = ev.clientY
    dnd.target = document.elementFromPoint(ev.clientX, ev.clientY)?.closest<HTMLElement>('[data-drop]')?.dataset.drop ?? ''
    dnd.copy = ev.ctrlKey || ev.altKey || (!!dnd.target && !dnd.target.startsWith(`${dnd.hostId}|${dnd.root ? 1 : 0}|`))
  }

  function dragStop() {
    removeEventListener('pointermove', dragMove)
    removeEventListener('pointerup', dragEnd)
    removeEventListener('keydown', dragKey, true)
    document.documentElement.classList.remove('jd-dragging')
    press = null
    dnd.on = false
    dnd.target = ''
  }

  function dragEnd() {
    const { on, target, paths, hostId, root, copy } = dnd
    dragStop()
    if (!on) return
    swallowClick = true // the click that ends a drag is not a selection
    setTimeout(() => (swallowClick = false))
    if (!target) return
    const [h, r] = target.split('|', 2)
    const dir = target.slice(h.length + r.length + 2)
    const same = +h === hostId && (r === '1') === root
    if (same && paths.some((p) => dir === p || dir.startsWith(p + '/'))) return // onto itself
    if (same && !copy && paths.every((p) => dirOf(p) === dir)) return // already there
    transfer(hostId, root, paths, !copy, +h, r === '1', dir)
  }

  function dragKey(ev: KeyboardEvent) {
    if (ev.key !== 'Escape') return
    ev.preventDefault()
    ev.stopPropagation()
    dragStop()
  }

  async function send(items: UploadItem[], dir = path) {
    if (!items.length) return
    const ctl = new AbortController()
    const t = $state<Task>({ id: ++taskId, label: `Uploading ${uploadLabel(items)}`, frac: 0, cancel: () => ctl.abort() })
    tasks.push(t)
    try {
      await uploadInto(base, dir, items, (f) => (t.frac = f), ctl.signal, dir === path ? entries.map((e) => e.name) : undefined)
    } catch (e) {
      if ((e as Error).name !== 'AbortError') fail(e)
    } finally {
      tasks = tasks.filter((x) => x.id !== t.id)
      touched(pane.hostId, [dir])
    }
  }

  function chmod(list: Entry[]) {
    if (list.length) chmodFor = { entries: list, mode: parseInt(list[0].mode, 8) }
  }

  function applyChmod() {
    const c = chmodFor!
    const mode = c.mode.toString(8)
    act('Changing permissions', [path], () => Promise.all(c.entries.map((e) => api('POST', `${base}/chmod`, { path: abs(e.name), mode }))))
  }

  function rowMenu(e: Entry, x: number, y: number) {
    if (!selected.has(e.name)) pick(e.name)
    cursor = e.name
    const list = targets(e)
    const one = list.length === 1
    const items: MenuItem[] = [
      { label: e.isDir ? 'Open' : 'Edit', icon: e.isDir ? 'folder' : 'pencil', hint: 'Enter', disabled: !one, run: () => open(e) },
    ]
    if (e.isDir) items.push({ label: 'Open terminal here', icon: 'terminal', disabled: !one, run: () => onterminal(abs(e.name)) })
    items.push(
      { label: one ? 'Download' : `Download ${list.length} as zip`, icon: 'download', run: () => download(list) },
      '-',
      { label: 'Cut', icon: 'scissors', hint: 'Ctrl+X', run: () => toClip(list, true) },
      { label: 'Copy', icon: 'copy', hint: 'Ctrl+C', run: () => toClip(list, false) },
    )
    if (e.isDir && one) items.push({ label: 'Paste into folder', icon: 'clipboard-paste', disabled: !clip.paths.length, run: () => paste(abs(e.name)) })
    items.push(
      '-',
      { label: 'Rename…', icon: 'pencil', hint: 'F2', disabled: !one, run: () => rename(e) },
      { label: 'Permissions…', icon: 'lock', run: () => chmod(list) },
      { label: one ? 'Copy path' : 'Copy paths', icon: 'copy', run: () => copyText(list.map((x) => abs(x.name)).join('\n')) },
      '-',
      { label: one ? 'Delete…' : `Delete ${list.length} items…`, icon: 'trash-2', hint: 'Del', run: () => del(list) },
    )
    menu = { x, y, items }
  }

  function bgMenu(x: number, y: number) {
    menu = {
      x,
      y,
      items: [
        { label: 'New folder…', icon: 'folder-plus', run: mkdir },
        { label: 'New file…', icon: 'file-plus', run: newFile },
        { label: 'Upload…', icon: 'upload', run: () => picker.click() },
        { label: 'Paste', icon: 'clipboard-paste', hint: 'Ctrl+V', disabled: !clip.paths.length, run: () => paste() },
        '-',
        { label: 'Open terminal here', icon: 'terminal', run: () => onterminal(path) },
        { label: 'Copy path', icon: 'copy', run: () => copyText(path) },
        { label: 'Show hidden files', checked: !pane.hideDot, run: () => (pane.hideDot = !pane.hideDot) },
        { label: 'Refresh', icon: 'refresh-cw', run: () => load(path) },
      ],
    }
  }

  function click(e: Entry, ev: MouseEvent) {
    if (swallowClick) return
    grid.focus()
    if (ev.shiftKey && anchor) {
      const [a, b] = [shown.findIndex((x) => x.name === anchor), shown.findIndex((x) => x.name === e.name)].sort((x, y) => x - y)
      if (!(ev.ctrlKey || ev.metaKey)) selected.clear()
      for (const x of shown.slice(a, b + 1)) selected.add(x.name)
      cursor = e.name
    } else if (ev.ctrlKey || ev.metaKey) {
      if (selected.has(e.name)) selected.delete(e.name)
      else selected.add(e.name)
      cursor = anchor = e.name
    } else pick(e.name)
  }

  function move(i: number, ev: KeyboardEvent) {
    const e = shown[Math.max(0, Math.min(shown.length - 1, i))]
    if (!e) return
    if (ev.shiftKey) {
      anchor ||= cursor || e.name
      const [a, b] = [shown.findIndex((x) => x.name === anchor), shown.indexOf(e)].sort((x, y) => x - y)
      selected.clear()
      for (const x of shown.slice(a, b + 1)) selected.add(x.name)
      cursor = e.name
    } else if (ev.ctrlKey || ev.metaKey) cursor = e.name
    else pick(e.name)
    tick().then(() => grid.querySelector(`#${CSS.escape(rowId(e.name))}`)?.scrollIntoView({ block: 'nearest' }))
  }

  function keydown(ev: KeyboardEvent) {
    const i = shown.findIndex((x) => x.name === cursor)
    const cur = shown[i]
    const mod = ev.ctrlKey || ev.metaKey
    const k = ev.key
    let handled = true
    if (k === 'ArrowDown') move(i + 1, ev)
    else if (k === 'ArrowUp' && ev.altKey) load(parent())
    else if (k === 'ArrowUp') move(i < 0 ? 0 : i - 1, ev)
    else if (k === 'Home') move(0, ev)
    else if (k === 'End') move(shown.length - 1, ev)
    else if (k === 'PageDown') move(i + 15, ev)
    else if (k === 'PageUp') move(i - 15, ev)
    else if (k === 'Enter' && cur) open(cur)
    else if (k === 'Backspace') load(parent())
    else if (k === 'Delete') del(targets(cur))
    else if (k === 'F2' && cur) rename(cur)
    else if (k === ' ' && cur && mod) selected.has(cur.name) ? selected.delete(cur.name) : selected.add(cur.name)
    else if (k === 'Escape') selected.clear()
    else if (mod && k === 'a') shown.forEach((x) => selected.add(x.name))
    else if (mod && k === 'c') toClip(targets(cur), false)
    else if (mod && k === 'x') toClip(targets(cur), true)
    else if (mod && k === 'v') paste()
    else if (k === 'ContextMenu' || (k === 'F10' && ev.shiftKey)) {
      const r = (cur && grid.querySelector(`#${CSS.escape(rowId(cur.name))}`))?.getBoundingClientRect() ?? grid.getBoundingClientRect()
      cur ? rowMenu(cur, r.left + 24, r.bottom) : bgMenu(r.left + 24, r.top + 24)
    } else if (k.length === 1 && !mod && !ev.altKey) {
      // Type-ahead: jump to the first name starting with what was typed in quick succession.
      typed = (performance.now() - typedAt < 800 ? typed : '') + k.toLowerCase()
      typedAt = performance.now()
      const j = shown.findIndex((x) => x.name.toLowerCase().startsWith(typed))
      if (j >= 0) move(j, new KeyboardEvent('keydown'))
    } else handled = false
    if (handled) ev.preventDefault()
  }

  const rowId = (name: string) => `${pane.key}-r-${name}`
  const hasFiles = (e: DragEvent) => !!e.dataTransfer?.types.includes('Files')

  function dragover(e: DragEvent) {
    if (!hasFiles(e)) return
    e.preventDefault()
    dragging = true
  }

  function drop(e: DragEvent, dir = path) {
    e.preventDefault()
    e.stopPropagation()
    dragging = false
    dropRow = ''
    if (e.dataTransfer) dropped(e.dataTransfer).then((items) => send(items, dir), fail)
  }

  function sortBy(k: 'name' | 'size' | 'mtime') {
    if ((pane.sort ?? 'name') === k) pane.desc = !pane.desc
    else {
      pane.sort = k
      pane.desc = k !== 'name' // biggest and newest first
    }
  }
  const ariaSort = (k: string) => ((pane.sort ?? 'name') === k ? (pane.desc ? 'descending' : 'ascending') : undefined)

  const bit = (b: number) => !!(chmodFor && chmodFor.mode & b)
  const flip = (b: number) => chmodFor && (chmodFor.mode ^= b)
</script>

<div class="files">
  <div class="toolbar" class:root={pane.sudo}>
    <button class="icon" title="Parent folder (Backspace)" aria-label="Parent folder" disabled={path === '/'} onclick={() => load(parent())}><Icon name="arrow-up" /></button>
    <button class="icon" title="Refresh" aria-label="Refresh" onclick={() => load(path)}><Icon name="refresh-cw" /></button>
    {#if pane.sudo}<span class="root-badge" title="Working as root, through sudo">root</span>{/if}
    <nav class="crumbs" aria-label="Path">
      {#each crumbs as c, i (c.path)}
        {#if i > 1}<span class="muted">/</span>{/if}
        <button class="link" class:drop-on={dnd.on && dnd.target === dropKey(c.path)} data-drop={dropKey(c.path)} onclick={() => load(c.path)} ondragover={dragover} ondrop={(e) => drop(e, c.path)}>{c.name}</button>
      {/each}
    </nav>
    <form class="path-form" onsubmit={(e) => (e.preventDefault(), load(input))}>
      <input bind:value={input} aria-label="Path" spellcheck="false" />
    </form>
    <button class="icon" title="New folder" aria-label="New folder" onclick={mkdir}><Icon name="folder-plus" /></button>
    <button class="icon" title="New file" aria-label="New file" onclick={newFile}><Icon name="file-plus" /></button>
    <button class="icon" title="Upload files" aria-label="Upload files" onclick={() => picker.click()}><Icon name="upload" /></button>
    <button class="icon" title="Paste (Ctrl+V)" aria-label="Paste" disabled={!clip.paths.length} onclick={() => paste()}><Icon name="clipboard-paste" /></button>
    <button class="icon" title="Open terminal here" aria-label="Open terminal here" onclick={() => onterminal(path)}><Icon name="terminal" /></button>
    {#if linked || linkable}
      <button
        class="icon"
        class:on={!!linked}
        title={linked ? 'Following the terminal: click to stop' : 'Follow the terminal: go where it cds'}
        aria-label="Follow the terminal"
        aria-pressed={!!linked}
        onclick={() => (pane.link = linked ? undefined : linkable)}><Icon name="link" /></button
      >
    {/if}
    <button class="icon" class:on={pane.sudo} title={pane.sudo ? 'Working as root (sudo): click to go back to your user' : 'Work as root, through sudo'} aria-label="Work as root" aria-pressed={!!pane.sudo} onclick={toggleRoot}><Icon name="shield" /></button>
    <button class="icon" class:on={!pane.hideDot} title="Show hidden files" aria-label="Show hidden files" aria-pressed={!pane.hideDot} onclick={() => (pane.hideDot = !pane.hideDot)}><Icon name="eye" /></button>
    <input type="file" multiple hidden bind:this={picker} onchange={() => (send(asUploads(picker.files ?? [])), (picker.value = ''))} />
  </div>

  {#if tasks.length}
    <div class="tasks" role="status">
      {#each tasks as t (t.id)}
        <div class="task">
          <span class="label">{t.frac === 1 ? 'Finishing…' : t.label}</span>
          {#if t.frac !== undefined}<progress value={t.frac} max="1"></progress><span class="pct">{Math.round(t.frac * 100)}%</span>{:else}<progress></progress>{/if}
          {#if t.cancel}<button class="icon" title="Cancel" aria-label="Cancel {t.label}" onclick={t.cancel}><Icon name="x" size={14} /></button>{/if}
        </div>
      {/each}
    </div>
  {/if}
  {#if err}<p class="error pad" role="alert">{err}</p>{/if}

  <!-- svelte-ignore a11y_no_static_element_interactions, a11y_click_events_have_key_events (keys live on the grid: Escape clears) -->
  <div
    class="listing"
    class:dragging={dragging || (dnd.on && dnd.target === dropKey(path))}
    data-drop={dropKey(path)}
    class:loading
    ondragover={dragover}
    ondragleave={(e) => !e.currentTarget.contains(e.relatedTarget as Node) && (dragging = false)}
    ondrop={(e) => drop(e)}
    oncontextmenu={(e) => (e.preventDefault(), bgMenu(e.clientX, e.clientY))}
    onclick={(e) => e.target === e.currentTarget && selected.clear()}
  >
    <table
      bind:this={grid}
      role="grid"
      aria-label="Files in {path}"
      aria-multiselectable="true"
      aria-activedescendant={cursor ? rowId(cursor) : undefined}
      tabindex="0"
      onkeydown={keydown}
    >
      <thead>
        <tr>
          <th aria-sort={ariaSort('name')}><button class="sort" onclick={() => sortBy('name')}>Name</button></th>
          <th class="num" aria-sort={ariaSort('size')}><button class="sort" onclick={() => sortBy('size')}>Size</button></th>
          <th class="perm">Permissions</th>
          <th class="owner">Owner</th>
          <th aria-sort={ariaSort('mtime')}><button class="sort" onclick={() => sortBy('mtime')}>Modified</button></th>
          <th><span class="sr">Actions</span></th>
        </tr>
      </thead>
      <tbody>
        {#each shown as e (e.name)}
          <tr
            id={rowId(e.name)}
            aria-selected={selected.has(e.name)}
            class:cursor={cursor === e.name}
            class:cut={cut.has(abs(e.name))}
            class:drop={dropRow === e.name || (dnd.on && e.isDir && dnd.target === dropKey(abs(e.name)))}
            data-drop={e.isDir ? dropKey(abs(e.name)) : undefined}
            onpointerdown={(ev) => rowDown(e, ev)}
            onclick={(ev) => click(e, ev)}
            ondblclick={() => open(e)}
            oncontextmenu={(ev) => (ev.preventDefault(), ev.stopPropagation(), rowMenu(e, ev.clientX, ev.clientY))}
            ondragover={e.isDir ? (ev) => hasFiles(ev) && (ev.preventDefault(), (dragging = true), (dropRow = e.name)) : undefined}
            ondragleave={e.isDir ? () => dropRow === e.name && (dropRow = '') : undefined}
            ondrop={e.isDir ? (ev) => drop(ev, abs(e.name)) : undefined}
          >
            <td class="name" class:dir={e.isDir} title={e.isLink ? `${e.name} → ${e.target ?? '?'}` : e.name}>
              <div><Icon name={e.isDir ? 'folder' : 'file'} size={14} /><span class="n">{e.name}</span>{#if e.isLink}<span class="muted link-to">→ {e.target}</span>{/if}</div>
            </td>
            <td class="num">{e.isDir ? '' : fmtBytes(e.size)}</td>
            <td class="mono perm" title={e.mode}>{e.perm}</td>
            <td class="owner" title="owner {e.owner}, group {e.group}">{e.owner === e.group ? e.owner : `${e.owner}:${e.group}`}</td>
            <td>{dateFmt.format(e.mtime * 1000)}</td>
            <td class="row-actions">
              <button
                class="icon"
                tabindex="-1"
                title="Actions"
                aria-label="Actions for {e.name}"
                onclick={(ev) => {
                  ev.stopPropagation()
                  const r = ev.currentTarget.getBoundingClientRect()
                  rowMenu(e, r.left, r.bottom)
                }}><Icon name="ellipsis" size={14} /></button
              >
            </td>
          </tr>
        {:else}
          {#if !loading && !err}<tr><td colspan="6" class="muted">{hiddenCount ? `Only hidden files here (${hiddenCount}).` : 'Empty folder. Drop files here to upload.'}</td></tr>{/if}
        {/each}
      </tbody>
    </table>
  </div>

  <footer class="status muted">
    <span>{shown.length} {shown.length === 1 ? 'item' : 'items'}{hiddenCount ? `, ${hiddenCount} hidden` : ''}</span>
    {#if chosen.length}
      <span>· {chosen.length} selected{#if chosen.some((e) => !e.isDir)}, {fmtBytes(chosen.reduce((s, e) => s + (e.isDir ? 0 : e.size), 0))}{/if}</span>
    {/if}
    {#if clip.paths.length}
      <span class="clip">· {clip.paths.length} {clip.move ? 'cut' : 'copied'}{clip.hostId === pane.hostId ? '' : ` on ${hostName(clip.hostId)}`}</span>
    {/if}
  </footer>
</div>

{#if dnd.on && dnd.owner === pane.key}
  <div class="drag-ghost" style:left="{dnd.x + 14}px" style:top="{dnd.y + 10}px">
    <Icon name={dnd.copy ? 'copy' : 'scissors'} size={14} />{dnd.copy ? 'Copy' : 'Move'} {dnd.label}
  </div>
{/if}

{#if menu}
  <Menu x={menu.x} y={menu.y} items={menu.items} label="File actions" onclose={() => (menu = null)} />
{/if}

{#if chmodFor}
  <Modal title={chmodFor.entries.length === 1 ? `Permissions of "${chmodFor.entries[0].name}"` : `Permissions of ${chmodFor.entries.length} items`} onclose={() => ((chmodFor = null), grid.focus())}>
    {#if chmodFor.entries.length === 1}<p class="muted">Owner {chmodFor.entries[0].owner}, group {chmodFor.entries[0].group}</p>{/if}
    <table class="perms">
      <thead><tr><th></th><th>Read</th><th>Write</th><th>Execute</th></tr></thead>
      <tbody>
        {#each [['Owner', 6], ['Group', 3], ['Others', 0]] as [who, sh] (who)}
          <tr>
            <th scope="row">{who}</th>
            {#each [4, 2, 1] as b (b)}
              <td><input type="checkbox" aria-label="{who} {b === 4 ? 'read' : b === 2 ? 'write' : 'execute'}" checked={bit(b << +sh)} onchange={() => flip(b << +sh)} /></td>
            {/each}
          </tr>
        {/each}
      </tbody>
    </table>
    <label class="octal">
      Octal
      <input
        class="mono"
        value={chmodFor.mode.toString(8).padStart(3, '0')}
        maxlength="4"
        spellcheck="false"
        oninput={(e) => /^[0-7]{1,4}$/.test(e.currentTarget.value) && chmodFor && (chmodFor.mode = parseInt(e.currentTarget.value, 8))}
      />
    </label>
    <form method="dialog" class="row end">
      <button>Cancel</button>
      <button class="primary" onclick={applyChmod}>Apply</button>
    </form>
  </Modal>
{/if}

<style>
  .toolbar .icon.on { color: var(--accent); }
  .toolbar.root { border-bottom-color: var(--warn); }
  .toolbar.root .icon.on :global(.i-shield) { color: var(--warn); }
  .tasks { display: flex; flex-direction: column; gap: 2px; padding: 4px 12px; border-bottom: 1px solid var(--line); }
  .task { display: flex; gap: 8px; align-items: center; min-width: 0; }
  .task .label { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; flex: 0 1 auto; }
  .task progress { flex: 1; max-width: 240px; min-width: 60px; }
  .task .pct { font-variant-numeric: tabular-nums; }
  table[role='grid'] { outline: none; user-select: none; }
  th button.sort { background: none; border: 0; padding: 0; color: inherit; font: inherit; }
  th[aria-sort] button.sort::after { content: ' ▴'; }
  th[aria-sort='descending'] button.sort::after { content: ' ▾'; }
  tbody tr { cursor: default; }
  tbody tr:hover { background: var(--bg2); }
  tr[aria-selected='true'] { background: color-mix(in srgb, var(--accent) 18%, transparent); }
  tr[aria-selected='true']:hover { background: color-mix(in srgb, var(--accent) 24%, transparent); }
  table[role='grid']:focus-visible tr.cursor { outline: 1px solid var(--accent); outline-offset: -1px; }
  tr.cut { opacity: 0.5; }
  tr.drop { outline: 2px solid var(--accent); outline-offset: -2px; }
  .crumbs .drop-on { outline: 2px solid var(--accent); border-radius: 3px; }
  .drag-ghost {
    position: fixed;
    z-index: 1000;
    pointer-events: none;
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 3px 8px;
    border: 1px solid var(--line);
    border-radius: 4px;
    background: var(--bg2);
    box-shadow: 0 4px 12px var(--shadow);
    white-space: nowrap;
  }
  /* the name column takes the spare width and truncates; the others fit their content */
  td.name { width: 100%; max-width: 0; }
  td.name > div { display: flex; align-items: center; gap: 6px; }
  td.name .n { min-width: 0; overflow: hidden; text-overflow: ellipsis; }
  td.name.dir .n { color: var(--accent); }
  td.name :global(.i-file) { color: var(--muted); }
  .link-to { min-width: 0; overflow: hidden; text-overflow: ellipsis; font-size: 12px; }
  .row-actions .icon { padding: 0 4px; }
  .status { display: flex; gap: 6px; padding: 2px 10px; border-top: 1px solid var(--line); font-size: 12px; background: var(--bg2); white-space: nowrap; overflow: hidden; }
  .perms { width: auto; margin-bottom: 8px; }
  .perms td, .perms th { text-align: center; border: 0; position: static; background: none; }
  .perms th[scope='row'] { text-align: left; }
  .octal { display: flex; gap: 8px; align-items: center; margin-bottom: 8px; }
  .octal input { width: 6ch; }
  .owner { color: var(--muted); }
  @container (max-width: 640px) {
    .owner { display: none; }
  }
  @container (max-width: 520px) {
    .perm { display: none; }
  }
</style>
