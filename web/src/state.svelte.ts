export type Host = {
  id: number
  name: string
  hostname: string
  port: number
  username: string
  auth: 'agent' | 'credential'
  credentialId: number | null
  jumpHostId: number | null
  group: string
  tags: string[]
  sort: number
  metricsEnabled: boolean
  state: 'disconnected' | 'connecting' | 'connected'
  reach: 'up' | 'down' | 'unknown'
}
export type Sample = { t: number; cpu: number; memUsed: number; memTotal: number; load1: number; rx: number; tx: number }
export type HostMetrics = {
  status: 'ok' | 'unsupported' | 'error' | 'off' | 'pending'
  error?: string
  samples: Sample[]
  disks: { mount: string; fs: string; size: number; used: number }[]
}
export type Session = { id: string; hostId: number; title: string; created: number; attached: boolean }
export type Credential = { id: number; name: string; kind: 'key' | 'password'; publicKey: string }
// n: per-host terminal number, stable for the tab's lifetime; absent on tabs saved before it existed (= 1).
export type Tab = { key: string; type: 'term' | 'files'; hostId: number; sessionId?: string; cwd?: string; n?: number }
export type HostKey = {
  kind: 'unknown' | 'changed'
  host: string
  port: number
  keyType: string
  key: string
  fingerprint: string
  knownFingerprint?: string
}

export const ui = $state({
  view: 'boot' as 'boot' | 'setup' | 'login' | 'main',
  totp: false,
  hosts: [] as Host[],
  metrics: {} as Record<string, HostMetrics>,
  sessions: [] as Session[],
  toasts: [] as { id: number; msg: string }[],
  hostkeys: [] as { info: HostKey; resolve: (ok: boolean) => void }[],
})

export class ApiError extends Error {
  status: number
  data: Record<string, any>
  constructor(status: number, data: Record<string, any>) {
    super(data.error || `HTTP ${status}`)
    this.status = status
    this.data = data
  }
}

let toastId = 0
export function toast(msg: string) {
  const id = ++toastId
  ui.toasts.push({ id, msg })
  setTimeout(() => (ui.toasts = ui.toasts.filter((t) => t.id !== id)), 6000)
}

export function fail(e: unknown) {
  if (e instanceof ApiError && e.status === 401 && ui.view === 'login') return
  toast(e instanceof Error ? e.message : String(e))
}

// 401 on these means "wrong password", not "session expired".
const credPaths = ['/api/auth/login', '/api/auth/setup', '/api/auth/password', '/api/auth/totp/disable']

const prompts = new Map<string, Promise<boolean>>()

// Resolves true once the user trusted the key (and it was saved), i.e. the caller should retry.
function confirmHostKey(info: HostKey): Promise<boolean> {
  const k = `${info.host}:${info.port} ${info.fingerprint}`
  let p = prompts.get(k)
  if (!p) {
    const { promise, resolve } = Promise.withResolvers<boolean>()
    ui.hostkeys.push({ info, resolve })
    p = promise
      .then(async (ok) => {
        if (ok) await api('POST', '/api/known_hosts', { host: info.host, port: info.port, keyType: info.keyType, key: info.key })
        return ok
      })
      .finally(() => prompts.delete(k))
    prompts.set(k, p)
  }
  return p
}

async function handleError<T>(path: string, status: number, data: Record<string, any>, retry: () => Promise<T>): Promise<T> {
  if (status === 401 && !credPaths.includes(path)) ui.view = 'login'
  if (status === 409 && data.error === 'hostkey') {
    if (await confirmHostKey(data as HostKey)) return retry()
    throw new ApiError(status, { ...data, error: data.kind === 'changed' ? 'host key changed — connection refused' : 'host key not trusted' })
  }
  throw new ApiError(status, data)
}

export async function api<T = any>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.ok) return res.status === 204 ? (null as T) : res.json()
  const data = await res.json().catch(() => ({ error: res.statusText || `HTTP ${res.status}` }))
  return handleError(path.split('?')[0], res.status, data, () => api<T>(method, path, body))
}

export function upload(url: string, files: File[], onprogress: (frac: number) => void): Promise<void> {
  const { promise, resolve, reject } = Promise.withResolvers<void>()
  const fd = new FormData()
  for (const f of files) fd.append('file', f)
  const x = new XMLHttpRequest()
  x.open('POST', url)
  x.upload.onprogress = (e) => e.lengthComputable && onprogress(e.loaded / e.total)
  x.onload = () => {
    if (x.status < 300) return resolve()
    let data
    try {
      data = JSON.parse(x.responseText)
    } catch {
      data = { error: x.statusText || `HTTP ${x.status}` }
    }
    handleError(url.split('?')[0], x.status, data, () => upload(url, files, onprogress)).then(resolve, reject)
  }
  x.onerror = () => reject(new Error('upload failed'))
  x.send(fd)
  return promise
}

export const hostName = (id: number) => ui.hosts.find((h) => h.id === id)?.name ?? `#${id}`
