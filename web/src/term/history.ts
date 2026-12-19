import { api, fail, prefs, ui } from '../state.svelte'

export type Entry = { id: number; hostId: number; command: string; at: number }

// Negative IDs live only in this window. Never backfill commands entered before opting in.
let recent: Entry[] = []
let next = -1
const pending = new Set<Promise<void>>()

export function forgetWindow() {
  recent = []
}

export function remember(hostId: number, command: string) {
  if (ui.view !== 'main' || !command || /^\s/.test(command) || /[\x00-\x1f\x7f-\x9f]/.test(command) || command.length > 8192) return
  const entry = { id: next--, hostId, command, at: Date.now() }
  recent.unshift(entry)
  if (recent.length > 500) recent.pop()
  if (!prefs.saveHistory) return
  const save = api('POST', '/api/history', { hostId, command }).then(() => {
    const index = recent.indexOf(entry)
    if (index !== -1) recent.splice(index, 1)
  }, fail).finally(() => pending.delete(save))
  pending.add(save)
}

export async function history() {
  await Promise.all(pending)
  const saved = await api<Entry[]>('GET', '/api/history')
  return saved.concat(recent.filter((e) => ui.hosts.some((h) => h.id === e.hostId))).sort((a, b) => b.at - a.at)
}

export async function forget(id?: number) {
  if (id === undefined) await Promise.all(pending)
  if (id === undefined || id > 0) await api('DELETE', id === undefined ? '/api/history' : `/api/history/${id}`)
  recent = recent.filter((e) => id !== undefined && e.id !== id)
}
