<script lang="ts" module>
  // Terminals holding a WebGL context, least recently shown first. Browsers cap live contexts (Chrome ~16) and drop
  // the oldest past that, so hidden terminals give theirs up once more are needed, not on hiding: dropping one makes
  // xterm redraw the screen as DOM, slow for a busy full-screen app like btop, and showing it again rebuilds it.
  const GL_MAX = 12
  const glLive: { shown: boolean; off: () => void }[] = []
</script>

<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import { Terminal, type IMarker } from '@xterm/xterm'
  import { FitAddon } from '@xterm/addon-fit'
  import { WebglAddon } from '@xterm/addon-webgl'
  import { SearchAddon } from '@xterm/addon-search'
  import { WebLinksAddon } from '@xterm/addon-web-links'
  import { UnicodeGraphemesAddon } from '@xterm/addon-unicode-graphemes'
  import { ClipboardAddon } from '@xterm/addon-clipboard'
  import { ImageAddon } from '@xterm/addon-image'
  import type { LigaturesAddon } from '@xterm/addon-ligatures'
  import '@xterm/xterm/css/xterm.css'
  import { api, upload, dropped, uploadLabel, fail, toast, hostName, ui, termStatus, prefs, termTheme, defaultPrefs, type Session } from './state.svelte'
  import Icon from './Icon.svelte'
  import { closePane, type Pane } from './workspace.svelte'
  import { chime, copyText, fontStack, NERD_SYMBOLS } from './util'
  import { Predictor, type Screen } from './term/predict'
  import { terms } from './term/registry'

  // sync: typed input also goes to the peers (the pane keys of the workspace, this one included).
  let {
    pane = $bindable(),
    visible,
    focused,
    sync,
    peers,
  }: { pane: Pane; visible: boolean; focused: boolean; sync: boolean; peers: string[] } = $props()

  const HIGH = 512 * 1024
  const LOW = 128 * 1024
  const LONG = 10000 // ms; finishing commands at least this long are reported
  const enc = new TextEncoder()
  // Replies the terminal generates (device/cursor reports, OSC/DCS answers, focus and mouse events): not typed input.
  const report = /^\x1b(\[[<M]|\[[IO]$|\[[\d;?>=]*\$?[Rcnty]$|[P\]_])/

  let el: HTMLDivElement
  let searchInput = $state<HTMLInputElement>()
  let searching = $state(false)
  let query = $state('')
  let notice = $state<null | { msg: string; action: string; run: () => void }>(null)
  let uploading = $state('')
  let ctrl = $state(false)
  let alt = $state(false)
  const theme = $derived(termTheme())

  let term: Terminal
  let fit: FitAddon
  let search: SearchAddon
  let lig: LigaturesAddon | undefined
  let gl: WebglAddon | undefined
  const glSlot = { shown: false, off: glOff }
  let ws: WebSocket | null = null
  let disposed = false
  let ended = false
  let born = -Infinity // when this pane started its shell; reattached shells count as old
  let attempts = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let gen = 0
  let pending = 0
  let paused = false
  let held: Uint8Array[] | null = null // output received before 'replayed'
  let rtt = 0 // smoothed ping round trip, ms
  let tmux = false // tmux-backed, as reported when this pane created the session

  const pred = new Predictor()
  let overlay: HTMLDivElement
  let predTimer: ReturnType<typeof setTimeout> | undefined

  let prompts: IMarker[] = []
  let cmdStart = 0
  let cmdTitle = ''

  const send = (m: object) => ws?.readyState === WebSocket.OPEN && ws.send(JSON.stringify(m))
  const sendBytes = (b: Uint8Array<ArrayBuffer>) => ws?.readyState === WebSocket.OPEN && ws.send(b)

  function st() {
    termStatus[pane.key] ??= {}
    return termStatus[pane.key]
  }

  function seen() {
    const s = termStatus[pane.key]
    if (s) delete s.activity, delete s.bell, delete s.done
  }

  function fitNow() {
    if (el.clientWidth && el.clientHeight) fit.fit()
  }

  async function start() {
    notice = null
    ended = false
    if (!pane.sessionId) {
      fitNow()
      // Setup steps as dim lines; the shell's screen (RIS + replay) replaces them, a failure leaves them in view.
      let logged = false
      const log = (line: string) => (term.write(`${logged ? '\r\n' : ''}${line}`), (logged = true))
      try {
        const body = { hostId: pane.hostId, cols: term.cols, rows: term.rows, ...(pane.cwd ? { cwd: pane.cwd } : {}) }
        const s = await api<Session>('POST', '/api/sessions', body, (step, ms) => log(`\x1b[2m${(ms / 1000).toFixed(1).padStart(5)}s  ${step}…\x1b[0m`))
        pane.sessionId = s.id
        born = performance.now()
        tmux = s.kind === 'tmux'
      } catch (e) {
        if (disposed) return
        if (logged) log(`\x1b[31m       ✗  ${(e as Error).message}\x1b[0m`)
        notice = { msg: (e as Error).message, action: 'Retry', run: start }
        return
      }
    }
    connect()
  }

  function restart() {
    pane.sessionId = undefined
    start()
  }

  function output(d: Uint8Array, g: number) {
    pending += d.length
    if (!paused && pending > HIGH) {
      paused = true
      send({ type: 'pause' })
    }
    term.write(d, () => {
      if (g !== gen) return
      pending -= d.length
      if (paused && pending < LOW) {
        paused = false
        send({ type: 'resume' })
      }
    })
  }

  function connect() {
    if (disposed) return
    clearTimeout(timer)
    const old = ws
    ws = null
    old?.close()
    const g = ++gen
    pending = 0
    paused = false
    held = []
    fitNow()
    const sock = (ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws/sessions/${pane.sessionId}?cols=${term.cols}&rows=${term.rows}`))
    sock.binaryType = 'arraybuffer'
    sock.onopen = () => {
      attempts = 0
      notice = null
      // The URL carries the size from before the WebGL renderer fitted the terminal; a resize while connecting was dropped.
      send({ type: 'resize', cols: term.cols, rows: term.rows })
    }
    sock.onmessage = (e) => {
      if (typeof e.data === 'string') {
        const m = JSON.parse(e.data)
        if (m.type === 'replayed' && held) {
          // RIS + history in one write: the old screen stays until the new one is fully parsed, no half-drawn frame.
          const buf = new Uint8Array(held.reduce((n, d) => n + d.length, 2))
          buf.set([0x1b, 0x63])
          held.reduce((o, d) => (buf.set(d, o), o + d.length), 2)
          held = null
          pred.reset()
          prompts = []
          cmdStart = 0
          output(buf, g)
        } else if (m.type === 'pong') {
          const s = performance.now() - m.t
          rtt = rtt ? rtt * 0.8 + s * 0.2 : s
        } else if (m.type === 'exit') {
          ended = true
          // Exit or Ctrl+D means done: the pane goes. A shell that died at once (broken rc file, no login shell) or by a
          // signal (crash, OOM, kill: 128+n; -1 unknown) keeps its pane, so the reason stays readable.
          if (m.code >= 0 && m.code < 128 && performance.now() - born > 3000) return void closePane(pane.key)
          term.write(`\r\n\x1b[2m[session ended${m.code ? `, exit code ${m.code}` : ''}]\x1b[0m\r\n`)
          notice = { msg: 'Session ended', action: 'Restart', run: restart }
        }
        return
      }
      const d = new Uint8Array(e.data)
      if (held) return void held.push(d)
      if (!visible && !termStatus[pane.key]?.activity) st().activity = true
      output(d, g)
    }
    sock.onclose = (e) => {
      if (sock !== ws || disposed || ended) return
      ws = null
      if (e.code === 4404) notice = { msg: 'Session no longer exists', action: 'New session', run: restart }
      else if (e.code === 4000) notice = { msg: 'Attached in another window', action: 'Take over', run: connect }
      else {
        const delay = Math.min(10000, 1000 * 2 ** attempts++)
        notice = { msg: `${(e.code === 4502 && e.reason) || 'Disconnected'}, reconnecting in ${delay / 1000}s`, action: 'Reconnect now', run: connect }
        timer = setTimeout(connect, delay)
      }
    }
  }

  // Typed input (keys, pastes, key row): applies the key row's one-shot modifiers, predicts, broadcasts.
  function input(d: string) {
    const typed = !report.test(d)
    if (typed) {
      if (ctrl && d.length === 1) {
        const c = d.toUpperCase().charCodeAt(0)
        if (c >= 63 && c < 96) d = String.fromCharCode(c === 63 ? 127 : c - 64)
      }
      if (alt) d = '\x1b' + d
      ctrl = alt = false
      if (prefs.predictiveEcho === 'on' || (prefs.predictiveEcho === 'auto' && rtt > 30)) pred.input(d, screen(), performance.now())
      else pred.reset()
      drawPred()
    }
    const b = enc.encode(d)
    sendBytes(b)
    if (typed && sync) for (const k of peers) if (k !== pane.key) terms.get(k)?.(b)
  }

  function glOn() {
    glSlot.shown = true
    const i = glLive.indexOf(glSlot)
    if (i >= 0) glLive.splice(i, 1)
    glLive.push(glSlot)
    if (!gl) {
      try {
        const addon = (gl = new WebglAddon())
        addon.onContextLoss(() => (gl === addon ? glOff() : addon.dispose()))
        term.loadAddon(addon)
      } catch {
        glOff()
      }
    }
    for (const o of glLive.filter((o) => !o.shown)) {
      if (glLive.length <= GL_MAX) break
      o.off()
    }
  }

  function glOff() {
    gl?.dispose()
    gl = undefined
    const i = glLive.indexOf(glSlot)
    if (i >= 0) glLive.splice(i, 1)
  }

  function screen(): Screen {
    const b = term.buffer.active
    return { x: b.cursorX, y: b.baseY + b.cursorY, cols: term.cols, alt: b.type === 'alternate', cell: (x, y) => b.getLine(y)?.getCell(x)?.getChars() || ' ' }
  }

  function drawPred() {
    clearTimeout(predTimer)
    const b = term.buffer.active
    const scr = overlay.parentElement!
    const w = scr.clientWidth / term.cols
    const h = scr.clientHeight / term.rows
    overlay.replaceChildren(
      ...(pred.confirmed && b.viewportY === b.baseY ? pred.preds : []).map((p) => {
        const s = document.createElement('span')
        s.textContent = p.ch
        s.style.cssText = `left:${p.x * w}px;top:${(p.y - b.viewportY) * h}px;width:${w}px;height:${h}px;line-height:${h}px`
        return s
      }),
    )
    // Re-judge while predictions are pending so unconfirmed ones expire even without output.
    if (pred.preds.length) predTimer = setTimeout(judge, 200)
  }

  function judge() {
    pred.update(screen(), performance.now(), 1000 + 2 * rtt)
    drawPred()
  }

  // Asks before a paste that would run lines immediately (no bracketed paste mode).
  function pasteOk(text: string) {
    if (!prefs.confirmMultilinePaste || term.modes.bracketedPasteMode || !/[\r\n]/.test(text)) return true
    const lines = text.replace(/[\r\n]+$/, '').split(/\r\n|\r|\n/)
    const preview = lines.slice(0, 5).map((l) => (l.length > 80 ? l.slice(0, 80) + '…' : l))
    const ok = confirm(`Paste ${lines.length} line${lines.length > 1 ? 's' : ''}? They run immediately.\n\n${preview.join('\n')}${lines.length > 5 ? '\n…' : ''}`)
    term.focus()
    return ok
  }

  function finished(code: number) {
    const dur = cmdStart && performance.now() - cmdStart
    const mark = prompts.at(-1)
    if (cmdStart && code && mark && !mark.isDisposed) term.registerDecoration({ marker: mark, width: 1 })?.onRender((e) => e.classList.add('cmd-fail'))
    cmdStart = 0
    if (dur < LONG || (visible && !document.hidden)) return
    const ok = code === 0
    st().done = { ok }
    if (prefs.notifySound) chime(ok)
    if (prefs.notifyLongCommands && document.hidden && window.Notification?.permission === 'granted') {
      const n = new Notification(hostName(pane.hostId), { body: `${cmdTitle || st().title || 'Command'}: ${ok ? 'done' : `exit ${code}`}` })
      n.onclick = () => {
        window.focus()
        n.close()
      }
    }
  }

  // Scrolls to the previous (-1) or next (1) shell prompt.
  function jump(dir: number) {
    const y = term.buffer.active.viewportY
    const lines = prompts.filter((m) => !m.isDisposed).map((m) => m.line)
    const t = dir < 0 ? lines.findLast((l) => l < y) : lines.find((l) => l > y)
    if (t !== undefined) term.scrollToLine(t)
    else if (dir > 0) term.scrollToBottom()
  }

  const opts = () => ({
    fontFamily: fontStack(prefs.fontFamily),
    fontSize: prefs.fontSize,
    theme,
    cursorStyle: prefs.cursorStyle,
    cursorBlink: prefs.cursorBlink,
    scrollback: prefs.scrollback,
  })

  onMount(() => {
    term = new Terminal({ allowProposedApi: true, ...opts() })
    fit = new FitAddon()
    search = new SearchAddon()
    term.loadAddon(fit)
    term.loadAddon(search)
    term.loadAddon(new WebLinksAddon())
    term.loadAddon(new UnicodeGraphemesAddon())
    // OSC 52 may set the local clipboard but never read it: reads answer ''.
    term.loadAddon(new ClipboardAddon(undefined, { readText: () => '', writeText: (_, t) => void (t && copyText(t)) }))
    term.loadAddon(new ImageAddon())
    // tmux 3.5a crashes on sixel once DA1 advertises it (the image addon adds "4"): tmux sessions get a reply
    // without it, so tmux draws placeholders instead. Registered after the addon, so it runs first.
    term.parser.registerCsiHandler({ final: 'c' }, (params) => {
      if (params[0] || !(tmux || ui.sessions.some((s) => s.id === pane.sessionId && s.kind === 'tmux'))) return false
      term.input('\x1b[?62;9;22c', false)
      return true
    })
    term.open(el)
    // The icon font downloads on the first icon drawn, which was cached with a fallback glyph: redraw once it's in.
    const onFonts = (e: FontFaceSetLoadEvent) => {
      if (!e.fontfaces.some((f) => f.family.replace(/"/g, '') === NERD_SYMBOLS)) return
      gl?.clearTextureAtlas()
      term.refresh(0, term.rows - 1)
    }
    document.fonts.addEventListener('loadingdone', onFonts)
    overlay = document.createElement('div')
    overlay.className = 'pred'
    term.element!.querySelector('.xterm-screen')!.append(overlay)

    term.parser.registerOscHandler(7, (d) => {
      try {
        const u = new URL(d)
        if (u.protocol === 'file:') st().cwd = decodeURIComponent(u.pathname)
      } catch {}
      return true
    })
    term.parser.registerOscHandler(133, (d) => {
      const [k, code] = d.split(';')
      if (k === 'A') prompts = [...prompts.filter((m) => !m.isDisposed), term.registerMarker(0)]
      else if (k === 'C') (cmdStart = performance.now()), (cmdTitle = '')
      else if (k === 'D') finished(Number(code) || 0)
      return true
    })
    term.onTitleChange((t) => {
      st().title = t
      if (cmdStart && !cmdTitle) cmdTitle = t
    })
    term.onBell(() => {
      if (!visible) st().bell = true
    })

    term.onData(input)
    term.onBinary((d) => sendBytes(Uint8Array.from(d, (c) => c.charCodeAt(0))))
    term.onResize(({ cols, rows }) => {
      send({ type: 'resize', cols, rows })
      pred.reset()
      drawPred()
    })
    term.onWriteParsed(() => pred.preds.length && judge())
    term.onScroll(drawPred)
    term.attachCustomKeyEventHandler((e) => {
      if (e.type !== 'keydown' || !e.ctrlKey || e.altKey || e.metaKey) return true
      const zoom = ({ '=': 1, '+': 1, '-': -1, '0': 0 } as Record<string, number>)[e.key]
      if (zoom !== undefined) {
        e.preventDefault()
        prefs.fontSize = zoom ? Math.min(32, Math.max(8, prefs.fontSize + zoom)) : defaultPrefs.fontSize
        return false
      }
      if (!e.shiftKey) return true
      if (e.code === 'KeyC') {
        e.preventDefault()
        copyText(term.getSelection())
        return false
      }
      // Skip xterm and let the browser fire its native paste event, which xterm handles.
      if (e.code === 'KeyV') return false
      if (e.code === 'KeyF') {
        e.preventDefault()
        searching = true
        return false
      }
      if (e.code === 'ArrowUp' || e.code === 'ArrowDown') {
        e.preventDefault()
        jump(e.code === 'ArrowUp' ? -1 : 1)
        return false
      }
      return true
    })

    // Capture phase: runs before xterm's own paste handler on its textarea.
    el.addEventListener(
      'paste',
      (e) => {
        if (pasteOk(e.clipboardData?.getData('text/plain') ?? '')) return
        e.preventDefault()
        e.stopPropagation()
      },
      true,
    )
    el.addEventListener('contextmenu', (e) => {
      if (!prefs.rightClickPaste || !navigator.clipboard?.readText) return
      e.preventDefault()
      navigator.clipboard.readText().then((t) => t && pasteOk(t) && term.paste(t), fail)
    })
    // After xterm's document-level mouseup has finished the selection.
    el.addEventListener('mouseup', () =>
      setTimeout(() => {
        if (!prefs.copyOnSelect || !term.hasSelection()) return
        copyText(term.getSelection())
        term.focus()
      }),
    )
    const onVisibility = () => !document.hidden && visible && seen()
    document.addEventListener('visibilitychange', onVisibility)

    terms.set(pane.key, sendBytes)
    const ro = new ResizeObserver(fitNow)
    ro.observe(el)
    const ping = setInterval(() => send({ type: 'ping', t: performance.now() }), 5000)
    start()

    return () => {
      disposed = true
      clearTimeout(timer)
      clearTimeout(predTimer)
      clearInterval(ping)
      document.removeEventListener('visibilitychange', onVisibility)
      document.fonts.removeEventListener('loadingdone', onFonts)
      terms.delete(pane.key)
      ro.disconnect()
      ws?.close()
      glOff()
      term.dispose()
    }
  })

  $effect(() => {
    Object.assign(term.options, opts())
    overlay.style.font = `${prefs.fontSize}px ${fontStack(prefs.fontFamily)}`
    if (!prefs.ligatures && lig) lig.dispose(), (lig = undefined)
    // Loaded on demand: the addon is large and off by default.
    else if (prefs.ligatures && !lig)
      import('@xterm/addon-ligatures')
        .then((m) => !disposed && prefs.ligatures && !lig && term.loadAddon((lig = new m.LigaturesAddon())))
        .catch(() => (lig = undefined))
    fitNow()
    pred.reset()
    drawPred()
  })

  $effect(() => {
    if (visible) {
      untrack(seen)
      untrack(glOn)
      requestAnimationFrame(fitNow)
    } else {
      glSlot.shown = false
    }
  })

  // Several terminals can be on screen; only the focused pane's takes the keyboard.
  $effect(() => {
    if (focused && visible) requestAnimationFrame(() => term.focus())
  })

  $effect(() => {
    if (searching) searchInput?.focus()
  })

  function closeSearch() {
    searching = false
    search.clearDecorations()
    term.focus()
  }

  function searchKey(e: KeyboardEvent) {
    if (e.key === 'Enter') {
      e.preventDefault()
      if (e.shiftKey) search.findPrevious(query)
      else search.findNext(query)
    } else if (e.key === 'Escape') closeSearch()
  }

  function dragover(e: DragEvent) {
    if (!e.dataTransfer?.types.includes('Files')) return
    e.preventDefault()
    e.dataTransfer.dropEffect = 'copy'
  }

  async function drop(e: DragEvent) {
    if (!e.dataTransfer?.types.includes('Files')) return
    e.preventDefault()
    const dir = termStatus[pane.key]?.cwd ?? '.'
    try {
      const items = await dropped(e.dataTransfer)
      if (!items.length) return
      const label = uploadLabel(items)
      uploading = `Uploading ${label}…`
      await upload(`/api/hosts/${pane.hostId}/fs/upload?path=${encodeURIComponent(dir)}`, items, (f) => (uploading = `Uploading ${label}… ${Math.round(f * 100)}%`))
      toast(`Uploaded ${label} to ${dir === '.' ? 'home' : dir}`)
    } catch (err) {
      fail(err)
    } finally {
      uploading = ''
    }
  }

  const keep = (e: PointerEvent) => e.preventDefault() // key row buttons must not take focus from xterm
  const arrow = (c: string) => (term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[') + c
</script>

<div class="term-wrap" class:sync style:background={theme.background} style:--pred-bg={theme.background} style:--pred-fg={theme.foreground}>
  <div class="term" bind:this={el} role="region" aria-label="Terminal, drop files to upload" ondragover={dragover} ondrop={drop}></div>
  {#if sync}<span class="badge">synced input</span>{/if}
  {#if searching}
    <div class="term-search">
      <input bind:this={searchInput} bind:value={query} onkeydown={searchKey} placeholder="Search" aria-label="Search terminal" />
      <button class="icon" aria-label="Previous match" onclick={() => search.findPrevious(query)}><Icon name="chevron-up" /></button>
      <button class="icon" aria-label="Next match" onclick={() => search.findNext(query)}><Icon name="chevron-down" /></button>
      <button class="icon" aria-label="Close search" onclick={closeSearch}><Icon name="x" /></button>
    </div>
  {/if}
  {#if notice || uploading}
    <div class="term-notice" role="status">
      {#if uploading}<span>{uploading}</span>{/if}
      {#if notice}
        {notice.msg}
        <button onclick={notice.run}>{notice.action}</button>
      {/if}
    </div>
  {/if}
  <div class="keys" role="toolbar" aria-label="Terminal keys">
    <button onpointerdown={keep} onclick={() => term.input('\x1b')}>Esc</button>
    <button onpointerdown={keep} onclick={() => term.input('\t')}>Tab</button>
    <button onpointerdown={keep} aria-pressed={ctrl} onclick={() => (ctrl = !ctrl)}>Ctrl</button>
    <button onpointerdown={keep} aria-pressed={alt} onclick={() => (alt = !alt)}>Alt</button>
    {#each [['←', 'D', 'Left'], ['↑', 'A', 'Up'], ['↓', 'B', 'Down'], ['→', 'C', 'Right']] as [label, c, name] (c)}
      <button onpointerdown={keep} aria-label={name} onclick={() => term.input(arrow(c))}>{label}</button>
    {/each}
    {#each ['|', '~', '/', '-'] as c (c)}
      <button onpointerdown={keep} onclick={() => term.input(c)}>{c}</button>
    {/each}
  </div>
</div>

<style>
  .term-wrap { flex-direction: column; }
  .term { min-height: 0; }
  .sync::after { content: ''; position: absolute; inset: 0; box-shadow: inset 0 0 0 2px var(--orange); pointer-events: none; z-index: 9; }
  .badge { position: absolute; left: 8px; bottom: 8px; z-index: 10; padding: 1px 6px; border-radius: 3px; background: var(--orange); color: var(--on-color); font-size: 11px; font-weight: 600; pointer-events: none; }
  .keys { display: none; flex: none; gap: 4px; padding: 4px; overflow-x: auto; background: var(--bg3); border-top: 1px solid var(--line); }
  @media (pointer: coarse) { .keys { display: flex; } }
  .keys button { flex: none; min-width: 38px; padding: 6px 8px; font-family: var(--mono); }
  .keys button[aria-pressed='true'] { background: var(--accent); color: var(--on-color); }
  /* xterm.css paints the viewport black, which shows as a dark fringe at fractional edges of light themes */
  .term :global(.xterm-viewport) { background-color: transparent; }
  .term :global(.pred) { position: absolute; inset: 0; z-index: 7; pointer-events: none; }
  .term :global(.pred span) { position: absolute; white-space: pre; background: var(--pred-bg); color: color-mix(in srgb, var(--pred-fg) 60%, var(--pred-bg)); text-decoration: underline; }
  .term :global(.cmd-fail) { width: 3px !important; margin-left: -5px; background: var(--bad); }
</style>
