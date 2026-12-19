<script lang="ts">
  import { onMount } from 'svelte'
  import type { Terminal, IMarker } from '@xterm/xterm'
  import type { Pane } from '../workspace.svelte'
  import { termStatus, toast } from '../state.svelte'
  import { copyText } from '../util'
  import Menu, { type MenuItem } from '../Menu.svelte'
  import Icon from '../Icon.svelte'
  import { fileLinks } from './fileLinks'
  import { hint } from './shortcuts'

  let { term, pane, onstart, onfinish, paste, openFile }: {
    term: Terminal
    pane: Pane
    onstart: () => void
    onfinish: (code: number) => void
    paste: (text: string) => void
    openFile: (path: string, line: number, column: number) => void
  } = $props()

  type Point = { mark: IMarker; x: number }
  type Command = { prompt: IMarker; cwd?: string; input?: Point; output?: Point; end?: Point; code?: number; ms?: number }
  type Mark = { cmd: Command; row: number }
  const commands: Command[] = []
  let replay = false
  let started: number | undefined
  let dirty = false
  let previous = -1
  let marks = $state.raw<Mark[]>([])
  let chosen = $state.raw<Command>()
  let pop = $state.raw<{ x: number; y: number; items: MenuItem[] }>()
  let folded = $state.raw<Command>()
  let foldText = $state('')
  let foldRows = $state(0)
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
    pop = folded = chosen = undefined
    marks = []
    foldText = ''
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
      folded = undefined
      if (c && !c.output) c.output = point(c.input?.mark)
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
      unfold()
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

  function actions(c: Command) {
    const input = range(c.input, c.output)
    const output = range(c.output, c.end)
    const items: MenuItem[] = [
      { label: 'Copy command', icon: 'copy', disabled: !input, run: () => copy(c, false) },
      { label: 'Copy output', icon: 'copy', disabled: !output, run: () => copy(c, true) },
      { label: 'Edit at prompt', icon: 'pencil', disabled: !input || !!commands.at(-1)?.output, run: () => edit(c) },
    ]
    if (output && output.end - output.start >= 4) {
      items.push({ label: folded === c ? 'Expand output' : 'Collapse output', icon: folded === c ? 'chevron-down' : 'chevron-up', run: () => toggle(c) })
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
    unfold()
    if (next) {
      chosen = next
      term.scrollToLine(next.prompt.line)
    } else if (dir > 0) {
      chosen = undefined
      term.scrollToBottom()
    }
  }

  function unfold() {
    if (!folded) return
    folded = undefined
    dirty = true
    draw()
  }

  // Compress just the rows above the following prompt. The cursor, live output and PTY scrollback stay native.
  function toggle(c: Command) {
    if (!normal() || !c.end || c.end.mark.isDisposed || c.prompt.isDisposed) return
    folded = folded === c ? undefined : c
    term.scrollToLine(folded ? Math.max(0, c.end.mark.line - Math.ceil(term.rows / 2)) : c.prompt.line)
    term.focus()
    dirty = true
    draw()
  }

  function draw() {
    const b = term.buffer.active
    const available = normal()
    const y = available ? b.viewportY : -1
    const tail = marks.at(-1)
    if (!dirty && previous === y && (!tail || tail.cmd.prompt.line - y === tail.row)) return
    if (!available) pop = folded = chosen = undefined
    previous = y
    dirty = false
    if (chosen && (chosen.prompt.line < y || chosen.prompt.line >= y + term.rows)) chosen = undefined
    foldRows = 0
    let context = ''
    if (folded?.end && folded.output) {
      const n = folded.end.mark.line - y
      if (n <= 0 || n > term.rows || folded.prompt.isDisposed || folded.output.mark.isDisposed) folded = undefined
      else {
        foldRows = n
        const start = folded.output.mark.line
        for (let i = Math.max(0, start - n + 1); i < start; i++) context += b.getLine(i)!.translateToString(true) + '\n'
      }
    }
    foldText = context
    while (commands[0]?.prompt.isDisposed) dispose(commands.shift()!)
    if (!available || !commands.length || commands.at(-1)!.prompt.line < y) {
      if (marks.length) marks = []
      return
    }
    const visible: Mark[] = []
    for (let i = commands.length - 1; i >= 0; i--) {
      const cmd = commands[i]
      if (cmd.prompt.isDisposed) continue
      const row = cmd.prompt.line - y
      if (row < foldRows) break
      if (cmd.end && row < term.rows) visible.push({ cmd, row })
    }
    marks = visible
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
    const links = fileLinks(term, (y) => commands.findLast((c) => c.prompt.line >= 0 && c.prompt.line <= y)?.cwd ?? cwd(), openFile)
    const listeners = [
      term.parser.registerOscHandler(133, osc),
      term.parser.registerEscHandler({ final: 'c' }, () => (reset(replay), false)),
      term.registerLinkProvider(links),
      term.onRender(draw),
      term.onResize(measure),
      term.buffer.onBufferChange(() => (dirty = true)),
      term.onSelectionChange(() => term.hasSelection() && unfold()),
    ]
    return () => {
      ro.disconnect()
      listeners.forEach((l) => l.dispose())
      reset()
    }
  })
</script>

<div class="gutter" bind:this={gutter}>
  {#each marks as { cmd, row } (cmd.prompt.id)}
    <div class="mark" class:failed={!!cmd.code} class:chosen={chosen === cmd} style:top="{row * cell}px" style:height="{cell}px">
      <button
        class="trigger"
        aria-label="Command actions, {status(cmd)}"
        aria-haspopup="menu"
        onpointerdown={(e) => e.preventDefault()}
        onclick={(e) => {
          const r = e.currentTarget.getBoundingClientRect()
          const jump = () => !cmd.prompt.isDisposed && term.scrollToLine(cmd.prompt.line)
          pop = { x: r.right, y: r.top, items: [{ label: 'Jump to command', hint: status(cmd), icon: 'terminal', run: jump }, ...actions(cmd)] }
        }}
      ><span><Icon name="ellipsis" size={14} />{status(cmd)}</span></button>
      <div class="quick">
        <button disabled={!range(cmd.input, cmd.output)} onclick={() => copy(cmd, false)}>Copy command</button>
        <button disabled={!range(cmd.output, cmd.end)} onclick={() => copy(cmd, true)}>Copy output</button>
        <button aria-label="Edit at prompt" title="Edit at prompt" disabled={!cmd.input} onclick={() => edit(cmd)}><Icon name="pencil" size={13} /></button>
        {#if cmd.output && cmd.end && cmd.end.mark.line - cmd.output.mark.line >= 5}
          <button aria-label="Collapse output" title="Collapse output" onclick={() => toggle(cmd)}><Icon name="chevron-up" size={13} /></button>
        {/if}
      </div>
    </div>
  {/each}
  {#if folded && foldRows && folded.end && folded.output}
    {@const c = folded}
    <div
      class="fold"
      style:height="{foldRows * cell}px"
      style:font="{term.options.fontSize}px/{cell}px {term.options.fontFamily}"
      onwheel={(e) => term.scrollLines(Math.sign(e.deltaY) * 3)}
    >
      <div class="context">{foldText}</div>
      <button style:height="{cell}px" onclick={() => toggle(c)}>
        <Icon name="chevron-down" size={14} /> Expand {folded.end.mark.line - folded.output.mark.line} lines · {status(c)}
      </button>
    </div>
  {/if}
</div>
{#if pop}
  <Menu x={pop.x} y={pop.y} items={pop.items} label="Command actions" onclose={() => (pop = undefined)} />
{/if}

<style>
  .gutter { position: absolute; left: 0; z-index: 8; }
  .mark { position: absolute; display: flex; min-width: 100%; --color: var(--ok); }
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
  .fold { position: absolute; left: 100%; top: 0; width: var(--screen); display: flex; flex-direction: column; justify-content: flex-end; overflow: hidden; background: var(--pred-bg); color: var(--pred-fg); }
  .context { flex: none; white-space: pre; user-select: text; }
  .fold button { display: flex; align-items: center; gap: 6px; flex: none; color: var(--accent); padding: 0 6px; font-size: 12px; }
</style>
