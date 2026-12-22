import { api, askOk, toast, ui } from './state.svelte'
import { dirty, flushWorkspace } from './workspace.svelte'
import { transferState } from './transfers.svelte'

type Status = {
  version: string // 'dev' when built from source
  supported: boolean
  off: boolean
  latest: { version: string; notes: string } | null
  failed: string
}

export const update = $state<{ status: Status | null }>({ status: null })

let loaded = '' // the version this page came from

// The server looks for a release at most once a day; now: right away.
export async function checkUpdate(now = false) {
  const s = await api<Status>('GET', now ? '/api/update?now' : '/api/update')
  update.status = s
  const wanted = sessionStorage.getItem('jd.updating')
  if (wanted) {
    sessionStorage.removeItem('jd.updating')
    toast(s.version === wanted ? `Updated to Jumpdeck ${wanted}` : `Jumpdeck ${wanted} didn't start. You are back on ${s.version}, with your data as it was.`)
  }
  const before = loaded
  loaded = s.version
  if (before && before !== s.version && await askOk('Jumpdeck was updated', `This page is still from ${before}. Reload it to use ${s.version}.`, 'Reload')) location.reload()
}

export async function installUpdate(version: string, onstep: (step: string) => void) {
  if (dirty.size) throw new Error('Save or close your unsaved editors before updating.')
  if (transferState.active) throw new Error('Finish or cancel active transfers before updating.')
  const plain = ui.sessions.filter((s) => s.kind === 'plain').length
  const ends = plain ? ` ${plain === 1 ? '1 plain shell ends' : `${plain} plain shells end`}.` : ''
  if (!await askOk(`Update to Jumpdeck ${version}?`, `Jumpdeck restarts and you log in again.${ends} Agent and tmux sessions keep running.`, 'Update and restart')) return
  await flushWorkspace()
  await api('POST', '/api/update', undefined, onstep)
  sessionStorage.setItem('jd.updating', version)
  ui.view = 'updating'
  // Logins don't survive a restart, so "not logged in" means the new process answers.
  for (;;) {
    const { promise, resolve } = Promise.withResolvers<void>()
    setTimeout(resolve, 1000)
    await promise
    const s = await fetch('/api/auth/state', { signal: AbortSignal.timeout(5000) }).then((r) => r.json()).catch(() => null)
    if (s?.authed === false) return location.reload()
  }
}
