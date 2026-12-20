<script lang="ts">
  import { onDestroy } from 'svelte'
  import type { Terminal } from '@xterm/xterm'
  import Icon from '../Icon.svelte'
  import { watchBack } from '../viewport.svelte'

  let { term, hide, select, paste, actions }: {
    term: Terminal
    hide: () => void
    select: () => void
    paste: () => void
    actions: () => void
  } = $props()

  // xterm's CSI modifier parameter is one plus this bit mask.
  const SHIFT = 1, ALT = 2, CTRL = 4
  const arrows = [['Left', '←', 'D'], ['Up', '↑', 'A'], ['Down', '↓', 'B'], ['Right', '→', 'C']]
  const functions = ['OP', 'OQ', 'OR', 'OS', '[15~', '[17~', '[18~', '[19~', '[20~', '[21~', '[23~', '[24~']
  const plain = "`1234567890-=[]\\;',./"
  const shifted = '~!@#$%^&*()_+{}|:"<>?'
  let expanded = $state(false)
  let fn = $state(false)
  let active = $state(0)
  let locked = $state(0)
  let previous = 0, time = 0

  function toggle(bit: number) {
    const now = performance.now()
    if (active & bit && !(locked & bit) && previous === bit && now - time <= 350) locked |= bit
    else {
      active ^= bit
      locked &= ~bit
    }
    previous = bit
    time = now
  }

  function consume() {
    const mask = active
    active = locked
    previous = 0
    return mask
  }

  export function reset() {
    stop()
    previous = active = locked = 0
    expanded = fn = false
  }

  export function control() {
    if (!(active & CTRL)) return false
    consume()
    return true
  }

  export function modified() {
    return !!active
  }

  // xterm also routes native keyboard, IME and accessibility input through onData.
  export function modify(data: string) {
    const mask = gestureMask ?? (active && consume())
    if (!mask) return data
    const special = /^\x1b(?:O|\[)([A-DFHP-S]|\d+~)$/.exec(data)?.[1]
    if (special) {
      const code = special.length === 1 ? '1' : special.slice(0, -1)
      return `\x1b[${code};${mask + 1}${special.at(-1)}`
    }
    if (mask & SHIFT && data === '\t') return '\x1b[Z'
    if (data.length === 1) {
      if (mask & SHIFT) {
        const i = plain.indexOf(data)
        if (i >= 0) data = shifted[i]
        else if (/[a-z]/.test(data)) data = data.toUpperCase()
      }
      // As xterm sends them; no toUpperCase, which turns ß into SS (XOFF) and ı into I.
      if (mask & CTRL) {
        const code = data.charCodeAt(0)
        if (data === '\x7f') data = term.buffer.active.type === 'normal' ? '\x17' : '\b'
        else if (data === ' ' || data === '2') data = '\0'
        else if (data === '?' || data === '8') data = '\x7f'
        else if (data === '/') data = '\x1f'
        else if (code >= 0x33 && code <= 0x37) data = String.fromCharCode(code - 24) // 3–7: ESC, FS, GS, RS, US
        else if (code >= 0x61 && code <= 0x7a) data = String.fromCharCode(code - 0x60)
        else if (code >= 0x40 && code < 0x60) data = String.fromCharCode(code - 0x40)
      }
    }
    return mask & ALT ? '\x1b' + data : data
  }

  const cursor = (code: string) => (term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[') + code
  let pointer: number | undefined
  let originX = 0, originY = 0, repeats = 0
  let drag = $state(false)
  let pressed = $state('')
  let timer: number | undefined
  let gestureMask: number | undefined
  let held: number | undefined

  function stop() {
    clearTimeout(timer)
    pointer = held = undefined
    pressed = ''
    drag = false
  }

  function move(code: string, count = 1) {
    // A long press or a drag is one keystroke for one-shot modifiers.
    held ??= consume()
    gestureMask = held
    for (let i = 0; i < count; i++) term.input(cursor(code))
    gestureMask = undefined
    pressed = code
  }

  function repeat() {
    move(pressed)
    timer = window.setTimeout(repeat, Math.max(32, 115 - ++repeats * 7))
  }

  function down(e: PointerEvent & { currentTarget: HTMLButtonElement }, code: string) {
    if (pointer !== undefined || e.button !== 0) return
    e.currentTarget.setPointerCapture(e.pointerId)
    pointer = e.pointerId
    originX = e.clientX
    originY = e.clientY
    pressed = code
    repeats = 0
    // Wait for release or the hold threshold: starting a drag must not insert a stray arrow.
    timer = window.setTimeout(repeat, 380)
  }

  function track(e: PointerEvent) {
    if (pointer !== e.pointerId) return
    const dx = e.clientX - originX, dy = e.clientY - originY
    const horizontal = Math.abs(dx) >= Math.abs(dy)
    const delta = horizontal ? dx : dy
    const step = horizontal ? 12 : 18
    const count = Math.floor(Math.abs(delta) / step)
    if (!count) return
    clearTimeout(timer)
    drag = true
    move(horizontal ? dx < 0 ? 'D' : 'C' : dy < 0 ? 'A' : 'B', count)
    originX = horizontal ? originX + Math.sign(dx) * count * step : e.clientX
    originY = horizontal ? e.clientY : originY + Math.sign(dy) * count * step
  }

  function up(e: PointerEvent) {
    if (pointer !== e.pointerId) return
    if (!drag && !repeats) move(pressed)
    stop()
  }

  onDestroy(stop)
  $effect(() => {
    if (expanded) return watchBack(() => (expanded = fn = false))
  })
</script>

<svelte:window onblur={reset} />
<svelte:document onvisibilitychange={reset} />

{#snippet modifier(bit: number, label: string)}
  <button aria-pressed={!!(active & bit)} class:locked={!!(locked & bit)} title="Tap once for the next key, twice to lock"
    onclick={() => toggle(bit)}>{label}{#if locked & bit}<span class="sr"> locked</span>{/if}</button>
{/snippet}

<div class="terminal-keys" role="toolbar" tabindex="-1" aria-label="Terminal keys" onpointerdown={(e) => e.preventDefault()}>
  <div class="primary-row">
    <button onclick={() => term.input('\x1b')}>Esc</button>
    <button onclick={() => term.input('\t')}>Tab</button>
    {@render modifier(CTRL, 'Ctrl')}
    {#each arrows as [name, label, code] (code)}
      <button class="arrow" class:pressed={pressed === code} class:drag aria-label={name} title="{name} · Hold to repeat, drag to move"
        onpointerdown={(e) => down(e, code)} onpointermove={track} onpointerup={up}
        onpointercancel={stop} onlostpointercapture={(e) => { if (pointer === e.pointerId) stop() }}
        onclick={(e) => { if (!e.detail) term.input(cursor(code)) }}>{label}</button>
    {/each}
    <button class="more" aria-label="Extended keys" aria-expanded={expanded} aria-pressed={!!(active & (ALT | SHIFT))}
      class:locked={!!(locked & (ALT | SHIFT))} onclick={() => { expanded = !expanded; fn = false }}>
      {#if !expanded && active & (ALT | SHIFT)}{active & SHIFT ? '⇧' : ''}{active & ALT ? 'Alt' : ''}
      {:else}<Icon name={expanded ? 'chevron-down' : 'ellipsis'} size={20} />{/if}
    </button>
  </div>
  {#if expanded}
    <div class="extras">
      {@render modifier(ALT, 'Alt')}
      {@render modifier(SHIFT, 'Shift')}
      <button onclick={() => term.input(cursor('H'))}>Home</button>
      <button onclick={() => term.input(cursor('F'))}>End</button>
      <button onclick={() => term.input('\x1b[5~')}>PgUp</button>
      <button onclick={() => term.input('\x1b[6~')}>PgDn</button>
      {#each ['C', 'D', 'R', 'W'] as c}
        <button onclick={() => term.input(String.fromCharCode(c.charCodeAt(0) - 64))}>Ctrl+{c}</button>
      {/each}
      <button onclick={() => term.input('\x1b[3~')}>Del</button>
      <button aria-pressed={fn} onclick={() => (fn = !fn)}>F1–12</button>
      {#if fn}
        {#each functions as code, i}
          <button onclick={() => term.input('\x1b' + code)}>F{i + 1}</button>
        {/each}
      {:else}
        {#each ['|', '~', '/', '-', '\\', '_'] as c}
          <button class="symbol" onclick={() => term.input(c)}>{c}</button>
        {/each}
      {/if}
      <button onclick={select}>Select</button>
      <button onclick={paste}>Paste</button>
      <button class="wide" onclick={actions}>Actions</button>
      <button class="wide" aria-label="Hide keyboard" onclick={hide}>Hide keys</button>
    </div>
  {/if}
</div>

<style>
  .terminal-keys { flex: none; user-select: none; -webkit-user-select: none; -webkit-touch-callout: none; background: var(--bg2); padding-block: 4px; border-top: 1px solid var(--line); }
  .primary-row, .extras { display: grid; grid-template-columns: repeat(8, minmax(0, 1fr)); }
  .extras { grid-template-columns: repeat(6, minmax(0, 1fr)); max-height: max(44px, 100cqh - 120px); overflow-y: auto; overscroll-behavior: contain; scroll-snap-type: y proximity; }
  button { padding: 0; height: 44px; min-width: 0; background: var(--bg3); border: 1px solid var(--bg2); font-size: 13px; font-weight: 500; touch-action: manipulation; scroll-snap-align: start; }
  .wide { grid-column: span 2; }
  .arrow, .symbol { font: 19px var(--mono); }
  .arrow { touch-action: none; }
  .arrow:not(.pressed):hover { color: var(--fg); background: var(--bg3); }
  .more { display: grid; place-items: center; }
  button[aria-pressed=true], button.pressed, button:not(.arrow):active { color: var(--accent); background: color-mix(in srgb, var(--accent) 15%, var(--bg2)); border-color: var(--accent); }
  button.locked, button.drag.pressed { color: var(--on-primary); background: var(--primary); box-shadow: inset 0 -4px currentColor; }
  @container (width < 352px) {
    .primary-row { grid-template-columns: repeat(4, minmax(0, 1fr)); }
    .more { grid-area: 1 / 4; }
    .extras { max-height: max(44px, 100cqh - 164px); }
    .extras button { font-size: 12px; }
  }
  @container (min-width: 720px) {
    .extras { grid-template-columns: repeat(12, minmax(0, 1fr)); }
  }
</style>
