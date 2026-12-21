import { tick } from 'svelte'
import { api, ApiError, dirOf, fail, hostName, toast, touched, ui, uploadInto, uploadLabel, type UploadItem } from './state.svelte'
import { fmtBytes } from './util'

// Cut / Copy is shared by Files panes and, like the transfers, lives only until logout.
export const clip = $state({ hostId: 0, root: false, paths: [] as string[], move: false })

type Details = {
  pane: string
  hosts: number[]
  kind: 'Upload' | 'Download' | 'Copy' | 'Move'
  label: string
  source: string
  destination: string
}
type Transfer = Details & {
  status: 'Active' | 'Completed' | 'Cancelled' | 'Failed'
  step: string
  frac?: number
  item?: string
  error: string
  cancel?: () => void
  run?: (t: Transfer, signal: AbortSignal) => Promise<void>
}

const items = $state<Transfer[]>([])
const running = $derived(items.filter((t) => t.status === 'Active'))
const failed = $derived(items.filter((t) => t.status === 'Failed').length)
export const transferState = {
  items,
  get running() { return running },
  get active() { return running.length },
  get failed() { return failed },
}

export function clearTransfers() {
  for (const t of items) t.cancel?.()
  items.length = 0
  clip.paths = []
}

export function dismiss(t?: Transfer) {
  for (let i = items.length - 1; i >= 0; i--) {
    if (items[i].status !== 'Active' && (!t || items[i] === t)) items.splice(i, 1)
  }
}

function start(details: Details, run: Transfer['run']) {
  const t = $state<Transfer>({ ...details, status: 'Active', step: '', error: '', run })
  items.unshift(t)
  void retry(t)
}

export async function retry(t: Transfer) {
  if (!t.run || t.cancel) return
  const ctl = new AbortController()
  t.cancel = () => ctl.abort()
  t.status = 'Active'
  t.step = t.error = ''
  t.frac = undefined
  t.item = undefined
  try {
    await t.run(t, ctl.signal)
    t.run = undefined // release files and path lists as soon as they are no longer needed
    t.status = 'Completed'
    t.frac = 1
  } catch (e) {
    if (ctl.signal.aborted || (e instanceof Error && e.name === 'AbortError')) t.status = 'Cancelled'
    else {
      t.status = 'Failed'
      t.error = e instanceof Error ? e.message : String(e)
      fail(e)
    }
  } finally {
    t.cancel = undefined
    // Bound history, including the local File handles needed to retry failed or cancelled uploads.
    let settled = 0
    for (let i = 0; i < items.length; i++) {
      if (items[i].status !== 'Active' && ++settled > 40) items.splice(i--, 1)
    }
  }
}

function remote(id: number, root: boolean) {
  const host = ui.hosts.find((h) => h.id === id)
  const name = hostName(id) + (root ? ' (root)' : '')
  return {
    name,
    base: `/api/hosts/${id}/${root ? 'rootfs' : 'fs'}`,
    check() {
      const now = ui.hosts.find((h) => h.id === id)
      if (!host || !now || host.hostname !== now.hostname || host.port !== now.port || host.username !== now.username || host.jumpHostId !== now.jumpHostId)
        throw new Error(`Connection for ${name} changed. Start a new transfer.`)
    },
  }
}

export function uploadFiles(pane: string, id: number, root: boolean, dir: string, files: UploadItem[] | ((signal: AbortSignal) => Promise<UploadItem[]>), names?: string[], terminal = false) {
  if (Array.isArray(files) && !files.length) return
  const to = remote(id, root)
  start({ pane, hosts: [id], kind: 'Upload', label: 'Files', source: 'This device', destination: `${to.name}: ${dir || 'home'}` }, async (t, signal) => {
    if (typeof files === 'function') {
      t.step = 'Reading files…'
      files = await files(signal)
    }
    if (!files.length) throw new Error('No readable files in this drop')
    t.label = uploadLabel(files)
    to.check()
    t.step = 'Checking destination…'
    let existing = names
    names = undefined // never reuse a listing on retry
    if (!existing) {
      const listing = await api<{ path: string; entries: { name: string }[] }>('GET', `${to.base}?path=${encodeURIComponent(dir)}`, undefined, undefined, signal)
      dir = listing.path
      existing = listing.entries.map((e) => e.name)
      t.destination = `${to.name}: ${dir}`
    }
    try {
      t.step = `Uploading ${t.label}`
      await uploadInto(to.base, dir, files, (f) => { t.frac = f }, signal, existing)
      if (terminal) toast(`Uploaded ${t.label} to ${dir}`)
      t.step = ''
    } finally {
      touched(id, [dir])
    }
  })
}

function selection(paths: string[]) {
  const single = paths.length === 1
  return { label: single ? paths[0].split('/').pop()! : `${paths.length} items`, path: single ? paths[0] : dirOf(paths[0]) }
}

export function pasteFiles(pane: string, from: number, fromRoot: boolean, paths: string[], move: boolean, to: number, toRoot: boolean, dir: string) {
  if (!paths.length) return
  const src = remote(from, fromRoot)
  const dst = remote(to, toRoot)
  const { label, path } = selection(paths)
  const count = paths.length
  const cut = move && paths === clip.paths ? paths : null
  let pending = [...paths]
  let target = ''
  let retry = false
  start({ pane, hosts: [from, to], kind: move ? 'Move' : 'Copy', label, source: `${src.name}: ${path}`, destination: `${dst.name}: ${dir}` }, async (t, signal) => {
    src.check()
    dst.check()
    let done = 0
    const url = `${dst.base}/paste?path=${encodeURIComponent(dir)}`
    try {
      await api('POST', url, { from, fromRoot, paths: pending, move, retry, target }, (step) => {
        if (step === 'done') {
          done++
          target = ''
          t.item = undefined
          t.frac = (count - pending.length + done) / count
        } else if (step.startsWith('bytes ')) {
          const [, sent, size, name] = /^bytes (\d+) (\d+) (.*)$/s.exec(step)!
          const completed = count - pending.length + done
          // A nested file has no bearing on how much of its folder is left.
          if (name.includes('/')) t.item = `Item ${completed + 1} of ${count}`
          else t.frac = (completed + (+size ? Math.min(1, +sent / +size) : 0)) / count
          t.step = `${fmtBytes(+sent)} of ${fmtBytes(+size)} · ${name}`
        } else if (step.startsWith('target:')) {
          target = step.slice(7)
          if (count === 1) t.destination = `${dst.name}: ${dir.replace(/\/$/, '')}/${target}`
        } else t.step = step
      }, signal)
      t.step = ''
    } catch (e) {
      // A lost response may hide a successful rename. Reuse the last target, never make another copy.
      retry = !!target || !(e instanceof ApiError)
      if (done < pending.length) throw e
    } finally {
      if (cut && cut === clip.paths) cut.splice(0, done)
      const dirs = move && [...new Set(pending.map(dirOf))]
      if (done) pending.splice(0, done)
      touched(to, [dir])
      if (dirs) {
        await tick() // let destination panes observe the change before publishing the source folders
        touched(from, dirs)
      }
    }
  })
}

export function downloadFiles(pane: string, id: number, root: boolean, paths: string[], zip: boolean) {
  const src = remote(id, root)
  const { label, path } = selection(paths)
  const url = `${src.base}/download?${paths.map((p) => `path=${encodeURIComponent(p)}`).join('&')}`
  start({ pane, hosts: [id], kind: 'Download', label: label + (zip ? ' (zip)' : ''), source: `${src.name}: ${path}`, destination: 'Browser downloads' }, async (t, signal) => {
    src.check()
    t.step = 'Preparing download…'
    const result = await api<{ cancelled: boolean } | null>('GET', url + '&watch=1', undefined, (step) => {
      signal.throwIfAborted()
      if (step.startsWith('download ')) {
        // The browser writes the attachment to disk. Only the small progress stream passes through JS.
        const a = document.createElement('a')
        a.href = `${url}&ticket=${encodeURIComponent(step.slice(9))}`
        a.download = ''
        a.click()
        t.step = 'Waiting for browser…'
      } else if (step.startsWith('bytes ')) {
        const [, sent, total] = step.split(' ').map(Number)
        t.frac = total ? sent / total : undefined
        t.step = total ? `${fmtBytes(sent)} of ${fmtBytes(total)}` : fmtBytes(sent)
      } else t.step = step
    }, signal)
    if (result?.cancelled) throw new DOMException('Download cancelled', 'AbortError')
  })
}
