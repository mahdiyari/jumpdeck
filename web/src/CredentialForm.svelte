<script lang="ts">
  import { ui, api, askOk, fail, type Credential } from './state.svelte'

  // cred: the credential to edit (an empty secret keeps it), else a new one.
  let { cred, onclose, onsaved }: { cred?: Credential; onclose: () => void; onsaved: (c: Credential) => void } = $props()

  const init = (c = cred) => ({ name: c?.name ?? '', kind: c?.kind ?? 'key', secret: '', passphrase: '' })
  let f = $state(init())
  let busy = $state(false)

  async function save(e: SubmitEvent) {
    e.preventDefault()
    const { name, kind, secret, passphrase } = f
    if (cred && secret && ui.hosts.some((h) => h.credentialId === cred.id) &&
        !await askOk('Replace credential?', 'This disconnects hosts using this credential and any connections through them. Plain shells end.', 'Save and disconnect', true)) return
    const pass = kind === 'key' && passphrase ? { passphrase } : {}
    busy = true
    try {
      onsaved(cred
        ? await api<Credential>('PUT', `/api/credentials/${cred.id}`, { name, secret, ...pass })
        : await api<Credential>('POST', '/api/credentials', { name, kind, secret, ...pass }))
    } catch (e) {
      fail(e)
    } finally {
      busy = false
    }
  }
</script>

<form class="form" onsubmit={save} autocapitalize="off" autocorrect="off">
  <div class="row">
    <label class="grow">Name <input bind:value={f.name} required /></label>
    <label>
      Kind
      <select bind:value={f.kind} disabled={!!cred}>
        <option value="key">Private key</option>
        <option value="password">Password</option>
      </select>
    </label>
  </div>
  {#if f.kind === 'key'}
    <label>
      Private key (PEM){cred ? ', leave empty to keep' : ''}
      <textarea bind:value={f.secret} rows="6" required={!cred} spellcheck="false" autocomplete="off" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"></textarea>
    </label>
    <label>Passphrase (only for encrypted keys) <input type="password" bind:value={f.passphrase} autocomplete="off" /></label>
  {:else}
    <label>
      Password{cred ? ', leave empty to keep' : ''}
      <input type="password" bind:value={f.secret} required={!cred} autocomplete="off" />
    </label>
  {/if}
  <div class="row end">
    <button type="button" onclick={onclose}>Cancel</button>
    <button class="primary" disabled={busy}>Save</button>
  </div>
</form>
