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
  persist: 'agent' | 'tmux' | 'off'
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
// kind: agent and tmux sessions live on the host (survive Jumpdeck restarts and SSH drops); plain ones in Jumpdeck.
export type Session = { id: string; hostId: number; title: string; created: number; attached: boolean; kind: 'plain' | 'tmux' | 'agent' }
export type Credential = { id: number; name: string; kind: 'key' | 'password'; publicKey: string }
export type HostKey = {
  kind: 'unknown' | 'changed'
  host: string
  port: number
  keyType: string
  key: string
  fingerprint: string
  knownFingerprint?: string
}

// Live per-terminal state, keyed by Pane.key. Written by Terminal.svelte, read by the tab bar. Not persisted.
export type TermStatus = {
  title?: string // last OSC 0/2 title from the shell
  cwd?: string // last OSC 7 directory
  activity?: boolean // output while not visible
  bell?: boolean // BEL while not visible
  done?: { ok: boolean } // long command finished while not visible
}
export const termStatus = $state<Record<string, TermStatus>>({})

export type TermPrefs = {
  fontFamily: string
  fontSize: number
  theme: keyof typeof themes
  cursorStyle: 'block' | 'bar' | 'underline'
  cursorBlink: boolean
  ligatures: boolean
  copyOnSelect: boolean
  rightClickPaste: boolean
  confirmMultilinePaste: boolean
  predictiveEcho: 'auto' | 'on' | 'off'
  notifyLongCommands: boolean
  notifySound: boolean
  scrollback: number
}

export const themes = {
  jumpdeck: { background: '#111318', foreground: '#d4d7dd', cursor: '#d4d7dd', selectionBackground: '#3a4a66' },
  dracula: {
    background: '#282a36', foreground: '#f8f8f2', cursor: '#f8f8f2', selectionBackground: '#44475a',
    black: '#21222c', red: '#ff5555', green: '#50fa7b', yellow: '#f1fa8c', blue: '#bd93f9', magenta: '#ff79c6', cyan: '#8be9fd', white: '#f8f8f2',
    brightBlack: '#6272a4', brightRed: '#ff6e6e', brightGreen: '#69ff94', brightYellow: '#ffffa5', brightBlue: '#d6acff', brightMagenta: '#ff92df', brightCyan: '#a4ffff', brightWhite: '#ffffff',
  },
  solarizedDark: {
    background: '#002b36', foreground: '#839496', cursor: '#93a1a1', selectionBackground: '#073642',
    black: '#073642', red: '#dc322f', green: '#859900', yellow: '#b58900', blue: '#268bd2', magenta: '#d33682', cyan: '#2aa198', white: '#eee8d5',
    brightBlack: '#586e75', brightRed: '#cb4b16', brightGreen: '#586e75', brightYellow: '#657b83', brightBlue: '#839496', brightMagenta: '#6c71c4', brightCyan: '#93a1a1', brightWhite: '#fdf6e3',
  },
  light: {
    background: '#fafafa', foreground: '#383a42', cursor: '#383a42', selectionBackground: '#cfd8e6',
    black: '#383a42', red: '#e45649', green: '#50a14f', yellow: '#c18401', blue: '#4078f2', magenta: '#a626a4', cyan: '#0184bc', white: '#a0a1a7',
    brightBlack: '#696c77', brightRed: '#e45649', brightGreen: '#50a14f', brightYellow: '#c18401', brightBlue: '#4078f2', brightMagenta: '#a626a4', brightCyan: '#0184bc', brightWhite: '#ffffff',
  },
}

export const defaultPrefs: TermPrefs = {
  fontFamily: 'ui-monospace, "Cascadia Mono", "JetBrains Mono", "SF Mono", Menlo, Consolas, "DejaVu Sans Mono", "Liberation Mono", monospace',
  fontSize: 13,
  theme: 'jumpdeck',
  cursorStyle: 'block',
  cursorBlink: true,
  ligatures: false,
  copyOnSelect: false,
  rightClickPaste: false,
  confirmMultilinePaste: true,
  predictiveEcho: 'auto',
  notifyLongCommands: true,
  notifySound: false,
  scrollback: 10000,
}

// Terminal preferences, per browser (localStorage 'jd.prefs'). Mutate fields directly; saved automatically.
export const prefs = $state<TermPrefs>({ ...defaultPrefs, ...(() => { try { return JSON.parse(localStorage.getItem('jd.prefs') || '{}') } catch { return {} } })() })
$effect.root(() => {
  $effect(() => localStorage.setItem('jd.prefs', JSON.stringify(prefs)))
})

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

// onstep: for endpoints that stream progress (NDJSON {step, ms} lines, then {result} or {status, body}).
export async function api<T = any>(method: string, path: string, body?: unknown, onstep?: (step: string, ms: number) => void): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const retry = () => api<T>(method, path, body, onstep)
  if (res.ok && res.headers.get('Content-Type') === 'application/x-ndjson') {
    let buf = ''
    for await (const chunk of res.body!.pipeThrough(new TextDecoderStream())) {
      const lines = (buf + chunk).split('\n')
      buf = lines.pop()!
      for (const line of lines) {
        const m = JSON.parse(line)
        if ('step' in m) onstep?.(m.step, m.ms)
        else if ('result' in m) return m.result
        else return handleError(path.split('?')[0], m.status, m.body, retry)
      }
    }
    throw new Error('connection to Jumpdeck lost')
  }
  if (res.ok) return res.status === 204 ? (null as T) : res.json()
  const data = await res.json().catch(() => ({ error: res.statusText || `HTTP ${res.status}` }))
  return handleError(path.split('?')[0], res.status, data, retry)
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
