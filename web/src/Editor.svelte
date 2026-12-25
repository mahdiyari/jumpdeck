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
  import { prefs, uiDark, ask, askOk, fail, handleError, ApiError, touched, dirOf, hostName } from './state.svelte'
  import { downloadFiles } from './transfers.svelte'
  import { dirty, ws, type Pane } from './workspace.svelte'
  import Icon from './Icon.svelte'
  import { viewport, watchBack } from './viewport.svelte'
  import type { EditorView, ViewUpdate } from '@codemirror/view'
  import type { Extension, Text, EditorState as State } from '@codemirror/state'

  let { pane = $bindable(), visible, focused }: { pane: Pane; visible: boolean; focused: boolean } = $props()

  const q = `?path=${encodeURIComponent(pane.path!)}`
  const url = $derived(`/api/hosts/${pane.hostId}/${pane.sudo ? 'rootfs' : 'fs'}/file`)
  const mobile = $derived(viewport.mobile)
  // Relative paths resolve against the SFTP user's home, which may change under sudo.
  const canElevate = $derived(mobile && !pane.sudo && pane.path!.startsWith('/') &&
    !ws.panes.some((p) => p.type === 'edit' && p.hostId === pane.hostId && p.path === pane.path && p.sudo))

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
  let editing = $state(false)
  let searching = $state(false)
  let wrap = $state(false)
  let canUndo = $state(false)
  let canRedo = $state(false)
  let gone = false

  // CodeMirror loads on first use (its own chunks), each language only for a file that needs it.
  async function setup() {
    const [
      { EditorView, keymap, lineNumbers, highlightActiveLine, highlightActiveLineGutter, highlightSpecialChars, drawSelection },
      { EditorState, Compartment },
      { defaultKeymap, history, historyKeymap, indentWithTab, undo, redo, undoDepth, redoDepth },
      { searchKeymap, highlightSelectionMatches, openSearchPanel, closeSearchPanel, searchPanelOpen },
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
    const mode = new Compartment()
    const wrapping = new Compartment()
    const access = (enabled: boolean) => enabled ? [] : [EditorState.readOnly.of(true), EditorView.editable.of(false)]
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
      '&': { height: '100%', color: 'var(--fg)', backgroundColor: 'transparent' },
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
      EditorView.contentAttributes.of({ autocapitalize: 'off', autocorrect: 'off' }),
      EditorView.updateListener.of(onupdate),
    ]
    return {
      // Line endings survive a save: CRLF stays CRLF, a stray CR in an LF file stays a CR (not a line break).
      state: (doc: string) => {
        const sep = doc.includes('\r\n') ? '\r\n' : doc.includes('\r') ? '\n' : ''
        return EditorState.create({
          doc,
          extensions: [
            exts, lang.of(support), dark.of(EditorView.darkTheme.of(uiDark())),
            sep ? [
              EditorState.lineSeparator.of(sep),
              EditorView.clipboardInputFilter.of((text) => text.replace(/\r?\n/g, sep)),
            ] : [],
            mode.of(access(!mobile)), wrapping.of(wrap ? EditorView.lineWrapping : []),
          ],
        })
      },
      view: (state: State) => new EditorView({ state, parent: host }),
      dark: (d: boolean) => dark.reconfigure(EditorView.darkTheme.of(d)),
      editable: (enabled: boolean) => mode.reconfigure(access(enabled)),
      wrapping: (enabled: boolean) => wrapping.reconfigure(enabled ? EditorView.lineWrapping : []),
      center: (anchor: number) => EditorView.scrollIntoView(anchor, { y: 'center' }),
      undo, redo, undoDepth, redoDepth, openSearchPanel, closeSearchPanel, searchPanelOpen,
    }
  }

  function setChanged(c: boolean) {
    changed = c
    if (c) dirty.add(pane.key)
    else dirty.delete(pane.key)
  }

  function onupdate(u: ViewUpdate) {
    const doc = u.state.doc
    if (u.docChanged) {
      setChanged(!(clean && doc.length === clean.length && doc.eq(clean)))
      canUndo = !!cm!.undoDepth(u.state)
      canRedo = !!cm!.redoDepth(u.state)
    }
    searching = cm!.searchPanelOpen(u.state)
    if (u.docChanged || u.selectionSet) {
      const h = u.state.selection.main.head
      const l = doc.lineAt(h)
      pos = `${l.number}:${h - l.from + 1}`
    }
  }

  function setEditing(on: boolean) {
    if (!view || !cm) return
    editing = on
    cm.closeSearchPanel(view)
    if (!on) view.contentDOM.blur()
    const enabled = !mobile || on
    if (view.state.readOnly === enabled) view.dispatch({ effects: cm.editable(enabled) })
    if (on) view.focus() // Keep focus in the Edit tap for iOS.
  }

  function insert(text: string) {
    if (!view || view.state.readOnly) return
    view.dispatch({ ...view.state.replaceSelection(text), userEvent: 'input.type', scrollIntoView: true })
    view.focus()
  }

  // Raw text both ways, so not api(); errors go through the same handling (login, host key prompt).
  async function req(method: 'GET' | 'PUT', query: string, body?: string): Promise<Response> {
    const res = await fetch(url + query, { method, body, redirect: 'manual', headers: body === undefined ? undefined : { 'Content-Type': 'text/plain; charset=utf-8' } })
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
      editing = searching = canUndo = canRedo = false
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
    if (!view || loading || err || saving || (!changed && !force)) return
    saving = true
    const doc = view.state.doc
    try {
      const res = await req('PUT', force ? q : `${q}&mtime=${encodeURIComponent(mtime)}`, (bom ? '\ufeff' : '') + view.state.sliceDoc())
      mtime = (await res.json()).mtime
      touched(pane.hostId, [dirOf(pane.path!)])
      if (gone) return
      clean = doc
      setChanged(!view.state.doc.eq(doc)) // typing during the save stays unsaved
    } catch (e) {
      if (gone) return
      if (canElevate && e instanceof ApiError && e.status === 403 && e.data.error === 'permission denied') {
        if (await askOk('Save as root?', `Permission denied for ${hostName(pane.hostId)}:${pane.path}. Use sudo for this editor?`, 'Save as root', true) && canElevate && !gone) {
          pane.sudo = true
          saving = false
          await save() // Check the original version again, even after a failed forced save.
        }
        return
      }
      if (!(e instanceof ApiError && e.status === 409 && e.data.error === 'changed')) return fail(e)
      const r = await ask({
        title: 'File changed on the server',
        message: `${pane.path} was changed or removed since you opened it.`,
        buttons: [
          { label: 'Cancel', value: '' },
          { label: 'Reload (discard mine)', value: 'reload' },
          { label: 'Overwrite', value: 'overwrite', danger: true },
        ],
      })
      if (gone) return
      saving = false
      if (r?.button === 'overwrite') await save(true)
      else if (r?.button === 'reload') load()
    } finally {
      saving = false
    }
  }

  function onkeydown(e: KeyboardEvent) {
    if (!e.isComposing && (e.ctrlKey || e.metaKey) && !e.altKey && e.code === 'KeyS') {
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
    if (!target || !view || !cm || loading || err || !visible) return
    if (mobile) setEditing(false)
    const doc = view.state.doc
    const line = doc.line(Math.max(1, Math.min(target.line, doc.lines)))
    const anchor = Math.min(line.to, line.from + Math.max(0, target.column - 1))
    view.dispatch({ selection: { anchor }, effects: cm.center(anchor) })
    delete targets[pane.key]
  })

  $effect(() => {
    if (!view) return
    if (mobile) {
      if (!visible || !focused || (!editing && !view.state.readOnly)) setEditing(false)
    } else {
      if (view.state.readOnly || editing) setEditing(false)
      if (focused && visible) {
        const frame = requestAnimationFrame(() => view?.focus())
        return () => cancelAnimationFrame(frame)
      }
    }
  })

  $effect(() => {
    if (mobile && visible && focused && view && searching) return watchBack(() => cm?.closeSearchPanel(view!))
  })

  $effect(() => {
    if (!mobile || !visible || !editing || !view) return
    void viewport.height
    void viewport.width
    if (view.hasFocus) view.dispatch({ scrollIntoView: true })
  })
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="editor" class:mobile {onkeydown}>
  <div class="toolbar">
    {#if pane.sudo}<span class="root-badge" title="Editing as root, through sudo">root</span>{/if}
    <span class="path" title={pane.path}>{#if mobile}<strong>{hostName(pane.hostId)}:</strong>{/if}{pane.path}</span>
    {#if changed}<span class="unsaved" role="img" aria-label="Unsaved changes" title="Unsaved changes"></span>{/if}
    <span class="status muted" aria-live="polite">{saving ? 'Saving…' : loading ? 'Loading…' : err ? '' : pos}</span>
    <button class="icon" title="Reload from the server" aria-label="Reload" disabled={loading || saving} onclick={reload}><Icon name="refresh-cw" /></button>
    {#if mobile}
      <button disabled={loading || !!err} onclick={() => setEditing(!editing)}>{editing ? 'Done' : 'Edit'}</button>
    {:else}
      <button class="primary" title="Save (Ctrl+S)" disabled={!changed || loading || saving || !!err} onclick={() => save()}>Save</button>
    {/if}
  </div>
  {#if err}
    <div class="pad" role="alert">
      <p class="error">Can't open {pane.path}: {err.msg}</p>
      <p>
        {#if err.status === 413 || err.status === 415}
          <button class="link" onclick={() => downloadFiles(pane.key, pane.hostId, !!pane.sudo, [pane.path!], false)}>Download it</button>
        {/if}
        {#if canElevate && err.status === 403}
          <button onclick={() => { pane.sudo = true; load() }}>Open as root</button>
        {/if}
        <button class="link" onclick={load}>Try again</button>
      </p>
    </div>
  {/if}
  <div class="cm" class:loading inert={loading} hidden={!!err} style:font-size="{mobile ? Math.max(16, prefs.fontSize) : prefs.fontSize}px" bind:this={host}></div>
  {#if mobile && view && !loading && !err}
    <div class="edit-tools">
      <div class="actions">
        <button class="primary" disabled={!changed || saving} onclick={() => save()}>Save</button>
        <button onclick={() => cm!.openSearchPanel(view!)}>Find</button>
        <button disabled={!editing || !canUndo} onmousedown={(e) => e.preventDefault()} onclick={() => cm!.undo(view!)}>Undo</button>
        <button disabled={!editing || !canRedo} onmousedown={(e) => e.preventDefault()} onclick={() => cm!.redo(view!)}>Redo</button>
        <button aria-pressed={wrap} onclick={() => { wrap = !wrap; view!.dispatch({ effects: cm!.wrapping(wrap) }) }}>Wrap</button>
      </div>
      {#if editing && !searching}
        <div class="keys" role="group" aria-label="Programming punctuation">
          {#each ['{', '}', '[', ']', '(', ')', ';', ':', '=', '/', '\\', '|', '"', "'", '`', '$', '#', '&', '<', '>', '_', '-'] as key}
            <button onmousedown={(e) => e.preventDefault()} onclick={() => insert(key)}>{key}</button>
          {/each}
        </div>
      {/if}
    </div>
  {/if}
</div>

<style>
  .editor { display: flex; flex-direction: column; background: var(--pane-bg); }
  :global([data-cramped]) .mobile .toolbar, :global([data-cramped]) .edit-tools { display: none; }
  .toolbar { flex-wrap: nowrap; }
  .path { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-family: var(--mono); font-size: 12px; }
  .unsaved { flex: none; width: 8px; height: 8px; border-radius: 50%; background: var(--warn); }
  .status { flex: 1; text-align: right; font-family: var(--mono); font-size: 12px; white-space: nowrap; font-variant-numeric: tabular-nums; }
  .cm { flex: 1; min-height: 0; }
  .cm[hidden] { display: none; }
  .cm.loading { opacity: 0.6; }
  .mobile { container-type: size; }
  .mobile .toolbar { flex: none; padding: 0 4px; }
  .mobile .path { flex: 1; overflow-x: auto; text-overflow: clip; }
  .mobile .status { flex: none; }
  .mobile .pad { overflow: auto; overflow-wrap: anywhere; }
  .mobile button { min-height: 44px; min-width: 44px; }
  .edit-tools { flex: none; background: var(--bg2); }
  .actions, .keys { display: flex; gap: 3px; overflow-x: auto; padding: 2px; }
  .actions button { flex: 1; padding: 2px 4px; }
  .actions button[aria-pressed=true] { color: var(--accent); border-color: currentColor; }
  .keys button { flex: 1; font: 16px var(--mono); }
  .mobile :global(.cm-panel.cm-search) { max-height: max(48px, 45cqh); overflow: auto; padding-right: 48px; }
  .mobile :global(.cm-search :is(button, label, .cm-textfield)) { min-height: 44px; min-width: 44px; }
  .mobile :global(.cm-search label) { display: inline-flex; align-items: center; }
  .mobile :global(.cm-search .cm-textfield) { font-size: 16px; max-width: 100%; }
  @container (max-height: 220px) {
    .edit-tools { display: flex; }
    .actions { flex: 1 0 auto; max-width: 75%; }
    .actions:only-child { max-width: none; }
  }
</style>
