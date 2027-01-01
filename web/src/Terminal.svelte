<script lang="ts" module>
  // Keep renderers stable: evicting on each tab switch stalls the GPU. At the limit, a terminal that comes into view
  // takes over from the one hidden longest, if that was over a minute ago.
  // WebKit can create a WebGL2 context but drop glyphs from xterm's atlas. Use its DOM renderer there.
  const webkit = /AppleWebKit\//.test(navigator.userAgent) && !/Chrome\//.test(navigator.userAgent)
  const mac = /Mac|iPhone|iPad/.test(navigator.userAgent)
  const GL_MAX = webkit ? 0 : 12
  const GL_IDLE = 60_000
  let glLive = 0
  const glHidden = new Map<() => void, number>() // hidden terminals' glOff -> since when, oldest first
</script>

<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import { Terminal } from '@xterm/xterm'
  import { FitAddon } from '@xterm/addon-fit'
  import { WebglAddon } from '@xterm/addon-webgl'
  import { wallpaper } from './wallpaper.svelte'
  import { WebLinksAddon } from '@xterm/addon-web-links'
  import { UnicodeGraphemesAddon } from '@xterm/addon-unicode-graphemes'
  import { ClipboardAddon } from '@xterm/addon-clipboard'
  import { ImageAddon } from '@xterm/addon-image'
  import type { LigaturesAddon } from '@xterm/addon-ligatures'
  import '@xterm/xterm/css/xterm.css'
  import { api, dropped, fail, toast, hostName, ui, termStatus, prefs, termTheme, askOk, type Session } from './state.svelte'
  import { viewport } from './viewport.svelte'
  import TerminalKeys from './mobile/TerminalKeys.svelte'
  import TerminalTouch from './mobile/TerminalTouch.svelte'
  import Modal from './Modal.svelte'
  import { transferState, uploadFiles } from './transfers.svelte'
  import { closePane, detachPane, endSession, paneLabel, paneOf, splitPane, type Pane } from './workspace.svelte'
  import { editAt } from './Editor.svelte'
  import Menu, { type MenuItem } from './Menu.svelte'
  import Commands from './term/Commands.svelte'
  import Find from './term/Find.svelte'
  import { hint, shortcut } from './term/shortcuts'
  import { chime, copyText, fontStack, NERD_SYMBOLS } from './util'
  import { notify } from './notify'
  import { terminalFont } from './fonts.svelte'
  import { Predictor, type Screen } from './term/predict'
  import { terms } from './term/registry'
  import { fileLinks } from './term/fileLinks'

  let {
    pane = $bindable(),
    visible,
    focused,
    peers,
    onpanes,
  }: { pane: Pane; visible: boolean; focused: boolean; peers: string[] | null; onpanes: () => void } = $props()

  const HIGH = 512 * 1024
  const LOW = 128 * 1024
  const LONG = 10000 // ms; finishing commands at least this long are reported
  const enc = new TextEncoder()
  // Replies the terminal generates (device/cursor reports, OSC/DCS answers, focus and mouse events): not typed input.
  const report = /^\x1b(\[[<M]|\[[IO]$|\[[\d;?>=]*\$?[Rcnty]$|\[\?[\d;]*S$|[P\]_])/

  let el: HTMLDivElement
  let mounted = $state(false)
  let measuring = $state(true)
  let typing = $state(false)
  let find = $state.raw<Find>()!
  let searching = $state(false)
  let commands = $state.raw<Commands>()!
  let menu = $state<{ x: number; y: number; items: MenuItem[]; label?: string } | null>(null)
  let pasteField = $state(false)
  let pasteText = $state('')
  let viewScale = $state(1) // pinch zoom of a view-only terminal, on top of fitting the writer's grid
  let fontDelta = $state(0)
  const fontSize = $derived(Math.max(8, Math.min(32, prefs.fontSize + fontDelta)))
  let notice = $state<null | { msg: string; action: string; run: () => void }>(null)
  const uploads = $derived(transferState.running.filter((t) => t.pane === pane.key))
  let keys = $state.raw<TerminalKeys>()
  let keyHeight = $state(0)
  let lastTyped = -Infinity
  const theme = $derived(termTheme())
  // Over a wallpaper .term-wrap paints the translucent background; xterm painting it too would double it.
  const xtermTheme = $derived(wallpaper.url ? { ...theme, background: `${theme.background}00` } : theme)

  let term = $state.raw<Terminal>()!
  let fit: FitAddon
  let lig: LigaturesAddon | undefined
  let gl: WebglAddon | undefined
  let glPaint: ResizeObserver | undefined
  let ws: WebSocket | null = null
  let disposed = false
  let ended = false
  let born = -Infinity // when this pane started its shell; reattached shells count as old
  let attempts = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let gen = 0
  let pending = 0
  let paused = false
  let held = $state.raw<Uint8Array[] | null>(null) // output received before 'replayed'
  let rtt = 0 // key to confirmed remote echo, including the SSH leg
  let live = false
  let viewing = $state(false)
  let showViewHint = $state(false)
  let viewHintTimer: ReturnType<typeof setTimeout> | undefined
  let pasting = false
  let selecting = false
  let busyNotice = false
  let replaying = false
  let tmux = false // tmux-backed, as reported when this pane created the session
  // Lets a reconnect replace this terminal's own attachment when its old socket died unnoticed.
  const owner = Math.random().toString(36).slice(2)
  let resume: { id: string; offset: number } | undefined // how far this terminal has its session's output
  let heard = 0 // when the socket last delivered anything
  let probing: ReturnType<typeof setTimeout> | undefined
  let ping = 0
  let checking = $state(false)
  let writer = $state(false)
  const queued: Uint8Array<ArrayBuffer>[] = []
  let queuedGroup: string[] | null = null
  let pasteMode: boolean | undefined
  let unsent = $state(0)

  const pred = new Predictor()
  let overlay: HTMLDivElement
  let predTimer: ReturnType<typeof setTimeout> | undefined

  let cmdStart = 0
  let cmdTitle = ''

  const send = (m: object) => ws?.readyState === WebSocket.OPEN && ws.send(JSON.stringify(m))
  const connected = () => live && ws?.readyState === WebSocket.OPEN
  const ready = () => !viewing && connected()
  const sendBytes = (b: Uint8Array<ArrayBuffer>) => {
    for (let i = 0; i < b.length; i += 64 * 1024) ws!.send(b.length <= 65536 ? b : b.subarray(i, i + 65536))
  }

  function hideKeyboard() {
    typing = false
    if (viewport.handheld) term.textarea!.inputMode = 'none'
    term.blur()
  }

  // Changing inputmode on an already focused field needn't bring up the OS keyboard.
  function typeHere() {
    term.blur()
    term.textarea!.inputMode = 'text'
    term.focus()
  }

  function setView(view: boolean) {
    viewing = view
    st().viewOnly = view
    term.options.disableStdin = view
    if (!view) {
      term.options.fontSize = fontSize
      term.options.letterSpacing = prefs.letterSpacing
      viewScale = 1
      clearTimeout(viewHintTimer)
      showViewHint = false
    }
    if (view && viewport.handheld && typing) hideKeyboard()
  }

  function status(connection: string, connected = false) {
    live = connected
    st().ready = connected && !viewing
    st().connection = connection
    busyNotice = false
    if (connected) writer = !viewing
    else {
      interrupt()
      keys?.reset()
      pred.reset()
      drawPred()
    }
  }

  function st() {
    termStatus[pane.key] ??= {}
    return termStatus[pane.key]
  }

  function seen() {
    const s = termStatus[pane.key]
    if (s) delete s.activity, delete s.bell, delete s.done
  }

  // xterm reflows the buffer on a width change but leaves a reader at the old physical row number.
  function resizeGrid(cols: number, rows: number) {
    const b = term.buffer.active
    if (cols === term.cols || b.type !== 'normal' || b.viewportY === b.baseY || replaying) return term.resize(cols, rows)
    let line = b.viewportY
    while (line > 0 && b.getLine(line)?.isWrapped) line--
    const offset = Math.floor((b.viewportY - line) * term.cols / cols)
    const mark = term.registerMarker(line - b.baseY - b.cursorY)
    term.resize(cols, rows)
    // xterm syncs the scrollbar's pixel range in its next render, not in resize().
    requestAnimationFrame(() => {
      if (!disposed && term.cols === cols && term.buffer.active === b) {
        term.scrollToTop()
        term.scrollToLine(mark.isDisposed ? 0 : mark.line + offset)
      }
      mark.dispose()
    })
  }

  function fitNow() {
    if (replaying || !el.clientWidth || !el.clientHeight) return
    if (!viewing) {
      const dims = fit.proposeDimensions()
      if (dims && (term.cols !== dims.cols || term.rows !== dims.rows)) resizeGrid(dims.cols, dims.rows)
      return
    }
    // Fit the writer's grid with xterm's own metrics: CSS zoom leaves its mouse and link targets unscaled.
    const screen = overlay.parentElement!
    term.options.fontSize = fontSize
    term.options.letterSpacing = prefs.letterSpacing
    const width = (el.clientWidth - 6) * viewScale, height = (el.clientHeight - 4) * viewScale
    const scale = Math.min(viewScale, width / screen.offsetWidth, height / screen.offsetHeight)
    term.options.letterSpacing = Math.trunc(prefs.letterSpacing * scale)
    term.options.fontSize = fontSize * scale
    // Browsers round line metrics, especially at phone sizes.
    const correction = Math.min(width / screen.offsetWidth, height / screen.offsetHeight)
    if (correction < 1) term.options.fontSize = fontSize * scale * correction
  }

  // Keep the pinch point still while a view-only terminal zooms.
  function zoomView(scale: number, x: number, y: number) {
    const before = viewScale
    viewScale = Math.max(1, Math.min(4, viewScale * scale))
    const r = el.getBoundingClientRect(), k = viewScale / before
    fitNow()
    el.scrollLeft = (el.scrollLeft + x - r.left) * k - (x - r.left)
    el.scrollTop = (el.scrollTop + y - r.top) * k - (y - r.top)
  }

  async function start() {
    notice = null
    ended = false
    const manual = !pane.sessionId || st().reattach
    if (!pane.sessionId) {
      status('Starting')
      fitNow()
      // Setup steps as dim lines; the shell's screen (RIS + replay) replaces them, a failure leaves them in view.
      let logged = false
      const log = (line: string) => (term.write(`${logged ? '\r\n' : ''}${line}`), (logged = true))
      try {
        const body = { hostId: pane.hostId, cols: term.cols, rows: term.rows, ...(pane.cwd ? { cwd: pane.cwd } : {}) }
        const s = await api<Session>('POST', '/api/sessions', body, (step, ms) => log(`\x1b[2m${(ms / 1000).toFixed(1).padStart(5)}s  ${step}…\x1b[0m`))
        if (!ui.sessions.some((x) => x.id === s.id)) ui.sessions.push(s)
        if (disposed) return
        pane.sessionId = s.id
        st().kind = s.kind
        born = performance.now()
        tmux = s.kind === 'tmux'
      } catch (e) {
        if (disposed) return
        status('Failed')
        if (logged) log(`\x1b[31m       ✗  ${(e as Error).message}\x1b[0m`)
        notice = { msg: (e as Error).message, action: 'Retry', run: start }
        return
      }
    }
    connect(manual ? 'manual' : 'auto')
  }

  function restart() {
    if (disposed) return
    discardInput()
    writer = false
    pane.cwd = st().cwd ?? pane.cwd
    pane.sessionId = undefined
    resume = undefined
    termStatus[pane.key] = {}
    setView(false)
    attempts = rtt = 0
    start()
  }

  async function restartLive() {
    const id = pane.sessionId
    if (!id || !ready() || !await askOk(`Restart ${paneLabel(pane)}?`, 'End this session and its jobs, then open a new shell in the same directory.', 'Restart', true)) return
    if (!ready() || id !== pane.sessionId || disposed) return
    ended = true
    status('Restarting')
    ws?.close()
    try {
      await endSession(id)
      restart()
    } catch (e) {
      fail(e)
      ended = false
      connect()
    }
  }

  function flow() {
    const stop = selecting || pending > (paused ? LOW : HIGH)
    if (paused === stop) return
    paused = stop
    send({ type: paused ? 'pause' : 'resume' })
  }

  function output(d: Uint8Array, g: number, done?: () => void) {
    pending += d.length
    flow()
    term.write(d, () => {
      if (g !== gen || disposed) return
      pending -= d.length
      flow()
      done?.()
    })
  }

  // Only a matching pong on the original socket may release held keys. A reconnect, another
  // suspension or a failed check leaves them for an explicit decision, never an automatic retry.
  function interrupt() {
    clearTimeout(probing)
    probing = undefined
    checking = false
    unsent = queued.length
  }

  function discardInput() {
    unsent = queued.length = 0
    pasteMode = undefined
    queuedGroup = null
  }

  function probe(wait: number, show = true) {
    if (!connected()) return
    if (show) checking = true
    if (probing) return
    send({ type: 'ping', t: ++ping })
    probing = setTimeout(() => {
      interrupt()
      if (connected()) connect()
    }, wait)
  }

  function releaseInput() {
    if (!ready() || document.hidden || ui.view !== 'main' || queuedGroup !== peers ||
        (pasteMode !== undefined && pasteMode !== term.modes.bracketedPasteMode)) return interrupt()
    for (const bytes of queued) sendBytes(bytes)
    discardInput()
  }

  function sendInput(bytes: Uint8Array<ArrayBuffer>) {
    if (!unsent && ready() && !probing && !document.hidden && Date.now() - heard <= 5000) return sendBytes(bytes)
    if (!queued.length) queuedGroup = peers
    if (pasting) pasteMode = term.modes.bracketedPasteMode
    queued.push(bytes)
    if (unsent || !ready() || document.hidden || queuedGroup !== peers) unsent = queued.length
    else probe(3000)
  }

  // The held keys as they would type, so Send/Discard isn't a guess: the last 40 characters, control keys as symbols.
  function heldText(_count: number) {
    const keys: Record<string, string> = { '\r': '⏎', '\t': '⇥', '\x7f': '⌫', '\x1b': '⎋', '\x1b[200~': '', '\x1b[201~': '', '\x1b[A': '↑', '\x1b[B': '↓', '\x1b[C': '→', '\x1b[D': '←', '\x1bOA': '↑', '\x1bOB': '↓', '\x1bOC': '→', '\x1bOD': '←' }
    const dec = new TextDecoder()
    const s = queued.map((b) => dec.decode(b)).join('')
      .replace(/\x1b(\[[0-9;]*[A-Za-z~]|O.)?|[\x00-\x1f\x7f]/g, (k) => keys[k] ?? (k.length === 1 ? '^' + String.fromCharCode(k.charCodeAt(0) + 64) : '⎋'))
    return s.length > 40 ? '…' + s.slice(-40) : s
  }

  function sendHeld() {
    if (!ready() || !unsent || peers) return
    if (pasteMode !== undefined && pasteMode !== term.modes.bracketedPasteMode) {
      return toast('Paste mode changed. Discard and paste again to review the text.')
    }
    queuedGroup = null
    unsent = 0
    probe(3000)
  }

  function wake() {
    if (disposed || ended) return
    interrupt()
    if (document.hidden) return
    if (connected()) probe(3000)
    else if (st().connection === 'Offline') connect()
  }

  function connect(intent: 'auto' | 'manual' | 'takeover' = 'auto') {
    if (disposed) return
    clearTimeout(timer)
    const old = ws
    ws = null
    old?.close()
    const g = ++gen
    replaying = false
    status('Attaching')
    notice = { msg: 'Attaching to shell…', action: 'Detach', run: () => detachPane(pane.key) }
    pending = 0
    paused = false
    held = []
    fitNow()
    const from = resume && resume.id === pane.sessionId ? `&offset=${resume.offset}` : ''
    const mode = intent === 'takeover' ? '&takeover=1' : viewing ? '&view=1' : ''
    const manual = intent === 'manual' ? '&manual=1' : ''
    const sock = (ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws/sessions/${pane.sessionId}?cols=${term.cols}&rows=${term.rows}&owner=${owner}${from}${mode}${manual}`))
    sock.binaryType = 'arraybuffer'
    sock.onmessage = (e) => {
      if (sock !== ws || disposed || ended) return
      heard = Date.now()
      if (typeof e.data === 'string') {
        const m = JSON.parse(e.data)
        if (m.type === 'pong') {
          if (!probing || m.t !== ping) return
          clearTimeout(probing)
          probing = undefined
          checking = false
          if (queued.length && !unsent) releaseInput()
        } else if (m.type === 'step') {
          notice = { msg: m.message, action: 'Detach', run: () => detachPane(pane.key) }
        } else if (m.type === 'resize' && viewing) {
          // A resize follows earlier bytes, including queued replay writes.
          output(new Uint8Array(), g, () => resizeGrid(m.cols, m.rows))
        } else if (m.type === 'clear' && viewing) {
          commands.reset()
          term.clear()
        } else if (m.type === 'catchup') {
          held = []
        } else if (m.type === 'replayed' && held) {
          setView(!!m.view)
          if (viewing) resizeGrid(m.cols, m.rows)
          else {
            fitNow()
            // The pane may have changed size while attaching.
            send({ type: 'resize', cols: term.cols, rows: term.rows })
          }
          // Resumed: only the missed output, which continues the screen as it is (scroll position, selection, folds).
          // Otherwise reset and replay each span at the width used by its cursor movements.
          const lead = m.resumed ? 0 : 2
          const buf = new Uint8Array(held.reduce((n, d) => n + d.length, lead))
          if (lead) buf.set([0x1b, 0x63])
          held.reduce((o, d) => (buf.set(d, o), o + d.length), lead)
          held = null
          attempts = 0
          resume = m.offset === undefined ? undefined : { id: pane.sessionId!, offset: m.offset }
          st().kind = m.kind ?? ui.sessions.find((s) => s.id === pane.sessionId)?.kind
          tmux = st().kind === 'tmux'
          replaying = true
          if (!m.resumed) {
            commands.reset(true)
            cmdStart = 0
          }
          const current = term.cols
          let start = 0, width = current
          for (const [at, cols] of m.widths ?? []) {
            // A remote agent must not be able to request arbitrarily large browser buffers.
            if (cols === width || cols < 2 || cols > 1024) continue
            output(buf.subarray(start, lead + at), g, () => term.resize(cols, term.rows))
            start = lead + at
            width = cols
          }
          output(start ? buf.subarray(start) : buf, g, () => {
            if (width !== current) term.resize(current, term.rows)
            replaying = false
            commands.replayed()
            if (sock !== ws || ended) return
            status(viewing ? 'View only' : m.truncated ? 'Earlier output expired' : 'Connected', true)
            notice = null
            fitNow()
            if (m.truncated && visible) toast(`${paneLabel(pane)}: earlier output is no longer in scrollback`)
          })
        } else if (m.type === 'exit') {
          ended = true
          ws = null
          resume = undefined
          status('Ended')
          ui.sessions = ui.sessions.filter((s) => s.id !== pane.sessionId)
          pane.sessionId = undefined
          if (!unsent && !m.detached && m.code === 0 && performance.now() - born > 3000) return detachPane(pane.key)
          term.write(`\r\n\x1b[2m[session ended${m.code ? `, exit code ${m.code}` : ''}]\x1b[0m\r\n`)
          notice = { msg: 'Session ended', action: 'Restart', run: restart }
        }
        return
      }
      const d = new Uint8Array(e.data)
      if (held) return void held.push(d)
      if (resume) resume.offset += d.length
      if (!visible && !termStatus[pane.key]?.activity) st().activity = true
      output(d, g)
    }
    sock.onclose = (e) => {
      if (sock !== ws || disposed || ended) return
      ws = null
      held = null
      if (e.code === 4404) {
        resume = undefined
        status('Ended')
        ui.sessions = ui.sessions.filter((s) => s.id !== pane.sessionId)
        pane.sessionId = undefined
        notice = { msg: 'Session no longer exists', action: 'New session', run: restart }
      } else if (e.code === 4000) {
        // Another browser took control. Keep following output, even across reconnects.
        setView(true)
        connect()
      } else {
        offline((e.code === 4502 && e.reason) || 'Disconnected')
      }
    }
  }

  function offline(reason: string) {
    status('Offline')
    const delay = Math.min(10000, 1000 * 2 ** attempts++)
    notice = { msg: `${reason} · Retrying automatically`, action: 'Reconnect now', run: reconnect }
    timer = setTimeout(connect, delay)
  }

  // Through the API first: unlike the socket, it can ask about an unknown host key.
  async function reconnect() {
    clearTimeout(timer)
    const g = ++gen
    status('Attaching')
    notice = { msg: 'Connecting to the host…', action: 'Detach', run: () => detachPane(pane.key) }
    const err = await api('POST', `/api/hosts/${pane.hostId}/connect`).then(() => null, (e: Error) => e)
    if (disposed || g !== gen) return
    if (err) offline(err.message)
    else connect('manual')
  }

  function hintTakeover() {
    if (showViewHint) return
    showViewHint = true
    viewHintTimer = setTimeout(() => (showViewHint = false), 2500)
  }

  function canSend() {
    if (viewing) {
      hintTakeover()
      return false
    }
    if (unsent) {
      toast('Send or discard the unsent keys first')
      return false
    }
    if (ready() && (!peers || peers.every((k) => terms.get(k)?.ready()))) return true
    if (!busyNotice) toast('Input not sent: terminal not connected')
    busyNotice = true
    return false
  }

  function input(d: string) {
    const typed = !pasting && !report.test(d)
    if (!typed && !pasting) {
      if (ready() && !replaying) sendBytes(enc.encode(d)) // the shell already got the answers to replayed queries
      return
    }
    if (typed) {
      if (!peers && writer && !ended && (!ready() || unsent)) {
        sendInput(enc.encode(keys ? keys.modify(d) : d))
        return
      }
      if (!canSend()) return
      lastTyped = performance.now()
      if (keys) d = keys.modify(d)
      if (!probing && Date.now() - heard <= 5000 && prefs.predictiveEcho !== 'off' && d.length === 1 && pred.preds.length < 128) pred.input(d, screen(), performance.now())
      else pred.reset()
      drawPred()
    }
    const b = enc.encode(d)
    sendInput(b)
    if (typed && peers) for (const k of peers) if (k !== pane.key) terms.get(k)!.send(b)
  }

  function glOn() {
    glHidden.delete(glOff)
    if (gl || !GL_MAX) return
    if (glLive >= GL_MAX) {
      const [off, since] = glHidden.entries().next().value ?? []
      if (!off || performance.now() - since! < GL_IDLE) return
      off()
    }
    try {
      gl = new WebglAddon()
      glLive++
      gl.onContextLoss(glOff)
      term.loadAddon(gl)
      // Resizing the canvas clears it and xterm 6.0 redraws a frame later: panes went blank while a divider was dragged.
      // Draw before that frame is painted, after xterm's own observer, as that can resize the canvas once more.
      // shortcut: uses xterm's internals, drop with xterm 6.1 and addon-webgl 0.20 unless panes still go blank during synchronized output.
      const r = (gl as any)._renderer
      glPaint = new ResizeObserver(() => r.renderRows(0, term.rows - 1))
      glPaint.observe(r._canvas, { box: 'device-pixel-content-box' })
    } catch {
      glOff()
    }
  }

  function glOff() {
    glHidden.delete(glOff)
    if (!gl) return
    glPaint?.disconnect()
    // Chrome counts a disposed context until it is collected, and drops live ones past its limit.
    for (const c of term.element!.querySelectorAll('canvas')) c.getContext('webgl2')?.getExtension('WEBGL_lose_context')?.loseContext()
    gl.dispose()
    gl = undefined
    glLive--
  }

  function screen(): Screen {
    const b = term.buffer.active
    return { x: b.cursorX, y: b.baseY + b.cursorY, cols: term.cols, alt: b.type === 'alternate', cell: (x, y) => b.getLine(y)?.getCell(x)?.getChars() || ' ' }
  }

  function drawPred() {
    clearTimeout(predTimer)
    if (pred.preds.length) predTimer = setTimeout(judge, 200)
    if (!visible || !pred.confirmed || !pred.preds.length || (prefs.predictiveEcho !== 'on' && rtt <= 30)) {
      if (overlay.firstChild) overlay.replaceChildren()
      return
    }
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
  }

  function judge() {
    const sample = pred.update(screen(), performance.now(), 1000 + 2 * rtt)
    if (sample !== undefined) {
      rtt = rtt ? rtt * 0.8 + sample * 0.2 : sample
      st().latency = Math.round(rtt)
    }
    drawPred()
  }

  // Wrap each paste according to the receiving program, never the originating pane.
  function pasteHere(text: string) {
    pred.reset()
    drawPred()
    pasting = true
    try {
      term.paste(text)
    } finally {
      pasting = false
    }
  }

  function insert(command: string) {
    if (viewing) return 'Take over before inserting a command.'
    if (unsent) return 'Send or discard the unsent keys first.'
    if (!ready() || !visible) return 'Reconnect this terminal before inserting a command.'
    if (peers) return 'Stop broadcasting before inserting a command.'
    term.scrollToBottom()
    pasteHere(command)
  }

  async function paste(text: string) {
    if (!text || !canSend()) return
    const group = peers, generation = gen
    const dest = (group ?? [pane.key]).map((k) => terms.get(k)!)
    const unsafe = () => dest.some((d) => !d.term.modes.bracketedPasteMode)
    const multiline = /[\r\n]/.test(text)
    const risky = /[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]/.test(text)
    if (risky || (multiline && (group || (prefs.confirmMultilinePaste && unsafe())))) {
      const names = group ? group.map((k) => paneLabel(paneOf(k)!)).join(', ') : paneLabel(pane)
      const preview = text.split(/\r\n?|\n/, 9)
      if (preview.length > 8) preview.splice(7, 2, '… more lines')
      for (const [i, l] of preview.entries()) {
        preview[i] = l.slice(0, 160).replace(/[\x00-\x1f\x7f]/g, (c) => `\\x${c.charCodeAt(0).toString(16).padStart(2, '0')}`) + (l.length > 160 ? '…' : '')
      }
      const warning = risky ? 'Includes control characters.' : unsafe() ? 'Lines may run immediately.' : 'This paste goes to multiple terminals.'
      if (!await askOk(`Paste into ${names}?`, warning, 'Paste', true, preview)) return
      if (disposed || generation !== gen || peers !== group || !canSend() || dest.some((d) => !d.ready())) return toast('Paste cancelled: destinations changed')
    }
    for (const d of dest) d.paste(text)
    term.focus()
  }

  // Without clipboard access (plain HTTP, refused permission), a field takes the system's own paste.
  function clipboard() {
    if (viewing) return hintTakeover()
    if (!navigator.clipboard?.readText) return void (pasteField = true)
    const generation = gen, group = peers
    navigator.clipboard.readText().then((text) => {
      if (!disposed && visible && generation === gen && group === peers) return paste(text)
    }, () => (pasteField = true))
  }

  function pasteFromField(e: SubmitEvent) {
    e.preventDefault()
    const text = pasteText
    pasteField = false
    pasteText = ''
    paste(text)
  }

  function finished(code: number) {
    const dur = cmdStart && performance.now() - cmdStart
    cmdStart = 0
    if (visible && !document.hidden) return
    const ok = code === 0
    if (!ok || dur >= LONG) st().done = { ok }
    if (dur < LONG) return
    if (prefs.notifySound) chime(ok)
    if (prefs.notifyLongCommands && document.hidden) {
      notify(hostName(pane.hostId), `${cmdTitle || st().title || 'Command'}: ${ok ? 'done' : `exit ${code}`}`, pane.key)
    }
  }

  const opts = () => ({
    fontFamily: fontStack(terminalFont.family),
    fontSize,
    fontWeight: prefs.fontWeight,
    lineHeight: prefs.lineHeight,
    letterSpacing: prefs.letterSpacing,
    minimumContrastRatio: prefs.minimumContrastRatio,
    screenReaderMode: prefs.screenReaderMode,
    allowTransparency: !!wallpaper.url,
    theme: xtermTheme,
    cursorStyle: prefs.cursorStyle,
    cursorBlink: prefs.cursorBlink && !viewport.reducedMotion,
    scrollback: prefs.scrollback,
  })

  // A tap may move the shell's cursor only while typing at a settled prompt, in this same connection.
  function positioner() {
    if (!typing || peers || !ready() || keys?.modified() || pending || pred.preds.length || performance.now() - lastTyped <= Math.max(80, rtt)) return
    const g = gen
    return (cell: number) => {
      if (g === gen && typing && ready() && !peers && !pending && !keys?.modified()) commands.positionInput(cell)
    }
  }

  function appInput(data: string) {
    if (viewing) hintTakeover()
    else if (data && ready() && !unsent) sendInput(enc.encode(data))
  }

  // A file tap should not also reposition the shell cursor.
  let files: ReturnType<typeof fileLinks>
  function tapFile(cell: number, touch: Touch) {
    const y = Math.floor(cell / term.cols) + 1, x = cell % term.cols + 1
    let hit = false
    files.provideLinks(y, (links) => {
      const file = links?.find(({ range: { start, end } }) =>
        (y > start.y || x >= start.x) && (y < end.y || x <= end.x))
      if (!file) return
      hit = true
      file.activate(new MouseEvent('click', { clientX: touch.clientX, clientY: touch.clientY }), file.text)
    })
    return hit
  }

  // Links open on Ctrl+click (⌘+click on macOS) or a tap after the key row's Ctrl; a plain tap shows the target first.
  function follow(e: MouseEvent, target: string, open: () => void, file = false) {
    if ((mac ? e.metaKey : e.ctrlKey) || keys?.control()) return open()
    if (viewport.input !== 'touch') return
    menu = { x: e.clientX, y: e.clientY, label: target, items: [
      { label: file ? 'Open in editor' : 'Open link', icon: file ? 'pencil' : 'square-arrow-out-up-right', run: open },
      { label: file ? 'Copy path' : 'Copy link', icon: 'copy', run: () => copyText(target) },
    ] }
  }
  function tip(text = '') {
    el.title = text ? `${text}\n${mac ? '⌘' : 'Ctrl'}+click to open` : ''
  }
  const link = { hover: (_: MouseEvent, text: string) => tip(text), leave: () => tip() }
  const openUrl = (e: MouseEvent, uri: string) => follow(e, uri, () => window.open(uri, '_blank', 'noopener'))

  function context(x: number, y: number) {
    menu = { x, y, items: [
      { label: 'Copy', hint: hint('copy'), disabled: !term.hasSelection(), run: () => copyText(term.getSelection()) },
      ...(viewport.mobile && term.hasSelection() && term.buffer.active.type === 'normal'
        ? [{ label: 'Read selection', run: () => commands.readSelection() }] : []),
      { label: 'Paste', hint: hint('paste'), disabled: !ready(), run: clipboard },
      { label: 'Keyboard selection', hint: hint('copyMode'), run: () => find.selectMode() },
      { label: 'Find…', hint: hint('find'), run: () => find.open() },
      { label: 'History and snippets…', icon: 'star', hint: hint('history'), run: commands.history },
      ...(viewport.mobile ? [
        { label: 'Previous prompt', run: () => commands.jump(-1) },
        { label: 'Next prompt', run: () => commands.jump(1) },
        { label: 'Larger text', disabled: fontSize >= 32, run: () => fontDelta++ },
        { label: 'Smaller text', disabled: fontSize <= 8, run: () => fontDelta-- },
        { label: 'Reset text size', run: () => (fontDelta = 0) },
      ] : []),
      ...commands.menu(),
      '-',
      // Server copies go too, so a reload does not bring the text back. Full-screen apps have no scrollback.
      { label: 'Clear scrollback', disabled: !ready() || term.buffer.active.type !== 'normal', run: () => { commands.reset(); term.clear(); send({ type: 'clear' }) } },
      { label: 'Split right', hint: hint('splitRight'), run: () => splitPane(pane.key, 'row') },
      { label: 'Split down', hint: hint('splitDown'), run: () => splitPane(pane.key, 'col') },
      '-',
      { label: 'Detach', hint: hint('detach'), disabled: !pane.sessionId, run: () => detachPane(pane.key) },
      { label: 'Restart session…', disabled: !ready(), run: restartLive },
      { label: 'Close pane…', run: () => closePane(pane.key) },
    ] }
  }

  function key(e: KeyboardEvent) {
    if (e.type !== 'keydown' || e.isComposing) return true
    if (find.key(e)) return false
    const action = shortcut(e)
    const ctrlC = e.code === 'KeyC' && e.ctrlKey && !e.shiftKey && !e.altKey && !e.metaKey
    if (action === 'fontUp' || action === 'fontDown' || action === 'fontReset') {
      const size = Math.min(32, Math.max(8, fontSize + (action === 'fontUp' ? 1 : -1)))
      fontDelta = action === 'fontReset' ? 0 : size - prefs.fontSize
    } else if (action === 'copy' || (!action && ctrlC)) {
      if (term.hasSelection()) {
        copyText(term.getSelection())
        term.focus()
      } else if (ctrlC) return true
    } else if (action === 'paste') {
      if (!viewing && ((e.code === 'KeyV' && (e.ctrlKey || e.metaKey) && !e.altKey) || (e.shiftKey && e.code === 'Insert'))) return false
      clipboard()
    } else if (action === 'find') find.open()
    else if (action === 'history') commands.history()
    else if (action === 'copyMode') find.selectMode()
    else if (action === 'prevPrompt' || action === 'nextPrompt') commands.jump(action === 'prevPrompt' ? -1 : 1)
    else if (action === 'prevFailed' || action === 'nextFailed') commands.jump(action === 'prevFailed' ? -1 : 1, true)
    else if (action === 'sendCtrlW' || (e.key === 'Backspace' && e.ctrlKey && !e.shiftKey && !e.altKey && !e.metaKey && term.buffer.active.type === 'normal')) {
      // xterm sends Ctrl+H (one character). Let the shell erase a word with Ctrl+W.
      if (viewing) hintTakeover()
      else term.input('\x17')
    } else if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
      const r = el.getBoundingClientRect()
      context(r.left + 8, r.top + 8)
    } else return true
    e.preventDefault()
    return false
  }

  onMount(() => {
    // OSC 8 links show their target on hover; xterm's default would ask with confirm().
    term = new Terminal({ allowProposedApi: true, linkHandler: { activate: openUrl, ...link }, ...opts() })
    fit = new FitAddon()
    term.loadAddon(fit)
    term.loadAddon(new WebLinksAddon(openUrl, link))
    files = fileLinks(term, (y) => commands?.cwdAt(y),
      (e, path, line, column) => follow(e, line ? `${path}:${line}` : path, () => editAt(pane.key, path, line, column), true), link)
    term.registerLinkProvider(files)
    term.loadAddon(new UnicodeGraphemesAddon())
    // OSC 52 may set the local clipboard but never read it: reads answer ''.
    term.loadAddon(new ClipboardAddon(undefined, { readText: () => '', writeText: (_, t) => void (!viewing && !replaying && t && copyText(t)) }))
    // The addon's reply repeats the selection field, which could hold a command. Registered after it, so it runs first.
    term.parser.registerOscHandler(52, (d) => !/^[cpqs0-7]*;/.test(d))
    term.loadAddon(new ImageAddon())
    // tmux 3.5a crashes on sixel once DA1 advertises it (the image addon adds "4"): tmux sessions get a reply
    // without it, so tmux draws placeholders instead. Registered after the addon, so it runs first.
    term.parser.registerCsiHandler({ final: 'c' }, (params) => {
      if (params[0] || !(tmux || ui.sessions.some((s) => s.id === pane.sessionId && s.kind === 'tmux'))) return false
      term.input('\x1b[?62;9;22c', false)
      return true
    })
    term.open(el)
    const field = term.textarea!
    field.autocomplete = 'off' // xterm sets autocorrect/autocapitalize/spellcheck off itself
    field.addEventListener('focus', () => (typing = field.inputMode !== 'none'))
    field.addEventListener('blur', () => {
      // Removing a focused terminal fires this inside Svelte's own update, where a tracked write throws.
      untrack(() => (typing = false))
      if (viewport.handheld) field.inputMode = 'none'
    })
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
    term.onTitleChange((t) => {
      st().title = t
      if (cmdStart && !cmdTitle) cmdTitle = t
    })
    term.onBell(() => {
      if (!replaying && !visible) st().bell = true
    })

    // xterm emits onKey for terminal keystrokes even when disableStdin suppresses onData.
    term.onKey(({ domEvent }) => {
      if (viewing && !domEvent.repeat) hintTakeover()
    })
    term.onData(input)
    term.onBinary((d) => ready() && sendBytes(Uint8Array.from(d, (c) => c.charCodeAt(0))))
    term.onResize(({ cols, rows }) => {
      if (replaying) return
      if (viewing) fitNow()
      else if (ready()) send({ type: 'resize', cols, rows })
      pred.reset()
      drawPred()
    })
    term.onWriteParsed(() => {
      if (pred.preds.length) judge()
      else if (pred.confirmed) pred.reset()
    })
    term.onScroll(drawPred)
    term.attachCustomKeyEventHandler(key)

    el.addEventListener('paste', (e) => {
      if (!e.clipboardData) return
      e.preventDefault()
      e.stopPropagation()
      paste(e.clipboardData.getData('text/plain'))
    }, true)
    el.addEventListener('contextmenu', (e) => {
      // A long press selects text (TerminalTouch); neither the browser nor xterm gets it.
      const touch = viewport.input === 'touch'
      if (!touch && (e.shiftKey || term.modes.mouseTrackingMode !== 'none')) return
      e.preventDefault()
      e.stopPropagation()
      if (touch) return
      if (!viewing && prefs.rightClickPaste && navigator.clipboard) clipboard()
      else context(e.clientX, e.clientY)
    }, true)

    // Throttle streaming output during a drag, but don't pause applications using mouse reporting.
    const release = () => {
      if (!selecting) return
      selecting = false
      flow()
    }
    el.addEventListener('pointerdown', (e) => {
      if (e.button !== 0 || e.pointerType !== 'mouse' || (term.modes.mouseTrackingMode !== 'none' && !e.shiftKey)) return
      selecting = true
      flow()
    })
    window.addEventListener('pointerup', release)
    window.addEventListener('pointercancel', release)
    window.addEventListener('blur', release)
    // After xterm's document-level mouseup has finished the selection.
    el.addEventListener('mouseup', () =>
      setTimeout(() => {
        if (!prefs.copyOnSelect || !term.hasSelection()) return
        copyText(term.getSelection())
        term.focus()
      }),
    )
    const onVisibility = () => {
      if (!document.hidden && visible) seen()
      wake()
    }
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('online', wake)
    window.addEventListener('offline', wake)
    const beat = setInterval(() => !document.hidden && Date.now() - heard > 10000 && probe(5000, false), 10000)

    const keyId = pane.key
    terms.set(pane.key, {
      term, ready: () => ready() && !unsent, send: sendInput, paste: pasteHere, restart: restartLive,
      actions: () => context(0, 0),
      lastRange: () => commands?.lastRange(), find: (options) => find.open(options), history: () => commands.history(),
    })
    // Each intermediate writer fit resizes the remote PTY during a keyboard animation.
    let fitTimer: ReturnType<typeof setTimeout> | undefined
    const settle = () => {
      fitNow()
      measuring = false
    }
    const ro = new ResizeObserver((entries) => {
      if (viewing && entries.every((e) => e.target !== el)) return
      clearTimeout(fitTimer)
      if (!visible && !measuring) return
      if (viewport.handheld && !viewing) fitTimer = setTimeout(settle, 100)
      else settle()
    })
    ro.observe(el)
    ro.observe(overlay.parentElement!)
    mounted = true
    // Even a momentarily disconnected desktop writer must not be replaced by a phone.
    if (viewport.handheld && pane.sessionId) setView(true)
    start()

    return () => {
      disposed = true
      clearTimeout(timer)
      clearTimeout(predTimer)
      clearTimeout(viewHintTimer)
      clearTimeout(probing)
      clearInterval(beat)
      window.removeEventListener('online', wake)
      window.removeEventListener('offline', wake)
      window.removeEventListener('pointerup', release)
      window.removeEventListener('pointercancel', release)
      window.removeEventListener('blur', release)
      document.removeEventListener('visibilitychange', onVisibility)
      document.fonts.removeEventListener('loadingdone', onFonts)
      terms.delete(keyId)
      delete termStatus[keyId]
      ro.disconnect()
      clearTimeout(fitTimer)
      ws?.close()
      glOff()
      term.dispose()
    }
  })

  $effect(() => {
    if (mounted && termStatus[pane.key]) termStatus[pane.key].keep = !!unsent || !!commands?.hasDraft()
  })

  $effect(() => {
    Object.assign(term.options, opts())
    overlay.style.font = `${prefs.fontWeight} ${fontSize}px ${term.options.fontFamily}`
    if (!prefs.ligatures && lig) lig.dispose(), (lig = undefined)
    // Loaded on demand: the addon is large and off by default.
    else if (prefs.ligatures && !lig)
      import('@xterm/addon-ligatures')
        .then((m) => !disposed && prefs.ligatures && !lig && term.loadAddon((lig = new m.LigaturesAddon())))
        .catch(() => (lig = undefined))
    fitNow()
    pred.reset()
    untrack(drawPred)
  })

  $effect(() => {
    if (visible) {
      untrack(seen)
      // Use the DOM renderer for the viewer's fractional font sizes.
      untrack(viewing ? glOff : glOn)
      requestAnimationFrame(fitNow)
    } else if (gl) glHidden.set(glOff, performance.now())
  })

  // xterm may focus itself on a tap or when a dialog closes. Only Type requests a soft keyboard.
  $effect(() => {
    if (!mounted) return
    if (viewport.handheld && typing && (!focused || !visible)) hideKeyboard()
    term.textarea!.inputMode = viewport.handheld && !typing ? 'none' : 'text'
  })

  // Android hides the keyboard (its own key, Back) without blurring the field: show Type again.
  let keyboardShown = false
  $effect(() => {
    const open = viewport.occluded > 150
    if (!typing || !viewport.handheld) keyboardShown = false
    else if (open) keyboardShown = true
    else if (keyboardShown) {
      keyboardShown = false
      untrack(hideKeyboard)
    }
  })

  // Several terminals can be on screen; only the focused pane's takes the keyboard.
  $effect(() => {
    if (!focused || !visible) return
    const frame = requestAnimationFrame(() => {
      if (viewport.handheld && viewport.input === 'touch') return
      if (!document.querySelector('dialog[open], [popover]:popover-open[role=menu]')) term.focus()
    })
    return () => cancelAnimationFrame(frame)
  })

  function dragover(e: DragEvent) {
    if (!e.dataTransfer?.types.includes('Files')) return
    e.preventDefault()
    e.dataTransfer.dropEffect = viewing ? 'none' : 'copy'
  }

  function drop(e: DragEvent) {
    if (!e.dataTransfer?.types.includes('Files')) return
    e.preventDefault()
    if (viewing) return
    const dir = termStatus[pane.key]?.cwd ?? '.'
    uploadFiles(pane.key, pane.hostId, false, dir, dropped(e.dataTransfer), undefined, true)
  }

</script>

<div class="term-wrap" class:measuring class:sync={!!peers} class:mobile={viewport.mobile} style:background="color-mix(in srgb, {theme.background} var(--pane-opacity), transparent)" style:--pred-bg={theme.background} style:--pred-fg={theme.foreground} style:--keys-height="{keyHeight}px">
  <div class="term" class:viewing bind:this={el} role="region" aria-label="Terminal on {paneLabel(pane)}, {viewing ? 'view only' : 'drop files to upload'}" ondragover={dragover} ondrop={drop}>
    {#if viewing && viewport.mobile}
      <div class="drawn"><p>Shown at the size of the window typing into it.<br>Take over to fit this screen.</p></div>
    {/if}
  </div>
  {#if mounted}
    <Commands bind:this={commands} {term} {pane} {searching} onstart={() => { pred.reset(); drawPred(); cmdStart = performance.now(); cmdTitle = '' }}
      onfinish={finished} onfind={() => find.open()} {paste} {insert} />
    <Find bind:this={find} bind:showing={searching} {term} {pane} lastRange={() => commands.lastRange()} {visible} {focused} />
    <TerminalTouch {term} {viewing} {fontSize} {tapFile} position={positioner} keys={appInput} zoom={zoomView}
      hold={(on) => { selecting = on; flow() }}
      font={(size) => (fontDelta = Math.max(8, Math.min(32, size)) - prefs.fontSize)}
      find={(query) => find.open({ query, regex: false, exact: false, word: false })}
      more={context} copyAt={(row) => commands.copyAt(row)} />
  {/if}
  {#if menu}
    <Menu label="Terminal actions" {...menu} onclose={() => (menu = null)} />
  {/if}
  {#if pasteField}
    <Modal title="Paste into {paneLabel(pane)}" onclose={() => { pasteField = false; pasteText = '' }}>
      <form class="form" onsubmit={pasteFromField}>
        <p class="muted">{isSecureContext ? "This browser doesn't let Jumpdeck read the clipboard." : 'Browsers allow reading the clipboard only over HTTPS.'} Paste here, then send it to the terminal.</p>
        <!-- svelte-ignore a11y_autofocus (the dialog's only field, opened by the user's own action) -->
        <textarea bind:value={pasteText} rows="5" aria-label="Text to paste" spellcheck="false" autocomplete="off" autocapitalize="off" autofocus></textarea>
        <div class="row end">
          <button type="button" onclick={() => { pasteField = false; pasteText = '' }}>Cancel</button>
          <button class="primary" disabled={!pasteText}>Paste</button>
        </div>
      </form>
    </Modal>
  {/if}
  {#if notice || checking || unsent || uploads.length || (viewing && held)}
    <div class="term-notice" role="status">
      {#if checking}Checking connection…{/if}
      {#if unsent}
        <span>Not sent: <code class="held">{heldText(unsent)}</code></span>
        <button disabled={!termStatus[pane.key]?.ready || !!peers} onclick={sendHeld}>Send</button>
        <button onclick={discardInput}>Discard</button>
      {/if}
      {#each uploads as t (t)}
        <span>{t.frac === 1 ? 'Finishing…' : t.step}{t.frac !== undefined ? ` ${Math.round(t.frac * 100)}%` : ''}</span>
        <button aria-label="Cancel upload of {t.label}" onclick={t.cancel}>Cancel</button>
      {/each}
      {#if notice}
        {notice.msg}
        <button disabled={!!unsent && !pane.sessionId} onclick={notice.run}>{notice.action}</button>
      {:else if viewing && held}
        Catching up when output slows…
      {/if}
    </div>
  {/if}
  <div class="accessories" bind:offsetHeight={keyHeight}>
    {#if viewport.mobile && (viewing || !typing) && !searching}
      <div class="quick" role="toolbar" aria-label="Terminal shortcuts">
        <button onclick={onpanes}>Panes</button>
        <button onclick={() => find.open()}>Find</button>
        <button onclick={() => commands.browse()}>Commands</button>
        {#if viewing}
          <button class="primary" disabled={!!notice} onclick={() => connect('takeover')}>Take over</button>
        {:else}
          <button disabled={!termStatus[pane.key]?.ready} onclick={clipboard}>Paste</button>
          <button class="primary" disabled={!writer || !pane.sessionId} onclick={typeHere}>Type</button>
        {/if}
      </div>
    {:else if viewing && !notice && !viewport.mobile}
      <div class="viewer" role="status">
        <span>{showViewHint ? 'View only — take over to send input.' : 'View only'}</span>
        <button class:primary={showViewHint} onclick={() => { connect('takeover'); term.focus() }} title="Move keyboard and resize control to this window">Take over</button>
      </div>
    {:else if !viewing && typing && !searching && termStatus[pane.key]?.ready && viewport.touchUI}
      <TerminalKeys bind:this={keys} {term} hide={hideKeyboard} select={() => { hideKeyboard(); find.selectMode() }} paste={clipboard} actions={() => context(0, 0)} />
    {/if}
  </div>
</div>

<style>
  /* A saved layout can start several shells at once. Measure even the hidden ones before opening their PTYs. */
  :global(.pane:not(.on)):has(> .measuring) { display: flex; visibility: hidden; }
  .term-wrap { flex-direction: column; container-type: size; }
  .term { min-height: 0; overflow: clip; }
  /* Touch gestures are the terminal's own (scroll, select, pinch); browser zoom stays available elsewhere. */
  .term :global(.xterm-screen) { touch-action: none; -webkit-touch-callout: none; }
  .form textarea { width: 100%; font: 14px/1.4 var(--mono); resize: vertical; }
  .term.viewing { overflow: auto; display: flex; flex-direction: column; }
  .viewing :global(.xterm) { flex: none; width: max-content; }
  /* Fills the space under a writer's grid shorter than the pane (xterm's element comes after it in the DOM); hidden when there's no room. */
  .drawn { order: 1; flex: 1 1 0; min-height: 0; overflow: hidden; container-type: size; display: grid; place-items: center; }
  .drawn p { margin: 0; padding: 12px 24px; text-align: center; font-size: 13px; color: color-mix(in srgb, var(--pred-fg) 55%, transparent); }
  @container (max-height: 72px) { .drawn p { display: none; } }
  .viewer { flex: none; display: flex; align-items: center; justify-content: space-between; gap: 6px; padding: 3px 8px; border-top: 1px solid var(--line); background: var(--bg3); color: var(--muted); }
  .viewer button { flex: none; padding: 3px 8px; }
  .quick { flex: none; display: flex; justify-content: center; padding: 4px; background: var(--bg2); border-top: 1px solid var(--line); overflow-x: auto; }
  .quick button { min-width: 44px; max-width: 180px; min-height: 44px; padding: 0 6px; font-size: 13px; flex: 1 0 auto; }
  .quick button:not(.primary) { background: none; border-color: transparent; }
  .quick button:active { background: var(--hover); }
  .accessories { flex: none; }
  .mobile:has(:global(.selection)) .accessories { display: none; }
  .mobile .term-notice button { min-height: 44px; min-width: 44px; }
  .held { white-space: pre-wrap; }
  .sync::after { content: ''; position: absolute; inset: 0; box-shadow: inset 0 0 0 2px var(--orange); pointer-events: none; z-index: 9; }
  .term-notice { bottom: calc(var(--keys-height, 0px) + 6px); max-height: calc(100% - var(--keys-height, 0px) - 12px); overflow: auto; }
  /* xterm.css paints the viewport black, which shows as a dark fringe at fractional edges of light themes */
  .term :global(.xterm-viewport) { background-color: transparent; }
  .term :global(.pred) { position: absolute; inset: 0; z-index: 7; pointer-events: none; }
  .term :global(.pred span) { position: absolute; white-space: pre; background: var(--pred-bg); color: color-mix(in srgb, var(--pred-fg) 60%, var(--pred-bg)); text-decoration: underline; }
</style>
