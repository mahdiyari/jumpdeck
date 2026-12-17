<script lang="ts">
  import { untrack } from 'svelte'
  import uPlot from 'uplot'
  import 'uplot/dist/uPlot.min.css'
  import { applied } from './state.svelte'

  let {
    title,
    data,
    series,
    fmt,
    max,
    sync,
  }: { title: string; data: uPlot.AlignedData; series: { label: string; stroke: string }[]; fmt: (v: number) => string; max?: number; sync: string } =
    $props()

  let el: HTMLDivElement
  let plot: uPlot | undefined
  const hhmm = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' })
  const hhmmss = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
  const day = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric' })
  const dayTime = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
  // The legend shows the hovered sample (blank in a gap), and the latest one while the pointer is elsewhere.
  const at = (u: uPlot, i: number, v: number | null, idx: number | null) => (idx == null ? u.data[i].at(-1) : v) ?? null

  // The value axis is as wide as its longest label ("1000B/s" doesn't fit a fixed width), measured in the axis font.
  const labelWidth = (u: uPlot, vs: string[] | null, i: number, cycle: number) => {
    const a = u.axes[i]
    if (cycle > 1) return (a as { _size?: number })._size ?? 0
    u.ctx.font = a.font?.[0] ?? u.ctx.font
    const w = Math.max(0, ...(vs ?? []).map((v) => u.ctx.measureText(v).width)) / devicePixelRatio
    return Math.ceil(w + (a.ticks?.size ?? 10) + (a.gap ?? 5) + 4)
  }

  // A canvas can't use CSS variables, so colors are resolved here and the chart is rebuilt when the theme changes.
  $effect(() => {
    void applied.theme
    const css = getComputedStyle(document.documentElement)
    const color = (v: string) => v.replace(/var\((--[\w-]+)\)/, (_, n) => css.getPropertyValue(n).trim())
    const axis = { stroke: color('var(--muted)'), grid: { stroke: color('var(--bg3)'), width: 1 }, ticks: { stroke: color('var(--bg3)'), width: 1 } }
    const p = untrack(
      () =>
        new uPlot(
          {
            width: el.clientWidth,
            height: 130,
            cursor: { sync: { key: sync } },
            scales: { y: { range: (_u, _lo, hi) => [0, max ?? (hi > 0 ? hi * 1.1 : 1)] } },
            axes: [
              { ...axis, space: 80, values: (_u, ts, _i, _s, incr) => ts.map((t) => (incr >= 86400 ? day : incr < 60 ? hhmmss : hhmm).format(t * 1000)) },
              { ...axis, size: labelWidth, values: (_u, vs) => vs.map(fmt) },
            ],
            series: [
              {
                value: (u, v, _s, idx) => {
                  const t = at(u, 0, v, idx)
                  const ts = u.data[0]
                  return t == null ? '' : (ts[ts.length - 1] - ts[0] > 86400 ? dayTime : hhmmss).format(t * 1000)
                },
              },
              ...series.map((s, i) => ({
                label: s.label,
                stroke: color(s.stroke),
                width: 1.5,
                value: (u: uPlot, v: number | null, _s: number, idx: number | null) => { const x = at(u, i + 1, v, idx); return x == null ? '' : fmt(x) },
              })),
            ],
          },
          data,
          el,
        ),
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
