import type { Terminal } from '@xterm/xterm'
import type { FindOptions } from './registry'
import type { Batch, Hits, Line } from './find.worker'

export type Range = { start: number; end: number }
type Target = { key: string; term: Terminal }
type Block = { first: number; positions: Uint32Array }
export type Result = { key: string; count: number; preview: string; blocks: Block[]; shift: () => number; dispose: () => void }

export function pattern({ query, regex, exact, word }: FindOptions) {
  const source = regex ? query : query.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const boundary = '[\\p{L}\\p{M}\\p{N}_]'
  return new RegExp(word ? `(?<!${boundary})(?:${source})(?!${boundary})` : source, exact ? 'gu' : 'giu')
}

// The worker needs logical lines, but the terminal draws physical cells. ASCII maps 1:1;
// only build a UTF-16 offset table when the line can contain wide or combined characters.
function batch(term: Terminal, start: number, end: number, shift: number, summary: boolean) {
  const b = term.buffer.active
  const cols = term.cols
  const cell = b.getNullCell()
  const lines: Line[] = []
  const transfer: ArrayBuffer[] = []
  let y = start
  while (y <= end && y < start + 512) {
    const first = y
    let text = ''
    let next = b.getLine(y)
    do {
      const line = next!
      next = ++y <= end ? b.getLine(y) : undefined
      let width = cols
      // A wide glyph that didn't fit left an empty cell before the wrap.
      if (next?.isWrapped && next.getCell(0, cell)?.getWidth() === 2 && line.getCell(cols - 1, cell)?.getCode() === 0 && cell.getWidth() === 1) width--
      text += line.translateToString(!next?.isWrapped, 0, width)
    } while (next?.isWrapped)
    if (!text) continue
    const line: Line = { text, start: (first + shift) * cols }
    if (!summary && /[^\x00-\x7f]/.test(text)) {
      const cells = new Uint32Array(text.length + 1)
      let i = 0
      for (let row = first; row < y; row++) {
        const physical = b.getLine(row)!
        const base = (row + shift) * cols
        let x = 0
        while (x < cols && i < text.length) {
          physical.getCell(x, cell)
          if (x === cols - 1 && row + 1 < y && !cell.getCode() && b.getLine(row + 1)!.getCell(0)?.getWidth() === 2) break
          const n = cell.getChars().length || 1
          for (let j = 0; j < n; j++) cells[i++] = base + x
          x += cell.getWidth() || 1
        }
        cells[i] = base + x
      }
      line.cells = cells
      transfer.push(cells.buffer)
    }
    lines.push(line)
  }
  return { lines, y, transfer }
}

// One batch in flight at a time bounds main-thread work and lets input, output and cancellation interleave.
export function scan(targets: Target[], pattern: RegExp, summary: boolean, range: Range | undefined, done: (results: Result[], error?: string) => void) {
  const worker = new Worker(new URL('./find.worker.ts', import.meta.url), { type: 'module' })
  const results: Result[] = []
  let timer: number
  let i = 0
  function stop() {
    clearTimeout(timer)
    worker.terminate()
    for (const r of results) r.dispose()
  }
  function fail(message: string) {
    stop()
    done([], message)
  }
  worker.onerror = () => fail('Search worker failed')
  function next() {
    const target = targets[i++]
    if (!target) {
      worker.terminate()
      done(results.filter((r) => r.count))
      return
    }
    const { key, term } = target
    const b = term.buffer.active
    const cols = term.cols
    const marker = term.registerMarker()
    const origin = marker.line
    const shift = () => origin - marker.line
    const result: Result = { key, count: 0, preview: '', blocks: [], shift, dispose: () => marker.dispose() }
    results.push(result)
    let y = range?.start ?? 0
    const end = range?.end ?? b.length - 1
    function send() {
      const trimmed = shift()
      const invalid = marker.isDisposed || cols !== term.cols || b.type !== term.buffer.active.type
      if (invalid || y > end || y - trimmed >= b.length) {
        if (invalid) result.count = 0
        if (summary || !result.count) marker.dispose()
        next()
        return
      }
      const chunk = batch(term, Math.max(0, y - trimmed), Math.min(b.length - 1, end - trimmed), trimmed, summary)
      y = chunk.y + trimmed
      timer = window.setTimeout(() => fail('Search took too long. Simplify the expression.'), 1500)
      worker.postMessage({ lines: chunk.lines, pattern, summary } satisfies Batch, chunk.transfer)
    }
    worker.onmessage = ({ data }: MessageEvent<Hits>) => {
      clearTimeout(timer)
      if (data.positions.length) result.blocks.push({ first: result.count, positions: data.positions })
      if (data.preview) result.preview = data.preview
      result.count += data.count
      send()
    }
    send()
  }
  next()
  return stop
}

export function position(result: Result, index: number, cols: number, end = false) {
  const block = result.blocks.findLast((b) => b.first <= index)!
  return block.positions[2 * (index - block.first) + Number(end)] - result.shift() * cols
}

export function nearest(result: Result, cell: number, cols: number) {
  let lo = 0, hi = result.count
  while (lo < hi) {
    const mid = (lo + hi) >>> 1
    if (position(result, mid, cols) < cell) lo = mid + 1
    else hi = mid
  }
  return Math.min(lo, result.count - 1)
}

// One transparent pixel per visible cell, not a marker and DOM decoration per occurrence.
export function highlight(canvas: HTMLCanvasElement, term: Terminal, result: Result, current: number) {
  const { cols, rows } = term
  const size = rows * cols
  const shift = (term.buffer.active.viewportY + result.shift()) * cols
  const ctx = canvas.getContext('2d')!
  if (canvas.width !== cols || canvas.height !== rows) {
    canvas.width = cols
    canvas.height = rows
  } else ctx.clearRect(0, 0, cols, rows)
  for (const { positions, first } of result.blocks) {
    if (positions[positions.length - 1] <= shift) continue
    if (positions[0] >= shift + size) break
    for (let i = 0; i < positions.length; i += 2) {
      let start = Math.max(0, positions[i] - shift)
      if (start >= size) break
      const end = Math.min(size, positions[i + 1] - shift)
      if (end <= start) continue
      ctx.fillStyle = first + i / 2 === current ? '#f5853fa6' : '#eaba3e66'
      while (start < end) {
        const x = start % cols
        const n = Math.min(cols - x, end - start)
        ctx.fillRect(x, Math.floor(start / cols), n, 1)
        start += n
      }
    }
  }
}
