<script lang="ts">
  import { ui, type Host } from './state.svelte'
  import { ws, spaceOf, splitPane, type Pane } from './workspace.svelte'
  import { problems } from './alerts'
  import { fmtBytes, fmtUptime } from './util'
  import Spark from './Spark.svelte'

  // Every host at a glance, from the metrics the sidebar already polls. A card opens the host's stats.
  let { pane }: { pane: Pane } = $props()

  const dot = (h: Host) => (h.state === 'connected' ? 'ok' : h.state === 'connecting' ? 'warn' : h.reach === 'down' ? 'bad' : '')

  // Shows the host's stats pane if one is open, else opens one next to this overview.
  function stats(h: Host) {
    const p = ws.panes.find((x) => x.type === 'stats' && x.hostId === h.id)
    const s = p && spaceOf(p.key)
    if (s) return void ((s.focus = p.key), (s.zoom = false), (ws.active = s.key))
    splitPane(pane.key, undefined, 'stats', { hostId: h.id })
  }
</script>

<div class="overview">
  {#each ui.hosts as h (h.id)}
    {@const m = ui.metrics[h.id]}
    {@const last = m?.samples.at(-1)}
    {@const disk = m?.disks.toSorted((a, b) => b.used / b.size - a.used / a.size)[0]}
    {@const bad = problems(h, m)}
    <button class="card" class:alert={bad.length > 0} onclick={() => stats(h)} title="Open stats for {h.name}">
      <div class="top">
        <span class="sr">Open stats for</span>
        <span class="dot {dot(h)}"></span>
        <strong class="name">{h.name}</strong>
        {#if last}<Spark values={m.samples.map((x) => x.cpu)} />{/if}
      </div>
      <div class="sub muted">
        {#if m?.info}{m.info.os || 'Linux'} · up {fmtUptime(m.info.uptime)}{:else if m?.status === 'off'}Metrics off{:else if m?.status === 'unsupported'}No stats (non-Linux){:else if m?.status === 'error'}{m.error}{:else}{h.state}{/if}
      </div>
      {#if last && m.status === 'ok'}
        <dl>
          <dt>CPU</dt>
          <dd><span class="meter"><span style:width="{last.cpu}%"></span></span>{Math.round(last.cpu)}%</dd>
          <dt>Memory</dt>
          <dd><span class="meter"><span style:width="{(last.memUsed / last.memTotal) * 100}%"></span></span>{fmtBytes(last.memUsed)} / {fmtBytes(last.memTotal)}</dd>
          {#if disk}
            <dt>Disk</dt>
            <dd title={disk.mount}><span class="meter"><span style:width="{(disk.used / disk.size) * 100}%"></span></span>{Math.round((disk.used / disk.size) * 100)}% {disk.mount}</dd>
          {/if}
          {#if m.info}
            <dt>Load</dt>
            <dd>{m.info.load[0].toFixed(2)} <span class="muted">/ {m.info.cores} cores</span></dd>
          {/if}
        </dl>
      {/if}
      {#each bad as p (p.key)}<div class="problem">{p.msg}</div>{/each}
    </button>
  {:else}
    <p class="muted">No hosts yet.</p>
  {/each}
</div>

<style>
  .overview { overflow: auto; padding: 16px; background: var(--pane-bg); display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 250px), 1fr)); gap: 12px; align-content: start; }
  /* A button sizes to its content, not its grid cell: width 100% holds it to the cell so long text gets an ellipsis. */
  .card { width: 100%; min-width: 0; display: flex; flex-direction: column; gap: 6px; padding: 12px 14px; text-align: left; white-space: normal; background: var(--bg2); border: 1px solid var(--line); border-radius: 8px; }
  .card:hover:not(:disabled) { background: var(--bg2); border-color: var(--muted); }
  .card.alert { border-color: var(--bad); }
  .top { display: flex; align-items: center; gap: 8px; }
  .name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .sub { font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  dl { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 4px 10px; margin: 4px 0 0; font-size: 12px; font-variant-numeric: tabular-nums; }
  dt { color: var(--muted); }
  dd { margin: 0; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .meter { display: inline-block; vertical-align: middle; width: 60px; height: 6px; margin-right: 6px; border-radius: 3px; background: var(--bg3); overflow: hidden; }
  .meter > span { display: block; height: 100%; max-width: 100%; background: var(--accent); }
  .problem { font-size: 12px; color: var(--bad); }
  :global(:root:is([data-compact], [data-touch])) .card :is(.name, .sub, dd, .problem) { white-space: normal; overflow-wrap: anywhere; }
</style>
