<script lang="ts">
  import Chart from './Chart.svelte'
  import { api, fail, toast, type HostMetrics, type Sample } from './state.svelte'
  import type { Pane } from './workspace.svelte'
  import { fmtBytes, fmtUptime } from './util'

  type Process = { pid: number; user: string; name: string; cmd: string; cpu: number; mem: number }
  type Range = NonNullable<Pane['range']>

  // A pane with a host's charts and processes. Polls only while shown: panes stay mounted when hidden.
  let { pane = $bindable(), visible }: { pane: Pane; visible: boolean } = $props()

  let m = $state<HostMetrics | null>(null)
  let hist = $state<Sample[] | null>(null) // stored averages; the last hour uses them before the live samples start
  let procs = $state<Process[] | null>(null)
  let procErr = $state('')
  let procsOpen = $state(true)
  let byMem = $state(false)
  let allProcs = $state(false)
  const range = $derived<Range>(pane.range ?? '1h')
  const ranges: Range[] = ['1h', '24h', '7d', '30d']

  $effect(() => {
    if (!visible) return
    const id = pane.hostId
    const load = () => api<HostMetrics>('GET', `/api/hosts/${id}/metrics`).then((r) => (m = r), fail)
    load()
    const iv = setInterval(load, 10000)
    return () => clearInterval(iv)
  })

  $effect(() => {
    if (!visible) return
    const id = pane.hostId
    hist = null // another range's rows would show under this one's axis
    const load = () => api<Sample[]>('GET', `/api/hosts/${id}/metrics/history?range=${range}`).then((r) => (hist = r), fail)
    load()
    const iv = setInterval(load, 60000)
    return () => clearInterval(iv)
  })

  // Each read takes a second on the host (it samples CPU use), so the next starts 5 s after the last one ended.
  $effect(() => {
    if (!visible || !procsOpen) return
    const id = pane.hostId
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const load = async () => {
      try {
        procs = await api<Process[]>('GET', `/api/hosts/${id}/processes`)
        procErr = ''
      } catch (e) {
        procErr = (e as Error).message
      }
      if (!stopped) timer = setTimeout(load, 5000)
    }
    load()
    return () => ((stopped = true), clearTimeout(timer))
  })

  // The last hour: live samples, after the minute averages from before they start (Jumpdeck restarted meanwhile).
  // A stretch without samples (Jumpdeck stopped, host unreachable) gets an empty point, so the lines break there
  // instead of bridging it: more than 2.5 steps apart, a step being 10 s live and the stored resolution before.
  const s = $derived.by(() => {
    const ring = range === '1h' ? (m?.samples ?? []) : []
    const first = ring[0]?.t ?? Infinity
    const pts = [...(hist ?? []).filter((x) => x.t < first), ...ring]
    const step = (range === '7d' || range === '30d' ? 900 : 60) * 1000
    const out: Sample[] = []
    for (const [i, x] of pts.entries()) {
      if (i && x.t - pts[i - 1].t > 2.5 * (x.t > first ? 10_000 : step)) out.push(gap(pts[i - 1].t + 1))
      out.push(x)
    }
    return out
  })
  const gap = (t: number) =>
    ({ t, cpu: null, iowait: null, steal: null, memUsed: null, memTotal: null, load1: null, rx: null, tx: null, diskR: null, diskW: null }) as unknown as Sample
  const t = $derived(s.map((x) => x.t / 1000))
  const memTotal = $derived(s.at(-1)?.memTotal ?? 0)
  const info = $derived(m?.info)
  const sorted = $derived(procs && (byMem ? procs.toSorted((a, b) => b.mem - a.mem) : procs))
  const pct = (v: number) => `${Math.round(v)}%`
  const rate = (v: number) => `${fmtBytes(v)}/s`
  const num = (v: number) => String(+v.toFixed(2))
  const sync = $derived(`stats-${pane.key}`)

  async function signal(p: Process, force: boolean) {
    const what = `${p.name} (PID ${p.pid})`
    if (!confirm(force ? `Kill ${what} now? It gets no chance to clean up.` : `Ask ${what} to end?`)) return
    try {
      await api('POST', `/api/hosts/${pane.hostId}/processes/${p.pid}/signal`, { force })
      toast(`${force ? 'Killed' : 'Asked to end:'} ${what}`)
    } catch (e) {
      fail(e)
    }
  }
</script>

<div class="stats">
  {#if !m}
    <p class="muted">Loading…</p>
  {:else if m.status === 'unsupported'}
    <p>Stats unsupported (non-Linux host)</p>
  {:else if m.status === 'off'}
    <p class="muted">Metrics are disabled for this host. Enable them in the host's settings.</p>
  {:else if m.status === 'error'}
    <p class="error">Metrics error: {m.error || 'unknown error'}</p>
  {:else}
    {#if info}
      <dl class="facts">
        <div><dt>System</dt><dd>{info.os || 'Linux'}</dd></div>
        <div><dt>Kernel</dt><dd class="mono">{info.kernel}</dd></div>
        <div><dt>Uptime</dt><dd>{fmtUptime(info.uptime)}</dd></div>
        <div><dt>CPU</dt><dd>{info.cores} {info.cores === 1 ? 'core' : 'cores'}</dd></div>
        <div title="Average runnable processes over 1, 5 and 15 minutes. Above the core count, work is waiting for CPU.">
          <dt>Load 1 / 5 / 15</dt>
          <dd>{#each info.load as l, i (i)}<span class:hot={l > info.cores}>{l.toFixed(2)}</span>{' '}{/each}</dd>
        </div>
        <div><dt>Swap</dt><dd>{info.swapTotal ? `${fmtBytes(info.swapUsed)} / ${fmtBytes(info.swapTotal)}` : 'none'}</dd></div>
      </dl>
    {/if}

    <div class="bar-row">
      <h3>Charts</h3>
      <div class="seg" role="radiogroup" aria-label="Time range">
        {#each ranges as r (r)}
          <label class:on={range === r}><input type="radio" name="range-{pane.key}" checked={range === r} onchange={() => (pane.range = r)} />{r}</label>
        {/each}
      </div>
    </div>
    {#if s.length < 2}
      <p class="muted">{!hist ? 'Loading…' : range === '1h' ? 'Collecting samples…' : 'No history yet. Jumpdeck stores minute averages from now on.'}</p>
    {:else}
      <div class="charts">
        <Chart
          title="CPU"
          {sync}
          data={[t, s.map((x) => x.cpu), s.map((x) => x.iowait), s.map((x) => x.steal)]}
          series={[
            { label: 'Busy', stroke: 'var(--accent)' },
            { label: 'I/O wait', stroke: 'var(--warn)' },
            { label: 'Steal', stroke: 'var(--bad)' },
          ]}
          fmt={pct}
          max={100}
        />
        <Chart title="Memory ({fmtBytes(memTotal)})" {sync} data={[t, s.map((x) => x.memUsed)]} series={[{ label: 'Used', stroke: 'var(--ok)' }]} fmt={fmtBytes} max={memTotal} />
        <Chart
          title="Network"
          {sync}
          data={[t, s.map((x) => x.rx), s.map((x) => x.tx)]}
          series={[
            { label: '↓ In', stroke: 'var(--accent)' },
            { label: '↑ Out', stroke: 'var(--warn)' },
          ]}
          fmt={rate}
        />
        <Chart
          title="Disk I/O"
          {sync}
          data={[t, s.map((x) => x.diskR), s.map((x) => x.diskW)]}
          series={[
            { label: 'Read', stroke: 'var(--accent)' },
            { label: 'Write', stroke: 'var(--orange)' },
          ]}
          fmt={rate}
        />
        <Chart title="Load (1 min)" {sync} data={[t, s.map((x) => x.load1)]} series={[{ label: 'Load', stroke: 'var(--purple)' }]} fmt={num} />
      </div>
    {/if}

    <div class="tables">
      {#if m.disks.length}
        <table>
          <thead><tr><th>Mount</th><th>Usage</th><th class="num">Used / Size</th></tr></thead>
          <tbody>
            {#each m.disks as d (d.mount)}
              {@const p = d.size ? (d.used / d.size) * 100 : 0}
              <tr title={d.fs}>
                <td class="mono">{d.mount}</td>
                <td><span class="bar" class:hot={p > 90}><span style:width="{p}%"></span></span> {p.toFixed(0)}%</td>
                <td class="num">{fmtBytes(d.used)} / {fmtBytes(d.size)}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
      {#if m.nets.length}
        <table>
          <thead><tr><th>Interface</th><th class="num">↓ In</th><th class="num">↑ Out</th></tr></thead>
          <tbody>
            {#each m.nets as n (n.name)}
              <tr><td class="mono">{n.name}</td><td class="num">{rate(n.rx)}</td><td class="num">{rate(n.tx)}</td></tr>
            {/each}
          </tbody>
        </table>
      {/if}
    </div>

    <div class="bar-row">
      <h3>Processes</h3>
      <button class="link" onclick={() => (procsOpen = !procsOpen)}>{procsOpen ? 'Hide' : 'Show'}</button>
    </div>
    {#if procsOpen}
      {#if procErr}
        <p class="error">{procErr}</p>
      {:else if !sorted}
        <p class="muted">Loading…</p>
      {:else}
        <table class="procs">
          <thead>
            <tr>
              <th class="num">PID</th>
              <th>User</th>
              <th class="num" aria-sort={byMem ? undefined : 'descending'}><button class="link" class:on={!byMem} onclick={() => (byMem = false)}>CPU</button></th>
              <th class="num" aria-sort={byMem ? 'descending' : undefined}><button class="link" class:on={byMem} onclick={() => (byMem = true)}>Memory</button></th>
              <th>Command</th>
              <th><span class="sr">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            {#each allProcs ? sorted : sorted.slice(0, 20) as p (p.pid)}
              <tr>
                <td class="num mono">{p.pid}</td>
                <td>{p.user}</td>
                <td class="num">{p.cpu.toFixed(1)}%</td>
                <td class="num">{fmtBytes(p.mem)}{#if memTotal}{' '}<span class="muted">{((p.mem / memTotal) * 100).toFixed(1)}%</span>{/if}</td>
                <td class="cmd mono" title={p.cmd || p.name}>{p.cmd || `[${p.name}]`}</td>
                <td class="row-actions">
                  <button class="icon danger" title="Send TERM: ask it to end" onclick={() => signal(p, false)}>End</button>
                  <button class="icon danger" title="Send KILL: end it at once" onclick={() => signal(p, true)}>Kill</button>
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
        {#if sorted.length > 20}
          <button class="link more" onclick={() => (allProcs = !allProcs)}>{allProcs ? 'Show top 20' : `Show all ${sorted.length}`}</button>
        {/if}
      {/if}
    {/if}
  {/if}
</div>

<style>
  .stats { overflow: auto; padding: 12px 16px 16px; background: var(--bg); }
  .stats > p { margin: 0; }
  .facts { display: grid; grid-template-columns: repeat(auto-fill, minmax(150px, 1fr)); gap: 8px 16px; margin: 0 0 16px; }
  .facts div { min-width: 0; }
  .facts dt { color: var(--muted); font-size: 11px; text-transform: uppercase; letter-spacing: 0.04em; }
  .facts dd { margin: 2px 0 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-variant-numeric: tabular-nums; }
  .hot { color: var(--bad); }
  .bar-row { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin: 20px 0 8px; }
  .bar-row:first-of-type { margin-top: 0; }
  .bar-row h3 { margin: 0; }
  .seg { display: inline-flex; border: 1px solid var(--line); border-radius: 6px; overflow: hidden; font-size: 12px; }
  .seg label { padding: 2px 10px; cursor: pointer; color: var(--muted); background: var(--bg3); }
  .seg label + label { border-left: 1px solid var(--line); }
  .seg label:hover { color: var(--fg); }
  .seg label.on { background: var(--primary); color: var(--on-primary); }
  .seg label:has(input:focus-visible) { outline: 2px solid var(--accent); outline-offset: -2px; }
  .seg input { position: absolute; opacity: 0; pointer-events: none; }
  /* Side by side while both fit their content, else stacked: a table never shrinks under its widest row. */
  .tables { display: flex; flex-wrap: wrap; gap: 16px; margin-top: 20px; align-items: flex-start; }
  .tables > table { flex: 1 1 300px; width: auto; }
  .procs .cmd { max-width: 0; width: 100%; overflow: hidden; text-overflow: ellipsis; }
  .procs th .link { color: var(--muted); font-weight: 500; padding: 0; }
  .procs th .link.on { color: var(--fg); }
  .procs .row-actions { white-space: nowrap; }
  .more { margin-top: 6px; }
</style>
