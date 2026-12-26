import type { Action } from './term/shortcuts'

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
  favorite: boolean
  temporary: boolean
  metricsEnabled: boolean
  persist: 'agent' | 'tmux' | 'off'
  color: string // #rrggbb, or empty
  state: 'disconnected' | 'connecting' | 'connected'
  reach: 'up' | 'down' | 'unknown'
}
export type Sample = {
  t: number
  cpu: number
  iowait: number
  steal: number
  memUsed: number
  memTotal: number
  load1: number
  rx: number
  tx: number
  diskR: number
  diskW: number
}
export type HostMetrics = {
  status: 'ok' | 'unsupported' | 'error' | 'off' | 'pending'
  error?: string
  samples: Sample[]
  disks: { mount: string; fs: string; size: number; used: number }[]
  nets: { name: string; rx: number; tx: number }[]
  info?: { os: string; kernel: string; uptime: number; cores: number; load: [number, number, number]; swapTotal: number; swapUsed: number }
}
// kind: agent and tmux sessions live on the host (survive Jumpdeck restarts and SSH drops); plain ones in Jumpdeck.
export type Session = { id: string; hostId: number; title: string; created: number; attached: boolean; kind: 'plain' | 'tmux' | 'agent'; note?: string }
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

// Live per-terminal state, keyed by Pane.key. Not persisted.
export type TermStatus = {
  reattach?: boolean // opened explicitly from Detached sessions, not restored with the workspace
  ready?: boolean
  viewOnly?: boolean
  keep?: boolean // a viewer with a local draft or unsent input must stay mounted
  kind?: Session['kind']
  latency?: number
  connection?: string
  title?: string // last OSC 0/2 title from the shell
  cwd?: string // last OSC 7 directory
  activity?: boolean // output while not visible
  bell?: boolean // BEL while not visible
  done?: { ok: boolean } // long command finished while not visible
}
export const termStatus = $state<Record<string, TermStatus>>({})

type ShortcutScheme = 'classic' | 'browser'
export type TermPrefs = {
  uiTheme: 'system' | 'dark' | 'light'
  fontFamily: string
  fontSize: number
  fontWeight: number
  lineHeight: number
  letterSpacing: number
  minimumContrastRatio: number
  screenReaderMode: boolean
  hostColors?: Record<number, string> // up to 0.1.1; Workspace.svelte moves them to the server
  shortcutScheme: ShortcutScheme
  shortcuts: Record<ShortcutScheme, Partial<Record<Action, string>>>
  theme: keyof typeof themes | 'auto' // auto: jumpdeck with the dark UI, light with the light one
  paneOpacity: number // with a wallpaper (wallpaper.svelte.ts), percent
  wallpaperBlur: number
  cursorStyle: 'block' | 'bar' | 'underline'
  cursorBlink: boolean
  ligatures: boolean
  copyOnSelect: boolean
  rightClickPaste: boolean
  confirmMultilinePaste: boolean
  saveHistory: boolean
  predictiveEcho: 'auto' | 'on' | 'off'
  notifyLongCommands: boolean
  notifySound: boolean
  hostAlerts: boolean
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
  uiTheme: 'system',
  fontFamily: '"JetBrains Mono", monospace',
  fontSize: 14,
  fontWeight: 400,
  lineHeight: 1.1,
  letterSpacing: 0,
  minimumContrastRatio: 1,
  screenReaderMode: false,
  shortcutScheme: 'classic',
  shortcuts: { classic: {}, browser: {} },
  theme: 'auto',
  paneOpacity: 80,
  wallpaperBlur: 0,
  cursorStyle: 'block',
  cursorBlink: true,
  ligatures: false,
  copyOnSelect: false,
  rightClickPaste: false,
  confirmMultilinePaste: true,
  saveHistory: false,
  predictiveEcho: 'auto',
  notifyLongCommands: true,
  notifySound: false,
  hostAlerts: true,
  scrollback: 10000,
}

export const systemFont = 'ui-monospace, monospace'

// Appearance and terminal preferences, per browser (localStorage 'jd.prefs'). Mutate fields directly; saved automatically.
const saved: Partial<TermPrefs> = (() => { try { return JSON.parse(localStorage.getItem('jd.prefs') || '{}') } catch { return {} } })()
// Saved before the light UI (no uiTheme yet): Jumpdeck was the default and matches Auto in the dark UI.
if (!saved.uiTheme && saved.theme === 'jumpdeck') saved.theme = 'auto'
// Keep the former System monospace preset from becoming a custom font.
if (saved.fontFamily === 'ui-monospace, "Cascadia Mono", "JetBrains Mono", "SF Mono", Menlo, Consolas, "DejaVu Sans Mono", "Liberation Mono", monospace') {
  saved.fontFamily = systemFont
}
export const prefs = $state<TermPrefs>({ ...defaultPrefs, ...saved })
const darkMq = matchMedia('(prefers-color-scheme: dark)')
const sys = $state({ dark: darkMq.matches })
darkMq.addEventListener('change', () => (sys.dark = darkMq.matches))
export const uiDark = () => (prefs.uiTheme === 'system' ? sys.dark : prefs.uiTheme === 'dark')
// The UI theme once it is on <html>, so CSS variables already follow it: what canvas code (charts) rebuilds on.
export const applied = $state({ theme: '' })
export const termTheme = (k = prefs.theme) => themes[k === 'auto' ? (uiDark() ? 'jumpdeck' : 'light') : k] ?? themes.jumpdeck

$effect.root(() => {
  $effect(() => localStorage.setItem('jd.prefs', JSON.stringify(prefs)))
  // Runs before the first paint (effects flush in a microtask), so a light UI never flashes dark.
  $effect(() => {
    const root = document.documentElement
    applied.theme = root.dataset.theme = uiDark() ? 'dark' : 'light'
    document.querySelector('meta[name="theme-color"]')?.setAttribute('content', getComputedStyle(root).getPropertyValue('--bg2').trim())
  })
})

export const ui = $state({
  view: 'boot' as 'boot' | 'setup' | 'login' | 'main' | 'reauth' | 'restored' | 'updating',
  keyMismatch: false,
  totp: false,
  hosts: [] as Host[],
  metrics: {} as Record<string, HostMetrics>,
  sessions: [] as Session[],
  toasts: [] as { id: number; msg: string }[],
  hostkeys: [] as { info: HostKey; resolve: (ok: boolean) => void }[],
  asks: [] as Ask[],
})

// A question in the house dialog (AskDialog.svelte), instead of prompt() / confirm(). input: a text field with this
// initial value (select: the range preselected in it). The primary button answers Enter.
export type AskButton = { label: string; value: string; primary?: boolean; danger?: boolean }
export type Ask = {
  title: string
  message?: string
  list?: string[]
  input?: string
  secret?: boolean // the input is a password
  select?: [number, number]
  danger?: boolean
  buttons: AskButton[]
  resolve: (r: { button: string; value: string } | null) => void
}
export function ask(q: Omit<Ask, 'resolve'>): Promise<{ button: string; value: string } | null> {
  const { promise, resolve } = Promise.withResolvers<{ button: string; value: string } | null>()
  ui.asks.push({ ...q, resolve })
  return promise
}
// A text answer, or null on cancel.
export async function askText(title: string, input: string, ok: string, select?: [number, number], message?: string): Promise<string | null> {
  const r = await ask({ title, message, input, select, buttons: [{ label: 'Cancel', value: '' }, { label: ok, value: 'ok', primary: true }] })
  return r?.button === 'ok' ? r.value : null
}
// true once the user chose ok (a destructive action when danger).
export async function askOk(title: string, message: string, ok: string, danger = false, list?: string[]): Promise<boolean> {
  const r = await ask({ title, message, list, danger, buttons: [{ label: 'Cancel', value: '' }, { label: ok, value: 'ok', primary: !danger, danger }] })
  return r?.button === 'ok'
}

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
  if (e instanceof ApiError && e.status === 401 && (ui.view === 'login' || ui.view === 'reauth')) return
  toast(e instanceof Error ? e.message : String(e))
}

// A login proxy in front of Jumpdeck (Authelia, Cloudflare Access) answers with a redirect or its own 401 once its login
// ends. Only loading a page gets past it. Requests don't follow redirects (Jumpdeck sends none), so one has status 0.
const proxyLogin = 'The login proxy in front of Jumpdeck signed you out. Open Jumpdeck in another tab to sign in, or reload this page'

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
        if (!ok) return false
        // The server never overwrites a trusted key, so the old one goes first.
        if (info.kind === 'changed') await api('DELETE', `/api/known_hosts?host=${encodeURIComponent(info.host)}&port=${info.port}`)
        await api('POST', '/api/known_hosts', { host: info.host, port: info.port, keyType: info.keyType, key: info.key })
        return true
      })
      .finally(() => prompts.delete(k))
    prompts.set(k, p)
  }
  return p
}

const sudoPrompts = new Map<string, Promise<boolean>>()

// Asks for the host's sudo password until sudo takes it; true once it did (the caller should retry).
function sudoPassword(hostId: string): Promise<boolean> {
  let p = sudoPrompts.get(hostId)
  if (!p) {
    p = (async () => {
      let message = 'Root access goes through sudo, which wants your password on this host. Jumpdeck keeps it in memory until the connection closes.'
      for (;;) {
        const r = await ask({
          title: `sudo password for ${hostName(+hostId)}`,
          message,
          input: '',
          secret: true,
          buttons: [{ label: 'Cancel', value: '' }, { label: 'Unlock', value: 'ok', primary: true }],
        })
        if (r?.button !== 'ok') return false
        try {
          await api('POST', `/api/hosts/${hostId}/sudo`, { password: r.value })
          return true
        } catch (e) {
          if (!(e instanceof ApiError && e.data.error === 'sudo-password')) throw e
          message = 'Sudo did not take that password. Try again.'
        }
      }
    })().finally(() => sudoPrompts.delete(hostId))
    sudoPrompts.set(hostId, p)
  }
  return p
}

export async function handleError<T>(path: string, status: number, data: Record<string, any>, retry: () => Promise<T>): Promise<T> {
  const loggedOut = status === 401 && ui.view === 'main'
  if (status === 0 || (loggedOut && data.error !== 'not logged in')) throw new Error(proxyLogin)
  if (loggedOut) ui.view = 'reauth'
  // A paste can need sudo on the source, not the host in the destination URL.
  const source = path.endsWith('/paste') && /^sudo-password:(\d+)$/.exec(data.error)?.[1]
  const host = source || path.match(/^\/api\/hosts\/(\d+)\/rootfs/)?.[1]
  if (status === 403 && (source || data.error === 'sudo-password') && host) {
    if (await sudoPassword(host)) return retry()
    throw new ApiError(status, { error: 'root access needs the sudo password' })
  }
  if (status === 409 && data.error === 'hostkey') {
    if (await confirmHostKey(data as HostKey)) return retry()
    throw new ApiError(status, { ...data, error: data.kind === 'changed' ? 'host key changed — connection refused' : 'host key not trusted' })
  }
  throw new ApiError(status, data)
}

// onstep: for endpoints that stream progress (NDJSON {step, ms} lines, then {result} or {status, body}). signal: cancels
// the request, also mid-stream (the server stops what it was doing).
export async function api<T = any>(method: string, path: string, body?: unknown, onstep?: (step: string, ms: number) => void, signal?: AbortSignal): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
    signal,
    redirect: 'manual',
  })
  const retry = () => api<T>(method, path, body, onstep, signal)
  if (res.ok && res.headers.get('Content-Type') === 'application/x-ndjson') {
    let buf = ''
    // Read through EOF: returning from the iterator on the result line cancels the HTTP response.
    let final: { result: T } | { status: number; body: Record<string, any> } | undefined
    for await (const chunk of res.body!.pipeThrough(new TextDecoderStream())) {
      const lines = (buf + chunk).split('\n')
      buf = lines.pop()!
      for (const line of lines) {
        const m = JSON.parse(line)
        if ('step' in m) onstep?.(m.step, m.ms)
        else final = m
      }
    }
    if (!final) throw new Error('connection to Jumpdeck lost')
    return 'result' in final ? final.result : handleError(path.split('?')[0], final.status, final.body, retry)
  }
  if (res.ok) return res.status === 204 ? (null as T) : res.json()
  const data = await res.json().catch(() => ({ error: res.statusText || `HTTP ${res.status}` }))
  return handleError(path.split('?')[0], res.status, data, retry)
}

/** A file or, without `file`, a folder to create; `path` is relative to the upload folder. */
export type UploadItem = { path: string; file?: File }

/** Capture the entries before the drop handler returns; a large folder scan can be cancelled and retried. */
export function dropped(dt: DataTransfer) {
  const entries = [...dt.items].map((i) => i.webkitGetAsEntry?.()).filter((e) => e != null)
  return entries.length ? (signal: AbortSignal) => scan(entries, signal) : asUploads(dt.files)
}

async function scan(entries: FileSystemEntry[], signal: AbortSignal): Promise<UploadItem[]> {
  const items: UploadItem[] = []
  const walk = async (entries: FileSystemEntry[]) => {
    for (const e of entries) {
      signal.throwIfAborted()
      const path = e.fullPath.replace(/^\/+/, '')
      if (e.isFile) {
        items.push({ path, file: await new Promise<File>((res, rej) => (e as FileSystemFileEntry).file(res, rej)) })
      } else if (e.isDirectory) {
        items.push({ path })
        const r = (e as FileSystemDirectoryEntry).createReader()
        // readEntries returns batches until an empty one
        for (let batch; (batch = await new Promise<FileSystemEntry[]>((res, rej) => r.readEntries(res, rej))).length; ) await walk(batch)
      }
    }
  }
  await walk(entries)
  return items
}

export const asUploads = (files: Iterable<File>): UploadItem[] => [...files].map((file) => ({ path: file.name, file }))

export function uploadLabel(items: UploadItem[]): string {
  const top = new Set(items.map((i) => i.path.split('/')[0]))
  return top.size === 1 ? [...top][0] : `${top.size} items`
}

// One upload request (XHR: fetch has no upload progress). An abort rejects with an AbortError; a lost connection with
// an error marked transient.
function send(url: string, body: FormData | Blob, onprogress: (frac: number) => void, signal: AbortSignal, accepted?: (n: number) => void): Promise<any> {
  const { promise, resolve, reject } = Promise.withResolvers<any>()
  signal.throwIfAborted()
  const x = new XMLHttpRequest()
  x.open('POST', url)
  x.upload.onprogress = (e) => e.lengthComputable && onprogress(e.loaded / e.total)
  x.onload = () => {
    let data
    try {
      data = JSON.parse(x.responseText)
    } catch {
      data = { error: x.statusText || `HTTP ${x.status}` }
    }
    if (x.status < 300) return resolve(data)
    const n = Number(x.getResponseHeader('X-Jumpdeck-Accepted'))
    if (n && accepted) {
      accepted(n)
      return reject(new ApiError(x.status, data))
    }
    handleError(url.split('?')[0], x.status, data, () => send(url, body, onprogress, signal, accepted)).then(resolve, reject)
  }
  x.onerror = () => reject(Object.assign(new Error('connection lost during upload'), { transient: true }))
  x.onabort = () => reject(new DOMException('upload cancelled', 'AbortError'))
  const abort = () => x.abort()
  signal.addEventListener('abort', abort)
  x.onloadend = () => signal.removeEventListener('abort', abort)
  x.send(body)
  return promise
}

// Tries a request again after a lost connection or a proxy's gateway error, waiting 1, 2, 4 s.
async function retrying<T>(fn: () => Promise<T>, signal: AbortSignal): Promise<T> {
  for (let i = 0; ; i++) {
    try {
      return await fn()
    } catch (e) {
      const transient = (e instanceof Error && 'transient' in e) || (e instanceof ApiError && [502, 503, 504].includes(e.status))
      if (!transient || i === 3 || signal.aborted) throw e
      const { promise, resolve } = Promise.withResolvers<void>()
      const timer = setTimeout(resolve, 1000 << i)
      const abort = () => resolve()
      signal.addEventListener('abort', abort)
      await promise
      signal.removeEventListener('abort', abort)
      clearTimeout(timer)
    }
  }
}

// Requests stay under proxies' body limits (Cloudflare: 100 MB; matches chunkMax on the server): small files go up
// together in batches, big ones in pieces.
const CHUNK = 8 << 20

async function upload(base: string, dir: string, items: UploadItem[], skip: boolean, onprogress: (frac: number) => void, signal: AbortSignal, accepted: (n: number) => void): Promise<string[]> {
  const total = items.reduce((n, i) => n + (i.file?.size ?? 0), 0) || 1
  let done = 0
  const skipped: string[] = []
  let batch: UploadItem[] = []
  let size = 0
  const flush = async () => {
    if (!batch.length) return
    const fd = new FormData()
    // Go's multipart strips folders from file names, so the relative path goes in a field before its file
    for (const i of batch) i.file ? (fd.append('path', i.path), fd.append('file', i.file)) : fd.append('dir', i.path)
    const n = size
    const url = `${base}/upload?path=${encodeURIComponent(dir)}${skip ? '&skip=1' : ''}`
    const post = () => send(url, fd, (f) => onprogress((done + f * n) / total), signal, accepted)
    // A lost reply might hide a committed write. Re-check conflicts before repeating a replacement.
    const r = await (skip ? retrying(post, signal) : post())
    skipped.push(...r.skipped)
    accepted(batch.length)
    done += n
    batch = []
    size = 0
  }
  // Items come folders first, so a folder is made (in a batch) before a big file inside it goes up.
  for (const i of items) {
    const n = i.file?.size ?? 0
    if (n > CHUNK) {
      await flush()
      if (await pieces(base, `${dir.replace(/\/$/, '')}/${i.path}`, i.file!, skip, (f) => onprogress((done + f * n) / total), signal)) skipped.push(i.path)
      accepted(1)
      done += n
      continue
    }
    if (size + n > CHUNK || batch.length >= 500) await flush()
    batch.push(i)
    size += n
  }
  await flush()
  return skipped
}

// Uploads a big file in pieces; true when skipped (it existed).
async function pieces(base: string, path: string, file: File, skip: boolean, onprogress: (frac: number) => void, signal: AbortSignal): Promise<boolean> {
  // randomUUID is unavailable over plain HTTP on a LAN.
  const id = crypto.getRandomValues(new Uint8Array(16)).reduce((s, b) => s + b.toString(16).padStart(2, '0'), '')
  const url = `${base}/chunk?path=${encodeURIComponent(path)}&id=${id}${skip ? '&skip=1' : ''}`
  try {
    for (let off = 0; off < file.size; off += CHUNK) {
      const end = Math.min(off + CHUNK, file.size)
      const final = end === file.size
      const q = `&offset=${off}${final ? '&final=1' : ''}`
      const piece = file.slice(off, end)
      const skipped = await retrying(async () => {
        const r = await send(url + q, piece, (f) => onprogress((off + f * piece.size) / file.size), signal)
        if (skip && !off && r?.skipped === true) return true
        if (final && r?.completed !== id) throw Object.assign(new Error('Upload completion not confirmed'), { transient: true })
        return false
      }, signal)
      if (skipped) return true
    }
  } catch (e) {
    fetch(url, { method: 'DELETE' }).catch(() => {})
    throw e
  }
  return false
}

// Keep only unacknowledged items for a retry, with a fresh conflict check on every attempt.
export async function uploadInto(base: string, dir: string, items: UploadItem[], onprogress: (frac: number) => void, signal: AbortSignal, names: string[]): Promise<void> {
  signal.throwIfAborted()
  const taken = new Set(names)
  const clash = [...new Set(items.map((i) => i.path.split('/')[0]))].filter((n) => taken.has(n))
  let skip = true
  if (clash.length) {
    const r = await ask({
      title: clash.length === 1 ? `"${clash[0]}" already exists` : `${clash.length} items already exist`,
      message: 'Folders are merged. Replace the files that exist, or keep them and upload only the new ones?',
      list: clash.length > 1 ? clash : undefined,
      buttons: [
        { label: 'Cancel', value: '' },
        { label: 'Keep existing', value: 'skip' },
        { label: 'Replace', value: 'replace', primary: true },
      ],
    })
    if (!r?.button) throw new DOMException('Upload cancelled', 'AbortError')
    skip = r.button === 'skip'
  }
  let sent = 0
  try {
    const skipped = await upload(base, dir, items, skip, onprogress, signal, (n) => (sent += n))
    if (skipped.length) toast(`Kept ${skipped.length} existing ${skipped.length === 1 ? 'file' : 'files'}`)
  } catch (e) {
    if (sent) items.splice(0, sent)
    throw e
  }
}

// Bumped after a change to folders of a host (absolute paths), so every Files pane showing one of them reloads.
export const fsChanged = $state({ n: 0, hostId: 0, dirs: [] as string[] })
export function touched(hostId: number, dirs: string[]) {
  fsChanged.hostId = hostId
  fsChanged.dirs = dirs
  fsChanged.n++
}
export const dirOf = (p: string) => p.replace(/\/[^/]+\/?$/, '') || '/'

export const hostName = (id: number) => ui.hosts.find((h) => h.id === id)?.name ?? `#${id}`
export const hostColor = (id: number) => ui.hosts.find((h) => h.id === id)?.color || undefined
