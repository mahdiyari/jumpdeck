<script lang="ts" module>
  import type { IconName } from './Icon.svelte'
  export type MenuItem = { label: string; run: () => void; disabled?: boolean; checked?: boolean; hint?: string; icon?: IconName; indent?: boolean } | '-'
</script>

<script lang="ts">
  import { onMount } from 'svelte'
  import Icon from './Icon.svelte'

  // A popover menu at (x, y), in the top layer. Manual popover: on Linux the contextmenu event fires on mouse *down*, and
  // an auto popover's light dismiss would then close the menu on that same click's mouse up.
  let { x, y, items, label, onclose }: { x: number; y: number; items: MenuItem[]; label: string; onclose: () => void } = $props()

  let el: HTMLDivElement
  const opener = document.activeElement as HTMLElement | null

  onMount(() => {
    el.showPopover()
    // Keep it on screen.
    const r = el.getBoundingClientRect()
    el.style.left = `${Math.max(4, Math.min(x, innerWidth - r.width - 4))}px`
    el.style.top = `${Math.max(4, Math.min(y, innerHeight - r.height - 4))}px`
    el.querySelector<HTMLButtonElement>('button:not(:disabled)')?.focus()
    const outside = (e: Event) => !el.contains(e.target as Node) && el.hidePopover()
    const hide = () => el.hidePopover()
    addEventListener('pointerdown', outside, true)
    addEventListener('blur', hide)
    addEventListener('resize', hide)
    return () => {
      removeEventListener('pointerdown', outside, true)
      removeEventListener('blur', hide)
      removeEventListener('resize', hide)
    }
  })

  // The queued toggle event can arrive after another menu has opened and close that one instead.
  function onbeforetoggle(e: ToggleEvent) {
    if (e.newState !== 'closed') return
    if (document.activeElement === document.body || el.contains(document.activeElement)) opener?.focus()
    onclose()
  }

  function onkeydown(e: KeyboardEvent) {
    if (e.key === 'Escape' || e.key === 'Tab') return void (e.preventDefault(), el.hidePopover())
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (!step) return
    e.preventDefault()
    const btns = [...el.querySelectorAll<HTMLButtonElement>('button:not(:disabled)')]
    btns[(btns.indexOf(document.activeElement as HTMLButtonElement) + step + btns.length) % btns.length]?.focus()
  }
</script>

<div bind:this={el} class="menu" popover="manual" role="menu" tabindex="-1" aria-label={label} style:left="{x}px" style:top="{y}px" {onbeforetoggle} {onkeydown}>
  {#each items as it, i (i)}
    {#if it === '-'}
      <hr />
    {:else}
      <button
        role={it.checked === undefined ? 'menuitem' : 'menuitemcheckbox'}
        aria-checked={it.checked}
        disabled={it.disabled}
        class:indent={it.indent}
        onclick={() => (el.hidePopover(), it.run())}
      >
        <span class="check">{#if it.checked}<Icon name="check" size={14} />{/if}</span>
        {#if it.icon}<Icon name={it.icon} size={14} />{/if}
        <span class="label">{it.label}</span>
        {#if it.hint}<span class="hint">{it.hint}</span>{/if}
      </button>
    {/if}
  {/each}
</div>

<style>
  .menu {
    position: fixed;
    inset: auto;
    margin: 0;
    min-width: 200px;
    max-width: min(420px, 90vw);
    max-height: 70vh;
    overflow-y: auto;
    padding: 4px;
    color: var(--fg);
    background: var(--bg2);
    border: 1px solid var(--line);
    border-radius: 6px;
    box-shadow: 0 8px 24px var(--shadow);
  }
  button {
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    text-align: left;
    background: none;
    border: 0;
    border-radius: 4px;
    padding: 5px 8px;
  }
  button:hover:not(:disabled),
  button:focus-visible {
    background: var(--bg3);
    outline: none;
  }
  .check { display: inline-flex; width: 14px; flex: none; color: var(--accent); }
  .indent { padding-left: 30px; }
  .label { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .hint { color: var(--muted); font-size: 12px; }
  hr { border: 0; border-top: 1px solid var(--line); margin: 4px 2px; }
</style>
