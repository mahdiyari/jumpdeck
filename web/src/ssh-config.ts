export type ConfigHost = {
  name: string
  hostname: string
  username: string
  port: number
  identities: string[]
  jump: string
  error: string
}

// Split SSH arguments, not shell commands. Keep # inside quotes or a word.
function words(text: string): string[] | null {
  const args: string[] = []
  let word = '', quote = '', started = false
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (!quote && /\s/.test(c)) {
      if (started) args.push(word)
      word = ''
      started = false
      continue
    }
    if (!quote && !started && c === '#') break
    started = true
    if (c === '\\' && /[\s"'\\#]/.test(text[i + 1] ?? '')) word += text[++i]
    else if (quote === c) quote = ''
    else if (!quote && (c === '"' || c === "'")) quote = c
    else word += c
  }
  if (quote) return null
  if (started) args.push(word)
  return args
}

// Backtrack only to the last star; config input is not a regular expression.
function matches(pattern: string, name: string) {
  let p = 0, i = 0, star = -1, retry = 0
  while (i < name.length) {
    if (pattern[p] === '*') {
      star = p++
      retry = i
    } else if (pattern[p] === '?' || pattern[p] === name[i]) {
      p++
      i++
    } else if (star >= 0) {
      p = star + 1
      i = ++retry
    } else return false
  }
  while (pattern[p] === '*') p++
  return p === pattern.length
}

type Options = {
  name: string
  hostname?: string
  user?: string
  port?: string
  identities: string[]
  route?: { key: string; value: string }
}

function resolve(o: Options): ConfigHost {
  const hostname = (o.hostname ?? o.name).replace(/%h/g, () => o.name)
  const username = o.user ?? ''
  const port = Number(o.port ?? 22)
  let jump = '', error = ''
  if (o.route && o.route.value.toLowerCase() !== 'none') {
    const { key, value } = o.route
    if (key === 'match') error = 'A Match block may change the proxy. Resolve it before importing.'
    else if (key === 'proxycommand') error = 'ProxyCommand is not supported.'
    else if (!value || /[\s@:,/%*?${}]/.test(value)) error = 'ProxyJump must be a single host alias without a user or port.'
    else jump = value
  }
  if (!hostname || /[\s/%$@*?]/.test(hostname)) error = 'Invalid or unsupported HostName.'
  if (o.user !== undefined && (!username.trim() || username !== username.trim() || /[%$]/.test(username))) error = 'Invalid or unsupported User.'
  if (o.port !== undefined && (!/^\d+$/.test(o.port) || port < 1 || port > 65535)) error = 'Port must be 1–65535.'
  return { name: o.name, hostname, username, port, identities: o.identities, jump, error }
}

export function parseConfig(source: string) {
  if (source.includes('\0') || /-----BEGIN [^\n]*PRIVATE KEY-----/.test(source)) throw new Error('Choose a text SSH config, not a key or binary file.')
  const hosts = new Map<string, Options>()
  const warnings = new Set<string>()
  const ignored = new Set<string>()
  let needsReview = false
  // Collect aliases first so earlier wildcard blocks apply to later declarations.
  const lines = []
  for (const [index, line] of source.split(/\r\n?|\n/).entries()) {
    const parts = /^\s*([^\s=#]+)\s*=?\s*(.*)$/.exec(line)
    if (!parts) continue
    const key = parts[1].toLowerCase()
    const args = words(parts[2])
    if (key === 'host') {
      if (!args?.length) warnings.add(`Line ${index + 1}: invalid Host block skipped.`)
      const excluded = args?.filter((s) => s.startsWith('!')).map((s) => s.slice(1).toLowerCase())
      for (const name of args ?? []) {
        if (name.startsWith('!') || /[*?]/.test(name) || excluded?.some((p) => matches(p, name.toLowerCase()))) continue
        if (!name || /[\s/@%$]/.test(name)) {
          warnings.add(`Line ${index + 1}: unsupported alias skipped.`)
          continue
        }
        const id = name.toLowerCase()
        if (hosts.has(id)) warnings.add(`Repeated Host ${name}: combined using the first value for each option.`)
        else hosts.set(id, { name, identities: [] })
      }
    } else if (key === 'include' || key === 'match') {
      needsReview = true
      warnings.add(key === 'include' ? 'Include files are not read. Paste their contents in place to apply them.' : 'Match blocks are not evaluated. Paste applicable options under Host instead.')
    } else if (!['hostname', 'user', 'port', 'identityfile', 'proxyjump', 'proxycommand'].includes(key)) {
      ignored.add(parts[1])
      continue
    }
    lines.push({ key, args, number: index + 1 })
  }
  if (ignored.size) warnings.add(`Ignored options: ${[...ignored].join(', ')}.`)

  let active: Iterable<Options> = [...hosts.values()]
  let conditional = false
  for (const { key, args, number } of lines) {
    if (key === 'host') {
      conditional = false
      const selected = new Set<Options>()
      const patterns = (args ?? []).map((s) => s.toLowerCase())
      for (const pattern of patterns) {
        if (pattern.startsWith('!')) continue
        if (/[*?]/.test(pattern)) {
          for (const [id, host] of hosts) if (matches(pattern, id)) selected.add(host)
        } else {
          const host = hosts.get(pattern)
          if (host) selected.add(host)
        }
      }
      for (const pattern of patterns) {
        if (!pattern.startsWith('!')) continue
        for (const host of selected) if (matches(pattern.slice(1), host.name.toLowerCase())) selected.delete(host)
      }
      active = selected
      continue
    }
    if (key === 'match') conditional = true
    if (conditional) {
      if (key === 'proxyjump' || key === 'proxycommand') {
        for (const host of hosts.values()) host.route ??= { key: 'match', value: '' }
      }
      continue
    }
    if (key === 'include') continue
    const value = args?.length === 1 ? args[0] : ''
    if (!value && key !== 'proxycommand') warnings.add(`Line ${number}: invalid ${key} argument.`)
    for (const host of active) {
      if (key === 'identityfile') {
        if (value && value.toLowerCase() !== 'none') host.identities.push(value)
      } else if (key === 'proxycommand' || key === 'proxyjump') host.route ??= { key, value }
      else if (key === 'hostname' || key === 'user' || key === 'port') host[key] ??= value
    }
  }
  return { hosts: Array.from(hosts.values(), resolve), warnings: [...warnings], needsReview }
}
