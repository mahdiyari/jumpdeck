// Mosh-style predictive local echo. Typed printable ASCII and backspace become predicted cells that the
// Terminal draws as an overlay; server output confirms or refutes them. Predictions are only shown once one
// in the current epoch was confirmed by a real echo, so no-echo input (passwords) never appears.

// x, y: predicted cell (y = absolute buffer line), ch: expected content, cx: cursor column after the key.
export type Pred = { x: number; y: number; ch: string; cx: number; t: number }
// The live screen: cursor (absolute line), width, alt-screen flag and a cell reader (' ' for empty cells).
export type Screen = { x: number; y: number; cols: number; alt: boolean; cell(x: number, y: number): string }

export class Predictor {
  preds: Pred[] = []
  confirmed = false

  reset() {
    this.preds = []
    this.confirmed = false
  }

  // Anything other than printable ASCII or backspace (Enter, control keys, escape sequences) ends the epoch.
  input(d: string, s: Screen, now: number) {
    for (const c of d) {
      const last = this.preds.at(-1)
      const x = last ? last.cx : s.x
      const y = last ? last.y : s.y
      if (s.alt) return this.reset()
      if (c >= ' ' && c <= '~' && x < s.cols - 1) this.preds.push({ x, y, ch: c, cx: x + 1, t: now })
      else if (c === '\x7f' && x > 0) this.preds.push({ x: x - 1, y, ch: ' ', cx: x - 1, t: now })
      else return this.reset()
    }
  }

  // Judge predictions in order against the screen after output; a wrong or expired one ends the epoch.
  update(s: Screen, now: number, ttl: number) {
    if (s.alt) return this.reset()
    let latency: number | undefined
    while (this.preds.length) {
      const p = this.preds[0]
      const erase = p.cx === p.x
      const passed = erase ? s.y === p.y && s.x <= p.x : s.y > p.y || (s.y === p.y && s.x >= p.cx)
      if (passed) {
        if (s.cell(p.x, p.y) !== p.ch) return this.reset()
        latency ??= now - p.t
        this.preds.shift()
        this.confirmed = true
      } else if (now - p.t > ttl || s.y < p.y || (erase && (s.y !== p.y || s.x > p.x + 1))) return this.reset()
      else break
    }
    return latency
  }
}
