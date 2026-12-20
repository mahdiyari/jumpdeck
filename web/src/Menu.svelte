<script lang="ts" module>
  import type { IconName } from './Icon.svelte'
  export type MenuItem = { label: string; run: () => void; disabled?: boolean; checked?: boolean; hint?: string; icon?: IconName; indent?: boolean; danger?: boolean } | '-'
</script>

<script lang="ts">
  import Icon from './Icon.svelte'
  import Modal from './Modal.svelte'
  import { viewport } from './viewport.svelte'

  // A popover menu at (x, y), in the top layer. Manual popover: on Linux the contextmenu event fires on mouse *down*, and
  // an auto popover's light dismiss would then close the menu on that same click's mouse up.
  let { x, y, items, label, onclose }: { x: number; y: number; items: MenuItem[]; label: string; onclose: () => void } = $props()

  let el = $state<HTMLDivElement>()!
  const opener = document.activeElement as HTMLElement | null
  const openedByTouch = viewport.input === 'touch'
  // Labels line up when some items have icons and others don't.
  const iconColumn = $derived(items.some((it) => it !== '-' && it.icon))

  let width = $state(0)
  let height = $state(0)

  function popover(node: HTMLDivElement) {
    node.showPopover()
    node.querySelector<HTMLButtonElement>('button:not(:disabled)')?.focus()
    const outside = (e: Event) => !node.contains(e.target as Node) && node.hidePopover()
    const hide = () => node.hidePopover()
    addEventListener('pointerdown', outside, true)
    addEventListener('blur', hide)
    return () => {
      removeEventListener('pointerdown', outside, true)
      removeEventListener('blur', hide)
    }
  }

  function dismiss() {
    if (el.popover) el.hidePopover()
    else el.closest('dialog')!.close()
  }

  // The queued toggle event can arrive after another menu has opened and close that one instead.
  function onbeforetoggle(e: ToggleEvent) {
    if (e.newState !== 'closed') return
    if (document.activeElement === document.body || el.contains(document.activeElement)) opener?.focus()
    onclose()
  }

  function onkeydown(e: KeyboardEvent) {
    if (e.key === 'Escape' || e.key === 'Tab') return void (e.preventDefault(), dismiss())
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (!step) return
    e.preventDefault()
    const btns = [...el.querySelectorAll<HTMLButtonElement>('button:not(:disabled)')]
    btns[(btns.indexOf(document.activeElement as HTMLButtonElement) + step + btns.length) % btns.length]?.focus()
  }
</script>

{#if viewport.mobile || openedByTouch}
  <Modal title={label} actions {onclose}>
    <div class="sheet" bind:this={el} role="menu" tabindex="-1" aria-label={label} {onkeydown}>
      {@render choices()}
    </div>
  </Modal>
{:else}
  <div bind:this={el} class="menu" popover="manual" role="menu" tabindex="-1" aria-label={label}
    bind:offsetWidth={width} bind:offsetHeight={height}
    style:left="clamp(var(--left) + 4px, {x}px, var(--left) + var(--usable-w) - {width + 4}px)"
    style:top="clamp(var(--top) + 4px, {y}px, var(--top) + var(--usable-h) - {height + 4}px)"
    {onbeforetoggle} {onkeydown} {@attach popover}>
    {@render choices()}
  </div>
{/if}

{#snippet choices()}
  {#each items as it, i (i)}
    {#if it === '-'}
      <hr />
    {:else}
      <button
        role={it.checked === undefined ? 'menuitem' : 'menuitemcheckbox'}
        aria-checked={it.checked}
        disabled={it.disabled}
        class:indent={it.indent}
        class:error={it.danger}
        onclick={() => (dismiss(), it.run())}
      >
        <span class="check">{#if it.checked}<Icon name="check" size={14} />{/if}</span>
        {#if it.icon}<Icon name={it.icon} size={14} />{:else if iconColumn}<span class="no-icon"></span>{/if}
        <span class="label">{it.label}</span>
        {#if it.hint && !viewport.touchUI}<span class="hint">{it.hint}</span>{/if}
      </button>
    {/if}
  {/each}
{/snippet}

<style>
  .menu {
    position: fixed;
    inset: auto;
    margin: 0;
    width: max-content;
    min-width: min(200px, var(--usable-w) - 8px);
    max-width: min(420px, var(--usable-w) - 8px);
    max-height: calc(var(--usable-h) * 0.7);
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
  .no-icon { width: 14px; flex: none; }
  .indent { padding-left: 30px; }
  .label { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .hint { color: var(--muted); font-size: 12px; }
  .sheet button { min-height: 48px; font-size: 14px; }
  .sheet .label { white-space: normal; overflow-wrap: anywhere; }
  .sheet .hint { max-width: 40%; white-space: normal; overflow-wrap: anywhere; }
  hr { border: 0; border-top: 1px solid var(--line); margin: 4px 2px; }
</style>
