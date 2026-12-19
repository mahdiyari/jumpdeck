<script lang="ts">
  import { onMount } from 'svelte'
  import Modal from './Modal.svelte'
  import { ui, api, askOk, fail, prefs, type Credential, type Host } from './state.svelte'

  let { host, onclose, onsaved }: { host: Host | null; onclose: () => void; onsaved: () => void } = $props()

  const init = (h = host) => ({
    name: h?.name ?? '',
    color: h ? prefs.hostColors[h.id] ?? '' : '',
    hostname: h?.hostname ?? '',
    port: h?.port ?? 22,
    username: h?.username ?? '',
    auth: h?.auth ?? 'agent',
    credentialId: h?.credentialId ?? null,
    jumpHostId: h?.jumpHostId ?? null,
    group: h?.group ?? '',
    tags: h?.tags.join(', ') ?? '',
    metricsEnabled: h?.metricsEnabled ?? true,
    persist: h?.persist ?? 'agent',
  })
  let f = $state(init())
  let creds = $state<Credential[]>([])
  let busy = $state(false)

  onMount(() => void api<Credential[]>('GET', '/api/credentials').then((c) => (creds = c), fail))

  async function save(e: SubmitEvent) {
    e.preventDefault()
    if (f.auth === 'credential' && f.credentialId === null) return fail(new Error('Choose a credential'))
    const { color, ...fields } = f
    const body = {
      ...fields,
      credentialId: f.auth === 'credential' ? f.credentialId : null,
      tags: f.tags.split(',').map((s) => s.trim()).filter(Boolean),
      sort: host?.sort ?? 0,
    }
    if (host && (host.hostname !== body.hostname.trim() || host.port !== body.port || host.username !== body.username.trim() ||
        host.auth !== body.auth || host.credentialId !== body.credentialId || host.jumpHostId !== body.jumpHostId)) {
      if (!await askOk(`Change connection for ${host.name}?`, 'This disconnects SSH on this host and hosts that use it as a jump host. Plain shells end. Sessions on the old server or account may no longer be reachable.', 'Save and disconnect', true)) return
    }
    busy = true
    try {
      const { id } = await api<Host>(host ? 'PUT' : 'POST', host ? `/api/hosts/${host.id}` : '/api/hosts', body)
      if (color) prefs.hostColors[id] = color
      else delete prefs.hostColors[id]
      onsaved()
      onclose()
    } catch (e) {
      fail(e)
    } finally {
      busy = false
    }
  }
</script>

<Modal title={host ? `Edit ${host.name}` : 'Add host'} {onclose}>
  <form class="form" onsubmit={save}>
    <label>Name <input bind:value={f.name} required /></label>
    <div class="row">
      <label class="grow">Hostname <input bind:value={f.hostname} required spellcheck="false" /></label>
      <label class="narrow">Port <input type="number" bind:value={f.port} min="1" max="65535" required /></label>
    </div>
    <label>Username <input bind:value={f.username} required spellcheck="false" autocomplete="off" /></label>
    <div class="row">
      <label>
        Auth
        <select bind:value={f.auth}>
          <option value="agent">SSH agent</option>
          <option value="credential">Credential</option>
        </select>
      </label>
      {#if f.auth === 'credential'}
        <label class="grow">
          Credential
          <select bind:value={f.credentialId}>
            <option value={null} disabled>Choose…</option>
            {#each creds as c (c.id)}<option value={c.id}>{c.name} ({c.kind})</option>{/each}
          </select>
        </label>
      {/if}
    </div>
    {#if f.auth === 'credential' && !creds.length}<p class="muted">No credentials yet. Add one in Settings.</p>{/if}
    <label>
      Jump host
      <select bind:value={f.jumpHostId}>
        <option value={null}>None</option>
        {#each ui.hosts.filter((h) => h.id !== host?.id) as h (h.id)}<option value={h.id}>{h.name}</option>{/each}
      </select>
    </label>
    <label>Group <input bind:value={f.group} list="jd-groups" /></label>
    <datalist id="jd-groups">
      {#each [...new Set(ui.hosts.map((h) => h.group).filter(Boolean))] as g (g)}<option value={g}></option>{/each}
    </datalist>
    <label>Tags <input bind:value={f.tags} placeholder="comma, separated" /></label>
    <div class="row">
      <label class="check"><input type="checkbox" checked={!!f.color} onchange={(e) => (f.color = e.currentTarget.checked ? '#e3564e' : '')} /> Mark host with color (this browser)</label>
      {#if f.color}<input type="color" aria-label="Host color" bind:value={f.color} />{/if}
    </div>
    <label>
      Keep terminals alive
      <select bind:value={f.persist} aria-describedby="persist-hint">
        <option value="agent">Jumpdeck agent (recommended)</option>
        <option value="tmux">tmux</option>
        <option value="off">Off</option>
      </select>
    </label>
    <p class="muted" id="persist-hint">
      {#if f.persist === 'agent'}
        Shells survive Jumpdeck restarts and dropped connections. Jumpdeck copies a small program to ~/.jumpdeck on the host
        (Linux); elsewhere it uses tmux, else a plain shell.
      {:else if f.persist === 'tmux'}
        Shells survive Jumpdeck restarts and dropped connections, using the host's tmux if it has one. Images show as
        placeholders.
      {:else}
        Plain shell: survives page reloads (for 30 minutes), but ends when Jumpdeck restarts or the connection drops.
      {/if}
    </p>
    <label class="check"><input type="checkbox" bind:checked={f.metricsEnabled} /> Collect stats (CPU, memory, disk)</label>
    <div class="row end">
      <button type="button" onclick={onclose}>Cancel</button>
      <button class="primary" disabled={busy}>Save</button>
    </div>
  </form>
</Modal>
