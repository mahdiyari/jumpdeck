<script lang="ts">
  import { onMount, type Snippet } from 'svelte'
  import Icon from './Icon.svelte'

  let {
    title,
    onclose,
    wide = false,
    full = false,
    danger = false,
    children,
  }: { title: string; onclose: () => void; wide?: boolean; full?: boolean; danger?: boolean; children: Snippet } = $props()

  let d: HTMLDialogElement
  onMount(() => d.showModal())
</script>

<dialog bind:this={d} {onclose} class:wide class:full class:danger aria-label={title}>
  <header>
    <h2>{title}</h2>
    <form method="dialog"><button class="icon" aria-label="Close"><Icon name="x" /></button></form>
  </header>
  <div class="body">{@render children()}</div>
</dialog>
