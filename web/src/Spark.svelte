<script lang="ts">
  let { values }: { values: number[] } = $props()
  const pts = $derived(values.map((v, i) => `${40 - ((values.length - 1 - i) / 59) * 40},${11 - (v / 100) * 10}`).join(' '))
</script>

{#if values.length > 1}
  <svg class="spark" width="40" height="12" viewBox="0 0 40 12" role="img" aria-label="CPU {Math.round(values[values.length - 1])}%">
    <polyline points={pts} />
  </svg>
{/if}
