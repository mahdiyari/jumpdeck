<script lang="ts">
  import { onMount, type Snippet } from 'svelte'
  import Icon from './Icon.svelte'
  import { watchBack } from './viewport.svelte'

  let {
    title,
    onclose,
    onback,
    wide = false,
    full = false,
    danger = false,
    locked = false,
    actions = false,
    children,
  }: { title: string; onclose: () => void; onback?: () => void; wide?: boolean; full?: boolean; danger?: boolean; locked?: boolean; actions?: boolean; children: Snippet } = $props()

  let d: HTMLDialogElement
  let pressed = false // the press started on the backdrop
  onMount(() => {
    d.showModal()
    if (actions) d.querySelector<HTMLButtonElement>('[role=menu] button:not(:disabled)')?.focus({ preventScroll: true })
    return watchBack(() => { if (!locked) onback ? onback() : d.close() })
  })
</script>

<!-- Light dismiss for action sheets. Not closedby="any": Safari lacks it before 27.3, and Chrome closes a sheet that
     a tap opens (a link preview on mouseup) with that same tap. The dialog has no padding, so only a backdrop tap
     targets it. Escape works through the dialog's own cancel. -->
<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
<dialog bind:this={d} {onclose} oncancel={(e) => {
  if (locked || onback) e.preventDefault()
  if (!locked) onback?.()
}}
  onpointerdown={(e) => (pressed = e.target === d)} onclick={(e) => { if (actions && pressed && e.target === d) d.close() }}
  class="modal" class:wide class:full class:danger class:actions aria-label={title}>
  <header>
    <h2>{title}</h2>
    <form method="dialog"><button class="icon" disabled={locked} aria-label="Close"><Icon name="x" /></button></form>
  </header>
  <div class="body">{@render children()}</div>
</dialog>
