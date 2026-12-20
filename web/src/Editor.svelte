<script lang="ts" module>
  import { editFile } from './workspace.svelte'

  // A newly opened editor may still be loading; keep the destination until its document is ready.
  const targets = $state<Record<string, { line: number; column: number }>>({})

  export function editAt(from: string, path: string, line: number, column: number) {
    const key = editFile(from, path)
    if (key) targets[key] = { line, column }
  }
</script>

<script lang="ts">
  import { onMount } from 'svelte'
  import { prefs, uiDark, ask, askOk, fail, handleError, ApiError, touched, dirOf } from './state.svelte'
  import { downloadFiles } from './transfers.svelte'
  import { dirty, type Pane } from './workspace.svelte'
  import Icon from './Icon.svelte'
  import { viewport } from './viewport.svelte'
  import type { EditorView, ViewUpdate } from '@codemirror/view'
  import type { Extension, Text, EditorState as State } from '@codemirror/state'

  let { pane = $bindable(), visible, focused }: { pane: Pane; visible: boolean; focused: boolean } = $props()

  const q = `?path=${encodeURIComponent(pane.path!)}`
  const fsBase = `/api/hosts/${pane.hostId}/${pane.sudo ? 'rootfs' : 'fs'}`
  const url = `${fsBase}/file`

  let host: HTMLDivElement
  let view = $state.raw<EditorView>()
  let cm: Awaited<ReturnType<typeof setup>> | undefined
  let clean: Text | undefined // the text as last loaded or saved
  let mtime = '' // the server's version of that text
  let bom = false // the file starts with a UTF-8 BOM, kept out of the editor and written back on save
  let err = $state<{ msg: string; status: number } | null>(null)
  let loading = $state(true)
  let saving = $state(false)
  let changed = $state(false)
  let pos = $state('')
  let gone = false

  // CodeMirror loads on first use (its own chunks), each language only for a file that needs it.
  async function setup() {
    const [
      { EditorView, keymap, lineNumbers, highlightActiveLine, highlightActiveLineGutter, highlightSpecialChars, drawSelection },
      { EditorState, Compartment },
      { defaultKeymap, history, historyKeymap, indentWithTab },
      { searchKeymap, highlightSelectionMatches },
      { syntaxHighlighting, HighlightStyle, indentOnInput, bracketMatching, LanguageDescription },
      { languages },
      { tags: t },
    ] = await Promise.all([
      import('@codemirror/view'),
      import('@codemirror/state'),
      import('@codemirror/commands'),
      import('@codemirror/search'),
      import('@codemirror/language'),
      import('@codemirror/language-data'),
      import('@lezer/highlight'),
    ])
    const lang = new Compartment()
    const dark = new Compartment()
    let support: Extension = []
    LanguageDescription.matchFilename(languages, pane.path!.split('/').pop()!)
      ?.load()
      .then((s) => ((support = s), view?.dispatch({ effects: lang.reconfigure(s) })), () => {})
    // Theme colors as CSS variables, so the editor follows the UI theme without rebuilding.
    const style = HighlightStyle.define([
      { tag: [t.keyword, t.operatorKeyword, t.modifier, t.controlKeyword], color: 'var(--purple)' },
      { tag: [t.string, t.special(t.string), t.regexp, t.character], color: 'var(--ok)' },
      { tag: [t.number, t.bool, t.atom, t.null, t.unit], color: 'var(--orange)' },
      { tag: [t.comment, t.lineComment, t.blockComment], color: 'var(--muted)', fontStyle: 'italic' },
      { tag: [t.function(t.variableName), t.function(t.propertyName), t.labelName, t.heading], color: 'var(--accent)' },
      { tag: [t.typeName, t.className, t.namespace, t.definition(t.propertyName), t.attributeName], color: 'var(--warn)' },
      { tag: [t.tagName, t.invalid, t.deleted], color: 'var(--bad)' },
      { tag: [t.meta, t.processingInstruction], color: 'var(--muted)' },
      { tag: t.heading, fontWeight: 'bold' },
      { tag: t.strong, fontWeight: 'bold' },
      { tag: t.emphasis, fontStyle: 'italic' },
      { tag: t.link, textDecoration: 'underline' },
    ])
    const mix = (v: string, pct: number) => `color-mix(in srgb, var(${v}) ${pct}%, transparent)`
    const theme = EditorView.theme({
      '&': { height: '100%', color: 'var(--fg)', backgroundColor: 'var(--bg)' },
      '.cm-scroller': { fontFamily: 'var(--mono)', lineHeight: '1.45' },
      '.cm-content': { caretColor: 'var(--fg)' },
      '.cm-cursor, .cm-dropCursor': { borderLeftColor: 'var(--fg)' },
      '&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection': { backgroundColor: mix('--accent', 30) },
      '.cm-activeLine': { backgroundColor: mix('--fg', 5) },
      '.cm-gutters': { backgroundColor: 'var(--bg2)', color: 'var(--muted)', borderRight: '1px solid var(--line)' },
      '.cm-activeLineGutter': { backgroundColor: 'var(--bg3)', color: 'var(--fg)' },
      '.cm-selectionMatch': { backgroundColor: mix('--warn', 20) },
      '&.cm-focused .cm-matchingBracket': { backgroundColor: mix('--ok', 25) },
      '&.cm-focused .cm-nonmatchingBracket': { backgroundColor: mix('--bad', 25) },
      '.cm-searchMatch': { backgroundColor: mix('--warn', 30), outline: `1px solid ${mix('--warn', 60)}` },
      '.cm-searchMatch.cm-searchMatch-selected': { backgroundColor: mix('--accent', 40) },
      '.cm-panels': { backgroundColor: 'var(--bg2)', color: 'var(--fg)' },
      '.cm-panels.cm-panels-bottom': { borderTop: '1px solid var(--line)' },
      '.cm-panel.cm-search label': { fontSize: '12px' },
      '.cm-button': { backgroundImage: 'none', backgroundColor: 'var(--bg3)', border: '1px solid var(--line)', borderRadius: '4px', color: 'var(--fg)' },
    })
    const exts = [
      lineNumbers(),
      highlightActiveLineGutter(),
      highlightSpecialChars(),
      history(),
      drawSelection(),
      indentOnInput(),
      syntaxHighlighting(style),
      bracketMatching(),
      highlightActiveLine(),
      highlightSelectionMatches(),
      keymap.of([...defaultKeymap, ...historyKeymap, ...searchKeymap, indentWithTab]),
      theme,
      EditorView.updateListener.of(onupdate),
    ]
    return {
      // Line endings survive a save: CRLF stays CRLF, a stray CR in an LF file stays a CR (not a line break).
      state: (doc: string) => {
        const sep = doc.includes('\r\n') ? '\r\n' : doc.includes('\r') ? '\n' : ''
        return EditorState.create({
          doc,
          extensions: [exts, lang.of(support), dark.of(EditorView.darkTheme.of(uiDark())), sep ? EditorState.lineSeparator.of(sep) : []],
        })
      },
      view: (state: State) => new EditorView({ state, parent: host }),
      dark: (d: boolean) => dark.reconfigure(EditorView.darkTheme.of(d)),
    }
  }

  function setChanged(c: boolean) {
    changed = c
    if (c) dirty.add(pane.key)
    else dirty.delete(pane.key)
  }

  function onupdate(u: ViewUpdate) {
    const doc = u.state.doc
    if (u.docChanged) setChanged(!(clean && doc.length === clean.length && doc.eq(clean)))
    if (u.docChanged || u.selectionSet) {
      const h = u.state.selection.main.head
      const l = doc.lineAt(h)
      pos = `${l.number}:${h - l.from + 1}`
    }
  }

  // Raw text both ways, so not api(); errors go through the same handling (login, host key prompt).
  async function req(method: 'GET' | 'PUT', query: string, body?: string): Promise<Response> {
    const res = await fetch(url + query, { method, body, headers: body === undefined ? undefined : { 'Content-Type': 'text/plain; charset=utf-8' } })
    if (res.ok) return res
    const data = await res.json().catch(() => ({ error: res.statusText || `HTTP ${res.status}` }))
    return handleError(url, res.status, data, () => req(method, query, body))
  }

  async function load() {
    loading = true
    err = null
    try {
      const [res, c] = await Promise.all([req('GET', q), cm ?? setup()])
      const raw = new TextDecoder('utf-8', { ignoreBOM: true }).decode(await res.arrayBuffer()) // res.text() drops the BOM
      if (gone) return
      cm = c
      bom = raw.startsWith('\ufeff')
      const text = bom ? raw.slice(1) : raw
      const version = res.headers.get('X-Mtime')
      if (!version) throw new Error('Missing file version')
      mtime = version
      const state = c.state(text)
      clean = state.doc
      if (view) view.setState(state)
      else view = c.view(state)
      setChanged(false)
      pos = '1:1'
    } catch (e) {
      err = { msg: e instanceof Error ? e.message : String(e), status: e instanceof ApiError ? e.status : 0 }
    } finally {
      loading = false
    }
  }

  async function reload() {
    if (!changed || (await askOk('Discard unsaved changes?', `Reloading ${pane.path} drops your changes.`, 'Reload', true))) load()
  }

  async function save(force = false) {
    if (!view || saving || (!changed && !force)) return
    saving = true
    const doc = view.state.doc
    try {
      const res = await req('PUT', force ? q : `${q}&mtime=${encodeURIComponent(mtime)}`, (bom ? '\ufeff' : '') + view.state.sliceDoc())
      mtime = (await res.json()).mtime
      touched(pane.hostId, [dirOf(pane.path!)])
      clean = doc
      setChanged(!view.state.doc.eq(doc)) // typing during the save stays unsaved
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 409 && e.data.error === 'changed')) return fail(e)
      saving = false
      const r = await ask({
        title: 'File changed on the server',
        message: `${pane.path} was changed or removed since you opened it.`,
        buttons: [
          { label: 'Cancel', value: '' },
          { label: 'Reload (discard mine)', value: 'reload' },
          { label: 'Overwrite', value: 'overwrite', danger: true },
        ],
      })
      if (r?.button === 'overwrite') await save(true)
      else if (r?.button === 'reload') load()
    } finally {
      saving = false
    }
  }

  function onkeydown(e: KeyboardEvent) {
    if ((e.ctrlKey || e.metaKey) && !e.altKey && e.code === 'KeyS') {
      e.preventDefault()
      save()
    }
  }

  onMount(() => {
    load()
    return () => {
      gone = true
      dirty.delete(pane.key)
      delete targets[pane.key]
      view?.destroy()
    }
  })

  $effect(() => {
    const d = uiDark()
    if (view && cm) view.dispatch({ effects: cm.dark(d) })
  })

  $effect(() => {
    void prefs.fontSize
    view?.requestMeasure()
  })

  $effect(() => {
    const target = targets[pane.key]
    if (!target || !view || loading || err || !visible) return
    const doc = view.state.doc
    const line = doc.line(Math.max(1, Math.min(target.line, doc.lines)))
    const anchor = Math.min(line.to, line.from + Math.max(0, target.column - 1))
    view.dispatch({ selection: { anchor }, scrollIntoView: true })
    delete targets[pane.key]
  })

  // On a phone the keyboard waits for a tap into the text, so opening a file shows all of it first.
  $effect(() => {
    if (focused && visible && view && !(viewport.handheld && viewport.input === 'touch')) requestAnimationFrame(() => view?.focus())
  })
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="editor" {onkeydown}>
  <div class="toolbar">
    {#if pane.sudo}<span class="root-badge" title="Editing as root, through sudo">root</span>{/if}
    <span class="path" title={pane.path}>{pane.path}</span>
    {#if changed}<span class="unsaved" role="img" aria-label="Unsaved changes" title="Unsaved changes"></span>{/if}
    <span class="status muted" aria-live="polite">{saving ? 'Saving…' : loading ? 'Loading…' : err ? '' : pos}</span>
    <button class="icon" title="Reload from the server" aria-label="Reload" disabled={loading} onclick={reload}><Icon name="refresh-cw" /></button>
    <button class="primary" title="Save (Ctrl+S)" disabled={!changed || saving || !!err} onclick={() => save()}>Save</button>
  </div>
  {#if err}
    <div class="pad" role="alert">
      <p class="error">Can't open {pane.path}: {err.msg}</p>
      <p>
        {#if err.status === 413 || err.status === 415}
          <button class="link" onclick={() => downloadFiles(pane.key, pane.hostId, !!pane.sudo, [pane.path!], false)}>Download it</button>
        {/if}
        <button class="link" onclick={load}>Try again</button>
      </p>
    </div>
  {/if}
  <div class="cm" class:loading hidden={!!err} style:font-size="{prefs.fontSize}px" bind:this={host}></div>
</div>

<style>
  .editor { display: flex; flex-direction: column; background: var(--bg); }
  .toolbar { flex-wrap: nowrap; }
  .path { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-family: var(--mono); font-size: 12px; }
  .unsaved { flex: none; width: 8px; height: 8px; border-radius: 50%; background: var(--warn); }
  .status { flex: 1; text-align: right; font-family: var(--mono); font-size: 12px; white-space: nowrap; font-variant-numeric: tabular-nums; }
  .cm { flex: 1; min-height: 0; }
  .cm[hidden] { display: none; }
  .cm.loading { opacity: 0.6; }
</style>
