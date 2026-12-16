<script lang="ts">
  import { onMount } from 'svelte'
  import Modal from './Modal.svelte'
  import Chart from './Chart.svelte'
  import { api, fail, type Host, type HostMetrics } from './state.svelte'
  import { fmtBytes } from './util'

  let { host, onclose }: { host: Host; onclose: () => void } = $props()

  let m = $state<HostMetrics | null>(null)

  onMount(() => {
    const load = () => api<HostMetrics>('GET', `/api/hosts/${host.id}/metrics`).then((r) => (m = r), fail)
    load()
    const iv = setInterval(load, 10000)
    return () => clearInterval(iv)
  })

  const s = $derived(m?.samples ?? [])
  const t = $derived(s.map((x) => x.t / 1000))
  const last = $derived(s[s.length - 1])
</script>

<Modal title="Stats · {host.name}" {onclose} wide>
  {#if !m}
    <p class="muted">Loading…</p>
  {:else if m.status === 'unsupported'}
    <p>Stats unsupported (non-Linux host)</p>
  {:else if m.status === 'off'}
    <p class="muted">Metrics are disabled for this host. Enable them in the host's settings.</p>
  {:else if m.status === 'error'}
    <p class="error">Metrics error: {m.error || 'unknown error'}</p>
  {:else if !last}
    <p class="muted">Waiting for the first sample…</p>
  {:else}
    <div class="charts">
      <Chart title="CPU {last.cpu.toFixed(0)}%" data={[t, s.map((x) => x.cpu)]} series={[{ label: 'CPU %', stroke: '#5fb3f9' }]} max={100} />
      <Chart
        title="Memory {fmtBytes(last.memUsed)} / {fmtBytes(last.memTotal)}"
        data={[t, s.map((x) => x.memUsed)]}
        series={[{ label: 'Used', stroke: '#8fd18f' }]}
        bytes
        max={last.memTotal}
      />
      <Chart
        title="Network ↓ {fmtBytes(last.rx)}/s  ↑ {fmtBytes(last.tx)}/s"
        data={[t, s.map((x) => x.rx), s.map((x) => x.tx)]}
        series={[
          { label: 'rx', stroke: '#5fb3f9' },
          { label: 'tx', stroke: '#e0a458' },
        ]}
        bytes
      />
      <Chart title="Load (1 min) {last.load1.toFixed(2)}" data={[t, s.map((x) => x.load1)]} series={[{ label: 'load1', stroke: '#c792ea' }]} />
    </div>
    {#if m.disks.length}
      <table class="disks">
        <thead><tr><th>Mount</th><th>Filesystem</th><th>Usage</th><th class="num">Used / Size</th></tr></thead>
        <tbody>
          {#each m.disks as d (d.mount)}
            {@const pct = d.size ? (d.used / d.size) * 100 : 0}
            <tr>
              <td class="mono">{d.mount}</td>
              <td class="mono muted">{d.fs}</td>
              <td><span class="bar" class:hot={pct > 90}><span style:width="{pct}%"></span></span> {pct.toFixed(0)}%</td>
              <td class="num">{fmtBytes(d.used)} / {fmtBytes(d.size)}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  {/if}
</Modal>
