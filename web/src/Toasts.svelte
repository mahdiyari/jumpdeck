<script lang="ts">
  import { ui } from './state.svelte'

  let el: HTMLDivElement

  // Re-showing a popover moves it to the top of the top layer, above any open modal dialog.
  $effect(() => {
    el.hidePopover()
    if (ui.toasts.length) el.showPopover()
  })
</script>

<div popover="manual" bind:this={el} class="toasts" role="status" aria-live="polite">
  {#each ui.toasts as t (t.id)}<div class="toast">{t.msg}</div>{/each}
</div>
