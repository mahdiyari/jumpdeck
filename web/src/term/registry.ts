import type { Terminal } from '@xterm/xterm'

export type FindOptions = { query: string; regex: boolean; exact: boolean; word: boolean }

export const terms = new Map<string, {
  term: Terminal
  ready: () => boolean
  send: (bytes: Uint8Array<ArrayBuffer>) => void
  paste: (text: string) => void
  actions: () => void
  lastRange: () => { start: number; end: number } | undefined
  find: (options?: FindOptions) => void
  history: () => void
  restart: () => void
}>()
