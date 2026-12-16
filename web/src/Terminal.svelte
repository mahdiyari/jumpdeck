<script lang="ts">
  import { onMount } from 'svelte'
  import { Terminal } from '@xterm/xterm'
  import { FitAddon } from '@xterm/addon-fit'
  import { WebglAddon } from '@xterm/addon-webgl'
  import { SearchAddon } from '@xterm/addon-search'
  import { WebLinksAddon } from '@xterm/addon-web-links'
  import '@xterm/xterm/css/xterm.css'
  import { api, type Session, type Tab } from './state.svelte'
  import { copyText } from './util'

  let { tab = $bindable(), visible }: { tab: Tab; visible: boolean } = $props()

  const HIGH = 512 * 1024
  const LOW = 128 * 1024
  const enc = new TextEncoder()

  let el: HTMLDivElement
  let searchInput = $state<HTMLInputElement>()
  let searching = $state(false)
  let query = $state('')
  let notice = $state<null | { msg: string; action: string; run: () => void }>(null)

  let term: Terminal
  let fit: FitAddon
  let search: SearchAddon
  let ws: WebSocket | null = null
  let disposed = false
  let ended = false
  let attempts = 0
  let timer: ReturnType<typeof setTimeout> | undefined
  let gen = 0
  let pending = 0
  let paused = false

  const send = (m: object) => ws?.readyState === WebSocket.OPEN && ws.send(JSON.stringify(m))
  const sendBytes = (b: Uint8Array<ArrayBuffer>) => ws?.readyState === WebSocket.OPEN && ws.send(b)

  function fitNow() {
    if (el.clientWidth && el.clientHeight) fit.fit()
  }

  async function start() {
    notice = null
    ended = false
    if (!tab.sessionId) {
      fitNow()
      try {
        const s = await api<Session>('POST', '/api/sessions', { hostId: tab.hostId, cols: term.cols, rows: term.rows, ...(tab.cwd ? { cwd: tab.cwd } : {}) })
        tab.sessionId = s.id
      } catch (e) {
        if (!disposed) notice = { msg: (e as Error).message, action: 'Retry', run: start }
        return
      }
    }
    connect()
  }

  function restart() {
    tab.sessionId = undefined
    start()
  }

  function connect() {
    if (disposed) return
    clearTimeout(timer)
    const old = ws
    ws = null
    old?.close()
    term.reset()
    const g = ++gen
    pending = 0
    paused = false
    const sock = (ws = new WebSocket(`${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws/sessions/${tab.sessionId}`))
    sock.binaryType = 'arraybuffer'
    sock.onopen = () => {
      attempts = 0
      notice = null
      send({ type: 'resize', cols: term.cols, rows: term.rows })
    }
    sock.onmessage = (e) => {
      if (typeof e.data === 'string') {
        const m = JSON.parse(e.data)
        if (m.type === 'exit') {
          ended = true
          term.write(`\r\n\x1b[2m[session ended${m.code ? `, exit code ${m.code}` : ''}]\x1b[0m\r\n`)
          notice = { msg: 'Session ended', action: 'Restart', run: restart }
        }
        return
      }
      const d = new Uint8Array(e.data)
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
    sock.onclose = (e) => {
      if (sock !== ws || disposed || ended) return
      ws = null
      if (e.code === 4404) notice = { msg: 'Session no longer exists', action: 'New session', run: restart }
      else if (e.code === 4000) notice = { msg: 'Attached in another window', action: 'Take over', run: connect }
      else {
        const delay = Math.min(10000, 1000 * 2 ** attempts++)
        notice = { msg: `Disconnected, reconnecting in ${delay / 1000}s`, action: 'Reconnect now', run: connect }
        timer = setTimeout(connect, delay)
      }
    }
  }

  onMount(() => {
    term = new Terminal({
      fontFamily: 'ui-monospace, "Cascadia Mono", "JetBrains Mono", "SF Mono", Menlo, Consolas, "DejaVu Sans Mono", "Liberation Mono", monospace',
      fontSize: 13,
      cursorBlink: true,
      scrollback: 10000,
      theme: { background: '#111318', foreground: '#d4d7dd', cursor: '#d4d7dd', selectionBackground: '#3a4a66' },
    })
    fit = new FitAddon()
    search = new SearchAddon()
    term.loadAddon(fit)
    term.loadAddon(search)
    term.loadAddon(new WebLinksAddon())
    term.open(el)
    try {
      const gl = new WebglAddon()
      gl.onContextLoss(() => gl.dispose())
      term.loadAddon(gl)
    } catch {}

    term.onData((d) => sendBytes(enc.encode(d)))
    term.onBinary((d) => sendBytes(Uint8Array.from(d, (c) => c.charCodeAt(0))))
    term.onResize(({ cols, rows }) => send({ type: 'resize', cols, rows }))
    term.attachCustomKeyEventHandler((e) => {
      if (e.type !== 'keydown' || !e.ctrlKey || !e.shiftKey || e.altKey) return true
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
      return true
    })

    const ro = new ResizeObserver(fitNow)
    ro.observe(el)
    const ping = setInterval(() => send({ type: 'ping' }), 20000)
    start()

    return () => {
      disposed = true
      clearTimeout(timer)
      clearInterval(ping)
      ro.disconnect()
      ws?.close()
      term.dispose()
    }
  })

  $effect(() => {
    if (visible)
      requestAnimationFrame(() => {
        fitNow()
        term.focus()
      })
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
</script>

<div class="term-wrap">
  <div class="term" bind:this={el}></div>
  {#if searching}
    <div class="term-search">
      <input bind:this={searchInput} bind:value={query} onkeydown={searchKey} placeholder="Search" aria-label="Search terminal" />
      <button class="icon" aria-label="Previous match" onclick={() => search.findPrevious(query)}>↑</button>
      <button class="icon" aria-label="Next match" onclick={() => search.findNext(query)}>↓</button>
      <button class="icon" aria-label="Close search" onclick={closeSearch}>×</button>
    </div>
  {/if}
  {#if notice}
    <div class="term-notice" role="status">
      {notice.msg}
      <button onclick={notice.run}>{notice.action}</button>
    </div>
  {/if}
</div>
