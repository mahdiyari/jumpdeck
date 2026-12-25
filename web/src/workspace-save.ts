import { get, writable } from 'svelte/store'
import { ApiError, ask, fail, handleError, toast, ui } from './state.svelte'
import { transferState } from './transfers.svelte'
import { uid } from './util'
import type { ws } from './workspace.svelte'

const path = '/api/state'
export const workspaceConflict = writable<((version: string) => void) | null>(null)
export const workspaceSaveError = writable('')

async function request(query = '', options?: RequestInit): Promise<{ version: string; res: Response }> {
  const res = await fetch(path + query, { ...options, redirect: 'manual' })
  if (!res.ok) {
    const data = await res.json().catch(() => ({ error: res.statusText || `HTTP ${res.status}` }))
    return handleError(path, res.status, data, () => request(query, options))
  }
  const version = res.headers.get('X-Version')
  if (!version) throw new Error('Missing workspace version')
  return { version, res }
}

async function readState() {
  const { version, res } = await request()
  return { version, state: (await res.json()) as Partial<typeof ws> }
}

export async function resolveConflict() {
  const replace = get(workspaceConflict)
  if (!replace) return
  try {
    const { state, version } = await readState()
    const answer = await ask({
      title: 'Workspaces changed elsewhere',
      message: 'Saving is paused in this window. Reload to discard local layout changes, or replace all workspaces and saved layouts on the server with this window’s copy.',
      list: [`On server: ${state.spaces?.length ?? 0} workspaces, ${state.panes?.length ?? 0} panes, ${state.templates?.length ?? 0} saved layouts`],
      buttons: [
        { label: 'Stay paused', value: '' },
        { label: 'Reload', value: 'reload' },
        { label: 'Replace on server', value: 'replace', danger: true },
      ],
    })
    if (replace !== get(workspaceConflict)) return
    if (answer?.button === 'reload') location.reload()
    if (answer?.button === 'replace') replace(version)
  } catch (e) {
    fail(e)
  }
}

export function workspaceSave(workspaces: () => typeof ws) {
  let version = '' // empty while loading or paused
  let loadedVersion = '' // pagehide must not write until hosts, sessions and panes are loaded
  let saved = '' // last acknowledged snapshot
  let latest = ''
  let writing = ''
  let unconfirmed = false // a lost response may have reached the server
  // Numbered, so the server can tell this window's earlier writes, answered or not, from another window's.
  const windowId = uid()
  let writes = 0
  let timer: number | undefined
  let migrating = false
  const released = new Map<number, string>() // host → write carrying its latest release

  function changed(body: string) {
    clearTimeout(timer)
    latest = body
    if (!version || writing) return
    if (body !== saved || unconfirmed || released.size) timer = window.setTimeout(save, 500)
    else workspaceSaveError.set('')
  }

  async function save(keepalive = false, signal?: AbortSignal) {
    const body = latest
    if (!version || ui.view !== 'main') return
    // A flush or pagehide can overtake a pending save. Either arrival order must leave the latest snapshot on disk.
    const write = `${windowId}.${String(++writes).padStart(9, '0')}`
    const query = new URLSearchParams({ version, write })
    for (const id of released.keys()) {
      // A transfer (or retry) can start after the last pane closes but before this save.
      if (transferState.running.some((t) => t.hosts.includes(id))) continue
      released.set(id, write)
      query.append('release', String(id))
    }
    if (!writing && !unconfirmed && body === saved && !query.has('release')) return
    writing = write
    try {
      const result = await request('?' + query, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body, keepalive, signal })
      if (writing !== write) return
      version = result.version
      unconfirmed = false
      workspaceSaveError.set('')
      saved = body
      for (const [id, owner] of released) if (owner === write) released.delete(id)
      const forgotten = result.res.headers.get('X-Forgotten')?.split(',').map(Number)
      if (forgotten) ui.hosts = ui.hosts.filter((h) => !forgotten.includes(h.id))
      if (migrating) {
        localStorage.removeItem('jd.tabs')
        migrating = false
      }
    } catch (e) {
      if (writing !== write) return
      if (e instanceof ApiError && e.status === 409) {
        version = ''
        unconfirmed = false
        workspaceSaveError.set('')
        workspaceConflict.set((current) => {
          workspaceConflict.set(null)
          version = current
          saved = ''
          void save()
        })
        toast('Workspaces changed elsewhere. Saving is paused in this window.')
      } else {
        unconfirmed = true
        workspaceSaveError.set(e instanceof Error ? e.message : String(e))
        timer = window.setTimeout(save, 5000)
      }
    } finally {
      if (writing === write) {
        writing = ''
        if (latest !== body || (released.size && !unconfirmed)) changed(latest)
      }
    }
  }

  addEventListener('pagehide', () => {
    clearTimeout(timer)
    latest = JSON.stringify(workspaces())
    void save(true)
  })

  return {
    release(id: number) {
      released.set(id, '')
      changed(latest)
    },
    retryReleases() {
      if (released.size && !unconfirmed) changed(latest)
    },
    async load() {
      clearTimeout(timer)
      released.clear()
      version = writing = ''
      unconfirmed = false
      workspaceConflict.set(null)
      workspaceSaveError.set('')
      const result = await readState()
      loadedVersion = result.version
      migrating = !result.state.spaces
      return result.state
    },
    async flush(signal?: AbortSignal) {
      clearTimeout(timer)
      latest = JSON.stringify(workspaces())
      await save(false, signal)
      if (!version || latest !== saved || unconfirmed) throw new Error('Resolve workspace saving errors before backing up.')
    },
    ready(pruned: boolean) {
      version = loadedVersion
      const state = workspaces()
      const body = JSON.stringify(state)
      saved = pruned || (migrating && state.spaces.length) ? '' : body
      changed(body)
    },
    changed,
  }
}
