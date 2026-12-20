<script lang="ts">
  import { untrack } from 'svelte'
  import uPlot from 'uplot'
  import 'uplot/dist/uPlot.min.css'
  import { applied } from './state.svelte'
  import { viewport } from './viewport.svelte'

  // fill: 'heat' shades by level, green to red over the value range (for percentages); 'fade' fades the line's color out.
  type Series = { label: string; stroke: string; fill?: 'heat' | 'fade' }
  let {
    title,
    data,
    series,
    fmt,
    max,
    sync,
    height = 130,
  }: { title?: string; data: uPlot.AlignedData; series: Series[]; fmt: (v: number) => string; max?: number; sync: string; height?: number } = $props()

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

  // Use the plot area as a slider. Keep vertical panning native so a stack of charts can still scroll.
  function inspect(p: uPlot) {
    const area = p.over
    area.tabIndex = 0
    area.setAttribute('role', 'slider')
    area.setAttribute('aria-label', `Inspect ${series.map((s) => s.label).join(', ')}`)
    area.setAttribute('aria-valuemin', '0')
    const live = () => p.setCursor({ left: -10, top: -10 })
    const show = (i: number) => p.setCursor({ left: p.valToPos(p.data[0][i], 'x'), top: area.clientHeight / 2 })
    const scrub = (e: PointerEvent) => {
      if (e.pointerType === 'mouse' || !e.isPrimary || !e.buttons) return
      if (e.type === 'pointerdown') {
        e.preventDefault()
        area.focus({ preventScroll: true })
      }
      show(p.posToIdx(e.clientX - area.getBoundingClientRect().left))
    }
    area.onpointerdown = area.onpointermove = scrub
    area.onpointercancel = area.onblur = live
    area.onkeydown = (e) => {
      const last = p.data[0].length - 1
      const i = p.cursor.idx ?? last
      switch (e.key) {
        case 'ArrowRight': case 'ArrowUp': show(Math.min(last, i + 1)); break
        case 'ArrowLeft': case 'ArrowDown': show(Math.max(0, i - 1)); break
        case 'Home': show(0); break
        case 'End': case 'Escape': live(); break
        default: return
      }
      e.preventDefault()
    }
  }

  function describe(p: uPlot) {
    const last = p.data[0].length - 1
    const i = p.legend.idx ?? last
    const values = series.map((s, j) => {
      const v = p.data[j + 1][i]
      return `${s.label}: ${v == null ? 'no data' : fmt(v)}`
    })
    p.over.setAttribute('aria-valuemax', String(last))
    p.over.setAttribute('aria-valuenow', String(i))
    p.over.setAttribute('aria-valuetext', `${dayTime.format(p.data[0][i] * 1000)}, ${values.join(', ')}`)
  }

  // A canvas can't use CSS variables, so colors are resolved here and the chart is rebuilt when the theme changes.
  $effect(() => {
    void applied.theme
    const mobile = viewport.mobile
    const css = getComputedStyle(document.documentElement)
    const color = (v: string) => v.replace(/var\((--[\w-]+)\)/, (_, n) => css.getPropertyValue(n).trim())
    const axis = {
      stroke: color('var(--muted)'),
      font: `11px ${css.getPropertyValue('--mono')}`,
      grid: { stroke: color('var(--bg3)'), width: 1 },
      ticks: { stroke: color('var(--bg3)'), width: 1 },
    }
    // Theme colors are #rrggbb, so an alpha byte appends.
    const heatStops = [color('var(--ok)'), color('var(--warn)'), color('var(--bad)')]
    const heat = (alpha: string) => (u: uPlot) => {
      const g = u.ctx.createLinearGradient(0, u.bbox.top + u.bbox.height, 0, u.bbox.top)
      heatStops.forEach((c, i) => g.addColorStop(i / 2, c + alpha))
      return g
    }
    const fade = (c: string) => (u: uPlot) => {
      const g = u.ctx.createLinearGradient(0, u.bbox.top, 0, u.bbox.top + u.bbox.height)
      g.addColorStop(0, c + '66')
      g.addColorStop(1, c + '08')
      return g
    }
    // Legend markers and hover points are HTML, where a canvas gradient means nothing: they take the plain color.
    const cols = ['', ...series.map((s) => color(s.stroke))]
    const plain = (_u: uPlot, i: number) => cols[i]
    const p = untrack(
      () =>
        new uPlot(
          {
            width: el.clientWidth,
            hooks: mobile ? { ready: [inspect], setLegend: [describe] } : {},
            height,
            cursor: { sync: { key: sync }, points: { stroke: plain, fill: plain } },
            legend: { markers: { stroke: plain, fill: plain } },
            scales: { y: { range: (_u, _lo, hi) => [0, max ?? (hi > 0 ? hi * 1.1 : 1)] } },
            axes: [
              { ...axis, size: 30, space: 110, values: (_u, ts, _i, _s, incr) => ts.map((t) => (incr >= 86400 ? day : incr < 60 ? hhmmss : hhmm).format(t * 1000)) },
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
                stroke: s.fill === 'heat' ? heat('') : cols[i + 1],
                fill: s.fill === 'heat' ? heat('4d') : s.fill === 'fade' ? fade(cols[i + 1]) : undefined,
                width: 1.5,
                points: { show: false },
                value: (u: uPlot, v: number | null, _s: number, idx: number | null) => { const x = at(u, i + 1, v, idx); return x == null ? '' : fmt(x) },
              })),
            ],
          },
          data,
          el,
        ),
    )
    plot = p
    // A hidden pane (display: none) measures 0 wide; skipping it spares a redraw on hiding and another on showing again.
    const ro = new ResizeObserver(() => el.clientWidth && el.clientWidth !== p.width && p.setSize({ width: el.clientWidth, height }))
    ro.observe(el)
    return () => {
      ro.disconnect()
      p.destroy()
    }
  })

  $effect(() => plot?.setData(data))
</script>

<figure class="chart">
  {#if title}<figcaption>{title}</figcaption>{/if}
  <div bind:this={el}></div>
</figure>

<style>
  .chart :global(.u-over[role=slider]) { touch-action: pan-y pinch-zoom; }
  :global(:root:is([data-compact], [data-touch])) .chart :global(.u-legend th) { min-height: 44px; display: inline-flex; align-items: center; }
</style>
