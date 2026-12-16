<script lang="ts">
  import { onMount } from 'svelte'
  import uPlot from 'uplot'
  import 'uplot/dist/uPlot.min.css'
  import { fmtBytes } from './util'

  let {
    title,
    data,
    series,
    bytes = false,
    max,
  }: { title: string; data: uPlot.AlignedData; series: uPlot.Series[]; bytes?: boolean; max?: number } = $props()

  let el: HTMLDivElement
  let plot: uPlot | undefined
  const axis = { stroke: '#8a90a0', grid: { stroke: '#262a33', width: 1 }, ticks: { stroke: '#262a33', width: 1 } }

  onMount(() => {
    const p = new uPlot(
      {
        width: el.clientWidth,
        height: 130,
        legend: { show: false },
        scales: { y: { range: (_u, _lo, hi) => [0, max ?? (hi > 0 ? hi * 1.1 : 1)] } },
        axes: [axis, { ...axis, size: 52, values: (_u, vals) => vals.map((v) => (bytes ? fmtBytes(v) : String(+v.toFixed(2)))) }],
        series: [{}, ...series.map((s) => ({ width: 1.5, ...s }))],
      },
      data,
      el,
    )
    plot = p
    const ro = new ResizeObserver(() => p.setSize({ width: el.clientWidth, height: 130 }))
    ro.observe(el)
    return () => {
      ro.disconnect()
      p.destroy()
    }
  })

  $effect(() => plot?.setData(data))
</script>

<figure class="chart">
  <figcaption>{title}</figcaption>
  <div bind:this={el}></div>
</figure>
