<script lang="ts" module>
  // Keep renderers stable: evicting on each tab switch stalls the GPU and Chrome drops contexts before GC.
  // WebKit can create a WebGL2 context but drop glyphs from xterm's atlas. Use its DOM renderer there.
  const webkit = /AppleWebKit\//.test(navigator.userAgent) && !/Chrome\//.test(navigator.userAgent)
  const mac = /Mac|iPhone|iPad/.test(navigator.userAgent)
  const GL_MAX = webkit ? 0 : 12
  let glLive = 0
</script>

<script lang="ts">
  import { onMount, untrack } from 'svelte'
  import { Terminal } from '@xterm/xterm'
  import { FitAddon } from '@xterm/addon-fit'
  import { WebglAddon } from '@xterm/addon-webgl'
  import { WebLinksAddon } from '@xterm/addon-web-links'
  import { UnicodeGraphemesAddon } from '@xterm/addon-unicode-graphemes'
  import { ClipboardAddon } from '@xterm/addon-clipboard'
  import { ImageAddon } from '@xterm/addon-image'
  import type { LigaturesAddon } from '@xterm/addon-ligatures'
  import '@xterm/xterm/css/xterm.css'
  import { api, dropped, fail, toast, hostName, ui, termStatus, prefs, termTheme, askOk, type Session } from './state.svelte'
  import { transferState, uploadFiles } from './transfers.svelte'
  import { closePane, detachPane, endSession, focusPane, paneLabel, paneOf, splitPane, type Pane } from './workspace.svelte'
  import { editAt } from './Editor.svelte'
  import Menu, { type MenuItem } from './Menu.svelte'
  import Commands from './term/Commands.svelte'
  import Find from './term/Find.svelte'
  import { hint, shortcut } from './term/shortcuts'
  import { chime, copyText, fontStack, NERD_SYMBOLS } from './util'
  import { terminalFont } from './fonts.svelte'
  import { Predictor, type Screen } from './term/predict'
  import { terms } from './term/registry'
  import { fileLinks } from './term/fileLinks'

  let {
    pane = $bindable(),
    visible,
    focused,
    peers,
  }: { pane: Pane; visible: boolean; focused: boolean; peers: string[] | null } = $props()

  const HIGH = 512 * 1024
  const LOW = 128 * 1024
  const LONG = 10000 // ms; finishing commands at least this long are reported
  const enc = new TextEncoder()
  // Replies the terminal generates (device/cursor reports, OSC/DCS answers, focus and mouse events): not typed input.
  const report = /^\x1b(\[[<M]|\[[IO]$|\[[\d;?>=]*\$?[Rcnty]$|[P\]_])/

  let el: HTMLDivElement
  let mounted = $state(false)
  let find = $state.raw<Find>()!
  let searching = $state(false)
  let commands = $state.raw<Commands>()!
  let menu = $state<{ x: number; y: number; items: MenuItem[] } | null>(null)
  let fontDelta = $state(0)
  const fontSize = $derived(Math.max(8, Math.min(32, prefs.fontSize + fontDelta)))
  let notice = $state<null | { msg: string; action: string; run: () => void }>(null)
  const uploads = $derived(transferState.running.filter((t) => t.pane === pane.key))
  let ctrl = $state(false)
  let alt = $state(false)
  const theme = $derived(termTheme())

  let term = $state.raw<Terminal>()!
  let fit: FitAddon
  let lig: LigaturesAddon | undefined
  let gl: WebglAddon | undefined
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

  function setView(view: boolean) {
    viewing = view
    st().viewOnly = view
    term.options.disableStdin = view
    if (!view) {
      term.element!.style.zoom = ''
      clearTimeout(viewHintTimer)
      showViewHint = false
    }
    ctrl = alt = false
  }

  function status(connection: string, connected = false) {
    live = connected
    st().ready = connected && !viewing
    st().connection = connection
    busyNotice = false
    if (!connected) {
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

  function fitNow() {
    if (!el.clientWidth || !el.clientHeight) return
    if (!viewing) return fit.fit()
    // Keep the writer's grid intact, including its bottom row in a smaller pane.
    const screen = overlay.parentElement!
    term.element!.style.zoom = String(Math.min(1, (el.clientWidth - 6) / screen.offsetWidth, (el.clientHeight - 4) / screen.offsetHeight))
  }

  async function start() {
    notice = null
    ended = false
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
    connect()
  }

  function restart() {
    if (disposed) return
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

  // A socket can look open long after its network is gone (sleep, Wi-Fi change): ask, and reconnect if no answer.
  function probe(wait: number) {
    if (!connected() || probing) return
    const asked = performance.now()
    send({ type: 'ping' })
    probing = setTimeout(() => {
      probing = undefined
      if (heard < asked && connected()) connect()
    }, wait)
  }

  function wake() {
    if (document.hidden || disposed) return
    if (connected()) probe(3000)
    else if (st().connection === 'Offline') connect()
  }

  function connect(takeover = false) {
    if (disposed) return
    clearTimeout(timer)
    clearTimeout(probing)
    probing = undefined
    const old = ws
    ws = null
    old?.close()
    const g = ++gen
    status('Attaching')
    notice = { msg: 'Attaching to shell…', action: 'Detach', run: () => detachPane(pane.key) }
    pending = 0
    paused = false
    held = []
    fitNow()
    const from = resume && resume.id === pane.sessionId ? `&offset=${resume.offset}` : ''
    const mode = takeover ? '&takeover=1' : viewing ? '&view=1' : ''
    const sock = (ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws/sessions/${pane.sessionId}?cols=${term.cols}&rows=${term.rows}&owner=${owner}${from}${mode}`))
    sock.binaryType = 'arraybuffer'
    sock.onmessage = (e) => {
      if (sock !== ws || disposed || ended) return
      heard = performance.now()
      if (typeof e.data === 'string') {
        const m = JSON.parse(e.data)
        if (m.type === 'step') {
          notice = { msg: m.message, action: 'Detach', run: () => detachPane(pane.key) }
        } else if (m.type === 'resize' && viewing) {
          term.resize(m.cols, m.rows)
        } else if (m.type === 'clear' && viewing) {
          commands.reset()
          term.clear()
        } else if (m.type === 'replayed' && held) {
          setView(!!m.view)
          if (viewing) term.resize(m.cols, m.rows)
          else {
            fitNow()
            // The pane may have changed size while attaching.
            send({ type: 'resize', cols: term.cols, rows: term.rows })
          }
          // Resumed: only the missed output, which continues the screen as it is (scroll position, selection, folds).
          // Else RIS + history in one write: the old screen stays until the new one is fully parsed, no half-drawn frame.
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
          output(buf, g, () => {
            replaying = false
            commands.replayed()
            if (sock !== ws || ended) return
            status(viewing ? 'View only' : m.truncated ? 'Earlier output expired' : 'Connected', true)
            notice = null
            if (m.truncated && visible) toast(`${paneLabel(pane)}: earlier output is no longer in scrollback`)
          })
        } else if (m.type === 'exit') {
          ended = true
          ws = null
          resume = undefined
          status('Ended')
          ui.sessions = ui.sessions.filter((s) => s.id !== pane.sessionId)
          pane.sessionId = undefined
          if (!m.detached && m.code === 0 && performance.now() - born > 3000) return detachPane(pane.key)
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
        status('Offline')
        const delay = Math.min(10000, 1000 * 2 ** attempts++)
        notice = { msg: `${(e.code === 4502 && e.reason) || 'Disconnected'}, retry in ${delay / 1000}s`, action: 'Reconnect now', run: () => connect() }
        timer = setTimeout(connect, delay)
      }
    }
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
    if (ready() && (!peers || peers.every((k) => terms.get(k)?.ready()))) return true
    if (!busyNotice) toast('Input not sent: terminal not connected')
    busyNotice = true
    return false
  }

  function input(d: string) {
    const typed = !pasting && !report.test(d)
    if (typed ? !canSend() : !ready()) return
    if (typed) {
      if (ctrl && d.length === 1) {
        const c = d.toUpperCase().charCodeAt(0)
        if (c >= 63 && c < 96) d = String.fromCharCode(c === 63 ? 127 : c - 64)
      }
      if (alt) d = '\x1b' + d
      ctrl = alt = false
      if (prefs.predictiveEcho !== 'off' && d.length === 1 && pred.preds.length < 128) pred.input(d, screen(), performance.now())
      else pred.reset()
      drawPred()
    }
    const b = enc.encode(d)
    sendBytes(b)
    // Typing after a quiet spell (back from sleep, say): make sure the keys are going somewhere.
    if (typed && performance.now() - heard > 5000) probe(3000)
    if (typed && peers) for (const k of peers) if (k !== pane.key) terms.get(k)!.send(b)
  }

  function glOn() {
    if (gl || glLive >= GL_MAX) return
    try {
      gl = new WebglAddon()
      glLive++
      gl.onContextLoss(glOff)
      term.loadAddon(gl)
    } catch {
      glOff()
    }
  }

  function glOff() {
    if (!gl) return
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

  function clipboard() {
    if (viewing) return hintTakeover()
    if (!navigator.clipboard?.readText) return toast('Use the browser paste shortcut or Shift + right click')
    const generation = gen, group = peers
    navigator.clipboard.readText().then((text) => {
      if (!disposed && visible && generation === gen && group === peers) return paste(text)
    }, fail)
  }

  function finished(code: number) {
    const dur = cmdStart && performance.now() - cmdStart
    cmdStart = 0
    if (dur < LONG || (visible && !document.hidden)) return
    const ok = code === 0
    st().done = { ok }
    if (prefs.notifySound) chime(ok)
    if (prefs.notifyLongCommands && document.hidden && window.Notification?.permission === 'granted') {
      const n = new Notification(hostName(pane.hostId), { body: `${cmdTitle || st().title || 'Command'}: ${ok ? 'done' : `exit ${code}`}` })
      n.onclick = () => {
        window.focus()
        focusPane(pane.key)
        n.close()
      }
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
    theme,
    cursorStyle: prefs.cursorStyle,
    cursorBlink: prefs.cursorBlink,
    scrollback: prefs.scrollback,
  })

  // Use the terminal's grid, not browser text selection (the WebGL surface is a canvas).
  function touchSelection() {
    const screen = overlay.parentElement!
    let anchor = -1, y = 0, moved = false
    let hold: number | undefined
    function cell(t: Touch) {
      const r = screen.getBoundingClientRect()
      const col = Math.max(0, Math.min(term.cols - 1, Math.floor((t.clientX - r.left) * term.cols / r.width)))
      const row = Math.max(0, Math.min(term.rows - 1, Math.floor((t.clientY - r.top) * term.rows / r.height)))
      return (term.buffer.active.viewportY + row) * term.cols + col
    }
    function stop() {
      clearTimeout(hold)
      if (anchor >= 0) {
        anchor = -1
        selecting = false
        flow()
      }
    }
    screen.addEventListener('touchstart', (e) => {
      stop()
      if (e.touches.length !== 1 || term.modes.mouseTrackingMode !== 'none') return
      const t = e.touches[0]
      y = t.clientY
      moved = false
      hold = window.setTimeout(() => {
        anchor = cell(t)
        selecting = true
        flow()
        term.select(anchor % term.cols, Math.floor(anchor / term.cols), 1)
      }, 450)
    }, { passive: true })
    screen.addEventListener('touchmove', (e) => {
      if (e.touches.length !== 1 || term.modes.mouseTrackingMode !== 'none') return
      const t = e.touches[0]
      if (anchor >= 0) {
        const end = cell(t), start = Math.min(anchor, end)
        term.select(start % term.cols, Math.floor(start / term.cols), Math.abs(anchor - end) + 1)
      } else {
        if (Math.abs(y - t.clientY) < 5 && !moved) return
        clearTimeout(hold)
        moved = true
        const height = screen.clientHeight / term.rows
        const lines = Math.trunc((y - t.clientY) / height)
        if (lines) term.scrollLines(lines)
        y -= lines * height
      }
      if (e.cancelable) e.preventDefault()
      e.stopPropagation()
    }, { passive: false, capture: true })
    screen.addEventListener('touchend', (e) => {
      if (anchor >= 0) {
        if (e.cancelable) e.preventDefault()
        const t = e.changedTouches[0]
        if (prefs.copyOnSelect) copyText(term.getSelection())
        else context(t.clientX, t.clientY)
      }
      stop()
    })
    screen.addEventListener('touchcancel', stop)
    return stop
  }

  // Links open on Ctrl+click (⌘+click on macOS) or a tap after the key row's Ctrl: a plain click only focuses.
  function follow(e: MouseEvent) {
    if (!(mac ? e.metaKey : e.ctrlKey) && !ctrl) return false
    ctrl = false
    return true
  }
  function tip(text = '') {
    el.title = text ? `${text}\n${mac ? '⌘' : 'Ctrl'}+click to open` : ''
  }
  const link = { hover: (_: MouseEvent, text: string) => tip(text), leave: () => tip() }
  const openUrl = (e: MouseEvent, uri: string) => follow(e) && window.open(uri, '_blank', 'noopener')

  function context(x: number, y: number) {
    menu = { x, y, items: [
      { label: 'Copy', hint: hint('copy'), disabled: !term.hasSelection(), run: () => copyText(term.getSelection()) },
      { label: 'Paste', hint: hint('paste'), disabled: !ready(), run: clipboard },
      { label: 'Keyboard selection', hint: hint('copyMode'), run: () => find.selectMode() },
      { label: 'Find…', hint: hint('find'), run: () => find.open() },
      { label: 'History and snippets…', icon: 'star', hint: hint('history'), run: commands.history },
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
    else if (action === 'sendCtrlW' || (e.key === 'Backspace' && (e.ctrlKey || ctrl) && !e.shiftKey && !e.altKey && !alt && !e.metaKey && term.buffer.active.type === 'normal')) {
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
    term.registerLinkProvider(fileLinks(term, (y) => commands?.cwdAt(y), (e, path, line, column) => follow(e) && editAt(pane.key, path, line, column), link))
    term.loadAddon(new UnicodeGraphemesAddon())
    // OSC 52 may set the local clipboard but never read it: reads answer ''.
    term.loadAddon(new ClipboardAddon(undefined, { readText: () => '', writeText: (_, t) => void (!viewing && !replaying && t && copyText(t)) }))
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
    const stopTouch = touchSelection()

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
      if (ready()) send({ type: 'resize', cols, rows })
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
      if (e.shiftKey || term.modes.mouseTrackingMode !== 'none') return
      e.preventDefault()
      e.stopPropagation()
      if ('pointerType' in e && e.pointerType === 'touch') return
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
    const beat = setInterval(() => performance.now() - heard > 10000 && probe(5000), 10000)

    terms.set(pane.key, {
      term, ready, send: sendBytes, paste: pasteHere, restart: restartLive,
      lastRange: () => commands?.lastRange(), find: (options) => find.open(options), history: () => commands.history(),
    })
    const ro = new ResizeObserver(fitNow)
    ro.observe(el)
    ro.observe(overlay.parentElement!)
    mounted = true
    start()

    return () => {
      disposed = true
      stopTouch()
      clearTimeout(timer)
      clearTimeout(predTimer)
      clearTimeout(viewHintTimer)
      clearTimeout(probing)
      clearInterval(beat)
      window.removeEventListener('online', wake)
      window.removeEventListener('pointerup', release)
      window.removeEventListener('pointercancel', release)
      window.removeEventListener('blur', release)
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
      untrack(glOn)
      requestAnimationFrame(fitNow)
    }
  })

  // Several terminals can be on screen; only the focused pane's takes the keyboard.
  $effect(() => {
    if (!focused || !visible) return
    const frame = requestAnimationFrame(() => {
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

  const keep = (e: PointerEvent) => e.preventDefault() // key row buttons must not take focus from xterm
  const arrow = (c: string) => (term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[') + c
</script>

<div class="term-wrap" class:sync={!!peers} style:background={theme.background} style:--pred-bg={theme.background} style:--pred-fg={theme.foreground}>
  <div class="term" class:viewing bind:this={el} role="region" aria-label="Terminal on {paneLabel(pane)}, {viewing ? 'view only' : 'drop files to upload'}" ondragover={dragover} ondrop={drop}></div>
  {#if mounted}
    <Commands bind:this={commands} {term} {pane} {searching} onstart={() => { pred.reset(); drawPred(); cmdStart = performance.now(); cmdTitle = '' }}
      onfinish={finished} {paste} {insert} />
    <Find bind:this={find} bind:showing={searching} {term} {pane} lastRange={() => commands.lastRange()} {visible} {focused} />
  {/if}
  {#if menu}
    <Menu {...menu} label="Terminal actions" onclose={() => (menu = null)} />
  {/if}
  {#if notice || uploads.length}
    <div class="term-notice" role="status">
      {#each uploads as t (t)}
        <span>{t.frac === 1 ? 'Finishing…' : t.step}{t.frac !== undefined ? ` ${Math.round(t.frac * 100)}%` : ''}</span>
        <button aria-label="Cancel upload of {t.label}" onclick={t.cancel}>Cancel</button>
      {/each}
      {#if notice}
        {notice.msg}
        <button onclick={notice.run}>{notice.action}</button>
      {/if}
    </div>
  {/if}
  {#if viewing && !notice}
    <div class="viewer" role="status">
      <span>{showViewHint ? 'View only — take over to send input.' : 'View only'}</span>
      <button class:primary={showViewHint} onclick={() => { connect(true); term.focus() }} title="Move keyboard and resize control to this window">Take over</button>
    </div>
  {/if}
  <div class="keys" role="toolbar" aria-label="Terminal keys">
    <button onpointerdown={keep} aria-label="Terminal actions" onclick={(e) => context(e.clientX, e.clientY)}>···</button>
    <button onpointerdown={keep} onclick={() => find.selectMode()}>Select</button>
    <button onpointerdown={keep} onclick={clipboard}>Paste</button>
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
  .term.viewing { overflow: auto; }
  .viewing :global(.xterm) { width: max-content; }
  .viewer { flex: none; display: flex; align-items: center; justify-content: space-between; gap: 6px; padding: 3px 8px; border-top: 1px solid var(--line); background: var(--bg3); color: var(--muted); }
  .viewer button { flex: none; padding: 3px 8px; }
  .sync::after { content: ''; position: absolute; inset: 0; box-shadow: inset 0 0 0 2px var(--orange); pointer-events: none; z-index: 9; }
  .keys { display: none; flex: none; gap: 4px; padding: 4px; overflow-x: auto; background: var(--bg3); border-top: 1px solid var(--line); }
  @media (pointer: coarse) {
    .term-wrap:not(:has(.viewing, :global(.selection))) .keys { display: flex; }
    .keys button { min-height: 40px; }
    .term-notice { bottom: 56px; }
  }
  .keys button { flex: none; min-width: 38px; padding: 6px 8px; font-family: var(--mono); }
  .keys button[aria-pressed='true'] { background: var(--accent); color: var(--on-color); }
  /* xterm.css paints the viewport black, which shows as a dark fringe at fractional edges of light themes */
  .term :global(.xterm-viewport) { background-color: transparent; }
  .term :global(.pred) { position: absolute; inset: 0; z-index: 7; pointer-events: none; }
  .term :global(.pred span) { position: absolute; white-space: pre; background: var(--pred-bg); color: color-mix(in srgb, var(--pred-fg) 60%, var(--pred-bg)); text-decoration: underline; }
</style>
