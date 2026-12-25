<script lang="ts">
  import { onDestroy, onMount } from 'svelte'
  import Modal from './Modal.svelte'
  import CredentialForm from './CredentialForm.svelte'
  import { ui, api, askOk, fail, type Credential, type Host } from './state.svelte'
  import { MANUAL } from './util'

  // from prefills a new host (duplicate, quick connect); quick: a Quick connect host, named by its address.
  let { host, from, quick = false, title, onclose, onsaved, onimport }: {
    host: Host | null; from?: Partial<Host>; quick?: boolean; title?: string; onclose: () => void; onsaved: (h: Host) => void
    onimport?: () => void
  } = $props()

  // New hosts log in with the credential most hosts use.
  function usualCredential() {
    const uses = new Map<number, number>()
    for (const h of ui.hosts) if (h.credentialId !== null) uses.set(h.credentialId, (uses.get(h.credentialId) ?? 0) + 1)
    return [...uses].sort((a, b) => b[1] - a[1])[0]?.[0] ?? null
  }

  const init = (h = host ?? from) => ({
    name: h?.name ?? '',
    color: h?.color ?? '',
    hostname: h?.hostname ?? '',
    port: h?.port ?? 22,
    username: h?.username ?? '',
    auth: h?.auth ?? 'credential',
    credentialId: h?.auth ? h.credentialId ?? null : usualCredential(),
    jumpHostId: h?.jumpHostId ?? null,
    group: h?.group ?? '',
    tags: h?.tags?.join(', ') ?? '',
    metricsEnabled: h?.metricsEnabled ?? true,
    persist: h?.persist ?? 'agent',
  })
  let f = $state(init())
  let creds = $state<Credential[]>([])
  let busy = $state(false)
  let testing = $state<AbortController>()
  let result = $state<{ ok: boolean; text: string }>()
  let addingCred = $state(false)
  let portInput: HTMLInputElement

  onMount(() => void api<Credential[]>('GET', '/api/credentials').then((c) => {
    creds = c
    if (f.auth === 'credential' && f.credentialId === null && c.length === 1) f.credentialId = c[0].id
  }, fail))
  onDestroy(() => testing?.abort())

  function hostBody() {
    return {
      ...f,
      temporary: quick || host?.temporary,
      name: quick ? `${f.username.trim()}@${f.hostname.trim()}${f.port !== 22 ? `:${f.port}` : ''}` : f.name,
      credentialId: f.auth === 'credential' ? f.credentialId : null,
      tags: f.tags.split(',').map((s) => s.trim()).filter(Boolean),
      sort: host?.sort ?? 0,
    }
  }

  function clearTest() {
    testing?.abort()
    testing = undefined
    result = undefined
  }

  async function testConnection() {
    clearTest()
    if (!portInput.reportValidity()) return
    const request = new AbortController()
    testing = request
    try {
      await api('POST', '/api/hosts/test', { id: host?.id, ...hostBody() }, undefined, request.signal)
      if (!request.signal.aborted) result = { ok: true, text: 'SSH login successful.' }
    } catch (e) {
      if (!request.signal.aborted) result = { ok: false, text: e instanceof Error ? e.message : String(e) }
    } finally {
      if (testing === request) testing = undefined
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault()
    if (busy || testing) return
    if (f.auth === 'credential' && f.credentialId === null) return fail(new Error('Choose a credential'))
    const body = hostBody()
    if (host && (host.hostname !== body.hostname.trim() || host.port !== body.port || host.username !== body.username.trim() ||
        host.auth !== body.auth || host.credentialId !== body.credentialId || host.jumpHostId !== body.jumpHostId)) {
      if (!await askOk(`Change connection for ${host.name}?`, 'This disconnects SSH on this host and hosts that use it as a jump host. Plain shells end. Sessions on the old server or account may no longer be reachable.', 'Save and disconnect', true)) return
    }
    busy = true
    try {
      const saved = await api<Host>(host ? 'PUT' : 'POST', host ? `/api/hosts/${host.id}` : '/api/hosts', body)
      onsaved(saved)
      onclose()
    } catch (e) {
      fail(e)
    } finally {
      busy = false
    }
  }
</script>

<Modal title={quick ? 'Quick connect' : title ?? (host ? `Edit ${host.name}` : 'Add host')} {onclose}>
  <form class="form" onsubmit={save} oninput={clearTest} onchange={clearTest} autocapitalize="off" autocorrect="off">
    {#if quick}<p class="muted">Temporary until you save or star it. Kept while panes, sessions or saved items use it.</p>
    {:else}
      {#if onimport}<p class="muted">Have an SSH config? <button type="button" class="link" onclick={onimport}>Import its hosts…</button></p>{/if}
      <label>Name <input bind:value={f.name} required /></label>
    {/if}
    <div class="row fields">
      <label class="grow">Hostname <input bind:value={f.hostname} inputmode="url" required spellcheck="false" autocomplete="off" /></label>
      <label class="narrow">Port <input type="number" inputmode="numeric" bind:this={portInput} bind:value={f.port} min="1" max="65535" required /></label>
    </div>
    <label>Username <input bind:value={f.username} required spellcheck="false" autocomplete="off" /></label>
    <div class="row fields">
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
        <button type="button" onclick={() => (addingCred = true)}>New credential…</button>
      {/if}
    </div>
    <label>
      Jump host
      <select bind:value={f.jumpHostId}>
        <option value={null}>None</option>
        {#each ui.hosts.filter((h) => h.id !== host?.id && !h.temporary) as h (h.id)}<option value={h.id}>{h.name}</option>{/each}
      </select>
    </label>
    {#if !quick}
    <label>Group <input bind:value={f.group} list="jd-groups" /></label>
    <datalist id="jd-groups">
      {#each [...new Set(ui.hosts.map((h) => h.group).filter(Boolean))] as g (g)}<option value={g}></option>{/each}
    </datalist>
    <label>Tags <input bind:value={f.tags} placeholder="comma, separated" /></label>
    <div class="row">
      <label class="check"><input type="checkbox" checked={!!f.color} onchange={(e) => (f.color = e.currentTarget.checked ? '#e3564e' : '')} /> Mark host with a color</label>
      {#if f.color}<input type="color" aria-label="Host color" bind:value={f.color} />{/if}
    </div>
    {/if}
    <label>
      Keep terminals alive
      <select bind:value={f.persist} aria-describedby="persist-hint">
        <option value="agent">Jumpdeck agent (recommended)</option>
        <option value="tmux">tmux</option>
        <option value="off">Off</option>
      </select>
    </label>
    <div class="muted" id="persist-hint">
      {#if f.persist === 'agent'}
        Shells survive Jumpdeck restarts and dropped connections. Jumpdeck copies a small program to ~/.jumpdeck on the host
        (Linux); elsewhere it uses tmux, else a plain shell.
      {:else if f.persist === 'tmux'}
        Shells survive Jumpdeck restarts and dropped connections, using the host's tmux if it has one. Images show as
        placeholders.
      {:else}
        Plain shell: survives page reloads (for 30 minutes), but ends when Jumpdeck restarts or the connection drops.
        Terminals install nothing on the host, so on most hosts you also lose:
        <ul>
          <li>command marks, the command list and command history</li>
          <li>alerts when a long command finishes</li>
          <li>Files following the terminal, and new panes opening in its folder</li>
        </ul>
        {#if host}
          What earlier terminals installed stays in ~/.jumpdeck.
          <a href="{MANUAL}#removing-jumpdeck-from-a-server" target="_blank" rel="noreferrer">How to remove it</a>
        {/if}
      {/if}
    </div>
    {#if !quick}
      <label class="check"><input type="checkbox" bind:checked={f.metricsEnabled} aria-describedby="stats-hint" /> Check this host and collect stats (CPU, memory, disk)</label>
      <div class="muted" id="stats-hint">
        {#if f.metricsEnabled}Every few seconds, also when you're not using it.
        {:else}Jumpdeck leaves this host alone until you use it or a host behind it: no stats, no alerts, and it won't show as down.{/if}
      </div>
    {/if}
    <span role="status" class="wrap" class:error={result && !result.ok} style:color={result?.ok ? 'var(--ok)' : undefined}>
      {testing ? 'Testing SSH login…' : result?.text}
    </span>
    <div class="row end">
      <button type="button" class="test" disabled={busy} onclick={testing ? clearTest : testConnection}>
        {testing ? 'Stop test' : 'Test connection'}
      </button>
      <button type="button" onclick={onclose}>Cancel</button>
      <button class="primary" disabled={busy || !!testing}>{quick ? 'Connect' : 'Save'}</button>
    </div>
  </form>
</Modal>

{#if addingCred}
  <Modal title="New credential" onclose={() => (addingCred = false)}>
    <CredentialForm onclose={() => (addingCred = false)} onsaved={(c) => {
      creds = [...creds, c]
      f.credentialId = c.id
      clearTest()
      addingCred = false
    }} />
  </Modal>
{/if}

<style>
  p { margin: 0; }
  .test { margin-right: auto; }
  :global(:root:is([data-compact], [data-touch])) .fields { display: grid; grid-template-columns: minmax(0, 1fr); }
  :global(:root:is([data-compact], [data-touch])) .narrow { width: auto; }
  select { min-width: 0; }
</style>
