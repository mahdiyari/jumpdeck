<script lang="ts">
  import Modal from './Modal.svelte'
  import { ui, type Ask } from './state.svelte'

  let { q }: { q: Ask } = $props()
  // svelte-ignore state_referenced_locally
  let value = $state(q.input ?? '')
  let chosen = ''
  let form: HTMLFormElement

  // Focus comes from autofocus: showModal() runs after this and focuses that element (else the close button).
  function select(el: HTMLInputElement) {
    el.setSelectionRange(...(q.select ?? [0, el.value.length]))
  }

  function enter(e: KeyboardEvent) {
    if (e.key !== 'Enter' || e.isComposing) return
    e.preventDefault()
    form.querySelector<HTMLButtonElement>('button.primary, button.danger')?.click()
  }

  function done() {
    q.resolve(chosen ? { button: chosen, value } : null)
    ui.asks.shift()
  }
</script>

<Modal title={q.title} danger={q.danger} onclose={done}>
  {#if q.message}<p class="ask-msg">{q.message}</p>{/if}
  {#if q.list?.length}
    <ul class="ask-list">
      {#each q.list.slice(0, 8) as l, i (i)}<li class="mono">{l}</li>{/each}
      {#if q.list.length > 8}<li class="muted">and {q.list.length - 8} more</li>{/if}
    </ul>
  {/if}
  {#if q.input !== undefined}
    <!-- A password manager saving a secret files it under this name, so it never autofills the Jumpdeck login. -->
    {#if q.secret}<input hidden autocomplete="username" value={q.title} />{/if}
    <!-- svelte-ignore a11y_autofocus (the dialog's only field, opened by the user's own action) -->
    <input class="ask-input" type={q.secret ? 'password' : 'text'} bind:value aria-label={q.title} spellcheck="false" autocomplete={q.secret ? 'current-password' : 'off'} autocapitalize="off" autocorrect="off" enterkeyhint="done" autofocus use:select onkeydown={enter} />
  {/if}
  <form method="dialog" class="row end" bind:this={form}>
    {#each q.buttons as b (b.value)}
      <button class:primary={b.primary} class:danger={b.danger} onclick={() => (chosen = b.value)}>{b.label}</button>
    {/each}
  </form>
</Modal>

<style>
  .ask-msg { margin: 0 0 8px; overflow-wrap: anywhere; }
  .ask-list { margin: 0 0 8px; padding-left: 18px; max-height: calc(var(--usable-h) * 0.4); overflow: auto; }
  .ask-list li { white-space: pre-wrap; overflow-wrap: anywhere; }
  .ask-input { width: 100%; margin-bottom: 8px; }
  button.danger { background: var(--bad); border-color: var(--bad); color: var(--on-color); }
  :global(:root[data-compact]) form button { flex: 1 1 110px; }
</style>
