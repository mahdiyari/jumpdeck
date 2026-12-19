import { get, writable } from 'svelte/store'
import { ApiError, ask, fail, handleError, toast } from './state.svelte'
import { uid } from './util'
import type { ws } from './workspace.svelte'

const path = '/api/state'
export const workspaceConflict = writable<((version: string) => void) | null>(null)

async function request(query = '', options?: RequestInit): Promise<{ version: string; res: Response }> {
  const res = await fetch(path + query, options)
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

export function workspaceSave(workspaces: typeof ws) {
  let version = '' // empty while loading or paused
  let saved = '' // last acknowledged snapshot
  let latest = ''
  let writing = ''
  let timer: number | undefined
  let migrating = false

  function changed(body: string) {
    clearTimeout(timer)
    latest = body
    if (version && !writing && body !== saved) timer = window.setTimeout(save, 500)
  }

  async function save(keepalive = false) {
    const body = latest
    if (!version || (!writing && body === saved)) return
    // Only pagehide can overtake a pending save. Either arrival order must leave the latest snapshot on disk.
    const write = uid()
    const query = new URLSearchParams({ version, write, after: writing })
    writing = write
    try {
      const result = await request('?' + query, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body, keepalive })
      if (writing !== write) return
      version = result.version
      saved = body
      if (migrating) {
        localStorage.removeItem('jd.tabs')
        migrating = false
      }
    } catch (e) {
      if (writing !== write) return
      if (e instanceof ApiError && e.status === 409) {
        version = ''
        workspaceConflict.set((current) => {
          workspaceConflict.set(null)
          version = current
          saved = ''
          void save()
        })
        toast('Workspaces changed elsewhere. Saving is paused in this window.')
      } else fail(e)
    } finally {
      if (writing === write) {
        writing = ''
        if (latest !== body) changed(latest)
      }
    }
  }

  addEventListener('pagehide', () => {
    clearTimeout(timer)
    latest = JSON.stringify(workspaces)
    void save(true)
  })

  return {
    async load() {
      clearTimeout(timer)
      version = writing = ''
      workspaceConflict.set(null)
      const result = await readState()
      version = result.version
      migrating = !result.state.spaces
      return result.state
    },
    ready() {
      const body = JSON.stringify(workspaces)
      saved = migrating && workspaces.spaces.length ? '' : body
      changed(body)
    },
    changed,
  }
}
