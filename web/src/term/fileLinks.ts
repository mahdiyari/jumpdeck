import type { ILink, ILinkProvider, Terminal } from '@xterm/xterm'

// The remote file API resolves relative paths against home. Use the command's directory, not today's prompt.
export function resolve(path: string, cwd?: string) {
  const home = path.startsWith('~/')
  const absolute = !home && (path.startsWith('/') || cwd?.startsWith('/'))
  const full = home ? path.slice(2) : absolute && !path.startsWith('/') ? `${cwd}/${path}` : path
  const parts: string[] = []
  for (const part of full.split('/')) {
    if (part === '..') {
      if (parts.length && parts.at(-1) !== '..') parts.pop()
      else if (!absolute) parts.push(part)
    } else if (part && part !== '.') parts.push(part)
  }
  return (absolute ? '/' : '') + parts.join('/') || '.'
}

export function* fileReferences(value: string) {
  const location = /(?:^|[\s'"`(\[<])(([^\s:'"`<>()[\],;]+):(\d{1,9})(?::(\d{1,9}))?)(?![\w/])/gu
  for (const match of value.matchAll(location)) {
    const [, text, file, line, col] = match
    if (/^[\d.]+$/.test(file)) continue
    yield { index: match.index + match[0].length - text.length, text, file, line: +line, column: Number(col) || 1 }
  }
}

export function fileLinks(
  term: Terminal,
  cwd: (y: number) => string | undefined,
  openFile: (e: MouseEvent, path: string, line: number, column: number) => void,
  hover: Pick<ILink, 'hover' | 'leave'>,
) {
  return {
    provideLinks(y, callback) {
      const b = term.buffer.active
      if (b.type !== 'normal' || term.modes.mouseTrackingMode !== 'none') return callback(undefined)

      // Include wrapped paths, but never walk an unbounded single line (e.g. minified JS).
      let first = y - 1
      const span = Math.ceil(4096 / term.cols)
      while (first > 0 && y - first <= span && b.getLine(first)?.isWrapped) first--
      const rows: string[] = []
      for (let i = first; i < y + span; i++) {
        const row = b.getLine(i)
        if (!row || (i !== first && !row.isWrapped)) break
        rows.push(row.translateToString(true))
      }

      // String offsets count UTF-16 units; xterm link coordinates count cells, starting at one.
      function position(offset: number) {
        let i = 0
        while (offset >= rows[i].length) offset -= rows[i++].length
        const row = b.getLine(first + i)!
        const cell = b.getNullCell()
        let x = 0
        while (offset > 0 && row.getCell(x, cell)) {
          offset -= cell.getChars().length || 1
          x += cell.getWidth() || 1
        }
        return { x: x + 1, y: first + i + 1 }
      }

      const links: ILink[] = []
      for (const { index, text, file, line, column } of fileReferences(rows.join(''))) {
        const start = position(index)
        const end = position(index + text.length - 1)
        if (y < start.y || y > end.y) continue
        const path = resolve(file, cwd(start.y - 1))
        links.push({
          text,
          range: { start, end },
          ...hover,
          activate: (e) => {
            if (!term.hasSelection() && term.buffer.active.type === 'normal' && term.modes.mouseTrackingMode === 'none') openFile(e, path, line, column)
          },
        })
      }
      callback(links)
    },
  } satisfies ILinkProvider
}
