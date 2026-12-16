<script lang="ts">
  import { onMount } from 'svelte'
  import { ui, api, fail, hostName, type Host, type HostMetrics, type Session, type Tab } from './state.svelte'
  import { uid } from './util'
  import Terminal from './Terminal.svelte'
  import Files from './Files.svelte'
  import Spark from './Spark.svelte'
  import HostForm from './HostForm.svelte'
  import Stats from './Stats.svelte'
  import Tunnels from './Tunnels.svelte'
  import Settings from './Settings.svelte'

  let tabs = $state<Tab[]>([])
  let active = $state<string | null>(null)
  let right = $state<string | null>(null)
  let modal = $state<
    null | { kind: 'host'; host: Host | null } | { kind: 'stats'; host: Host } | { kind: 'tunnels' } | { kind: 'settings' }
  >(null)
  let ready = false

  async function refresh() {
    try {
      const [h, m, s] = await Promise.all([
        api<Host[]>('GET', '/api/hosts'),
        api<Record<string, HostMetrics>>('GET', '/api/metrics'),
        api<Session[]>('GET', '/api/sessions'),
      ])
      ui.hosts = h
      ui.metrics = m
      ui.sessions = s
      return true
    } catch (e) {
      fail(e)
      return false
    }
  }

  onMount(() => {
    refresh().then((ok) => {
      if (ok) {
        try {
          const saved = JSON.parse(localStorage.getItem('jd.tabs') || '{}')
          tabs = (saved.tabs ?? []).filter(
            (t: Tab) => ui.hosts.some((h) => h.id === t.hostId) && (t.type === 'files' || ui.sessions.some((s) => s.id === t.sessionId)),
          )
          active = tabs.find((t) => t.key === saved.active)?.key ?? tabs[0]?.key ?? null
          right = tabs.find((t) => t.key === saved.right && t.key !== active)?.key ?? null
        } catch {}
      }
      ready = true
    })
    const iv = setInterval(refresh, 10000)
    return () => clearInterval(iv)
  })

  $effect(() => {
    const s = JSON.stringify({ tabs, active, right })
    if (ready) localStorage.setItem('jd.tabs', s)
  })

  // Chrome reserves Ctrl+W/T/N in a browser tab (the page can't cancel them), so ask before a stray Ctrl+W closes it.
  $effect(() => {
    if (!tabs.some((t) => t.type === 'term')) return
    const stop = (e: BeforeUnloadEvent) => e.preventDefault()
    addEventListener('beforeunload', stop)
    return () => removeEventListener('beforeunload', stop)
  })

  const groups = $derived.by(() => {
    const m = new Map<string, Host[]>()
    for (const h of ui.hosts) m.set(h.group, [...(m.get(h.group) ?? []), h])
    return [...m]
  })
  const detached = $derived(ui.sessions.filter((s) => !tabs.some((t) => t.sessionId === s.id)))

  const dot = (h: Host) =>
    h.state === 'connected' ? 'ok' : h.state === 'connecting' ? 'warn' : h.reach === 'down' ? 'bad' : ''

  function open(type: Tab['type'], hostId: number, extra: Partial<Tab> = {}) {
    const key = uid()
    let n: number | undefined
    if (type === 'term') {
      const used = new Set(tabs.filter((t) => t.type === 'term' && t.hostId === hostId).map((t) => t.n ?? 1))
      for (n = 1; used.has(n); n++);
    }
    tabs.push({ key, type, hostId, n, ...extra })
    active = key
  }

  const label = (t: Tab) => ((t.n ?? 1) > 1 ? `${hostName(t.hostId)} (${t.n})` : hostName(t.hostId))

  function activate(key: string) {
    if (key === right) right = active
    active = key
  }

  function toRight(key: string) {
    if (key === active) {
      const other = right ?? tabs.find((t) => t.key !== key)?.key
      if (!other) return
      active = other
    }
    right = key
  }

  function close(t: Tab) {
    if (t.type === 'term' && t.sessionId) api('DELETE', `/api/sessions/${t.sessionId}`).catch(() => {})
    const i = tabs.findIndex((x) => x.key === t.key)
    tabs = tabs.filter((x) => x.key !== t.key)
    if (right === t.key) right = null
    if (active === t.key) {
      const rest = tabs.filter((x) => x.key !== right)
      active = rest[Math.min(i, rest.length - 1)]?.key ?? right
      if (active === right) right = null
    }
  }

  async function delHost(h: Host) {
    if (!confirm(`Delete host "${h.name}"? Its sessions and tunnels are closed.`)) return
    try {
      await api('DELETE', `/api/hosts/${h.id}`)
      for (const t of tabs.filter((t) => t.hostId === h.id)) close(t)
      await refresh()
    } catch (e) {
      fail(e)
    }
  }

  async function killSession(s: Session) {
    if (!confirm(`Kill session "${s.title}" on ${hostName(s.hostId)}?`)) return
    await api('DELETE', `/api/sessions/${s.id}`).catch(fail)
    refresh()
  }

  async function logout() {
    await api('POST', '/api/auth/logout').catch(() => {})
    ui.view = 'login'
  }
</script>

<div class="layout">
  <aside class="sidebar">
    <div class="brand">Jumpdeck</div>
    <nav class="hosts" aria-label="Hosts">
      {#each groups as [g, hs] (g)}
        {#if g}<div class="group">{g}</div>{/if}
        {#each hs as h (h.id)}
          <div class="host">
            <button class="host-main" onclick={() => open('term', h.id)} title="{h.username}@{h.hostname}:{h.port}">
              <span class="dot {dot(h)}" title="{h.state}, reach {h.reach}"></span>
              <span class="name">{h.name}</span>
              <Spark values={ui.metrics[h.id]?.samples.map((s) => s.cpu) ?? []} />
            </button>
            <span class="actions">
              <button class="icon" title="Terminal" aria-label="Terminal on {h.name}" onclick={() => open('term', h.id)}>&gt;_</button>
              <button class="icon" title="Files" aria-label="Files on {h.name}" onclick={() => open('files', h.id)}>▤</button>
              <button class="icon" title="Stats" aria-label="Stats for {h.name}" onclick={() => (modal = { kind: 'stats', host: h })}>∿</button>
              <button class="icon" title="Edit" aria-label="Edit {h.name}" onclick={() => (modal = { kind: 'host', host: h })}>✎</button>
              <button class="icon" title="Delete" aria-label="Delete {h.name}" onclick={() => delHost(h)}>✕</button>
            </span>
          </div>
        {/each}
      {:else}
        <p class="muted pad">No hosts yet.</p>
      {/each}
    </nav>
    {#if detached.length}
      <div class="detached">
        <div class="group">Detached sessions</div>
        {#each detached as s (s.id)}
          <div class="host">
            <button class="host-main" onclick={() => open('term', s.hostId, { sessionId: s.id })} title="Reopen">
              <span class="ticon">&gt;_</span>
              <span class="name">{hostName(s.hostId)} · {s.title}{s.attached ? ' (attached elsewhere)' : ''}</span>
            </button>
            <span class="actions">
              <button class="icon" title="Kill session" aria-label="Kill session {s.title}" onclick={() => killSession(s)}>✕</button>
            </span>
          </div>
        {/each}
      </div>
    {/if}
    <div class="side-buttons">
      <button onclick={() => (modal = { kind: 'host', host: null })}>+ Add host</button>
      <button onclick={() => (modal = { kind: 'tunnels' })}>Tunnels</button>
      <button onclick={() => (modal = { kind: 'settings' })}>Settings</button>
      <button onclick={logout}>Log out</button>
    </div>
  </aside>

  <main class="main">
    <div class="tabbar" role="tablist">
      {#each tabs as t (t.key)}
        <div class="tab" class:active={t.key === active} class:right={t.key === right}>
          <button role="tab" aria-selected={t.key === active} onclick={() => activate(t.key)} onauxclick={(e) => e.button === 1 && close(t)}>
            <span class="ticon">{t.type === 'term' ? '>_' : '▤'}</span>{label(t)}
          </button>
          <button class="icon" title="Show in right pane" aria-label="Show {label(t)} in right pane" onclick={() => toRight(t.key)}>◫</button>
          <button class="icon" title="Close" aria-label="Close {label(t)} tab" onclick={() => close(t)}>×</button>
        </div>
      {/each}
      <span class="spacer"></span>
      <button
        class="split-toggle"
        aria-pressed={right !== null}
        disabled={tabs.length < 2}
        onclick={() => (right = right ? null : (tabs.find((t) => t.key !== active)?.key ?? null))}>◫ Split</button
      >
    </div>
    <div class="panes" class:split={right !== null}>
      {#each tabs as t, i (t.key)}
        <div class="pane" class:left={t.key === active} class:rightpane={t.key === right}>
          {#if t.key === right}<div class="pane-title"><span class="ticon">{t.type === 'term' ? '>_' : '▤'}</span>{label(t)}</div>{/if}
          {#if t.type === 'term'}
            <Terminal bind:tab={tabs[i]} visible={t.key === active || t.key === right} />
          {:else}
            <Files bind:tab={tabs[i]} onterminal={(cwd) => open('term', t.hostId, { cwd })} />
          {/if}
        </div>
      {/each}
      {#if !tabs.length}
        <div class="empty muted">Pick a host on the left to open a terminal.</div>
      {/if}
    </div>
  </main>
</div>

{#if modal?.kind === 'host'}
  <HostForm host={modal.host} onclose={() => (modal = null)} onsaved={refresh} />
{:else if modal?.kind === 'stats'}
  <Stats host={modal.host} onclose={() => (modal = null)} />
{:else if modal?.kind === 'tunnels'}
  <Tunnels onclose={() => (modal = null)} />
{:else if modal?.kind === 'settings'}
  <Settings onclose={() => (modal = null)} />
{/if}
