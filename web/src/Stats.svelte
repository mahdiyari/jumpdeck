<script lang="ts">
  import Chart from './Chart.svelte'
  import { poll, viewport } from './viewport.svelte'
  import { api, askOk, fail, toast, type HostMetrics, type Sample } from './state.svelte'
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
  let histFor = '' // the host and range hist holds: showing the pane again keeps it instead of rebuilding the charts

  $effect(() => {
    if (!visible) return
    const id = pane.hostId
    const load = () => api<HostMetrics>('GET', `/api/hosts/${id}/metrics`).then((r) => (m = r), fail)
    return poll(load, 10000)
  })

  $effect(() => {
    if (!visible) return
    const id = pane.hostId
    if (histFor !== `${id} ${range}`) {
      hist = null // another range's rows would show under this one's axis
      histFor = `${id} ${range}`
    }
    const key = histFor
    return poll(() => api<Sample[]>('GET', `/api/hosts/${id}/metrics/history?range=${range}`).then((r) => {
      if (histFor === key) hist = r
    }, fail), 60000)
  })

  // Sampling CPU takes a second on the host. Never overlap reads, even when returning to the app.
  $effect(() => {
    if (!visible || !procsOpen) return
    const id = pane.hostId
    let stopped = false
    let busy = false
    const stop = poll(async () => {
      if (busy) return
      busy = true
      try {
        const rows = await api<Process[]>('GET', `/api/hosts/${id}/processes`)
        if (stopped) return
        procs = rows
        procErr = ''
      } catch (e) {
        if (!stopped) procErr = (e as Error).message
      } finally {
        busy = false
      }
    }, 6000)
    return () => ((stopped = true), stop())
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
  const last = $derived(m?.samples.at(-1))
  const share = (part: number, whole: number) => (whole ? (part / whole) * 100 : 0)
  const sorted = $derived(procs && (byMem ? procs.toSorted((a, b) => b.mem - a.mem) : procs))
  const shown = $derived(allProcs ? sorted : sorted?.slice(0, 20))
  const pct = (v: number) => `${Math.round(v)}%`
  const rate = (v: number) => `${fmtBytes(v)}/s`
  const num = (v: number) => String(+v.toFixed(2))
  const sync = $derived(`stats-${pane.key}`)

  async function signal(p: Process, force: boolean) {
    const what = `${p.name} (PID ${p.pid})`
    if (!await askOk(force ? `Kill ${what} now?` : `Ask ${what} to end?`,
      force ? 'It gets no chance to clean up.' : 'Send the process a termination request.', force ? 'Kill' : 'End', true)) return
    try {
      await api('POST', `/api/hosts/${pane.hostId}/processes/${p.pid}/signal`, { force })
      toast(`${force ? 'Killed' : 'Asked to end:'} ${what}`)
    } catch (e) {
      fail(e)
    }
  }
</script>

<div class="stats" class:mobile={viewport.mobile}>
  {#if !m}
    <p class="muted">Loading…</p>
  {:else if m.status === 'unsupported'}
    <p>Stats unsupported (non-Linux host)</p>
  {:else if m.status === 'off'}
    <p class="muted">Metrics are disabled for this host. Enable them in the host's settings.</p>
  {:else if m.status === 'error' && !m.info}
    <p class="error">Metrics error: {m.error || 'unknown error'}</p>
  {:else}
    {#if m.status === 'error'}<p class="error stale">Stats paused: {m.error || 'unknown error'}</p>{/if}
    <div class="grid">
      <section class="box cpu">
        <h3>cpu</h3>
        <div class="seg corner" role="radiogroup" aria-label="Time range">
          {#each ranges as r (r)}
            <label class:on={range === r}><input type="radio" name="range-{pane.key}" checked={range === r} onchange={() => (pane.range = r)} />{r}</label>
          {/each}
        </div>
        <div class="split">
          <div>
            {#if s.length < 2}
              <p class="muted">{!hist ? 'Loading…' : range === '1h' ? 'Collecting samples…' : 'No history yet. Jumpdeck stores minute averages from now on.'}</p>
            {:else}
              <Chart
                {sync}
                height={150}
                data={[t, s.map((x) => x.cpu), s.map((x) => x.iowait), s.map((x) => x.steal)]}
                series={[
                  { label: 'Busy', stroke: 'var(--ok)', fill: 'heat' },
                  { label: 'I/O wait', stroke: 'var(--warn)' },
                  { label: 'Steal', stroke: 'var(--bad)' },
                ]}
                fmt={pct}
                max={100}
              />
              <Chart {sync} height={100} data={[t, s.map((x) => x.load1)]} series={[{ label: 'Load 1m', stroke: 'var(--purple)', fill: 'fade' }]} fmt={num} />
            {/if}
          </div>
          {#if info}
            <dl class="rows">
              {#if last}<dt>Busy</dt><dd class="meter">{@render gauge(last.cpu)}<span>{pct(last.cpu)}</span></dd>{/if}
              <dt title="Average runnable processes over 1, 5 and 15 minutes. Above the core count, work is waiting for CPU.">Load</dt>
              <dd>{#each info.load as l, i (i)}<span class:hot={l > info.cores}>{l.toFixed(2)}</span>{' '}{/each}</dd>
              <dt>Cores</dt><dd>{info.cores}</dd>
              <dt>Uptime</dt><dd>{fmtUptime(info.uptime)}</dd>
              <dt>System</dt><dd title={info.os}>{info.os || 'Linux'}</dd>
              <dt>Kernel</dt><dd title={info.kernel}>{info.kernel}</dd>
            </dl>
          {/if}
        </div>
      </section>

      <section class="box mem">
        <h3>mem</h3>
        {#if last}
          <dl class="rows">
            <dt>Used</dt>
            <dd class="meter">{@render gauge(share(last.memUsed, last.memTotal))}<span>{fmtBytes(last.memUsed)} / {fmtBytes(last.memTotal)}</span></dd>
            {#if info}
              <dt>Swap</dt>
              <dd class="meter">
                {#if info.swapTotal}{@render gauge(share(info.swapUsed, info.swapTotal))}<span>{fmtBytes(info.swapUsed)} / {fmtBytes(info.swapTotal)}</span>
                {:else}<span class="muted">none</span>{/if}
              </dd>
            {/if}
          </dl>
        {/if}
        {#if s.length >= 2}
          <Chart {sync} data={[t, s.map((x) => x.memUsed)]} series={[{ label: 'Used', stroke: 'var(--ok)', fill: 'heat' }]} fmt={fmtBytes} max={memTotal} />
        {/if}
      </section>

      <section class="box net">
        <h3>net</h3>
        {#if m.nets.length}
          <dl class="rows">
            {#each m.nets as n (n.name)}<dt>{n.name}</dt><dd>↓ {rate(n.rx)} &nbsp;↑ {rate(n.tx)}</dd>{/each}
          </dl>
        {/if}
        {#if s.length >= 2}
          <Chart
            {sync}
            data={[t, s.map((x) => x.rx), s.map((x) => x.tx)]}
            series={[
              { label: '↓ In', stroke: 'var(--accent)', fill: 'fade' },
              { label: '↑ Out', stroke: 'var(--purple)', fill: 'fade' },
            ]}
            fmt={rate}
          />
        {/if}
      </section>

      <section class="box disk">
        <h3>disks</h3>
        {#if m.disks.length}
          <dl class="rows">
            {#each m.disks as d (d.mount)}
              {@const p = share(d.used, d.size)}
              <dt title="{d.mount} ({d.fs})">{d.mount}</dt>
              <dd class="meter">{@render gauge(p)}<span>{Math.round(p)}% · {fmtBytes(d.used)} / {fmtBytes(d.size)}</span></dd>
            {/each}
          </dl>
        {/if}
        {#if s.length >= 2}
          <Chart
            {sync}
            data={[t, s.map((x) => x.diskR), s.map((x) => x.diskW)]}
            series={[
              { label: 'Read', stroke: 'var(--accent)', fill: 'fade' },
              { label: 'Write', stroke: 'var(--orange)', fill: 'fade' },
            ]}
            fmt={rate}
          />
        {/if}
      </section>

      <section class="box proc">
        <h3>proc</h3>
        <button class="link corner" aria-expanded={procsOpen} onclick={() => (procsOpen = !procsOpen)}>{procsOpen ? 'Hide' : 'Show'}<span class="sr"> processes</span></button>
        {#if !procsOpen}
          <p class="muted">Hidden. Showing processes reads them on the host every few seconds.</p>
        {:else if procErr}
          <p class="error">{procErr}</p>
        {:else if !sorted}
          <p class="muted">Loading…</p>
        {:else}
          {#if viewport.mobile}
            <div class="row">
              Sort by
              <button aria-pressed={!byMem} class:primary={!byMem} onclick={() => (byMem = false)}>CPU</button>
              <button aria-pressed={byMem} class:primary={byMem} onclick={() => (byMem = true)}>Memory</button>
            </div>
            {#each shown ?? [] as p (p.pid)}
              <details>
                <summary>{p.name} · PID {p.pid} · {p.cpu.toFixed(1)}% CPU · {fmtBytes(p.mem)}</summary>
                <div>User: {p.user}{#if memTotal} · Memory: {share(p.mem, memTotal).toFixed(1)}%{/if}</div>
                <code>{p.cmd || `[${p.name}]`}</code>
                <div class="row end">
                  <button onclick={() => signal(p, false)}>End (TERM)</button>
                  <button class="kill" onclick={() => signal(p, true)}>Kill (KILL)</button>
                </div>
              </details>
            {/each}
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
              {#each shown ?? [] as p (p.pid)}
                <tr>
                  <td class="num">{p.pid}</td>
                  <td>{p.user}</td>
                  <td class="num">{@render gauge(p.cpu)}{p.cpu.toFixed(1)}%</td>
                  <td class="num">{fmtBytes(p.mem)}{#if memTotal}{' '}<span class="muted">{share(p.mem, memTotal).toFixed(1)}%</span>{/if}</td>
                  <td class="cmd" title={p.cmd || p.name}>{p.cmd || `[${p.name}]`}</td>
                  <td class="row-actions">
                    <button class="icon danger" title="Send TERM: ask it to end" onclick={() => signal(p, false)}>End</button>
                    <button class="icon danger" title="Send KILL: end it at once" onclick={() => signal(p, true)}>Kill</button>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
          {/if}
          {#if sorted.length > 20}
            <button class="link more" onclick={() => (allProcs = !allProcs)}>{allProcs ? 'Show top 20' : `Show all ${sorted.length}`}</button>
          {/if}
        {/if}
      </section>
    </div>
  {/if}
</div>

<!-- A segmented meter colored by position, green to red: how full it is reads from its color as well as its length. -->
{#snippet gauge(p: number)}<span class="gauge" style:--p="{Math.min(100, Math.max(0, p))}%" aria-hidden="true"></span>{/snippet}

<style>
  .stats { overflow: auto; padding: 16px 12px 12px; background: var(--bg); container-type: inline-size; font: 12px/1.4 var(--mono); font-variant-numeric: tabular-nums; }
  .stats > p { margin: 0; }
  .stats > p.stale { margin-bottom: 12px; }
  /* Flex, not grid: full-width boxes in a grid keep every auto-fit column, so the middle row left empty ones. */
  .grid { display: flex; flex-wrap: wrap; gap: 20px 12px; }
  /* btop's boxes: a colored frame per kind, the title set into the top border. */
  .box { flex: 1 1 300px; position: relative; min-width: 0; padding: 14px 10px 8px; border: 1px solid color-mix(in srgb, var(--c) 45%, var(--line)); border-radius: 6px; }
  .box > h3 { position: absolute; top: 0; left: 10px; transform: translateY(-50%); padding: 0 6px; background: var(--bg); color: var(--c); font: 600 12px/1 var(--mono); }
  .box p { margin: 0; }
  .cpu, .proc { flex-basis: 100%; }
  .corner { position: absolute; top: 0; right: 10px; transform: translateY(-50%); background: var(--bg); }
  button.corner { padding: 0 6px; }
  .cpu { --c: var(--ok); }
  .mem { --c: var(--warn); }
  .net { --c: var(--purple); }
  .disk { --c: var(--orange); }
  .proc { --c: var(--bad); }
  .split { display: grid; grid-template-columns: minmax(0, 1fr) 240px; gap: 16px; align-items: start; }
  @container (width < 640px) {
    .split { grid-template-columns: minmax(0, 1fr); }
  }
  .rows { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 4px 10px; align-items: center; margin: 0 0 8px; }
  .rows dt { max-width: 18ch; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--muted); }
  .rows dd { margin: 0; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .meter { display: flex; align-items: center; gap: 8px; }
  .gauge {
    display: inline-block;
    flex: 1;
    min-width: 40px;
    height: 9px;
    vertical-align: middle;
    background: linear-gradient(90deg, transparent var(--p), var(--bg3) var(--p)), linear-gradient(90deg, var(--ok), var(--warn) 60%, var(--bad));
    mask: repeating-linear-gradient(90deg, #000 0 5px, transparent 5px 7px);
  }
  .hot { color: var(--bad); }
  .seg { display: inline-flex; border: 1px solid var(--line); border-radius: 6px; overflow: hidden; font-size: 11px; }
  .seg label { padding: 1px 8px; cursor: pointer; color: var(--muted); background: var(--bg3); }
  .seg label + label { border-left: 1px solid var(--line); }
  .seg label:hover { color: var(--fg); }
  .seg label.on { background: var(--primary); color: var(--on-primary); }
  .seg label:has(input:focus-visible) { outline: 2px solid var(--accent); outline-offset: -2px; }
  .seg input { position: absolute; opacity: 0; pointer-events: none; }
  .procs .gauge { width: 40px; margin-right: 8px; }
  .procs .cmd { max-width: 0; width: 100%; overflow: hidden; text-overflow: ellipsis; }
  .procs th .link { color: var(--muted); font-weight: 500; padding: 0; }
  .procs th .link.on { color: var(--fg); }
  .procs .row-actions { white-space: nowrap; }
  /* A phone's width: the command keeps room, the user column and CPU meters go. */
  @container (width < 520px) {
    .procs :is(th, td):nth-child(2), .procs .gauge { display: none; }
  }
  .more { margin-top: 6px; }
  .mobile { padding-top: 28px; overflow-wrap: anywhere; }
  .mobile .box { flex-basis: 100%; }
  .mobile .cpu, .mobile .proc { padding-top: 28px; }
  .mobile .seg label, .mobile button { min-width: 44px; min-height: 44px; display: inline-grid; place-content: center; }
  .mobile .rows :is(dt, dd) { white-space: normal; }
  .mobile .rows dt { max-width: 10ch; }
  .mobile .meter, .mobile .row { flex-wrap: wrap; align-items: center; }
  details { border-top: 1px solid var(--line); margin-top: 4px; }
  summary { cursor: pointer; min-height: 44px; padding: 12px 0; }
  code { display: block; margin: 8px 0; white-space: pre-wrap; }
  .kill { color: var(--bad); }
</style>
