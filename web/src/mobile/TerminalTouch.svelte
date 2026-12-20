<script lang="ts">
  import { onMount } from 'svelte'
  import type { Terminal } from '@xterm/xterm'
  import Icon from '../Icon.svelte'
  import { prefs, toast } from '../state.svelte'
  import { copyText } from '../util'
  import { viewport } from '../viewport.svelte'

  type CopyItem = { label: string; text: () => string }
  let { term, viewing, fontSize, position, tapFile, hold, keys, font, zoom, find, more, copyAt }: {
    term: Terminal
    viewing: boolean
    fontSize: number
    /** Called as a tap starts: a function that moves the shell cursor to a cell, if that's safe now. */
    position: () => ((cell: number) => void) | undefined
    tapFile: (cell: number, touch: Touch) => boolean
    /** Pause output while a finger shapes the selection. */
    hold: (on: boolean) => void
    /** Input for a full-screen application (scrolling without mouse reporting). */
    keys: (data: string) => void
    font: (size: number) => void
    zoom: (scale: number, x: number, y: number) => void
    find: (text: string) => void
    more: (x: number, y: number) => void
    copyAt: (row: number) => CopyItem[]
  } = $props()

  const LONG_PRESS = 450 // ms
  const SLOP = 8 // px a tap may wander
  const FLICK = 0.3 // px/ms at release to keep scrolling
  const FRICTION = 0.997 // velocity kept per ms of momentum

  let layer: HTMLDivElement
  let screen: HTMLElement
  type Spot = { x: number; y: number }
  let marks = $state<{ start?: Spot; end?: Spot; bar: number; row: number; extra: CopyItem[] } | null>(null)
  let loupe = $state<{ x: number; y: number; cells: { ch: string; on: boolean; here: boolean }[] } | null>(null)
  let thumb = $state<number | null>(null)
  let shaping = $state(false) // a finger or handle is changing the selection

  const buf = () => term.buffer.active
  const local = () => buf().type === 'normal' && term.modes.mouseTrackingMode === 'none'
  const clamp = (n: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, n))
  const rect = () => screen.getBoundingClientRect()

  function cellAt(x: number, y: number) {
    const r = rect()
    const col = clamp(Math.floor((x - r.left) * term.cols / r.width), 0, term.cols - 1)
    const row = clamp(Math.floor((y - r.top) * term.rows / r.height), 0, term.rows - 1)
    return (buf().viewportY + row) * term.cols + col
  }

  const widthAt = (cell: number) => buf().getLine(Math.floor(cell / term.cols))?.getCell(cell % term.cols)?.getWidth() ?? 1
  // The cell where the character covering this cell starts: wide characters span two.
  const lead = (cell: number) => (cell > 0 && widthAt(cell) === 0 ? cell - 1 : cell)

  function select(a: number, b: number) {
    const first = lead(Math.min(a, b)), last = lead(Math.max(a, b))
    term.select(first % term.cols, Math.floor(first / term.cols), last - first + (widthAt(last) || 1))
  }

  // From xterm's own selection, so trimmed scrollback and reflow carry both ends along.
  function selected(): [number, number] | undefined {
    const r = term.getSelectionPosition()
    if (!r) return
    const first = r.start.y * term.cols + r.start.x
    const last = r.end.y * term.cols + r.end.x - 1
    return last >= first ? [first, last] : undefined
  }

  // The logical line around a row, joining soft-wrapped rows, with the cell behind each UTF-16 unit.
  function line(row: number) {
    const b = buf()
    let top = row, bottom = row
    while (top > 0 && row - top < 64 && b.getLine(top)?.isWrapped) top--
    while (bottom - row < 64 && b.getLine(bottom + 1)?.isWrapped) bottom++
    const cell = b.getNullCell()
    const at: number[] = []
    let text = ''
    for (let y = top; y <= bottom; y++) {
      const l = b.getLine(y)
      if (!l) break
      for (let x = 0; x < term.cols; x++) {
        l.getCell(x, cell)
        if (!cell.getWidth()) continue
        const ch = cell.getChars() || ' '
        text += ch
        for (let i = 0; i < ch.length; i++) at.push(y * term.cols + x)
      }
    }
    return { text, at }
  }

  // What people copy from a terminal: a URL, else a path, address or word without the punctuation around it.
  function word(cell: number): [number, number] {
    const { text, at } = line(Math.floor(cell / term.cols))
    const i = at.findLastIndex((c) => c <= cell)
    if (i < 0 || /\s/.test(text[i])) return [cell, cell]
    for (const m of text.matchAll(/\b(?:https?|ftp|file|ssh):\/\/[^\s"'<>`]+/g)) {
      let end = m.index + m[0].length - 1
      if (i < m.index || i > end) continue
      while (end > i && /[.,;:!?'")\]}>]/.test(text[end])) end--
      return [at[m.index], at[end]]
    }
    let s = i, e = i
    while (s > 0 && !/\s/.test(text[s - 1])) s--
    while (e < text.length - 1 && !/\s/.test(text[e + 1])) e++
    while (s < i && /[([{<"'`]/.test(text[s])) s++
    while (e > i && /[)\]}>"'`,;:.!?]/.test(text[e])) e--
    return [at[s], at[e]]
  }

  // Selection shaping, shared by the finger after a long press and by the handles.
  let fixed: [number, number] = [0, 0]
  let finger: Spot = { x: 0, y: 0 }
  let autoDir = 0
  let autoTimer: number | undefined

  function shapeTo(x: number, y: number) {
    finger = { x, y }
    const r = rect(), h = r.height / term.rows
    autoDir = local() ? (y < r.top + h / 2 ? -1 : y > r.bottom - h / 2 ? 1 : 0) : 0
    if (!autoDir) stopAuto()
    else autoTimer ??= window.setInterval(() => {
      term.scrollLines(autoDir)
      extend()
    }, 60)
    extend()
  }

  function stopAuto() {
    clearInterval(autoTimer)
    autoTimer = undefined
  }

  function extend() {
    const c = cellAt(finger.x, finger.y)
    if (c < fixed[0]) select(c, fixed[1])
    else select(fixed[0], Math.max(c, fixed[1]))
    magnify(c)
  }

  // Text above the finger, from the grid: the same with the DOM and WebGL renderers.
  function magnify(cell: number) {
    const b = buf(), row = Math.floor(cell / term.cols), l = b.getLine(row)
    if (!l) return
    const sel = selected(), here = lead(cell), from = clamp(cell % term.cols - 10, 0, Math.max(0, term.cols - 21))
    const nc = b.getNullCell()
    const cells = []
    for (let x = from; x < Math.min(term.cols, from + 21); x++) {
      if (!l.getCell(x, nc)?.getWidth()) continue
      const at = row * term.cols + x
      cells.push({ ch: nc.getChars() || ' ', on: !!sel && at >= sel[0] && at <= sel[1], here: at === here })
    }
    const lr = layer.getBoundingClientRect()
    const top = finger.y - lr.top - 84
    loupe = { x: finger.x - lr.left, y: top < 4 ? finger.y - lr.top + 56 : top, cells }
  }

  function endShape() {
    stopAuto()
    loupe = null
    shaping = false
    hold(false)
    schedule()
  }

  // Touch gestures on the grid: tap, scroll with momentum, long-press selection, pinch.
  let kind: '' | 'tap' | 'scroll' | 'select' | 'pinch' = ''
  let x0 = 0, y0 = 0, lastX = 0, lastY = 0, carry = 0
  let samples: { t: number; y: number }[] = []
  let pressTimer: number | undefined
  let place: ((cell: number) => void) | undefined
  let start = 0
  let swallow = false // this touch stopped momentum or dismisses a selection, so it's not a tap
  let lined = false // the last drag moved scrollback, not a zoomed view
  let pinch = { dist: 1, x: 0, y: 0, scale: 1 }
  let fling = 0
  let showThumb = 0

  function cancel(e: TouchEvent) {
    if (e.cancelable) e.preventDefault()
    e.stopPropagation()
  }

  // Only fingers on the grid: a thumb holding an arrow key or resting on the action bar is no pinch.
  const fingers = (e: TouchEvent) => [...e.touches].filter((t) => screen.contains(t.target as Node))

  function begin(e: TouchEvent) {
    clearTimeout(pressTimer)
    const touches = fingers(e)
    if (touches.length === 2 && kind !== 'select') {
      const [a, b] = touches
      const r = rect()
      kind = 'pinch'
      pinch = { dist: Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY) || 1, x: (a.clientX + b.clientX) / 2, y: (a.clientY + b.clientY) / 2, scale: 1 }
      screen.style.transformOrigin = `${pinch.x - r.left}px ${pinch.y - r.top}px`
      return
    }
    if (touches.length !== 1) return
    if (kind === 'pinch') screen.style.transform = screen.style.transformOrigin = ''
    const t = touches[0]
    swallow = !!fling || term.hasSelection()
    stopFling()
    kind = 'tap'
    x0 = lastX = t.clientX
    y0 = lastY = t.clientY
    carry = 0
    samples = [{ t: e.timeStamp, y: t.clientY }]
    start = cellAt(x0, y0)
    place = swallow ? undefined : position()
    pressTimer = window.setTimeout(longPress, LONG_PRESS)
  }

  function longPress() {
    if (kind !== 'tap') return
    kind = 'select'
    shaping = true
    hold(true)
    fixed = word(cellAt(x0, y0))
    select(...fixed)
    finger = { x: x0, y: y0 }
    magnify(cellAt(x0, y0))
    navigator.vibrate?.(10)
  }

  function move(e: TouchEvent) {
    const touches = fingers(e)
    if (kind === 'pinch') {
      if (touches.length === 2) {
        const [a, b] = touches
        pinch.scale = clamp(Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY) / pinch.dist, 0.4, 3)
        // Preview only: the grid refits once, at the end, so a writer's PTY isn't resized on every step.
        screen.style.transform = `scale(${pinch.scale})`
      }
      return cancel(e)
    }
    if (!kind || touches.length !== 1) return
    const t = touches[0]
    if (kind === 'select') {
      shapeTo(t.clientX, t.clientY)
      return cancel(e)
    }
    if (kind === 'tap') {
      if (Math.hypot(t.clientX - x0, t.clientY - y0) < SLOP) return cancel(e)
      clearTimeout(pressTimer)
      place = undefined
      kind = 'scroll'
    }
    const dx = lastX - t.clientX, dy = lastY - t.clientY
    lastX = t.clientX
    lastY = t.clientY
    samples.push({ t: e.timeStamp, y: t.clientY })
    while (samples.length > 2 && e.timeStamp - samples[0].t > 100) samples.shift()
    pan(dx, dy, t)
    cancel(e)
  }

  function end(e: TouchEvent) {
    clearTimeout(pressTimer)
    if (kind === 'pinch') {
      if (fingers(e).length) return cancel(e)
      kind = ''
      screen.style.transform = screen.style.transformOrigin = ''
      const s = pinch.scale
      if (Math.abs(s - 1) > 0.05) {
        if (viewing) zoom(s, pinch.x, pinch.y)
        else font(Math.round(fontSize * s))
      }
      return cancel(e)
    }
    if (kind === 'select') {
      kind = ''
      endShape()
      if (prefs.copyOnSelect) copy(term.getSelection(), false)
      return cancel(e)
    }
    if (kind === 'scroll') {
      kind = ''
      const a = samples[0], b = samples[samples.length - 1]
      const v = b.t > a.t && e.timeStamp - b.t < 50 ? (a.y - b.y) / (b.t - a.t) : 0
      if (!viewport.reducedMotion && lined && local() && Math.abs(v) > FLICK) momentum(v / (rect().height / term.rows))
      return cancel(e)
    }
    if (kind === 'tap') {
      kind = ''
      // A tap that only stops momentum or dismisses a selection must not reach the shell or an application.
      if (swallow) {
        term.clearSelection()
        return cancel(e)
      }
      const t = e.changedTouches[0]
      if (cellAt(t.clientX, t.clientY) !== start) return
      if (local() && tapFile(start, t)) return cancel(e)
      place?.(start)
    }
  }

  function abort() {
    clearTimeout(pressTimer)
    if (kind === 'select') endShape()
    if (kind === 'pinch') screen.style.transform = screen.style.transformOrigin = ''
    kind = ''
  }

  function pan(dx: number, dy: number, t: Touch) {
    const box = term.element!.parentElement!
    lined = true
    // A view-only terminal zoomed past its fit scrolls like a picture.
    if (viewing) {
      box.scrollLeft += dx
      if (box.scrollHeight > box.clientHeight + 1) {
        box.scrollTop += dy
        lined = false
        return
      }
    }
    carry += dy / (rect().height / term.rows)
    const lines = Math.trunc(carry)
    carry -= lines
    if (lines) scroll(lines, t)
  }

  // Scrollback locally; otherwise the application scrolls, as with a mouse wheel on desktop.
  function scroll(lines: number, t?: Touch) {
    if (local()) {
      term.scrollLines(lines)
      showThumb = performance.now() + 1500
      return schedule()
    }
    if (!t) return
    if (viewing) return keys('')
    if (term.modes.mouseTrackingMode !== 'none') {
      const init = { deltaY: Math.sign(lines), deltaMode: WheelEvent.DOM_DELTA_LINE, clientX: t.clientX, clientY: t.clientY, bubbles: true, cancelable: true }
      for (let i = 0; i < Math.abs(lines); i++) screen.dispatchEvent(new WheelEvent('wheel', init))
    } else {
      keys(((term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[') + (lines < 0 ? 'A' : 'B')).repeat(Math.abs(lines)))
    }
  }

  function momentum(v: number) {
    let last = performance.now()
    const step = (now: number) => {
      const dt = Math.min(48, now - last)
      last = now
      carry += v * dt
      const lines = Math.trunc(carry)
      carry -= lines
      if (lines) scroll(lines)
      v *= FRICTION ** dt
      const b = buf()
      const done = Math.abs(v) < 0.003 || !local() || (v < 0 ? b.viewportY <= 0 : b.viewportY >= b.baseY)
      fling = done ? 0 : requestAnimationFrame(step)
    }
    fling = requestAnimationFrame(step)
  }

  function stopFling() {
    cancelAnimationFrame(fling)
    fling = 0
  }

  // Drags follow the pointer on the window: the handle or thumb being dragged may scroll out of the DOM.
  let dragging: AbortController | undefined
  function follow(e: PointerEvent, move: (e: PointerEvent) => void, up: () => void) {
    e.preventDefault()
    stopFling()
    dragging?.abort()
    const signal = (dragging = new AbortController()).signal
    const id = e.pointerId
    const done = (e: PointerEvent) => {
      if (e.pointerId !== id) return
      dragging?.abort()
      dragging = undefined
      up()
    }
    addEventListener('pointermove', (e) => e.pointerId === id && move(e), { signal })
    addEventListener('pointerup', done, { signal })
    addEventListener('pointercancel', done, { signal })
  }

  // Handles: drag either end; the other one stays put.
  let grab: Spot = { x: 0, y: 0 }
  function handleDown(e: PointerEvent, which: 'start' | 'end') {
    const sel = selected()
    const spot = which === 'start' ? marks?.start : marks?.end
    if (!sel || !spot || e.button) return
    follow(e, (e) => shapeTo(e.clientX - grab.x, e.clientY - grab.y), endShape)
    const r = rect(), lr = layer.getBoundingClientRect()
    const cw = r.width / term.cols, ch = r.height / term.rows
    // Keep the finger's offset from the cell it moves, so that cell stays in view above the finger.
    grab = { x: e.clientX - (lr.left + spot.x + (which === 'start' ? cw / 2 : -cw / 2)), y: e.clientY - (lr.top + spot.y - ch / 2) }
    fixed = which === 'start' ? [sel[1], sel[1]] : [sel[0], sel[0]]
    shaping = true
    hold(true)
  }

  // A thumb for long histories, shown while scrolling.
  let thumbGrab: number | undefined
  function thumbDown(e: PointerEvent & { currentTarget: HTMLElement }) {
    follow(e, thumbMove, thumbUp)
    thumbGrab = e.clientY - e.currentTarget.getBoundingClientRect().top
  }

  function thumbMove(e: PointerEvent) {
    if (thumbGrab === undefined) return
    const r = rect()
    const f = clamp((e.clientY - thumbGrab - r.top) / Math.max(1, r.height - 48), 0, 1)
    term.scrollToLine(Math.round(f * buf().baseY))
    showThumb = performance.now() + 1500
    schedule()
  }

  function thumbUp() {
    thumbGrab = undefined
    showThumb = performance.now() + 1500
    schedule()
  }

  let frame = 0
  let hideTimer: number | undefined
  function schedule() {
    frame ||= requestAnimationFrame(update)
  }

  function update() {
    frame = 0
    const b = buf(), r = rect(), lr = layer.getBoundingClientRect()
    const cw = r.width / term.cols, ch = r.height / term.rows
    const left = r.left - lr.left, top = r.top - lr.top
    const sel = viewport.touchUI ? selected() : undefined
    if (sel) {
      const spot = (cell: number, after: boolean): Spot | undefined => {
        const row = Math.floor(cell / term.cols) - b.viewportY
        const col = cell % term.cols + (after ? widthAt(cell) || 1 : 0)
        return row < 0 || row >= term.rows ? undefined : { x: left + col * cw, y: top + (row + 1) * ch }
      }
      const start = spot(sel[0], false), end = spot(sel[1], true)
      const above = start && start.y - ch - 52
      const bar = above !== undefined && above >= top ? above : end && end.y + 34 <= top + r.height - 44 ? end.y + 34 : top + 4
      const row = Math.floor(sel[0] / term.cols)
      marks = { start, end, bar, row, extra: marks?.row === row ? marks.extra : copyAt(row) }
    } else marks = null

    const now = performance.now()
    if (viewport.touchUI && b.type === 'normal' && b.baseY > term.rows * 3 && (thumbGrab !== undefined || now < showThumb)) {
      thumb = top + (b.viewportY / b.baseY) * Math.max(0, r.height - 48)
      clearTimeout(hideTimer)
      if (thumbGrab === undefined) hideTimer = window.setTimeout(schedule, showThumb - now + 20)
    } else thumb = null
  }

  async function copy(text: string, clear = true) {
    if (!text) return
    const ok = await copyText(text)
    toast(ok ? 'Copied' : 'Could not copy: the browser refused clipboard access')
    if (ok && clear) term.clearSelection()
  }

  onMount(() => {
    screen = term.element!.querySelector<HTMLElement>('.xterm-screen')!
    const box = term.element!.parentElement!
    const gesture = (e: Event) => e.preventDefault() // Safari's own pinch zoom
    screen.addEventListener('touchstart', begin, { passive: true })
    screen.addEventListener('touchmove', move, { passive: false, capture: true })
    screen.addEventListener('touchend', end, { passive: false })
    screen.addEventListener('touchcancel', abort)
    screen.addEventListener('gesturestart', gesture)
    box.addEventListener('scroll', schedule, { passive: true })
    const subs = [
      term.onSelectionChange(schedule),
      term.onResize(schedule),
      term.onRender(() => (marks || thumb !== null) && schedule()),
    ]
    return () => {
      abort()
      dragging?.abort()
      if (shaping) endShape()
      stopFling()
      stopAuto()
      cancelAnimationFrame(frame)
      clearTimeout(hideTimer)
      for (const sub of subs) sub.dispose()
      screen.removeEventListener('touchstart', begin)
      screen.removeEventListener('touchmove', move, { capture: true })
      screen.removeEventListener('touchend', end)
      screen.removeEventListener('touchcancel', abort)
      screen.removeEventListener('gesturestart', gesture)
      box.removeEventListener('scroll', schedule)
    }
  })

  $effect(() => {
    if (viewport.touchUI || !viewport.touchUI) schedule()
  })
</script>

<div class="touch-layer" bind:this={layer}>
  {#if marks}
    {#each [['start', marks.start], ['end', marks.end]] as const as [which, spot] (which)}
      {#if spot}
        <span class="handle {which}" style:left="{spot.x}px" style:top="{spot.y}px" aria-hidden="true" onpointerdown={(e) => handleDown(e, which)}></span>
      {/if}
    {/each}
    {#if !shaping}
      <div class="bar" role="toolbar" tabindex="-1" aria-label="Selection" style:top="{marks.bar}px" onpointerdown={(e) => e.preventDefault()}>
        <button onclick={() => copy(term.getSelection())}>Copy</button>
        <button onclick={() => marks && copy(line(marks.row).text.trimEnd())}>Copy line</button>
        {#each marks.extra as item (item.label)}
          <button onclick={() => copy(item.text())}>{item.label}</button>
        {/each}
        <button onclick={() => find(term.getSelection().trim().split('\n')[0].slice(0, 200))}>Find</button>
        <button class="icon" aria-label="More actions" onclick={(e) => more(e.clientX, e.clientY)}><Icon name="ellipsis" size={20} /></button>
      </div>
    {/if}
  {/if}
  {#if loupe}
    <div class="loupe" style:left="{loupe.x}px" style:top="{loupe.y}px" aria-hidden="true">
      {#each loupe.cells as c, i (i)}<span class:on={c.on} class:here={c.here}>{c.ch}</span>{/each}
    </div>
  {/if}
  {#if thumb !== null}
    <span class="thumb" style:top="{thumb}px" aria-hidden="true" onpointerdown={thumbDown}></span>
  {/if}
</div>

<style>
  .touch-layer { position: absolute; inset: 0; z-index: 8; pointer-events: none; overflow: clip; }
  .touch-layer > * { pointer-events: auto; position: absolute; }
  /* 44px targets; the visible knob hangs from the selection edge. */
  .handle { width: 44px; height: 44px; margin-left: -22px; touch-action: none; }
  .handle::before { content: ''; position: absolute; left: 21px; top: -1.2em; width: 2px; height: 1.2em; background: var(--accent); }
  .handle::after { content: ''; position: absolute; left: 14px; top: 0; width: 16px; height: 16px; border-radius: 0 50% 50% 50%; background: var(--accent); }
  .handle.end::after { border-radius: 50% 0 50% 50%; }
  .bar { left: 8px; right: 8px; margin: 0 auto; width: max-content; max-width: calc(100% - 16px); display: flex; overflow-x: auto; scrollbar-width: none;
    background: var(--bg2); border: 1px solid var(--line); border-radius: 10px; box-shadow: 0 4px 14px var(--shadow); }
  .bar button { flex: none; min-height: 44px; min-width: 44px; padding: 0 12px; background: none; border: 0; border-radius: 0; font-size: 14px; }
  .bar button + button { border-left: 1px solid var(--line); }
  .bar button:active { background: var(--hover); }
  :global(.term-wrap:has(.term-search.selection)) .bar { display: none; }
  .loupe { transform: translateX(-50%); padding: 4px 6px; white-space: pre; font: 22px/1.3 var(--mono); background: var(--bg2); border: 1px solid var(--line); border-radius: 8px; box-shadow: 0 4px 14px var(--shadow); pointer-events: none; }
  .loupe .on { background: color-mix(in srgb, var(--accent) 35%, transparent); }
  .loupe .here { box-shadow: inset 0 -3px var(--accent); }
  .thumb { right: 0; width: 28px; height: 48px; touch-action: none; border-radius: 8px 0 0 8px; background: color-mix(in srgb, var(--fg) 35%, transparent); }
  .thumb::after { content: ''; position: absolute; inset: 14px 9px; border-block: 2px solid var(--bg); }
</style>
