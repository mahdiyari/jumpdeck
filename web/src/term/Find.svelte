<script lang="ts">
  import { onMount, tick, untrack } from 'svelte'
  import type { Terminal, IMarker } from '@xterm/xterm'
  import Icon from '../Icon.svelte'
  import { hostName, termStatus } from '../state.svelte'
  import { watchBack } from '../viewport.svelte'
  import { focusPane, paneName, paneOf, ws, type Pane } from '../workspace.svelte'
  import { copyText } from '../util'
  import { terms, type FindOptions } from './registry'
  import { highlight, nearest, pattern, position, scan, type Range, type Result } from './find'

  let { term, pane, lastRange, visible, focused, showing = $bindable() }: {
    term: Terminal; pane: Pane; lastRange: () => Range | undefined; visible: boolean; focused: boolean; showing: boolean
  } = $props()

  let field = $state<HTMLInputElement>()
  let options = $state<FindOptions>({ query: '', regex: false, exact: false, word: false })
  let scope = $state('pane')
  const all = $derived(scope === 'all')
  const unloaded = $derived(all && showing ? ws.panes.filter((p) => p.type === 'term' && !termStatus[p.key]) : [])
  let results = $state.raw<Result[]>([])
  let current = $state(0)
  let busy = $state(false)
  let error = $state('')
  const count = $derived(results.reduce((n, r) => n + r.count, 0))
  const groups = $derived(all ? results.flatMap((r) => {
    const p = paneOf(r.key)
    return p ? [{ pane: p, result: r }] : []
  }) : [])
  let list = $state<HTMLDivElement>()!
  const highlighting = $derived(!all && !!results.length)
  let canvas = $state<HTMLCanvasElement>()
  let below = $state(false)
  let selecting = $state(false)
  let selected = $state(false)
  let extend = $state(false)
  let backwards = false
  let up = $state(false)
  let unread = $state(false)

  $effect(() => {
    if (visible && focused && (showing || selecting || selected)) return watchBack(() => {
      term.clearSelection()
      showing = selecting = false
    })
  })

  export function open(from?: FindOptions) {
    if (from) options = from, scope = 'pane'
    selecting = false
    showing = true
    tick().then(() => field?.select())
  }

  export function close() {
    showing = selecting = false
    if (visible && focused) term.focus()
  }

  $effect(() => {
    if (!visible || !focused) {
      showing = selecting = false
    } else if (showing && field) {
      // A newly focused pane also focuses xterm on the next frame.
      const id = requestAnimationFrame(() => field?.focus())
      return () => cancelAnimationFrame(id)
    }
  })

  function reveal() {
    const result = results[0]
    if (!result || all) return
    const row = Math.floor(position(result, current, term.cols) / term.cols)
    term.scrollToLine(Math.max(0, row - Math.floor(term.rows / 2)))
  }

  // Keep the previous results usable while output streams. Refresh at most once per interval,
  // never interrupt an in-flight scan for output, and never move the viewport on refresh.
  $effect(() => {
    results = []
    current = 0
    busy = false
    error = ''
    if (!showing || !options.query) return
    let re: RegExp
    try {
      re = pattern(options)
    } catch {
      error = 'Invalid regular expression'
      return
    }
    const summary = all
    const last = scope === 'last'
    const targets = summary ? ws.panes.filter((p) => p.type === 'term' && termStatus[p.key]).sort((a, b) => a.hostId - b.hostId).flatMap((p) => {
      const t = terms.get(p.key)
      return t ? [{ key: p.key, term: t.term }] : []
    }) : [{ key: pane.key, term }]
    let dirty = false
    let running = false
    let revealed = false
    let cancel: (() => void) | undefined
    let timer: number | undefined
    busy = true
    function refresh() {
      dirty = true
      if (!running && !timer) timer = window.setTimeout(run, 500)
    }
    function run() {
      timer = undefined
      dirty = false
      const range = last ? lastRange() : undefined
      if (last && !range) {
        for (const r of results) r.dispose()
        results = []
        busy = false
        error = 'No last command output available'
        return
      }
      running = true
      cancel = scan(targets, re, summary, range, (next, message) => {
        running = false
        const old = results[0]
        const first = next[0]
        if (summary) current = Math.max(0, next.findIndex((r) => r.key === results[current]?.key))
        else if (first) current = old ? nearest(first, position(old, current, term.cols), term.cols) : first.count - 1
        for (const r of results) r.dispose()
        results = next
        if (first && !revealed) {
          reveal()
          revealed = true
        }
        busy = false
        error = message ?? ''
        if (message) for (const sub of subs) sub.dispose()
        else if (dirty) refresh()
      })
    }
    const subs = targets.flatMap(({ term: t }) => [t.onWriteParsed(refresh), t.onResize(refresh)])
    timer = window.setTimeout(run, 80)
    return () => {
      clearTimeout(timer)
      if (running) cancel?.()
      untrack(() => results.forEach((r) => r.dispose()))
      for (const sub of subs) sub.dispose()
    }
  })

  $effect(() => {
    if (highlighting) {
      const layer = document.createElement('canvas')
      canvas = layer
      layer.className = 'term-matches'
      layer.setAttribute('aria-hidden', 'true')
      term.element!.querySelector('.xterm-screen')!.append(layer)
      return () => {
        layer.remove()
        canvas = undefined
      }
    }
  })

  function draw() {
    if (highlighting && canvas) {
      const row = Math.floor(position(results[0], current, term.cols) / term.cols) - term.buffer.active.viewportY
      below = row >= 0 && row < 5 && term.rows >= 10
      highlight(canvas, term, results[0], current)
    }
  }
  $effect(draw)

  function step(delta: number) {
    const n = all ? groups.length : count
    if (!n) return
    current = (current + delta + n) % n
    if (all) list.querySelectorAll('button')[current]?.scrollIntoView({ block: 'nearest' })
    else reveal()
    field?.focus()
  }

  function jump(key: string) {
    const target = terms.get(key)
    if (!target) return
    showing = false
    focusPane(key)
    target.find({ ...options })
  }

  function searchKey(e: KeyboardEvent) {
    if (e.isComposing) return
    if (e.key === 'Escape') close()
    else if (e.target !== field) return
    else if (e.key === 'Enter' && all) {
      if (groups[current]) jump(groups[current].pane.key)
    } else if (e.key === 'Enter' && e.ctrlKey && count) selectMode()
    else if (e.key === 'Enter' || e.key === 'F3') step(e.shiftKey ? -1 : 1)
    else if (e.key === 'ArrowUp' || e.key === 'ArrowDown') step(e.key === 'ArrowUp' ? -1 : 1)
    else return
    e.preventDefault()
  }

  export function selectMode() {
    if (showing && !all && results[0]) {
      const start = position(results[0], current, term.cols)
      const end = position(results[0], current, term.cols, true)
      if (start >= 0 && end <= term.buffer.active.length * term.cols) {
        reveal()
        term.select(start % term.cols, Math.floor(start / term.cols), end - start)
      }
    }
    showing = false
    selecting = true
    extend = backwards = false
    if (!term.hasSelection()) {
      const b = term.buffer.active
      const x = up ? 0 : Math.min(b.cursorX, term.cols - 1)
      const y = up ? b.viewportY + Math.floor(term.rows / 2) : b.baseY + b.cursorY
      term.select(x, y, b.getLine(y)?.getCell(x)?.getWidth() || 1)
    }
    term.focus()
  }

  function copy() {
    const text = term.getSelection()
    if (text) copyText(text)
    close()
  }

  // Derive both ends from xterm's selection so scrollback trimming moves them with the text.
  export function key(e: KeyboardEvent): boolean {
    if (!selecting && !(showing && e.key === 'Escape')) return false
    e.preventDefault()
    if (e.key === 'Escape') close()
    else if (e.key === 'Enter' || e.key === 'y' || ((e.ctrlKey || e.metaKey) && e.code === 'KeyC')) copy()
    else if (e.key === ' ' || e.key === 'v') extend = !extend
    else if ((e.ctrlKey || e.metaKey) && e.code === 'KeyA') term.selectAll()
    else move(e)
    return true
  }

  function move(e: Pick<KeyboardEvent, 'key' | 'ctrlKey' | 'shiftKey'>) {
    const range = term.getSelectionPosition()
    if (!range) return selectMode()
    const { rows, cols } = term
    const b = term.buffer.active
    const bottom = b.length * cols - 1
    const first = Math.min(bottom, range.start.y * cols + range.start.x)
    const last = Math.min(bottom, range.end.y * cols + range.end.x - 1)
    const anchor = backwards ? last : first
    let cell = backwards ? first : last
    const width = (pos: number) => b.getLine(Math.floor(pos / cols))!.getCell(pos % cols)!.getWidth()
    if (!width(cell)) cell--
    switch (e.key) {
      case 'ArrowLeft': case 'h': cell--; break
      case 'ArrowRight': case 'l': cell += width(cell); break
      case 'ArrowUp': case 'k': cell -= cols; break
      case 'ArrowDown': case 'j': cell += cols; break
      case 'PageUp': cell -= (rows - 1) * cols; break
      case 'PageDown': cell += (rows - 1) * cols; break
      case 'Home': cell = e.ctrlKey ? 0 : cell - cell % cols; break
      case 'End': cell = e.ctrlKey ? bottom : cell - cell % cols + cols - 1; break
      default: return
    }
    cell = Math.max(0, Math.min(cell, bottom))
    if (!width(cell)) cell--
    const from = extend || e.shiftKey ? anchor : cell
    const start = Math.min(from, cell)
    const end = Math.max(from, cell)
    backwards = cell < from
    term.select(start % cols, Math.floor(start / cols), end - start + (width(end) || 1))
    const y = Math.floor(cell / cols)
    if (y < b.viewportY) term.scrollToLine(y)
    else if (y >= b.viewportY + rows) term.scrollToLine(y - rows + 1)
  }

  onMount(() => {
    let pin: IMarker | undefined
    let dragging = false
    function pinSelection() {
      selected = term.hasSelection()
      pin?.dispose()
      const b = term.buffer.active
      if (b.type === 'normal' && b.viewportY === b.baseY && (dragging || term.hasSelection())) pin = term.registerMarker(-b.cursorY)
      else pin = undefined
    }
    function down(e: MouseEvent) {
      if (e.button || (term.modes.mouseTrackingMode !== 'none' && !e.shiftKey)) return
      dragging = true
      pinSelection()
      window.addEventListener('mouseup', released, { once: true })
    }
    function released() {
      dragging = false
      pinSelection()
    }
    function scroll() {
      const b = term.buffer.active
      up = b.viewportY < b.baseY
      if (!up) unread = false
      if (canvas) draw()
    }
    scroll()
    const el = term.element!
    el.addEventListener('mousedown', down)
    const subs = [term.onSelectionChange(pinSelection), term.onScroll(scroll), term.onResize(scroll), term.onWriteParsed(() => {
      // A drag starting at the live edge would otherwise chase every new line. Once scrolled
      // back, xterm itself tracks both the viewport and the selection as the buffer trims.
      if (pin && (pin.isDisposed || up || term.buffer.active.viewportY !== pin.line)) {
        if (!up && !pin.isDisposed) {
          term.scrollToLine(pin.line)
          unread = true
        }
        pin.dispose()
        pin = undefined
      }
      if (up && !unread) unread = true
    })]
    return () => {
      pin?.dispose()
      for (const sub of subs) sub.dispose()
      el.removeEventListener('mousedown', down)
      window.removeEventListener('mouseup', released)
    }
  })
</script>

{#if showing}
  <div class="term-search" class:below={highlighting && below} role="toolbar" tabindex="-1" aria-label="Terminal search" onkeydown={searchKey}>
    <div class="controls">
      <input bind:this={field} bind:value={options.query} aria-label="Search terminal" placeholder="Search" spellcheck="false" autocomplete="off" autocapitalize="off" />
      <span role="status" class="muted">{busy ? '…' : !options.query || error ? '' : !count ? 'No matches' : all ? `${count} matches` : `${current + 1}/${count}`}</span>
      <button class="icon" aria-label="Previous match" title="Previous (Shift+Enter)" disabled={!count} onclick={() => step(-1)}><Icon name="chevron-up" /></button>
      <button class="icon" aria-label="Next match" title="Next (Enter)" disabled={!count} onclick={() => step(1)}><Icon name="chevron-down" /></button>
      <button class="icon" aria-label="Close search" title="Close (Esc)" onclick={close}><Icon name="x" /></button>
    </div>
    <div class="controls">
      <select aria-label="Search in" bind:value={scope}>
        <option value="pane">This terminal</option>
        <option value="last">Last command output</option>
        <option value="all">All open terminals</option>
      </select>
      <button title="Match case" aria-label="Match case" aria-pressed={options.exact} onclick={() => (options.exact = !options.exact)}>Aa</button>
      <button title="Whole word" aria-label="Whole word" aria-pressed={options.word} onclick={() => (options.word = !options.word)}><u>ab</u></button>
      <button title="Regular expression" aria-label="Regular expression" aria-pressed={options.regex} onclick={() => (options.regex = !options.regex)}>.*</button>
      {#if !all}
        <button class="icon" title="Select match (Ctrl+Enter)" aria-label="Select match" disabled={!count} onclick={selectMode}><Icon name="copy" /></button>
      {/if}
    </div>
    {#if error}<span class="error" role="status">{error}</span>{/if}
    {#if unloaded.length}
      <details>
        <summary>{unloaded.length} not loaded · open to search</summary>
        {#each unloaded as p (p.key)}
          <button onclick={() => {
            showing = false
            focusPane(p.key)
            tick().then(() => terms.get(p.key)?.find({ ...options }))
          }}>{paneName(p)}</button>
        {/each}
      </details>
    {/if}
    {#if groups.length}
      <div class="results" bind:this={list}>
        {#each groups as { pane: p, result }, i (p.key)}
          {#if p.hostId !== groups[i - 1]?.pane.hostId}<h3>{hostName(p.hostId)}</h3>{/if}
          <button aria-current={i === current} onclick={() => jump(p.key)}>
            <span>{paneName(p)}{termStatus[p.key]?.title ? `: ${termStatus[p.key].title}` : ''}</span><span class="count">{result.count}</span>
            <code>{result.preview}</code>
          </button>
        {/each}
      </div>
    {/if}
  </div>
{:else if selecting}
  <div class="term-search selection" role="status">
    <span>Arrows move · Shift extends · Space {extend ? 'unlocks' : 'locks'} selection</span>
    <div class="touch-move">
      <button aria-pressed={extend} onclick={() => (extend = !extend)}>Extend</button>
      {#each [['←', 'Left'], ['↑', 'Up'], ['↓', 'Down'], ['→', 'Right']] as [label, direction] (direction)}
        <button aria-label="Select {direction}" onclick={() => move({ key: `Arrow${direction}`, shiftKey: false, ctrlKey: false })}>{label}</button>
      {/each}
    </div>
    <button onclick={copy}>Copy (Enter)</button>
    <button class="icon" onclick={close} aria-label="Leave selection mode" title="Leave selection (Esc)"><Icon name="x" /></button>
  </div>
{/if}
{#if up}
  <button class="bottom" class:unread aria-label="{unread ? 'New output. ' : ''}Scroll to bottom" onclick={() => { term.scrollToBottom(); term.focus() }}>
    {#if unread}New output{/if}<Icon name="chevron-down" />
  </button>
{/if}

<style>
  .term-search { width: min(360px, calc(100% - 24px)); max-height: calc(100% - var(--keys-height, 0px) - 12px); overflow: auto; flex-direction: column; gap: 4px; background: var(--bg2); box-shadow: 0 3px 12px var(--shadow); }
  .controls, .selection { display: flex; flex-direction: row; align-items: center; gap: 3px; font-size: 12px; }
  .controls input, select { flex: 1; min-width: 0; }
  .controls button[aria-pressed='true'], .unread { background: var(--accent); color: var(--on-color); }
  .controls span { white-space: nowrap; font-variant-numeric: tabular-nums; }
  .below { top: auto; bottom: calc(var(--keys-height, 0px) + 6px); }
  @container (min-width: 560px) and (max-height: 160px) {
    .term-search:not(.selection) { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); width: min(720px, calc(100% - 24px)); }
    .results, .error { grid-column: 1 / -1; }
  }
  .selection { font-size: 11px; }
  .touch-move { display: none; }
  :global([data-touch-ui]) .selection { flex-wrap: wrap; }
  :global([data-touch-ui]) .selection span { display: none; }
  :global([data-touch-ui]) .touch-move { display: flex; gap: 2px; }
  .touch-move button { min-width: 44px; min-height: 44px; }
  .touch-move [aria-pressed=true] { background: var(--primary); color: var(--on-primary); }
  details button { display: block; width: 100%; text-align: left; overflow-wrap: anywhere; }
  summary { cursor: pointer; color: var(--muted); }
  :global([data-touch-ui]) :is(.term-search button, select, input, summary) { min-height: 44px; min-width: 44px; }
  :global([data-touch-ui]) summary { padding: 12px 4px; }
  :global([data-touch-ui]) .controls :is(input, select) { min-width: 0; }
  :global([data-touch-ui]) .controls { flex-wrap: wrap; }
  :global([data-touch-ui]) .controls span { max-width: 30%; overflow-wrap: anywhere; white-space: normal; }
  :global([data-touch-ui]) .controls input { flex-basis: 72px; }
  :global([data-touch-ui]) .controls select { flex-basis: 112px; }
  .results { overflow-y: auto; }
  .results h3 { margin: 6px 4px 2px; font-size: 11px; }
  .results button { display: grid; grid-template-columns: 1fr auto; width: 100%; text-align: left; border: 0; background: none; }
  .results button[aria-current='true'] { background: var(--primary); color: var(--on-primary); }
  .results code, .results span { overflow: hidden; text-overflow: ellipsis; }
  .results code { grid-column: 1 / -1; }
  .count { color: var(--fg); }
  .bottom { position: absolute; right: 16px; bottom: calc(var(--keys-height, 0px) + 10px); z-index: 10; display: flex; align-items: center; gap: 4px; border-radius: 16px; box-shadow: 0 2px 6px var(--shadow); }
  .below ~ .bottom { bottom: auto; top: 10px; }
  :global([data-touch-ui]) .bottom { min-height: 44px; min-width: 44px; padding-inline: 12px; justify-content: center; }
  :global(.term-matches) { position: absolute; inset: 0; z-index: 6; width: 100%; height: 100%; image-rendering: pixelated; pointer-events: none; }
</style>
