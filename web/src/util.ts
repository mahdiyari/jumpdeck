// First match wins: Edge and Opera also say Chrome, everything says Safari, iPhones say Mac OS, Android says Linux.
const browsers = { Edg: 'Edge', OPR: 'Opera', SamsungBrowser: 'Samsung Internet', Firefox: 'Firefox', FxiOS: 'Firefox', Chrome: 'Chrome', CriOS: 'Chrome', Safari: 'Safari' }
const systems = { Android: 'Android', iPhone: 'iPhone', iPad: 'iPad', Windows: 'Windows', 'Mac OS': 'macOS', CrOS: 'ChromeOS', Linux: 'Linux' }

export function browserName(ua: string) {
  const find = (names: Record<string, string>) => Object.entries(names).find(([k]) => ua.includes(k))?.[1]
  const os = find(systems)
  return (find(browsers) ?? 'Unknown browser') + (os ? ` on ${os}` : '')
}

export function fmtUptime(sec: number) {
  const d = Math.floor(sec / 86400)
  const h = Math.floor((sec % 86400) / 3600)
  const m = Math.floor((sec % 3600) / 60)
  return d ? `${d}d ${h}h` : h ? `${h}h ${m}m` : `${m}m`
}

export function fmtBytes(n: number): string {
  const u = ['B', 'K', 'M', 'G', 'T', 'P']
  let i = 0
  while (n >= 1024 && i < u.length - 1) (n /= 1024), i++
  return `${i && n < 10 ? n.toFixed(1) : Math.round(n)}${u[i]}`
}

export const uid = () => Date.now().toString(36) + Math.random().toString(36).slice(2)

let audio: AudioContext | undefined
// Two-note chime, synthesized (no audio file). ok=false plays it falling instead of rising.
export function chime(ok = true) {
  audio ??= new AudioContext()
  void audio.resume() // suspended until the page had a user gesture; typing in a terminal counts
  const t = audio.currentTime
  ;(ok ? [660, 880] : [660, 440]).forEach((f, i) => {
    const o = audio!.createOscillator()
    const g = audio!.createGain()
    o.frequency.value = f
    g.gain.setValueAtTime(0, t + i * 0.15)
    g.gain.linearRampToValueAtTime(0.15, t + i * 0.15 + 0.01)
    g.gain.exponentialRampToValueAtTime(0.001, t + i * 0.15 + 0.4)
    o.connect(g).connect(audio!.destination)
    o.start(t + i * 0.15)
    o.stop(t + i * 0.15 + 0.4)
  })
}

// Terminal font stack: the chosen font, then the bundled Nerd Font icons for what it lacks.
export const NERD_SYMBOLS = 'Symbols Nerd Font Mono'
export const fontStack = (family: string) => `${family}, "${NERD_SYMBOLS}"`

export const MANUAL = 'https://github.com/mahdiyari/jumpdeck/blob/master/MANUAL.md'
export const HTTPS_GUIDE = MANUAL + '#https'

// navigator.clipboard only exists in secure contexts (plain http on a LAN IP) and may refuse: fall back to execCommand.
// Resolves whether the text reached the clipboard.
export async function copyText(text: string) {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    const ta = document.createElement('textarea')
    const focused = document.activeElement as HTMLElement | null
    ta.value = text
    // a modal <dialog> makes the rest of the page inert, so the helper must live inside it
    ;(focused?.closest('dialog') ?? document.body).append(ta)
    ta.select()
    const ok = document.execCommand('copy')
    ta.remove()
    focused?.focus({ preventScroll: true })
    return ok
  }
}
