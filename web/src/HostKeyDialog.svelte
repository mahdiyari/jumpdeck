<script lang="ts">
  import Modal from './Modal.svelte'
  import { ui, type HostKey } from './state.svelte'

  let { item }: { item: { info: HostKey; resolve: (ok: boolean) => void } } = $props()
  const k = $derived(item.info)
  let ok = false
  let wait = $state(5) // seconds before a changed key can be trusted, so the warning gets read

  $effect(() => {
    const t = setInterval(() => --wait || clearInterval(t), 1000)
    return () => clearInterval(t)
  })

  function done() {
    item.resolve(ok)
    ui.hostkeys.shift()
  }
</script>

{#if k.kind === 'changed'}
  <Modal title="Host key changed!" danger onclose={done}>
    <p class="error"><strong>The host key for {k.host}:{k.port} does not match the one you trusted.</strong> Someone may be intercepting the connection (man-in-the-middle). Jumpdeck refused to connect.</p>
    <dl class="kv">
      <dt>Trusted</dt><dd><code>{k.knownFingerprint}</code></dd>
      <dt>Offered</dt><dd><code>{k.fingerprint}</code> ({k.keyType})</dd>
    </dl>
    <p class="muted">Only trust the new key if you know why it changed, for example because the server was reinstalled. It replaces the old one.</p>
    <form method="dialog" class="row end">
      <button>Cancel</button>
      <button class="danger" disabled={wait > 0} onclick={() => (ok = true)}>Trust new key &amp; connect{wait > 0 ? ` (${wait})` : ''}</button>
    </form>
  </Modal>
{:else}
  <Modal title="Unknown host key" onclose={done}>
    <p>First connection to <strong>{k.host}:{k.port}</strong>. Verify the fingerprint before trusting it.</p>
    <dl class="kv">
      <dt>Key type</dt><dd><code>{k.keyType}</code></dd>
      <dt>Fingerprint</dt><dd><code>{k.fingerprint}</code></dd>
    </dl>
    <form method="dialog" class="row end">
      <button>Cancel</button>
      <button class="primary" onclick={() => (ok = true)}>Trust &amp; connect</button>
    </form>
  </Modal>
{/if}

<style>
  button.danger { background: var(--bad); border-color: var(--bad); color: var(--on-color); }
</style>
