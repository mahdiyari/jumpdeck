import { prefs } from '../state.svelte'

// Store physical key codes so Shift, Option and non-Latin layouts don't change the binding.
const panes = {
  palette: ['Command palette', 'Alt+Shift+KeyP'],
  newSpace: ['New workspace', 'Alt+Shift+KeyN'],
  switchTo: ['Switch to workspace 1…9', 'Alt+Digit'],
  prevSpace: ['Previous workspace', 'Alt+Shift+BracketLeft'],
  nextSpace: ['Next workspace', 'Alt+Shift+BracketRight'],
  splitRight: ['Split right', 'Alt+Shift+Equal'],
  splitDown: ['Split down', 'Alt+Shift+Minus'],
  focusLeft: ['Focus left', 'Alt+Shift+ArrowLeft'],
  focusRight: ['Focus right', 'Alt+Shift+ArrowRight'],
  focusUp: ['Focus above', 'Alt+Shift+ArrowUp'],
  focusDown: ['Focus below', 'Alt+Shift+ArrowDown'],
  zoom: ['Toggle pane zoom', 'Alt+Shift+KeyZ'],
  arrange: ['Arrange panes', 'Alt+Shift+KeyR'],
  breakOut: ['Move pane to a new workspace', 'Alt+Shift+KeyX'],
  moveTo: ['Move pane to workspace 1…9', 'Alt+Shift+Digit'],
  sync: ['Broadcast input', 'Alt+Shift+KeyS'],
  detach: ['Detach terminal', 'Alt+Shift+KeyD'],
  reopen: ['Reopen detached terminal', 'Alt+Shift+KeyT'],
}
const terminal = {
  copy: ['Copy selection', 'Ctrl+Shift+KeyC'],
  paste: ['Paste', 'Ctrl+Shift+KeyV'],
  sendCtrlW: ['Send Ctrl+W', 'Ctrl+Alt+KeyW'],
  copyMode: ['Keyboard copy mode', 'Alt+Shift+KeyM'],
  find: ['Search terminals', 'Ctrl+Shift+KeyF'],
  history: ['History and snippets', 'Alt+Shift+KeyH'],
  prevPrompt: ['Previous prompt', 'Ctrl+Shift+ArrowUp'],
  nextPrompt: ['Next prompt', 'Ctrl+Shift+ArrowDown'],
  prevFailed: ['Previous failed command', 'Alt+Shift+PageUp'],
  nextFailed: ['Next failed command', 'Alt+Shift+PageDown'],
  fontUp: ['Increase pane font size', 'Ctrl+Equal'],
  fontDown: ['Decrease pane font size', 'Ctrl+Minus'],
  fontReset: ['Reset pane font size', 'Ctrl+Digit0'],
}
export const actions = { ...panes, ...terminal }
export type Action = keyof typeof actions
export const shortcutGroups = [
  { title: 'Workspaces and panes', keys: Object.keys(panes) as Action[] },
  { title: 'Terminal', keys: Object.keys(terminal) as Action[] },
]

// Leave the browser's inspector, find and page zoom alone. Keep native clipboard paste.
const browser: Partial<Record<Action, string>> = {
  copy: 'Alt+Shift+KeyC',
  find: 'Alt+Shift+KeyF',
  fontUp: 'Alt+Shift+Period',
  fontDown: 'Alt+Shift+Comma',
  fontReset: 'Alt+Shift+Digit0',
}

function binding(action: Action) {
  const scheme = prefs.shortcutScheme
  return prefs.shortcuts[scheme][action] ?? (scheme === 'browser' && browser[action] || actions[action][1])
}

const symbols: Record<string, string> = {
  Equal: '=', Minus: '-', BracketLeft: '[', BracketRight: ']', Comma: ',', Period: '.', Slash: '/', Backslash: '\\',
  Semicolon: ';', Quote: "'", Backquote: '`', ArrowLeft: '←', ArrowRight: '→', ArrowUp: '↑', ArrowDown: '↓',
}
export function hint(action: Action, digit?: number): string {
  return binding(action).replace(/\w+$/, (key) => key === 'Digit' ? String(digit ?? '1…9') : symbols[key] ?? key.replace(/^(Key|Digit)/, ''))
}

const numbered = /Digit[1-9]$/
function match(key: string, except?: Action) {
  const range = key.replace(numbered, 'Digit')
  for (const group of shortcutGroups) {
    for (const action of group.keys) {
      if (action === except) continue
      const bound = binding(action)
      if (bound === key || bound === range || (key.endsWith('Digit') && bound.replace(numbered, 'Digit') === key)) return action
    }
  }
}

function chord(e: KeyboardEvent) {
  if (!e.ctrlKey && !e.altKey && !e.metaKey && !(e.shiftKey && e.code === 'Insert')) return ''
  if (!e.code || e.isComposing || e.keyCode === 229 || e.key === 'Dead') return ''
  // Firefox on macOS reports Option as AltGraph; don't drop Option+Shift shortcuts there.
  if (e.ctrlKey && e.altKey && e.getModifierState('AltGraph')) return ''
  return (e.ctrlKey ? 'Ctrl+' : '') + (e.altKey ? 'Alt+' : '') + (e.shiftKey ? 'Shift+' : '') + (e.metaKey ? 'Meta+' : '') + e.code
}

export function shortcut(e: KeyboardEvent): Action | undefined {
  const key = chord(e)
  if (!key || (e.target instanceof Element && e.target.closest('dialog'))) return
  const action = match(key)
  if (action) return action
  // Preserve Ctrl++ and keypad zoom unless the user chose different bindings.
  if (e.ctrlKey && !e.metaKey && !e.altKey && prefs.shortcutScheme === 'classic') {
    const zoom = e.key === '+' || e.key === '=' ? 'fontUp' : e.key === '-' ? 'fontDown' : e.key === '0' ? 'fontReset' : undefined
    if (zoom && prefs.shortcuts.classic[zoom] === undefined) return zoom
  }
}

// A blank override disables a shortcut. Numbered commands always own the whole 1…9 range.
export function rebind(action: Action, e: KeyboardEvent): string {
  let key = chord(e)
  if (e.key === 'Backspace' || e.key === 'Delete') key = ''
  else {
    if (!key) return 'Include Ctrl, Alt or Meta.'
    if (action === 'moveTo' || action === 'switchTo') {
      if (!numbered.test(key)) return 'Use a number key from 1 to 9.'
      key = key.slice(0, -1)
    }
    const conflict = match(key, action)
    if (conflict) return `Already used by “${actions[conflict][0]}”.`
  }
  prefs.shortcuts[prefs.shortcutScheme][action] = key
  return ''
}
