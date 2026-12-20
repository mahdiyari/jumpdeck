// Touch-first: a coarse pointer, or no hovering pointer at all (Firefox on Android can report its touchscreen as fine).
const coarse = matchMedia('(pointer: coarse), (hover: none) and (any-hover: none)')
const standalone = matchMedia('(display-mode: standalone)')
const reduced = matchMedia('(prefers-reduced-motion: reduce)')

// mobile: the single-pane shell (narrow window or touch-first device).
// handheld: a touch-first device (phone, tablet without trackpad): soft keyboard, view-only restore,
// navigation kept local. A narrow desktop window or a touchscreen laptop with a mouse is not handheld.
export const viewport = $state({
  width: innerWidth, height: innerHeight, left: 0, top: 0, occluded: 0,
  reducedMotion: reduced.matches,
  compact: false, mobile: false, handheld: coarse.matches, touchUI: coarse.matches, input: coarse.matches ? 'touch' : 'mouse', standalone: false,
})

// Back on a handheld device. Places the app moves between (visit) are history entries; Back returns to the one before
// (onPlace). Open surfaces (sheets, the selection, the key panel) close first: they share one extra history entry
// above the place, taken off again with history.back() once the last one closes. Not close requests alone
// (CloseWatcher, a modal dialog's own): Firefox on Android sometimes skips them and steps back a place instead. A
// dialog keeps its own too: when Back closes it that way, its cleanup takes the entry off.
const layers = new Set<() => void>()
let entry = false // the open surfaces' history entry is there
let popping = false // our own history.back() taking it off is on its way
let closing = false // Back is closing a surface: it took the entry already
let pending: { place: object; replace: boolean } | undefined // a move made while surfaces were open
let onPlace: (place: unknown) => void = () => {}

function addEntry() {
  if (!layers.size || entry || popping) return
  history.pushState(history.state, '')
  entry = true
}

// Surfaces opened or closed with no history.back() on its way: an entry for what is open, else the move made meanwhile.
function settle() {
  if (layers.size) return addEntry()
  const p = pending
  pending = undefined
  if (p) visit(p.place, p.replace)
}

addEventListener('popstate', (e) => {
  if (popping) {
    popping = false
    entry = false
    return settle()
  }
  if (layers.size) {
    entry = false
    closing = true
    try {
      ;[...layers].at(-1)!()
    } finally {
      closing = false
    }
    return settle() // still open (or closes later): it gets its entry back
  }
  onPlace(e.state)
})

export function trackPlaces(restore: (place: unknown) => void) {
  onPlace = restore
}

// Records the place the app shows now: a new history entry, or the current one replaced.
export function visit(place: object, replace: boolean) {
  if (popping || layers.size) {
    pending = { place, replace: replace && (pending?.replace ?? true) }
    return
  }
  pending = undefined
  if (JSON.stringify(history.state) === JSON.stringify(place)) return
  if (replace) history.replaceState(place, '')
  else history.pushState(place, '')
}

export function watchBack(close: () => void) {
  if (!viewport.handheld) return
  layers.add(close)
  // Firefox's Back skips an entry the user never touched while it was current. A surface opened mid-touch (long press)
  // adds its entry once the finger lifts, so that touch counts for the place below instead.
  if (navigator.userActivation?.isActive === false) addEventListener('pointerup', addEntry, { once: true, capture: true })
  else addEntry()
  return () => {
    if (!layers.delete(close) || layers.size || popping || closing) return
    if (!entry) return settle()
    popping = true
    history.back()
  }
}

// Resume with fresh data, not the remainder of a background timer.
export function poll(refresh: () => void, ms: number) {
  let timer: number | undefined
  function update() {
    clearInterval(timer)
    if (document.hidden) return
    refresh()
    timer = window.setInterval(refresh, ms)
  }
  update()
  document.addEventListener('visibilitychange', update)
  return () => {
    clearInterval(timer)
    document.removeEventListener('visibilitychange', update)
  }
}

export function trackViewport() {
  const root = document.documentElement
  const visual = window.visualViewport
  let frame = 0
  let tallest = 0, tallWidth = 0

  function controls() {
    viewport.touchUI = coarse.matches || viewport.input === 'touch'
    root.toggleAttribute('data-touch-ui', viewport.touchUI)
  }
  function pointer(e: PointerEvent) {
    if (e.pointerType && e.pointerType !== viewport.input) {
      viewport.input = e.pointerType
      controls()
    }
  }
  function keyboard(e: KeyboardEvent) {
    // Soft keyboards also emit keydown; don't remove the accessory keys while typing.
    if (e.code && e.code !== 'Unidentified' && !e.isComposing && viewport.input !== 'keyboard') {
      viewport.input = 'keyboard'
      controls()
    }
  }

  function measure() {
    frame = 0
    // Pinch zoom (or a page restored zoomed) pans over the layout viewport: size the app by that, not by the zoomed
    // part, and keep measuring so rotation and the keyboard still resize it.
    const zoomed = !visual || Math.abs(visual.scale - 1) > 0.01
    const width = zoomed ? innerWidth : visual.width
    const height = zoomed ? innerHeight : visual.height
    const resized = width !== viewport.width || height !== viewport.height
    viewport.width = width
    viewport.height = height
    viewport.left = zoomed ? 0 : visual.offsetLeft
    viewport.top = zoomed ? 0 : visual.offsetTop
    // Safari overlays the keyboard (innerHeight stays); Chromium resizes the layout (innerHeight shrinks, and an
    // installed app keeps reporting the bottom inset). Compare with the tallest height at this width; a smaller
    // shrink is browser toolbars, not a keyboard.
    if (width !== tallWidth) tallWidth = width, tallest = 0
    tallest = Math.max(tallest, innerHeight)
    viewport.occluded = tallest - height > 150 ? tallest - height : Math.max(0, innerHeight - height)
    viewport.handheld = coarse.matches
    viewport.reducedMotion = reduced.matches
    viewport.standalone = standalone.matches || ('standalone' in navigator && navigator.standalone === true)
    // Width stays stable as the keyboard opens. A phone (screen's short side under 600 px, Android's tablet line)
    // stays compact in either orientation, even when landscape is wider than 1000 px.
    viewport.compact = width <= 700 || (coarse.matches && (width < 1000 || Math.min(screen.width, screen.height) < 600))
    viewport.mobile = viewport.compact || viewport.handheld
    root.toggleAttribute('data-compact', viewport.compact)
    root.toggleAttribute('data-touch', viewport.handheld)
    // A phone in landscape with the keyboard open leaves ~70 px: give it all to the content.
    root.toggleAttribute('data-cramped', viewport.handheld && height < 200)
    controls()
    root.style.setProperty('--view-x', `${viewport.left}px`)
    root.style.setProperty('--view-y', `${viewport.top}px`)
    root.style.setProperty('--view-w', `${width}px`)
    root.style.setProperty('--view-h', `${height}px`)
    root.style.setProperty('--occluded', `${viewport.occluded}px`)
    // Firefox reports the gesture bar's inset even though its page ends above the bar: subtract the space below it.
    const below = 'mozInnerScreenY' in window && typeof window.mozInnerScreenY === 'number' ? Math.max(0, screen.height - window.mozInnerScreenY - innerHeight) : 0
    root.style.setProperty('--below', `${below}px`)

    const field = document.activeElement
    if (resized && viewport.handheld && field?.matches('input, select, textarea:not(.xterm-helper-textarea)')) {
      field.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    }
  }
  function schedule() {
    frame ||= requestAnimationFrame(measure)
  }

  const events = new AbortController()
  const options = { signal: events.signal, capture: true }
  window.addEventListener('pointerdown', pointer, options)
  window.addEventListener('keydown', keyboard, options)
  window.addEventListener('resize', schedule, options)
  visual?.addEventListener('resize', schedule, options)
  visual?.addEventListener('scroll', schedule, options)
  for (const query of [coarse, standalone, reduced]) query.addEventListener('change', schedule, options)
  measure()
  return () => {
    events.abort()
    cancelAnimationFrame(frame)
  }
}
