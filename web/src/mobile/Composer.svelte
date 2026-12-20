<script lang="ts">
  import { tick } from 'svelte'
  import Modal from '../Modal.svelte'
  import { hostName } from '../state.svelte'
  import CommandPicker, { commandError } from '../term/CommandPicker.svelte'

  let { hostId, value = $bindable(), insert, onclose }: {
    hostId: number
    value: string
    insert: (command: string) => string | undefined
    onclose: () => void
  } = $props()

  let field: HTMLTextAreaElement
  let picking = $state(false)
  let error = $state('')

  function add(text: string) {
    field.focus()
    // Native editing keeps the insertion in the field's undo stack where supported.
    if (document.activeElement !== field || !document.execCommand('insertText', false, text)) {
      field.setRangeText(text, field.selectionStart, field.selectionEnd, 'end')
    }
    value = field.value
    error = ''
  }

  function submit() {
    error = commandError(value) ?? insert(value) ?? ''
    if (!error) {
      value = ''
      onclose()
    }
  }
</script>

<Modal title="Compose · {hostName(hostId)}" {onclose}>
  <div class="form">
    <!-- svelte-ignore a11y_autofocus (Compose explicitly requests a local editing field) -->
    <textarea bind:this={field} bind:value rows="5" aria-label="Command draft" autofocus
      spellcheck="false" autocorrect="off" autocapitalize="off" autocomplete="off" oninput={() => (error = '')}></textarea>
    <div class="keys" role="group" aria-label="Shell punctuation">
      {#each ['|', '"', "'", '/', '-', '~', '\\', '_', '$', '&', '>', '<', ';', '*', '`'] as key (key)}
        <button onpointerdown={(e) => e.preventDefault()} onclick={() => add(key)}>{key}</button>
      {/each}
    </div>
    {#if error}<span class="error" role="alert">{error}</span>{/if}
    <div class="row">
      <button onclick={() => (picking = true)}>History and snippets</button>
      <button class="primary" disabled={!value} onclick={submit}>Insert</button>
    </div>
  </div>
</Modal>

{#if picking}
  <CommandPicker {hostId} composing insert={(text) => { tick().then(() => add(text)); return undefined }} onclose={() => (picking = false)} />
{/if}

<style>
  textarea { resize: none; height: clamp(68px, var(--usable-h) * .32, 240px); font: 16px/1.5 var(--mono); }
  .keys { display: flex; gap: 4px; overflow-x: auto; overscroll-behavior-x: contain; }
  .keys button { flex: 1 0 44px; min-height: 44px; font: 17px var(--mono); }
  .row { justify-content: space-between; }
  .primary { min-width: 84px; }
</style>
