<script lang="ts" module>
  export type Command = { label: string; run: () => void; hint?: string }
</script>

<script lang="ts">
  import { onMount } from 'svelte'

  // Prefer literal matches, then ordered subsequences with short gaps.
  function score(label: string, word: string) {
    if (label.includes(word)) return 0
    let pos = 0, gap = 1
    for (const ch of word) {
      const i = label.indexOf(ch, pos)
      if (i < 0) return Infinity
      if (pos) gap += i - pos
      pos = i + ch.length
    }
    return gap
  }
  let { commands, onclose }: { commands: Command[]; onclose: () => void } = $props()

  let d: HTMLDialogElement
  let list: HTMLUListElement
  let q = $state('')
  let sel = $state(0)
  const shown = $derived.by(() => {
    const words = q.toLowerCase().split(/\s+/).filter(Boolean)
    if (!q.trim()) return commands
    return commands.map((c) => {
      const label = c.label.toLowerCase()
      return { c, rank: words.reduce((n, w) => n + score(label, w), 0) }
    }).filter((x) => isFinite(x.rank)).sort((a, b) => a.rank - b.rank).map((x) => x.c)
  })

  onMount(() => d.showModal())

  function run(c: Command) {
    d.close()
    c.run()
  }

  function onkeydown(e: KeyboardEvent) {
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key]
    if (step && shown.length) {
      e.preventDefault()
      sel = (sel + step + shown.length) % shown.length
      list.children[sel]?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === 'Enter' && shown[sel]) {
      e.preventDefault()
      run(shown[sel])
    }
  }
</script>

<dialog bind:this={d} class="palette" {onclose} aria-label="Commands">
  <input
    bind:value={q}
    oninput={() => (sel = 0)}
    {onkeydown}
    placeholder="Find a command, pane, directory or host"
    aria-label="Command"
    role="combobox"
    aria-expanded="true"
    aria-controls="palette-list"
    aria-activedescendant={shown[sel] ? `cmd-${sel}` : undefined}
    spellcheck="false"
    autocomplete="off"
  />
  <!-- The input owns the keyboard (combobox); the options are clickable too. -->
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <ul bind:this={list} id="palette-list" role="listbox" aria-label="Commands">
    {#each shown as c, i (i)}
      <li id="cmd-{i}" role="option" aria-selected={i === sel} onclick={() => run(c)} onpointermove={() => (sel = i)}>
        <span class="label">{c.label}</span>
        {#if c.hint}<kbd>{c.hint}</kbd>{/if}
      </li>
    {:else}
      <li class="none muted" role="option" aria-selected="false" aria-disabled="true">No matching command</li>
    {/each}
  </ul>
</dialog>

<style>
  .palette[open] { position: fixed; inset: 12vh auto auto 50%; transform: translateX(-50%); margin: 0; width: min(560px, 92vw); max-height: 60vh; padding: 0; display: flex; flex-direction: column; }
  input { margin: 8px; padding: 6px 10px; font-size: 14px; }
  ul { list-style: none; margin: 0; padding: 0 4px 6px; overflow-y: auto; }
  li { display: flex; align-items: center; gap: 12px; padding: 5px 10px; border-radius: 4px; cursor: pointer; }
  li[aria-selected='true'] { background: var(--bg3); }
  li.none { cursor: default; }
  .label { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  kbd { flex: none; color: var(--muted); font-family: var(--mono); font-size: 11px; }
</style>
