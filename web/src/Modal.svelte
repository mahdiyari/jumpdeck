<script lang="ts">
  import { onMount, type Snippet } from 'svelte'
  import Icon from './Icon.svelte'

  let {
    title,
    onclose,
    wide = false,
    full = false,
    danger = false,
    locked = false,
    children,
  }: { title: string; onclose: () => void; wide?: boolean; full?: boolean; danger?: boolean; locked?: boolean; children: Snippet } = $props()

  let d: HTMLDialogElement
  onMount(() => d.showModal())
</script>

<dialog bind:this={d} {onclose} oncancel={(e) => { if (locked) e.preventDefault() }} class:wide class:full class:danger aria-label={title}>
  <header>
    <h2>{title}</h2>
    <form method="dialog"><button class="icon" disabled={locked} aria-label="Close"><Icon name="x" /></button></form>
  </header>
  <div class="body">{@render children()}</div>
</dialog>
