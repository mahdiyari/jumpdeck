// Host health: the problems the overview highlights, and alerts when one starts. Checked after every refresh of
// hosts and metrics (Workspace.svelte); alerts need this browser open.
import { notify } from './notify'
import { prefs, toast, type Host, type HostMetrics } from './state.svelte'

export type Problem = { key: string; msg: string }

// Thresholds trip at the first value and clear below the second, so a value hovering at the line alerts once.
const DISK = [90, 88]
const MEM = [95, 93]
const LOAD = [1, 0.9] // 5-minute load per core

// problems lists what is wrong with a host now; firing (from the previous check) holds problems until they clear.
export function problems(h: Host, m: HostMetrics | undefined, firing: (key: string) => boolean = () => false): Problem[] {
  const out: Problem[] = []
  const over = (key: string, v: number, [trip, clear]: number[]) => v > (firing(key) ? clear : trip)
  if (h.reach === 'down') out.push({ key: 'down', msg: `${h.name} is unreachable` })
  if (m?.status !== 'ok') return out
  for (const d of m.disks) {
    const pct = d.size ? (d.used / d.size) * 100 : 0
    if (over(`disk:${d.mount}`, pct, DISK)) out.push({ key: `disk:${d.mount}`, msg: `${h.name}: ${d.mount} is ${Math.round(pct)}% full` })
  }
  const s = m.samples.at(-1)
  if (s && over('mem', (s.memUsed / s.memTotal) * 100, MEM)) out.push({ key: 'mem', msg: `${h.name}: memory ${Math.round((s.memUsed / s.memTotal) * 100)}% used` })
  const i = m.info
  if (i?.cores && over('load', i.load[1] / i.cores, LOAD)) out.push({ key: 'load', msg: `${h.name}: load ${i.load[1].toFixed(2)} on ${i.cores} cores` })
  return out
}

const firing = new Map<number, Set<string>>() // host -> problem keys at the last check

// checkAlerts notifies about problems that started since the last check. A host's first check only records its
// state: what was already wrong when Jumpdeck opened shows in the overview instead of alerting on every reload.
export function checkAlerts(hosts: Host[], metrics: Record<string, HostMetrics>) {
  for (const h of hosts) {
    const was = firing.get(h.id)
    const now = problems(h, metrics[h.id], (k) => !!was?.has(k))
    firing.set(h.id, new Set(now.map((p) => p.key)))
    if (!was || !prefs.hostAlerts) continue
    const fresh = now.filter((p) => !was.has(p.key)).map((p) => p.msg)
    if (!fresh.length) continue
    const msg = fresh.slice(0, 3).join('; ') + (fresh.length > 3 ? ` and ${fresh.length - 3} more` : '')
    toast(msg)
    if (document.hidden) notify('Jumpdeck', msg)
  }
}
