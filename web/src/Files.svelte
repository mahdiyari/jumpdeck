<script lang="ts">
  import { onMount } from 'svelte'
  import { api, upload, fail, dropped, asUploads, uploadLabel, type UploadItem } from './state.svelte'
  import type { Pane } from './workspace.svelte'
  import { fmtBytes } from './util'
  import Icon from './Icon.svelte'

  type Entry = { name: string; size: number; mode: string; perm: string; isDir: boolean; isLink: boolean; mtime: number }

  let { pane = $bindable(), onterminal }: { pane: Pane; onterminal: (cwd: string) => void } = $props()

  const base = `/api/hosts/${pane.hostId}/fs`
  const dateFmt = new Intl.DateTimeFormat(undefined, { dateStyle: 'short', timeStyle: 'short' })

  let path = $state('')
  let input = $state('')
  let entries = $state<Entry[]>([])
  let loading = $state(false)
  let err = $state('')
  let dragging = $state(false)
  let uploads = $state<{ id: number; label: string; frac: number }[]>([])
  let picker: HTMLInputElement
  let upId = 0

  const abs = (name: string) => (name.startsWith('/') ? name : (path.endsWith('/') ? path : path + '/') + name)
  const parent = () => path.replace(/\/[^/]+\/?$/, '') || '/'
  const crumbs = $derived.by(() => {
    const out = [{ name: '/', path: '/' }]
    for (const s of path.split('/').filter(Boolean)) out.push({ name: s, path: (out.length > 1 ? out[out.length - 1].path : '') + '/' + s })
    return out
  })

  async function load(p: string) {
    loading = true
    err = ''
    try {
      const r = await api<{ path: string; entries: Entry[] }>('GET', `${base}?path=${encodeURIComponent(p)}`)
      path = input = pane.cwd = r.path
      entries = r.entries
    } catch (e) {
      err = (e as Error).message
      input = path
    } finally {
      loading = false
    }
  }
  onMount(() => void load(pane.cwd ?? ''))

  async function act(fn: () => Promise<unknown>) {
    try {
      await fn()
    } catch (e) {
      fail(e)
    }
    load(path)
  }

  function mkdir() {
    const n = prompt('New folder name')
    if (n) act(() => api('POST', `${base}/mkdir`, { path: abs(n) }))
  }

  function rename(e: Entry) {
    const n = prompt(`Rename "${e.name}" to`, e.name)
    if (n && n !== e.name) act(() => api('POST', `${base}/rename`, { from: abs(e.name), to: abs(n) }))
  }

  function del(e: Entry) {
    if (confirm(e.isDir ? `Delete folder "${e.name}" and everything in it?` : `Delete "${e.name}"?`))
      act(() => api('POST', `${base}/delete`, { path: abs(e.name) }))
  }

  function chmod(e: Entry) {
    const m = prompt(`Permissions for "${e.name}" (octal)`, e.mode.replace(/^0(?=[0-7]{3}$)/, ''))
    if (m === null) return
    if (!/^[0-7]{3,4}$/.test(m)) return fail(new Error('Mode must be octal, e.g. 755'))
    act(() => api('POST', `${base}/chmod`, { path: abs(e.name), mode: m }))
  }

  async function send(items: UploadItem[]) {
    if (!items.length) return
    const id = ++upId
    uploads.push({ id, label: uploadLabel(items), frac: 0 })
    const u = uploads[uploads.length - 1]
    const dir = path
    try {
      await upload(`${base}/upload?path=${encodeURIComponent(dir)}`, items, (f) => (u.frac = f))
      if (dir === path) load(path)
    } catch (e) {
      fail(e)
    } finally {
      uploads = uploads.filter((x) => x.id !== id)
    }
  }

  function drop(e: DragEvent) {
    e.preventDefault()
    dragging = false
    if (e.dataTransfer) dropped(e.dataTransfer).then(send, fail)
  }

  function dragover(e: DragEvent) {
    if (!e.dataTransfer?.types.includes('Files')) return
    e.preventDefault()
    dragging = true
  }

  const enter = (e: Entry) => e.isDir && load(abs(e.name))
  const download = (e: Entry) => `${base}/download?path=${encodeURIComponent(abs(e.name))}`
</script>

<div class="files">
  <div class="toolbar">
    <button class="icon" title="Up" aria-label="Parent folder" disabled={path === '/'} onclick={() => load(parent())}><Icon name="arrow-up" /></button>
    <button class="icon" title="Refresh" aria-label="Refresh" onclick={() => load(path)}><Icon name="refresh-cw" /></button>
    <nav class="crumbs" aria-label="Path">
      {#each crumbs as c, i (c.path)}
        {#if i > 1}<span class="muted">/</span>{/if}
        <button class="link" onclick={() => load(c.path)}>{c.name}</button>
      {/each}
    </nav>
    <form class="path-form" onsubmit={(e) => (e.preventDefault(), load(input))}>
      <input bind:value={input} aria-label="Path" spellcheck="false" />
    </form>
    <button onclick={mkdir}>New folder</button>
    <button onclick={() => picker.click()}>Upload</button>
    <button onclick={() => onterminal(path)}>Open terminal here</button>
    <input type="file" multiple hidden bind:this={picker} onchange={() => (send(asUploads(picker.files ?? [])), (picker.value = ''))} />
  </div>

  {#if uploads.length}
    <div class="uploads">
      {#each uploads as u (u.id)}
        <label>{u.label} <progress value={u.frac} max="1"></progress> {Math.round(u.frac * 100)}%</label>
      {/each}
    </div>
  {/if}
  {#if err}<p class="error pad" role="alert">{err}</p>{/if}

  <div class="listing" class:dragging class:loading role="region" aria-label="Files, drop to upload" ondragover={dragover} ondragleave={() => (dragging = false)} ondrop={drop}>
    <table>
      <thead>
        <tr><th>Name</th><th class="num">Size</th><th>Permissions</th><th>Modified</th><th><span class="sr">Actions</span></th></tr>
      </thead>
      <tbody>
        {#if path && path !== '/'}
          <tr><td colspan="5"><button class="name dir" ondblclick={() => load(parent())} onkeydown={(k) => k.key === 'Enter' && load(parent())}>..</button></td></tr>
        {/if}
        {#each entries as e (e.name)}
          <tr>
            <td>
              <button class="name" class:dir={e.isDir} ondblclick={() => enter(e)} onkeydown={(k) => k.key === 'Enter' && enter(e)}>
                <Icon name={e.isDir ? 'folder' : 'file'} size={14} />{e.name}{e.isLink ? ' →' : ''}
              </button>
            </td>
            <td class="num">{e.isDir ? '' : fmtBytes(e.size)}</td>
            <td class="mono">{e.perm}</td>
            <td>{dateFmt.format(e.mtime * 1000)}</td>
            <td class="row-actions">
              <a class="icon" href={download(e)} download title="Download" aria-label="Download {e.name}"><Icon name="download" /></a>
              <button class="icon" title="Rename" aria-label="Rename {e.name}" onclick={() => rename(e)}><Icon name="pencil" /></button>
              <button class="icon" title="Permissions" aria-label="Change permissions of {e.name}" onclick={() => chmod(e)}><Icon name="lock" /></button>
              <button class="icon danger" title="Delete" aria-label="Delete {e.name}" onclick={() => del(e)}><Icon name="trash-2" /></button>
            </td>
          </tr>
        {:else}
          {#if !loading && !err}<tr><td colspan="5" class="muted">Empty folder. Drop files here to upload.</td></tr>{/if}
        {/each}
      </tbody>
    </table>
  </div>
</div>
