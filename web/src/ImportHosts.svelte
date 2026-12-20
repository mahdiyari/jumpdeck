<script lang="ts">
  import Modal from './Modal.svelte'
  import { api, fail, toast, type Credential, type Host } from './state.svelte'
  import { parseConfig, type ConfigHost } from './ssh-config'
  import { viewport } from './viewport.svelte'

  let { onclose, onsaved }: { onclose: () => void; onsaved: () => void } = $props()

  type Row = ConfigHost & { selected: boolean; credentialId: number | null; failure: string; imported: boolean }
  let source = $state('')
  let rows = $state<Row[] | null>(null)
  let warnings = $state<string[]>([])
  let needsReview = $state(false)
  let acknowledged = $state(false)
  let username = $state('')
  let credentials = $state<Credential[]>([])
  let saved = $state<Host[]>([])
  let error = $state('')
  let busy = $state(false)
  let closed = false

  async function choose(input: HTMLInputElement) {
    const file = input.files?.[0]
    if (!file) return
    input.value = ''
    busy = true
    error = ''
    try {
      source = await file.text()
    } catch (e) {
      error = `Could not read ${file.name}: ${e instanceof Error ? e.message : e}`
    } finally {
      busy = false
    }
  }

  function showStep(el: HTMLElement) {
    if (viewport.mobile) el.focus()
  }

  function editConfig() {
    rows = null
    error = ''
    warnings = []
  }

  async function review() {
    error = ''
    warnings = []
    busy = true
    try {
      const parsed = parseConfig(source)
      warnings = parsed.warnings
      if (!parsed.hosts.length) {
        error = 'No concrete Host aliases found. Wildcards only provide defaults.'
        return
      }
      const [hosts, creds] = await Promise.all([api<Host[]>('GET', '/api/hosts'), api<Credential[]>('GET', '/api/credentials')])
      saved = hosts
      credentials = creds
      needsReview = parsed.needsReview
      acknowledged = false
      rows = parsed.hosts.map((h) => ({
        ...h, selected: !h.error && !existing.has(h.name.toLowerCase()), credentialId: null, failure: '', imported: false,
      }))
    } catch (e) {
      error = e instanceof Error ? e.message : String(e)
    } finally {
      busy = false
    }
  }

  const existing = $derived.by(() => {
    const aliases = new Map<string, Host | null>()
    for (const h of saved) {
      const key = h.name.toLowerCase()
      aliases.set(key, aliases.has(key) ? null : h)
    }
    return aliases
  })
  const available = $derived((rows ?? []).filter((r) => !r.error && !existing.has(r.name.toLowerCase())))
  const selected = $derived(available.filter((r) => r.selected))

  // Follow each selected chain once, ordering dependencies before their clients.
  const plan = $derived.by(() => {
    const byName = new Map(selected.map((r) => [r.name.toLowerCase(), r]))
    const blocked = new Map<Row, string>()
    const ordered: Row[] = []
    const seen = new Set<Row>()
    for (const start of selected) {
      if (seen.has(start)) continue
      const chain: Row[] = []
      let row = start
      let problem = ''
      while (true) {
        if (seen.has(row)) {
          problem = blocked.get(row) ?? 'Circular ProxyJump chain.'
          break
        }
        seen.add(row)
        chain.push(row)
        if (!row.username && !username.trim()) {
          problem = `Set a default username for ${row.name}.`
          break
        }
        if (!row.jump) break
        const key = row.jump.toLowerCase()
        if (existing.has(key)) {
          if (!existing.get(key)) problem = `Multiple saved hosts named ${row.jump}.`
          break
        }
        const next = byName.get(key)
        if (!next) {
          problem = `Select or save jump host ${row.jump} first.`
          break
        }
        row = next
      }
      for (const item of chain.reverse()) {
        blocked.set(item, problem)
        if (!problem) ordered.push(item)
      }
    }
    return { blocked, ordered }
  })

  async function save() {
    busy = true
    error = ''
    const batch = plan.ordered
    const aliases = new Map(existing)
    let count = 0
    for (const row of batch) {
      if (closed) break
      row.failure = ''
      const jump = row.jump ? aliases.get(row.jump.toLowerCase()) : null
      if (row.jump && !jump) {
        row.failure = `Jump host ${row.jump} could not be imported.`
        continue
      }
      try {
        const host = await api<Host>('POST', '/api/hosts', {
          name: row.name, hostname: row.hostname, port: row.port, username: row.username || username.trim(),
          auth: row.credentialId === null ? 'agent' : 'credential', credentialId: row.credentialId,
          jumpHostId: jump?.id ?? null, tags: [], metricsEnabled: true, persist: 'agent',
        })
        aliases.set(row.name.toLowerCase(), host)
        saved.push(host)
        row.imported = true
        row.selected = false
        count++
      } catch (e) {
        row.failure = e instanceof Error ? e.message : String(e)
        if (closed) fail(e)
      }
    }
    if (!closed && count !== batch.length) {
      error = `Imported ${count} of ${batch.length} hosts. Review the errors below before retrying.`
      // A lost response does not mean the server failed to save the host.
      try {
        saved = await api<Host[]>('GET', '/api/hosts')
      } catch (e) {
        rows = null
        error += ` Could not refresh saved hosts: ${e instanceof Error ? e.message : e}. Review the config again.`
      }
    }
    busy = false
    onsaved()
    if (closed || count === batch.length) {
      toast(`Imported ${count} of ${batch.length} hosts.`)
      if (!closed) onclose()
    }
  }
</script>

<Modal title="Import SSH hosts" wide onclose={() => { closed = true; onclose() }} onback={viewport.mobile && rows && !busy ? editConfig : undefined}>
  <div class="form wrap">
    {#if !rows}
      <p tabindex="-1" use:showStep>Choose your local <code>~/.ssh/config</code> or paste it below. Only reviewed host settings are sent to Jumpdeck. Referenced files are never opened and commands never run.</p>
      <label>SSH config file <input type="file" disabled={busy} onchange={(e) => choose(e.currentTarget)} /></label>
      <label>Config text
        <textarea rows="12" spellcheck="false" autocomplete="off" autocapitalize="off" autocorrect="off" bind:value={source} disabled={busy} placeholder={'Host example\n  HostName server.example.com\n  User alex'}></textarea>
      </label>
    {:else}
      <p tabindex="-1" use:showStep>Review connection details. IdentityFile paths are hints only. No keys or passwords are imported. New hosts use Jumpdeck agent persistence and collect stats.</p>
    {/if}
    {#each warnings as warning}<p class="warning">{warning}</p>{/each}
    {#if rows}
      {#if needsReview}
        <label class="check"><input type="checkbox" bind:checked={acknowledged} disabled={busy} /> I verified the destinations and proxy routes without Include or Match rules.</label>
      {/if}
      {#if available.some((r) => !r.username)}
        <label>Default username for hosts without User
          <input bind:value={username} autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" disabled={busy} />
        </label>
      {/if}
      <div class="row controls">
        <label class="check grow"><input type="checkbox" disabled={busy || !available.length}
          checked={!!available.length && selected.length === available.length}
          indeterminate={!!selected.length && selected.length < available.length}
          onchange={(e) => { for (const r of available) r.selected = e.currentTarget.checked }} /> Select all ({available.length})</label>
        {#if credentials.length}
          <select aria-label="Apply authentication to selected hosts" disabled={busy || !selected.length} onchange={(e) => {
            for (const r of selected) r.credentialId = Number(e.currentTarget.value) || null
            e.currentTarget.selectedIndex = 0
          }}>
            <option value="" disabled selected>Set auth for selected…</option>
            <option value="0">SSH agent</option>
            {#each credentials as c (c.id)}<option value={c.id}>{c.name} ({c.kind})</option>{/each}
          </select>
        {/if}
      </div>
      <div class="review-list">
        {#each rows as r (r.name)}
          {@const duplicate = existing.has(r.name.toLowerCase())}
          {@const jump = existing.get(r.jump.toLowerCase())}
          <div class="entry">
            <div class="grow">
              <label class="check">
                <input type="checkbox" disabled={busy || duplicate || !!r.error} bind:checked={r.selected} />
                <strong>{r.name}</strong>
              </label>
              <div class="mono">{r.username || username.trim() || '?'}@{r.hostname.includes(':') ? `[${r.hostname}]` : r.hostname}:{r.port}
                {#if r.jump} via {r.jump}{#if jump} (saved: {jump.username}@{jump.hostname}:{jump.port}){/if}{:else if !r.error} · direct{/if}
              </div>
              {#each r.identities as path}<div class="muted">IdentityFile: {path}</div>{/each}
              {#if r.imported}<div>Imported</div>
              {:else if duplicate}<div class="muted">Already saved · skipped</div>
              {:else if r.error || plan.blocked.get(r) || r.failure}<div class="error">{r.error || plan.blocked.get(r) || r.failure}</div>{/if}
            </div>
            {#if !duplicate && !r.error}
              <select aria-label={`Authentication for ${r.name}`} bind:value={r.credentialId} disabled={busy || !r.selected}>
                <option value={null}>SSH agent</option>
                {#each credentials as c (c.id)}<option value={c.id}>{c.name} ({c.kind})</option>{/each}
              </select>
            {/if}
          </div>
        {/each}
      </div>
    {/if}
    {#if error}<p class="error" role="alert">{error}</p>{/if}
    <div class="row end">
      {#if rows}
        <button disabled={busy} onclick={editConfig}>Edit config</button>
        <button class="primary" disabled={busy || !selected.length || selected.length !== plan.ordered.length || (needsReview && !acknowledged)} onclick={save}>
          {busy ? 'Importing…' : `Import ${selected.length} selected`}
        </button>
      {:else}
        <button onclick={onclose}>Cancel</button>
        <button class="primary" disabled={busy || !source.trim()} onclick={review}>Review hosts</button>
      {/if}
    </div>
  </div>
</Modal>

<style>
  p { margin: 0; }
  .row { flex-wrap: wrap; align-items: center; }
  .controls { margin-top: 4px; }
  .review-list { max-height: calc(var(--usable-h) * 0.45); overflow: auto; border-block: 1px solid var(--line); }
  .entry { display: flex; align-items: center; gap: 8px; padding: 8px 4px; }
  .entry + .entry { border-top: 1px solid var(--line); }
  .entry .grow > div { margin-left: 26px; }
  select { width: min(220px, 100%); }
  input, select, .grow { min-width: 0; }
  input[type='checkbox'] { flex-shrink: 0; }
  :global(:root[data-compact]) .entry { flex-direction: column; align-items: stretch; }
  :global(:root[data-compact]) select { width: 100%; }
  :global(:root[data-compact]) .review-list { max-height: none; }
  :global(:root[data-compact]) textarea { max-height: max(88px, var(--usable-h) * 0.4); }
</style>
