<script lang="ts">
  import { onMount, tick, untrack } from 'svelte'
  import type { Terminal, IMarker } from '@xterm/xterm'
  import type { Pane } from '../workspace.svelte'
  import { prefs, termStatus, toast } from '../state.svelte'
  import { copyText } from '../util'
  import Menu, { type MenuItem } from '../Menu.svelte'
  import Icon from '../Icon.svelte'
  import { hint } from './shortcuts'
  import { remember } from './history'
  import CommandPicker from './CommandPicker.svelte'

  let { term, pane, searching, onstart, onfinish, paste, insert }: {
    term: Terminal
    pane: Pane
    searching: boolean
    onstart: () => void
    onfinish: (code: number) => void
    paste: (text: string) => void
    insert: (command: string) => string | undefined
  } = $props()

  type Point = { mark: IMarker; x: number }
  type Command = { prompt: IMarker; cwd?: string; input?: Point; output?: Point; end?: Point; code?: number; ms?: number; folded?: boolean }
  type Mark = { cmd: Command; row: number; folded: boolean }
  type Fold = { cmd: Command; row: number; lines: number; context: string }
  const commands: Command[] = []
  let replay = false
  let started: number | undefined
  let dirty = false
  let previous = -1
  let previousPrompt: number | undefined
  let selected = false
  let picker = $state<string>()
  let marks = $state.raw<Mark[]>([])
  let pinned = $state.raw<{ cmd: Command; label: string }>()
  let chosen = $state.raw<Command>()
  let pop = $state.raw<{ x: number; y: number; items: MenuItem[] }>()
  let folds = $state.raw<Fold[]>([])
  let gutter: HTMLDivElement
  let cell = $state(0)
  const normal = () => term.buffer.active.type === 'normal' && term.modes.mouseTrackingMode === 'none'
  const cwd = () => termStatus[pane.key]?.cwd ?? pane.cwd
  const cursor = () => term.buffer.active.baseY + term.buffer.active.cursorY
  const last = () => commands.findLast((c) => c.end && !c.prompt.isDisposed)

  function dispose(c: Command) {
    c.prompt.dispose()
    c.input?.mark.dispose()
    c.output?.mark.dispose()
    c.end?.mark.dispose()
  }

  export function reset(replaying = false) {
    replay = replaying
    started = undefined
    commands.forEach(dispose)
    commands.length = 0
    pop = chosen = undefined
    pinned = undefined
    marks = []
    folds = []
    dirty = true
  }

  export function replayed() {
    replay = false
  }

  function point(mark?: IMarker) {
    return { mark: mark?.line === cursor() ? mark : term.registerMarker(), x: term.buffer.active.cursorX }
  }

  function osc(data: string) {
    if (term.buffer.active.type !== 'normal') return true
    const [event, status] = data.split(';', 2)
    const c = commands.at(-1)
    if (event === 'A') {
      chosen = undefined
      // xterm updates every live marker on each scrollback trim. Cap the cost even with very large buffers.
      while (commands.length >= 256 || commands[0]?.prompt.isDisposed) dispose(commands.shift()!)
      commands.push({ prompt: term.registerMarker(), cwd: cwd() })
    } else if (event === 'B' && c && !c.output) {
      if (c.input && c.input.mark !== c.prompt) c.input.mark.dispose()
      c.input = point(c.prompt)
    } else if (event === 'C') {
      if (c && !c.output) {
        c.output = point(c.input?.mark)
        if (!replay && c.input && !termStatus[pane.key]?.viewOnly) remember(pane.hostId, text(c, false))
      }
      if (!replay) {
        started = performance.now()
        onstart()
      }
    } else if (event === 'D') {
      const code = Number(status) || 0
      if (c?.output && !c.end) {
        c.end = point(c.output.mark)
        c.code = code
        if (started !== undefined) c.ms = performance.now() - started
      }
      if (started !== undefined) onfinish(code)
      started = undefined
    }
    dirty = true
    return true
  }

  // OSC points are half-open. A command that doesn't print a final newline shares its last row with the next prompt.
  function range(from?: Point, to?: Point) {
    if (!from || !to || from.mark.isDisposed || to.mark.isDisposed) return
    const start = from.mark.line
    const end = to.mark.line - (to.x ? 0 : 1)
    if (end < start || (start === to.mark.line && from.x >= to.x)) return
    return { start, end }
  }

  // The directory a command on row y ran in: relative paths in its output resolve against it.
  export function cwdAt(y: number) {
    return commands.findLast((c) => c.prompt.line >= 0 && c.prompt.line <= y)?.cwd ?? cwd()
  }

  // Send horizontal steps only within the current OSC 133;B input. Hard breaks, blank
  // padding, wide cells and composed glyphs don't reliably correspond to editor steps.
  export function positionInput(target: number) {
    const c = commands.at(-1)
    const start = c?.input
    const b = term.buffer.active
    if (replay || !normal() || !start || c?.output || start.mark.isDisposed || start.x >= term.cols ||
        b.viewportY !== b.baseY || b.cursorX >= term.cols || term.hasSelection()) return
    const from = cursor() * term.cols + b.cursorX
    const first = start.mark.line * term.cols + start.x
    const end = Math.max(from, target)
    if (from === target || Math.min(from, target) < first || start.mark.line < b.viewportY) return
    const cell = b.getNullCell()
    for (let y = start.mark.line; y <= Math.floor(end / term.cols); y++) {
      const row = b.getLine(y)
      if (!row || (y !== start.mark.line && !row.isWrapped)) return
      const limit = Math.min(term.cols, end - y * term.cols)
      for (let x = y === start.mark.line ? start.x : 0; x < limit; x++) {
        if (!row.getCell(x, cell) || cell.getWidth() !== 1 || !/^[ -~]$/.test(cell.getChars())) return
        // fish and zsh-autosuggestions draw suggestions dim or bright black; a Right arrow there accepts them.
        const at = y * term.cols + x
        if (at >= from && (cell.isDim() || (cell.isFgPalette() && cell.getFgColor() === 8))) return
      }
    }
    const arrow = term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b['
    term.input((arrow + (target < from ? 'D' : 'C')).repeat(Math.abs(target - from)))
  }

  // Copy actions for the command whose input or output includes row y.
  export function copyAt(y: number): { label: string; text: () => string }[] {
    const c = normal() ? commands.findLast((c) => !c.prompt.isDisposed && c.prompt.line <= y) : undefined
    const within = (r?: { start: number; end: number }) => !!r && r.start <= y && y <= r.end
    if (c && within(range(c.output, c.end))) return [{ label: 'Copy output', text: () => text(c, true) }]
    if (c && within(range(c.input, c.output))) return [{ label: 'Copy command', text: () => text(c, false) }]
    return []
  }

  export function lastRange() {
    const c = last()
    return normal() ? range(c?.output, c?.end) : undefined
  }

  function text(c: Command, output: boolean) {
    const from = output ? c.output : c.input
    const to = output ? c.end : c.output
    const rows = range(from, to)
    if (!from || !to || !rows || !normal()) return ''
    const b = term.buffer.active
    let result = ''
    let x = from.x
    for (let y = rows.start; y <= rows.end; y++) {
      const row = b.getLine(y)!
      if (y !== rows.start && !row.isWrapped) result += '\n'
      result += row.translateToString(true, x, y === to.mark.line ? to.x : undefined)
      // A resize can wrap part of the prompt onto another row.
      x = Math.max(0, x - term.cols)
    }
    return output && !to.x ? result + '\n' : result
  }

  export function history() {
    picker = ''
  }

  function insertCommand(command: string) {
    if (replay || !normal() || commands.at(-1)?.output) return 'Return to a shell prompt before inserting a command.'
    return insert(command)
  }

  function edit(c: Command) {
    const prompt = commands.at(-1)
    const input = prompt?.input
    const b = term.buffer.active
    if (replay || !normal() || !input || prompt?.output || cursor() !== input.mark.line || b.cursorX !== input.x || b.getLine(cursor())?.translateToString(true, input.x)) {
      return toast('Start with an empty shell prompt to edit a command.')
    }
    // Never send Enter or a control key, including on shells without bracketed paste.
    const value = text(c, false).replace(/[\x00-\x1f\x7f-\x9f]+/g, ' ')
    if (value) {
      term.scrollToBottom()
      term.focus()
      paste(value)
    }
  }

  function copy(c: Command, output: boolean) {
    const value = text(c, output)
    if (value) {
      copyText(value)
      term.focus()
    }
  }

  function status(c: Command) {
    const elapsed = c.ms === undefined ? '' : c.ms < 1000 ? ` · ${Math.round(c.ms)} ms` : ` · ${(c.ms / 1000).toFixed(1)} s`
    return `Exit ${c.code}${elapsed}`
  }

  function describe(c: Command) {
    const input = c.input
    const name = input && !input.mark.isDisposed
      ? term.buffer.normal.getLine(input.mark.line)?.translateToString(true, input.x, input.x + 64).trim()
      : ''
    return name ? `${name}, ${status(c)}` : status(c)
  }

  function actions(c: Command) {
    const input = range(c.input, c.output)
    const output = range(c.output, c.end)
    const items: MenuItem[] = [
      { label: 'Copy command', icon: 'copy', disabled: !input, run: () => copy(c, false) },
      { label: 'Copy output', icon: 'copy', disabled: !output, run: () => copy(c, true) },
      { label: 'Edit at prompt', icon: 'pencil', disabled: !input || !!commands.at(-1)?.output, run: () => edit(c) },
      { label: 'Save as snippet…', icon: 'star', disabled: !input, run: () => (picker = text(c, false)) },
    ]
    if (canFold(c)) {
      items.push({ label: c.folded ? 'Expand output' : 'Collapse output', icon: c.folded ? 'chevron-down' : 'chevron-up', run: () => toggle(c) })
    }
    return items
  }

  export function menu() {
    const c = chosen?.end && !chosen.prompt.isDisposed ? chosen : last()
    if (!normal() || !c) return []
    const items = actions(c)
    if (commands.some((cmd) => cmd.code && !cmd.prompt.isDisposed)) {
      items.push(
        { label: 'Previous failed command', hint: hint('prevFailed'), run: () => jump(-1, true) },
        { label: 'Next failed command', hint: hint('nextFailed'), run: () => jump(1, true) },
      )
    }
    return items
  }

  export function jump(dir: number, failed = false) {
    if (!normal()) return
    const b = term.buffer.active
    const y = chosen?.prompt.line ?? (dir < 0 && b.viewportY === b.baseY ? cursor() : b.viewportY)
    const usable = (c: Command) => !c.prompt.isDisposed && (!failed || !!c.code)
    const next = dir < 0 ? commands.findLast((c) => usable(c) && c.prompt.line < y) : commands.find((c) => usable(c) && c.prompt.line > y)
    if (next) {
      chosen = next
      term.scrollToLine(next.prompt.line)
    } else if (dir > 0) {
      chosen = undefined
      term.scrollToBottom()
    }
  }

  function jumpTo(cmd: Command) {
    if (cmd.prompt.isDisposed) return
    chosen = cmd
    term.scrollToLine(cmd.prompt.line)
    term.focus()
  }

  function pin(y: number) {
    const cmd = y >= 0 && term.rows > 1 ? commands.findLast((c) => c.prompt.line <= y) : undefined
    // Leave at least one row of this command's output visible below the header.
    if (!cmd?.output || cmd.prompt.line >= y || cmd.output.mark.line > y || (cmd.end ? cmd.end.mark.line <= y + 1 : cursor() <= y)) {
      pinned = undefined
    } else if (cmd !== pinned?.cmd) {
      const label = text(cmd, false).replace(/\n/g, ' ').trim()
      pinned = label ? { cmd, label } : undefined
    }
  }

  function canFold(c: Command) {
    return c.output && c.end && !c.output.mark.isDisposed && !c.end.mark.isDisposed &&
      (c.folded || c.end.mark.line - c.output.mark.line >= 5)
  }

  function toggle(c: Command) {
    if (!normal() || c.prompt.isDisposed || !c.end || !canFold(c)) return
    c.folded = !c.folded
    term.clearSelection()
    const y = term.buffer.active.viewportY
    if (!c.folded) term.scrollToLine(c.prompt.line)
    else if (c.end.mark.line > y + term.rows) term.scrollToLine(c.end.mark.line - Math.ceil(term.rows / 2))
    term.focus()
    redraw()
  }

  function redraw() {
    dirty = true
    draw()
  }

  // Search and selection address native buffer coordinates, not the compressed rows.
  $effect(() => {
    searching
    untrack(redraw)
  })

  function draw() {
    const b = term.buffer.active
    const available = normal()
    const y = available ? b.viewportY : -1
    const latest = commands.at(-1)?.prompt.line
    if (!dirty && previous === y && previousPrompt === latest) return
    if (!available) pop = chosen = undefined
    previous = y
    previousPrompt = latest
    dirty = false
    while (commands[0]?.prompt.isDisposed) dispose(commands.shift()!)
    const compress = !searching && !selected
    pin(compress ? y : -1)
    if (!available || !commands.length || commands.at(-1)!.prompt.line < y) {
      if (marks.length) marks = []
      if (folds.length) folds = []
      chosen = undefined
      return
    }

    // Work backwards from the live prompt. Only remap rows above a fold; never change PTY scrollback.
    const visible: Mark[] = []
    const collapsed: Fold[] = []
    let shift = 0
    for (let i = commands.length - 1; i >= 0; i--) {
      const cmd = commands[i]
      if (cmd.prompt.isDisposed || !cmd.end) continue
      if (compress && cmd.folded && cmd.output && !cmd.output.mark.isDisposed && !cmd.end.mark.isDisposed) {
        const lines = cmd.end.mark.line - cmd.output.mark.line
        const row = cmd.end.mark.line - y + shift - 1
        if (row >= 0 && row < term.rows && lines > 1) {
          collapsed.push({ cmd, row, lines, context: '' })
          shift += lines - 1
        }
      }
      const row = cmd.prompt.line - y + shift
      if (row < 0) break
      if (row < term.rows) visible.push({ cmd, row, folded: !!cmd.folded })
    }
    for (let i = 0; i < collapsed.length; i++) {
      const fold = collapsed[i]
      const end = fold.cmd.output!.mark.line
      const count = fold.row - (collapsed[i + 1]?.row ?? -1) - 1
      for (let line = Math.max(0, end - count); line < end; line++) {
        fold.context += b.getLine(line)!.translateToString(true) + '\n'
      }
    }
    if (chosen && !visible.some((m) => m.cmd === chosen)) chosen = undefined
    marks = visible
    folds = collapsed
  }

  onMount(() => {
    const screen = term.element!.querySelector<HTMLElement>('.xterm-screen')!
    const measure = () => {
      const rect = screen.getBoundingClientRect()
      const parent = gutter.parentElement!.getBoundingClientRect()
      gutter.style.cssText = `top:${rect.top - parent.top}px;width:${rect.left - parent.left}px;--screen:${rect.width}px`
      cell = rect.height / term.rows
      dirty = true
      draw()
    }
    const ro = new ResizeObserver(measure)
    ro.observe(screen)
    const listeners = [
      term.parser.registerOscHandler(133, osc),
      term.parser.registerEscHandler({ final: 'c' }, () => (reset(replay), false)),
      term.onRender(draw),
      term.onResize(measure),
      term.buffer.onBufferChange(() => (dirty = true)),
      term.onSelectionChange(() => {
        if (selected === term.hasSelection()) return
        selected = !selected
        redraw()
      }),
    ]
    return () => {
      ro.disconnect()
      listeners.forEach((l) => l.dispose())
      reset()
    }
  })
</script>

{#if picker !== undefined}
  <CommandPicker hostId={pane.hostId} initial={picker} insert={insertCommand} onclose={() => { picker = undefined; tick().then(() => term.focus()) }} />
{/if}

<div class="gutter" bind:this={gutter}>
  {#if prefs.screenReaderMode}
    <span class="announcement" aria-live="polite" aria-atomic="true">{chosen ? describe(chosen) : ''}</span>
  {/if}
  {#if pinned && !folds.length}
    {@const header = pinned}
    <button
      class="pinned"
      style:height="{cell}px"
      style:font="{term.options.fontSize}px/{cell}px {term.options.fontFamily}"
      title="Jump to command: {header.label}"
      aria-label="Jump to command: {header.label}"
      onwheel={(e) => term.scrollLines(Math.sign(e.deltaY) * 3)}
      onclick={() => jumpTo(header.cmd)}
    ><Icon name="chevron-up" size={14} /><span>{header.label}</span></button>
  {/if}
  {#each marks as { cmd, row, folded } (cmd.prompt.id)}
    <div class="mark" class:failed={!!cmd.code} class:chosen={chosen === cmd} style:top="{row * cell}px" style:height="{cell}px">
      <button
        class="trigger"
        aria-label="Command actions, {describe(cmd)}"
        aria-haspopup="menu"
        onpointerdown={(e) => e.preventDefault()}
        onclick={(e) => {
          const r = e.currentTarget.getBoundingClientRect()
          pop = { x: r.right, y: r.top, items: [{ label: 'Jump to command', hint: status(cmd), icon: 'terminal', run: () => jumpTo(cmd) }, ...actions(cmd)] }
        }}
      ><span><Icon name="ellipsis" size={14} />{status(cmd)}</span></button>
      <div class="quick">
        <button disabled={!range(cmd.input, cmd.output)} onclick={() => copy(cmd, false)}>Copy command</button>
        <button disabled={!range(cmd.output, cmd.end)} onclick={() => copy(cmd, true)}>Copy output</button>
        <button aria-label="Edit at prompt" title="Edit at prompt" disabled={!cmd.input} onclick={() => edit(cmd)}><Icon name="pencil" size={13} /></button>
        {#if canFold(cmd)}
          {@const label = folded ? 'Expand output' : 'Collapse output'}
          <button aria-label={label} title={label} onclick={() => toggle(cmd)}><Icon name={folded ? 'chevron-down' : 'chevron-up'} size={13} /></button>
        {/if}
      </div>
    </div>
  {/each}
  {#if folds.length}
    <div
      class="fold"
      style:height="{(folds[0].row + 1) * cell}px"
      style:font="{term.options.fontSize}px/{cell}px {term.options.fontFamily}"
      onwheel={(e) => term.scrollLines(Math.sign(e.deltaY) * 3)}
    >
      {#each folds as { cmd, lines, context } (cmd.prompt.id)}
        <button style:height="{cell}px" aria-label="Expand {lines} lines, {describe(cmd)}" onclick={() => toggle(cmd)}>
          <Icon name="chevron-down" size={14} /> Expand {lines} lines · {status(cmd)}
        </button>
        <div class="context" aria-hidden="true">{context}</div>
      {/each}
    </div>
  {/if}
</div>
{#if pop}
  <Menu x={pop.x} y={pop.y} items={pop.items} label="Command actions" onclose={() => (pop = undefined)} />
{/if}

<style>
  .gutter { position: absolute; left: 0; z-index: 8; }
  .announcement { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); }
  .pinned { position: absolute; left: 100%; width: var(--screen); display: flex; align-items: center; gap: 6px; padding: 0 6px; border: 0; border-radius: 0; background: var(--bg3); color: var(--accent); box-shadow: 0 2px 4px var(--shadow); }
  .pinned span { overflow: hidden; text-overflow: ellipsis; white-space: pre; color: var(--fg); }
  .mark { position: absolute; display: flex; min-width: 100%; z-index: 1; --color: var(--ok); }
  .mark.failed { --color: var(--bad); }
  .mark button { display: flex; align-items: center; background: var(--bg2); border: 0; padding: 0 6px; font-size: 12px; }
  .mark button:hover:not(:disabled) { background: var(--hover); }
  .mark .trigger { padding: 0; background: transparent; color: var(--color); }
  .trigger::before { content: ''; margin: 1px; align-self: stretch; width: 3px; border-radius: 2px; background: var(--color); opacity: .65; }
  .failed .trigger::before, .mark:hover .trigger::before, .chosen .trigger::before { opacity: 1; }
  .chosen .trigger::before { width: 5px; margin: 0; }
  .trigger span, .quick { display: none; }
  .trigger span { gap: 5px; align-items: center; padding: 0 6px; height: 100%; background: var(--bg2); }
  .mark:is(:hover, :focus-within) :is(span, .quick) { display: flex; }
  .fold { position: absolute; left: 100%; top: 0; width: var(--screen); display: flex; flex-direction: column-reverse; overflow: hidden; background: var(--pred-bg); color: var(--pred-fg); }
  .context { flex: none; white-space: pre; user-select: text; }
  .fold button { display: flex; align-items: center; gap: 6px; flex: none; color: var(--accent); padding: 0 6px; font-size: 12px; }
</style>
