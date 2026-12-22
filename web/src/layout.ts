// Tiling layout: a tree of splits whose leaves each show one tab (by key). Pure functions over immutable trees.

export type Leaf = { tab: string }
export type Split = { dir: 'row' | 'col'; sizes: number[]; kids: Node[] } // row = side by side; sizes are fractions summing to 1
export type Node = Leaf | Split
export type Rect = { x: number; y: number; w: number; h: number } // fractions of the whole area
export type Divider = Rect & { path: number[]; i: number; dir: Split['dir']; extent: Rect }
export type Dir = 'left' | 'right' | 'up' | 'down'

const MIN = 0.06 // smallest share of a split a pane can be dragged to

export const isLeaf = (n: Node): n is Leaf => 'tab' in n

export const leaves = (n: Node | null): string[] => (!n ? [] : isLeaf(n) ? [n.tab] : n.kids.flatMap(leaves))

const make = (dir: Split['dir'], kids: Node[], sizes: number[]): Node => {
  if (kids.length === 1) return kids[0]
  const sum = sizes.reduce((a, b) => a + b, 0)
  return { dir, kids, sizes: sizes.map((s) => s / sum) }
}

// Puts `node` (a pane or a whole layout) next to the leaf showing `at`, after it or `before` it. A split in the
// parent's direction joins the parent instead of nesting.
export function split(n: Node, at: string, node: Node, dir: Split['dir'], before = false): Node {
  if (isLeaf(n)) return n.tab === at ? { dir, kids: before ? [node, n] : [n, node], sizes: [0.5, 0.5] } : n
  const i = n.kids.findIndex((k) => isLeaf(k) && k.tab === at)
  if (i >= 0 && n.dir === dir) {
    const j = before ? i : i + 1
    const kids = [...n.kids.slice(0, j), node, ...n.kids.slice(j)]
    const sizes = [...n.sizes.slice(0, i), n.sizes[i] / 2, n.sizes[i] / 2, ...n.sizes.slice(i + 1)]
    return { dir, kids, sizes }
  }
  return { ...n, kids: n.kids.map((k) => split(k, at, node, dir, before)) }
}

// Drops the leaf showing `tab`; its share goes to the remaining siblings and one-child splits collapse.
export function remove(n: Node, tab: string): Node | null {
  if (isLeaf(n)) return n.tab === tab ? null : n
  const kept = n.kids.map((k, i) => [remove(k, tab), n.sizes[i]] as const).filter(([k]) => k)
  if (!kept.length) return null
  return make(n.dir, kept.map(([k]) => k!), kept.map(([, s]) => s))
}

// Puts `node` in place of the leaf showing `at`.
export const replace = (n: Node, at: string, node: Node): Node =>
  isLeaf(n) ? (n.tab === at ? node : n) : { ...n, kids: n.kids.map((k) => replace(k, at, node)) }

export const swap = (n: Node, a: string, b: string): Node =>
  isLeaf(n) ? (n.tab === a ? { tab: b } : n.tab === b ? { tab: a } : n) : { ...n, kids: n.kids.map((k) => swap(k, a, b)) }

// Layout presets, as tmux's select-layout. main: the first tab large on the left, the rest stacked on the right.
export const presets = ['grid', 'main', 'row', 'col'] as const
export type Preset = (typeof presets)[number]
export const presetNames: Record<Preset, string> = { grid: 'Grid', main: 'Main and stack', row: 'Side by side', col: 'Stacked' }

export function arrange(tabs: string[], p: Preset): Node {
  const even = (dir: Split['dir'], kids: Node[]) => make(dir, kids, kids.map(() => 1))
  const leaf = (tab: string): Node => ({ tab })
  if (p === 'row' || p === 'col') return even(p, tabs.map(leaf))
  if (p === 'main') return tabs.length < 2 ? leaf(tabs[0]) : make('row', [leaf(tabs[0]), even('col', tabs.slice(1).map(leaf))], [0.6, 0.4])
  const cols = Math.ceil(Math.sqrt(tabs.length))
  const rows: Node[] = []
  for (let i = 0; i < tabs.length; i += cols) rows.push(even('row', tabs.slice(i, i + cols).map(leaf)))
  return even('col', rows)
}

// Keeps only leaves whose tab is in `keep` (e.g. after loading a saved layout).
export function prune(n: Node | null, keep: Set<string>): Node | null {
  for (const t of leaves(n)) if (!keep.has(t)) n = n && remove(n, t)
  return n
}

export function rects(n: Node | null) {
  const out: { leaves: (Rect & { tab: string })[]; dividers: Divider[] } = { leaves: [], dividers: [] }
  const walk = (n: Node, r: Rect, path: number[]) => {
    if (isLeaf(n)) return void out.leaves.push({ tab: n.tab, ...r })
    let off = 0
    n.kids.forEach((k, i) => {
      const s = n.sizes[i]
      const kr = n.dir === 'row' ? { ...r, x: r.x + off * r.w, w: s * r.w } : { ...r, y: r.y + off * r.h, h: s * r.h }
      off += s
      if (i < n.kids.length - 1) {
        const d = n.dir === 'row' ? { x: r.x + off * r.w, y: r.y, w: 0, h: r.h } : { x: r.x, y: r.y + off * r.h, w: r.w, h: 0 }
        out.dividers.push({ ...d, path, i, dir: n.dir, extent: r })
      }
      walk(k, kr, [...path, i])
    })
  }
  if (n) walk(n, { x: 0, y: 0, w: 1, h: 1 }, [])
  return out
}

function update(n: Node, path: number[], fn: (s: Split) => Split): Node {
  if (!path.length) return fn(n as Split)
  const s = n as Split
  return { ...s, kids: s.kids.map((k, i) => (i === path[0] ? update(k, path.slice(1), fn) : k)) }
}

// Moves the boundary after kid `i` of the split at `path` by `delta` (fraction of that split's extent).
export function resize(n: Node, path: number[], i: number, delta: number): Node {
  return update(n, path, (s) => {
    const a = s.sizes[i]
    const b = s.sizes[i + 1]
    // A pane already under MIN (many splits) can grow but not shrink; it must not jump.
    const d = Math.max(Math.min(0, MIN - a), Math.min(Math.max(0, b - MIN), delta))
    const sizes = [...s.sizes]
    sizes[i] = a + d
    sizes[i + 1] = b - d
    return { ...s, sizes }
  })
}

export const equalize = (n: Node, path: number[]): Node =>
  update(n, path, (s) => ({ ...s, sizes: s.kids.map(() => 1 / s.kids.length) }))

export const equalizeAll = (n: Node): Node =>
  isLeaf(n) ? n : { ...n, sizes: n.kids.map(() => 1 / n.kids.length), kids: n.kids.map(equalizeAll) }

// Moves a border of the pane showing `tab` toward `dir` by `step` (fraction of the whole area), as tmux's resize-pane:
// the right (bottom) border if it has one, else the left (top) one.
export function nudge(n: Node, tab: string, dir: Dir, step = 0.03): Node {
  const { leaves, dividers } = rects(n)
  const a = leaves.find((l) => l.tab === tab)
  if (!a) return n
  const horiz = dir === 'left' || dir === 'right'
  const on = (d: Divider, edge: number) =>
    horiz
      ? d.dir === 'row' && Math.abs(d.x - edge) < 1e-6 && Math.min(d.y + d.h, a.y + a.h) - Math.max(d.y, a.y) > 1e-6
      : d.dir === 'col' && Math.abs(d.y - edge) < 1e-6 && Math.min(d.x + d.w, a.x + a.w) - Math.max(d.x, a.x) > 1e-6
  const d = dividers.find((d) => on(d, horiz ? a.x + a.w : a.y + a.h)) ?? dividers.find((d) => on(d, horiz ? a.x : a.y))
  if (!d) return n
  const sign = dir === 'right' || dir === 'down' ? 1 : -1
  return resize(n, d.path, d.i, (sign * step) / (horiz ? d.extent.w : d.extent.h))
}

// The pane next to `from` in direction `dir`: touching that edge, with the most overlap, nearest the center on ties.
export function neighbor(n: Node | null, from: string, dir: Dir): string | undefined {
  const all = rects(n).leaves
  const a = all.find((r) => r.tab === from)
  if (!a) return
  const eps = 1e-6
  const touches = (b: Rect) =>
    dir === 'left' ? Math.abs(b.x + b.w - a.x) < eps
    : dir === 'right' ? Math.abs(a.x + a.w - b.x) < eps
    : dir === 'up' ? Math.abs(b.y + b.h - a.y) < eps
    : Math.abs(a.y + a.h - b.y) < eps
  const horiz = dir === 'left' || dir === 'right'
  const overlap = (b: Rect) =>
    horiz ? Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y) : Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x)
  return all.filter((b) => b.tab !== from && touches(b) && overlap(b) > eps).sort((p, q) => overlap(q) - overlap(p))[0]?.tab
}
