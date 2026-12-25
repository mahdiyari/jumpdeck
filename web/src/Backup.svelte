<script lang="ts">
  import { askOk, handleError, ui } from './state.svelte'
  import { dirty, flushWorkspace } from './workspace.svelte'
  import { transferState } from './transfers.svelte'
  import { viewport } from './viewport.svelte'

  let { busy = $bindable(false) }: { busy: boolean } = $props()
  let current = $state('')
  let password = $state('')
  let files = $state<FileList>()
  let operation = $state<'backup' | 'restore'>('backup')
  let error = $state('')
  let downloaded = $state('')

  async function post(path: string, options: RequestInit): Promise<Response> {
    const response = await fetch(path, { method: 'POST', redirect: 'manual', ...options })
    if (response.ok) return response
    const body = await response.json().catch(() => ({ error: response.status === 413 ? 'Upload too large. Check the reverse proxy’s request size limit.' : `HTTP ${response.status}` }))
    return handleError<Response>(path, response.status, body, () => post(path, options))
  }

  async function download() {
    await flushWorkspace()
    const res = await post('/api/backup', { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ password: current }) })
    const url = URL.createObjectURL(await res.blob())
    const a = document.createElement('a')
    a.download = res.headers.get('Content-Disposition')?.match(/filename="([^"]+)"/)?.[1] ?? 'jumpdeck.jumpdeck'
    a.href = url
    a.click()
    setTimeout(() => URL.revokeObjectURL(url), 30000)
    downloaded = a.download
  }

  async function restore() {
    const file = files?.[0]
    if (!file || !file.size) throw new Error('Select a nonempty Jumpdeck backup.')
    if (file.size > (128 << 20)) throw new Error('This backup exceeds the 128 MiB browser restore limit.')
    if (dirty.size) throw new Error('Save or close your unsaved editors before restoring.')
    if (transferState.active) throw new Error('Finish or cancel active transfers before restoring.')
    if (!await askOk('Replace this installation?', `Restore ${file.name}? This replaces all server data, signs out every browser and restarts Jumpdeck. Plain shells end. Close other Jumpdeck tabs first.`, 'Replace and restart', true)) return
    const body = new FormData()
    body.append('currentPassword', current)
    body.append('backupPassword', password)
    body.append('backup', file)
    const res = await post('/api/restore', { body })
    ui.keyMismatch = (await res.json()).keyMismatch
    ui.view = 'restored'
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault()
    if (busy) return
    error = downloaded = ''
    busy = true
    try {
      if (operation === 'backup') await download()
      else await restore()
      current = password = ''
    } catch (e) {
      error = e instanceof Error ? e.message : String(e)
    } finally {
      busy = false
    }
  }
</script>

<form class="form" onsubmit={submit} aria-busy={busy}>
  <div class="row" role="radiogroup" aria-label="Backup operation" onchange={() => { error = downloaded = password = ''; files = undefined }}>
    <label class="check"><input type="radio" name="operation" value="backup" bind:group={operation} disabled={busy} /> Back up</label>
    <label class="check"><input type="radio" name="operation" value="restore" bind:group={operation} disabled={busy} /> Restore</label>
  </div>
  {#if operation === 'backup'}
    <p>The download is encrypted with your current Jumpdeck password. Keep that password and your authenticator, even if you change them later.</p>
  {:else}
    <p class="warning">Only restore a backup you trust. Your current data will be replaced, not merged. Back up first. You’ll need the login and authenticator from the time of the backup.</p>
    <!-- Mobile pickers can hide files with an unknown extension when accept is set. -->
    <label>Backup file (.jumpdeck) <input type="file" accept={viewport.handheld ? undefined : '.jumpdeck'} required disabled={busy} bind:files /></label>
    {#if files?.[0]}<p class="muted" role="status">{files[0].name}</p>{/if}
    <label>Password at backup time <input type="password" required autocomplete="off" enterkeyhint="next" disabled={busy} bind:value={password} /></label>
  {/if}
  <label>Current Jumpdeck password <input type="password" required autocomplete="current-password" enterkeyhint="done" disabled={busy} bind:value={current} /></label>
  {#if error}<p class="error" role="alert">{error}</p>{/if}
  {#if downloaded && operation === 'backup'}<p role="status">Download started: {downloaded}</p>{/if}
  <div class="row end">
    {#if operation === 'backup'}
      <button class="primary" disabled={busy}>{busy ? 'Creating backup…' : 'Download backup'}</button>
    {:else}
      <button class="danger" disabled={busy}>{busy ? 'Restoring…' : 'Restore backup…'}</button>
    {/if}
  </div>
</form>

<style>
  form { background: var(--bg); border: 1px solid var(--line); border-radius: 8px; padding: 16px; gap: 14px; }
  p { margin: 0; overflow-wrap: anywhere; }
  input { min-width: 0; }
  .danger { color: var(--bad); }
  :global(:root[data-compact]) .row > :is(label, button) { flex: 1; justify-content: center; }
</style>
