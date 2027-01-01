<script lang="ts">
  import { onMount } from 'svelte'
  import Modal from './Modal.svelte'
  import { poll, viewport } from './viewport.svelte'
  import { ui, api, askOk, fail, hostName } from './state.svelte'

  type Tunnel = {
    id: number
    hostId: number
    kind: 'L' | 'R' | 'D'
    bindAddr: string
    bindPort: number
    destHost: string
    destPort: number
    autostart: boolean
    status: 'up' | 'retrying' | 'stopped'
    reason: string
  }
  type Form = Omit<Tunnel, 'id' | 'status' | 'reason' | 'bindPort' | 'destPort'> & { id?: number; bindPort: number | null; destPort: number | null }

  let { onclose }: { onclose: () => void } = $props()

  const kinds = {
    L: 'Local: reach a service on the SSH host’s network from Jumpdeck.',
    R: 'Remote: reach a service on Jumpdeck’s network from the SSH host.',
    D: 'Dynamic: use Jumpdeck as a SOCKS5 proxy through the SSH host.',
  }

  let list = $state<Tunnel[]>([])
  let form = $state<Form | null>(null)
  const ports = $derived([...new Set((form ? [form] : list).flatMap((t) =>
    t.kind !== 'R' && t.bindPort && t.bindPort > 0 && t.bindPort <= 65535 ? [t.bindPort] : [],
  ))])

  const load = () => api<Tunnel[]>('GET', '/api/tunnels').then((r) => (list = r), fail)
  onMount(() => poll(load, 3000))

  const blank = (): Form => ({ hostId: ui.hosts[0]?.id ?? 0, kind: 'L', bindAddr: '127.0.0.1', bindPort: null, destHost: '127.0.0.1', destPort: null, autostart: true })

  async function run(p: Promise<unknown>) {
    await p.catch(fail)
    load()
  }

  async function save(e: SubmitEvent) {
    e.preventDefault()
    const { id, hostId, kind, bindAddr, bindPort, destHost, destPort, autostart } = form!
    const body = { hostId, kind, bindAddr, bindPort, destHost, destPort, autostart }
    try {
      await api(id ? 'PUT' : 'POST', id ? `/api/tunnels/${id}` : '/api/tunnels', body)
      form = null
      load()
    } catch (e) {
      fail(e)
    }
  }

  function focusEditor(node: HTMLElement) {
    if (viewport.mobile) node.focus()
  }

  async function del(t: Tunnel) {
    if (await askOk('Delete tunnel?', describe(t), 'Delete', true)) run(api('DELETE', `/api/tunnels/${t.id}`))
  }

  const describe = (t: Tunnel) =>
    `${t.kind} ${t.bindAddr}:${t.bindPort}${t.kind === 'D' ? ' (SOCKS)' : ` → ${t.destHost}:${t.destPort}`} via ${hostName(t.hostId)}`
</script>

{#snippet examples()}
  {#if !form || form.kind === 'L'}
    <p><strong>L · Open a remote dashboard.</strong> Bind <code>127.0.0.1:13000</code> on Jumpdeck. Set destination to <code>127.0.0.1:3000</code> on the SSH host. Open <code>http://127.0.0.1:13000</code> on the machine running Jumpdeck.</p>
  {/if}
  {#if !form || form.kind === 'R'}
    <p><strong>R · Share a local preview.</strong> Bind <code>127.0.0.1:9000</code> on the SSH host. Set destination to <code>127.0.0.1:3000</code> for an app running alongside Jumpdeck. On the SSH host, run <code>curl http://127.0.0.1:9000</code>.</p>
  {/if}
  {#if !form || form.kind === 'D'}
    <p><strong>D · Browse through SSH.</strong> Bind <code>127.0.0.1:1080</code> on Jumpdeck. The SOCKS5 client chooses the destination. On the machine running Jumpdeck, try <code>curl --proxy socks5h://127.0.0.1:1080 https://example.com</code>.</p>
  {/if}
{/snippet}

{#snippet docker()}
  {#if form?.kind !== 'R'}
    {@const sample = form ? [form.kind === 'L' ? 13000 : 1080] : [13000, 1080]}
    <p>With bridge networking, a tunnel bound to <code>127.0.0.1</code> stays inside the container. For L or D, bind to <code>0.0.0.0</code> inside Jumpdeck. Under <code>services.jumpdeck.ports</code>, publish only the ports you need:</p>
    <pre>{(ports.length ? ports : sample).map((p) => `- "127.0.0.1:${p}:${p}"`).join('\n')}</pre>
    <p>Recreate the container (ends plain shells). Connect to the first port on the Docker host’s localhost. The second is the tunnel’s bind port. Other containers on the network can use the tunnel without authentication.</p>
  {/if}
  {#if !form || form.kind === 'R'}
    <p>R needs no published port. For a Compose service named <code>app</code> on Jumpdeck’s network, use destination <code>app:3000</code>. For an app on the Docker host, use <code>host.docker.internal:3000</code> (on Linux, add <code>extra_hosts: ["host.docker.internal:host-gateway"]</code> to the Jumpdeck service). The app must accept connections from the container.</p>
  {/if}
{/snippet}

<Modal title="Tunnels" {onclose} wide onback={viewport.mobile && form ? () => (form = null) : undefined}>
  <p class="note">L and D listen on the Jumpdeck server, not in your browser. R listens on the SSH host. “Listening” doesn’t verify the destination or publish a Docker port.</p>
  {#if !form}
    <details>
      <summary>Tunnel examples and Docker Compose setup</summary>
      {@render examples()}
      <strong>Docker Compose</strong>
      {@render docker()}
    </details>
  {/if}
  {#if list.length && !(form && viewport.mobile)}
    <table class="tunnels" class:cards={viewport.mobile}>
      <tbody>
        {#each list as t (t.id)}
          <tr>
            <td>
              <span class="dot {t.status === 'up' ? 'ok' : t.status === 'retrying' ? 'warn' : ''}"></span>
              {t.status === 'up' ? 'Listening' : t.status}{#if t.status === 'retrying' && t.reason}: <span class="muted">{t.reason}</span>{/if}
            </td>
            <td>
              <span class="mono">{describe(t)}</span>
              <div class="muted">Listener: {t.kind === 'R' ? hostName(t.hostId) : 'Jumpdeck'}{#if t.kind !== 'R' && (t.bindAddr === '127.0.0.1' || t.bindAddr === 'localhost' || t.bindAddr === '::1')} · container-only on Docker bridge{/if}</div>
            </td>
            <td>{t.autostart ? 'autostart' : ''}</td>
            <td class="row-actions always">
              {#if t.status === 'stopped'}
                <button onclick={() => run(api('POST', `/api/tunnels/${t.id}/start`))}>Start</button>
              {:else}
                <button onclick={() => run(api('POST', `/api/tunnels/${t.id}/stop`))}>Stop</button>
              {/if}
              <button onclick={() => (form = { ...t })}>Edit</button>
              <button class="delete" onclick={() => del(t)}>Delete</button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {:else if !list.length}
    <p class="muted">No tunnels.</p>
  {/if}

  {#if form}
    <form class="form boxed" onsubmit={save}>
      <h3 tabindex="-1" use:focusEditor>{form.id ? 'Edit tunnel' : 'New tunnel'}</h3>
      <label>
        Host
        <select bind:value={form.hostId} required>
          {#each ui.hosts as h (h.id)}<option value={h.id}>{h.name}</option>{/each}
        </select>
      </label>
      <fieldset>
        <legend>Kind</legend>
        {#each Object.entries(kinds) as [k, text] (k)}
          <label class="check"><input type="radio" bind:group={form.kind} value={k} /> <strong>{k}</strong> <span class="muted">{text}</span></label>
        {/each}
      </fieldset>
      <div class="note">
        {@render examples()}
        <details>
          <summary>Using Docker Compose?</summary>
          {@render docker()}
        </details>
      </div>
      <div class="row">
        <label class="grow">Bind address <input bind:value={form.bindAddr} required spellcheck="false" /></label>
        <label class="narrow">Bind port <input type="number" inputmode="numeric" bind:value={form.bindPort} min="1" max="65535" required /></label>
      </div>
      <label class="check">
        <input
          type="checkbox"
          checked={form.bindAddr === '0.0.0.0'}
          onchange={(e) => (form!.bindAddr = e.currentTarget.checked ? '0.0.0.0' : '127.0.0.1')}
        />
        Expose on all interfaces (0.0.0.0)
      </label>
      {#if form.bindAddr === '0.0.0.0'}
        <p class="warning">Anyone who can reach {form.kind === 'R' ? 'the remote host' : 'the Jumpdeck server'} on this port can use the tunnel, with no authentication.{form.kind === 'L' ? ` Open it at another name or address than ${location.hostname}: a page there could get your Jumpdeck login.` : ''}</p>
      {/if}
      {#if form.kind !== 'D'}
        <div class="row">
          <label class="grow">Destination host <input bind:value={form.destHost} required spellcheck="false" /></label>
          <label class="narrow">Destination port <input type="number" inputmode="numeric" bind:value={form.destPort} min="1" max="65535" required /></label>
        </div>
      {/if}
      <label class="check"><input type="checkbox" bind:checked={form.autostart} /> Start on first unlock after restart</label>
      {#if !form.id}<span class="muted">After saving, click Start to use the tunnel now.</span>{/if}
      <div class="row end">
        <button type="button" onclick={() => (form = null)}>Cancel</button>
        <button class="primary">Save</button>
      </div>
    </form>
  {:else}
    <div class="row end"><button class="primary" disabled={!ui.hosts.length} onclick={() => (form = blank())}>+ New tunnel</button></div>
  {/if}
</Modal>

<style>
  .note, details { overflow-wrap: anywhere; }
  .form .note, .note p:first-child { margin: 0; }
  details { margin-bottom: 12px; }
  .note details { margin: 6px 0 0; }
  summary { cursor: pointer; color: var(--accent); }
  p, pre { margin: 6px 0; }
  pre { background: var(--bg); padding: 8px; border-radius: 4px; user-select: all; white-space: pre-wrap; }
  td:not(.row-actions) { white-space: normal; overflow-wrap: anywhere; }
  .cards, .cards tbody, .cards td { display: block; }
  .cards tr { display: grid; gap: 6px; padding: 12px; margin-bottom: 12px; border: 1px solid var(--line); border-radius: 6px; }
  .cards td { min-width: 0; padding: 0; border: 0; }
  .cards td.row-actions { display: flex; flex-wrap: wrap; gap: 8px; }
  .cards .delete { margin-left: auto; color: var(--bad); }
  :global(:root:is([data-compact], [data-touch-ui])) :is(.check, summary) { min-height: 44px; }
  :global(:root[data-compact]) .form .row:not(.end) { flex-direction: column; align-items: stretch; }
  :global(:root[data-compact] dialog) .form .row > .grow { flex-basis: auto; }
  :global(:root[data-compact]) .narrow { width: auto; }
</style>
