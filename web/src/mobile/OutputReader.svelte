<script lang="ts">
  import Modal from '../Modal.svelte'
  import Icon from '../Icon.svelte'
  import { copyText } from '../util'
  import { fileReferences, resolve } from '../term/fileLinks'
  import { pattern } from '../term/find'

  let { output, cwd, command, status, onfile, onclose }: {
    output: string
    cwd?: string
    command?: string
    status?: string
    onfile: (path: string, line: number, column: number) => void
    onclose: () => void
  } = $props()

  let content: HTMLPreElement
  let feedback = $state('')
  let query = $state('')
  let index = $state(0)
  const links = $derived([...fileReferences(output)])
  const hits = $derived.by(() => {
    const offsets: number[] = []
    if (query) {
      const regex = pattern({ query, exact: false, regex: false, word: false })
      for (const hit of output.matchAll(regex)) offsets.push(hit.index)
    }
    return offsets
  })
  const start = $derived(hits[index] ?? -1)
  const end = $derived(start < 0 ? -1 : start + query.length)
  $effect(() => {
    if (start >= 0) content.querySelector('mark')?.scrollIntoView({ block: 'center' })
  })

  function after(i: number) {
    const previous = links[i - 1]
    return previous ? previous.index + previous.text.length : 0
  }

  function next(step: number) {
    if (hits.length) index = (index + hits.length + step) % hits.length
  }

  async function copy() {
    const selection = window.getSelection()
    const part = selection && content.contains(selection.anchorNode) && content.contains(selection.focusNode) ? selection.toString() : ''
    feedback = await copyText(part || output) ? part ? 'Selection copied' : 'Output copied' : 'Could not copy. Select text and use the system Copy action.'
  }
</script>

<Modal full title={status ? `Read output · ${status}` : 'Read selection'} {onclose}>
  <div class="reader">
    <div class="reader-tools">
      <input type="search" aria-label="Find in output" placeholder="Find" spellcheck="false" autocapitalize="off" autocomplete="off"
        bind:value={query} oninput={() => (index = 0)} onkeydown={(e) => { if (e.key === 'Enter' && !e.isComposing) next(e.shiftKey ? -1 : 1) }} />
      {#if query}<span class="muted" role="status">{hits.length ? `${index + 1}/${hits.length}` : '0'}</span>{/if}
      <button class="icon" aria-label="Previous match" disabled={!hits.length} onclick={() => next(-1)}><Icon name="chevron-up" /></button>
      <button class="icon" aria-label="Next match" disabled={!hits.length} onclick={() => next(1)}><Icon name="chevron-down" /></button>
      <button onpointerdown={(e) => e.preventDefault()} onclick={copy}>Copy</button>
    </div>
    {#if feedback}<span role="status" class="muted pad">{feedback}</span>{/if}
    <div class="scroll">
      {#if command}<div class="command">$ {command}</div>{/if}
      <pre bind:this={content}>{#each links as link, i (link.index)}{@render part(after(i), link.index)}<button
        class="file" aria-label="Open {link.text} in editor"
        onclick={() => onfile(resolve(link.file, cwd), link.line, link.column)}
      >{@render part(link.index, after(i + 1))}</button>{/each}{@render part(after(links.length), output.length)}</pre>
    </div>
  </div>
</Modal>

{#snippet part(from: number, to: number)}
  {#if end <= from || start >= to}
    {output.slice(from, to)}
  {:else}
    {@const left = Math.max(start, from)}
    {@const right = Math.min(end, to)}
    {output.slice(from, left)}<mark>{output.slice(left, right)}</mark>{output.slice(right, to)}
  {/if}
{/snippet}

<style>
  .reader { height: 100%; display: flex; flex-direction: column; }
  .reader-tools { display: flex; flex: none; align-items: center; gap: 4px; padding: 6px 8px; border-bottom: 1px solid var(--line); }
  .reader-tools input { min-width: 0; flex: 1; }
  .reader-tools span { font-size: 12px; }
  .scroll { overflow: auto; flex: 1; padding: 14px; overscroll-behavior: contain; background: var(--bg); }
  .command { color: var(--accent); margin-bottom: 1em; }
  pre, .command { font: 16px/1.5 var(--mono); white-space: pre-wrap; overflow-wrap: anywhere; }
  pre { margin: 0; }
  pre, .file { user-select: text; -webkit-user-select: text; }
  pre button.file { display: inline; min-height: 0; min-width: 0; padding: 0; border: 0; background: none; text-align: left; color: var(--accent); white-space: inherit; text-decoration: underline; }
  mark { background: var(--warn); color: var(--bg); }
</style>
