// Run even user-supplied expressions off the UI thread. The owner can terminate a stuck match.
export type Line = { text: string; start: number; cells?: Uint32Array }
export type Batch = { lines: Line[]; pattern: RegExp; summary: boolean }
export type Hits = { positions: Uint32Array; count: number; preview: string }

self.onmessage = ({ data: { lines, pattern, summary } }: MessageEvent<Batch>) => {
  const pairs: number[] = []
  let latest = ''
  let from = 0
  let count = 0
  for (const { text, start, cells } of lines) {
    for (const m of text.matchAll(pattern)) {
      if (!m[0]) continue
      count++
      if (summary) {
        latest = text
        from = Math.max(0, m.index - 36)
      } else {
        let end = m.index + m[0].length
        if (cells) {
          // A match inside a combined character still highlights the entire cell.
          while (end < text.length && cells[end] === cells[end - 1]) end++
          pairs.push(cells[m.index], cells[end])
        } else pairs.push(start + m.index, start + end)
      }
    }
  }
  const preview = (from ? '…' : '') + latest.slice(from, from + 120)
  const positions = Uint32Array.from(pairs)
  self.postMessage({ positions, count, preview } satisfies Hits, { transfer: [positions.buffer] })
}
