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

// Puts `tab` next to the leaf showing `at`. A split in the parent's direction joins the parent instead of nesting.
export function split(n: Node, at: string, tab: string, dir: Split['dir']): Node {
  if (isLeaf(n)) return n.tab === at ? { dir, kids: [n, { tab }], sizes: [0.5, 0.5] } : n
  const i = n.kids.findIndex((k) => isLeaf(k) && k.tab === at)
  if (i >= 0 && n.dir === dir) {
    const kids = [...n.kids.slice(0, i + 1), { tab }, ...n.kids.slice(i + 1)]
    const sizes = [...n.sizes.slice(0, i), n.sizes[i] / 2, n.sizes[i] / 2, ...n.sizes.slice(i + 1)]
    return { dir, kids, sizes }
  }
  return { ...n, kids: n.kids.map((k) => split(k, at, tab, dir)) }
}

// Drops the leaf showing `tab`; its share goes to the remaining siblings and one-child splits collapse.
export function remove(n: Node, tab: string): Node | null {
  if (isLeaf(n)) return n.tab === tab ? null : n
  const kept = n.kids.map((k, i) => [remove(k, tab), n.sizes[i]] as const).filter(([k]) => k)
  if (!kept.length) return null
  return make(n.dir, kept.map(([k]) => k!), kept.map(([, s]) => s))
}

export const replace = (n: Node, at: string, tab: string): Node =>
  isLeaf(n) ? (n.tab === at ? { tab } : n) : { ...n, kids: n.kids.map((k) => replace(k, at, tab)) }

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
    const d = Math.max(MIN - a, Math.min(b - MIN, delta))
    const sizes = [...s.sizes]
    sizes[i] = a + d
    sizes[i + 1] = b - d
    return { ...s, sizes }
  })
}

export const equalize = (n: Node, path: number[]): Node =>
  update(n, path, (s) => ({ ...s, sizes: s.kids.map(() => 1 / s.kids.length) }))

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
