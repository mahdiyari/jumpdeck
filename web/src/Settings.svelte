<script lang="ts">
  import { onMount } from 'svelte'
  import Modal from './Modal.svelte'
  import { ui, api, fail, toast, type Credential } from './state.svelte'
  import { copyText } from './util'

  type Known = { host: string; port: number; keyType: string; fingerprint: string; firstSeen: number }
  type CredForm = { id?: number; name: string; kind: 'key' | 'password'; secret: string; passphrase: string }

  let { onclose }: { onclose: () => void } = $props()

  let totp = $state(ui.totp)
  let creds = $state<Credential[]>([])
  let known = $state<Known[]>([])
  let pw = $state({ old: '', new: '', confirm: '' })
  let totpSetup = $state<{ secret: string; uri: string } | null>(null)
  let totpCode = $state('')
  let totpPw = $state('')
  let cf = $state<CredForm | null>(null)

  const loadCreds = () => api<Credential[]>('GET', '/api/credentials').then((r) => (creds = r), fail)
  const loadKnown = () => api<Known[]>('GET', '/api/known_hosts').then((r) => (known = r), fail)

  onMount(() => {
    api<{ totp: boolean }>('GET', '/api/auth/state').then((s) => (totp = ui.totp = s.totp), fail)
    loadCreds()
    loadKnown()
  })

  async function changePassword(e: SubmitEvent) {
    e.preventDefault()
    if (pw.new !== pw.confirm) return fail(new Error('New passwords do not match'))
    try {
      await api('POST', '/api/auth/password', { old: pw.old, new: pw.new })
      pw = { old: '', new: '', confirm: '' }
      toast('Password changed')
    } catch (e) {
      fail(e)
    }
  }

  async function startTotp() {
    try {
      totpSetup = await api('POST', '/api/auth/totp/setup')
    } catch (e) {
      fail(e)
    }
  }

  async function enableTotp(e: SubmitEvent) {
    e.preventDefault()
    try {
      await api('POST', '/api/auth/totp/enable', { code: totpCode })
      totp = ui.totp = true
      totpSetup = null
      totpCode = ''
      toast('Two-factor authentication enabled')
    } catch (e) {
      fail(e)
    }
  }

  async function disableTotp(e: SubmitEvent) {
    e.preventDefault()
    try {
      await api('POST', '/api/auth/totp/disable', { password: totpPw })
      totp = ui.totp = false
      totpPw = ''
      toast('Two-factor authentication disabled')
    } catch (e) {
      fail(e)
    }
  }

  async function saveCred(e: SubmitEvent) {
    e.preventDefault()
    const { id, name, kind, secret, passphrase } = cf!
    const pass = kind === 'key' && passphrase ? { passphrase } : {}
    try {
      if (id) await api('PUT', `/api/credentials/${id}`, { name, secret, ...pass })
      else await api('POST', '/api/credentials', { name, kind, secret, ...pass })
      cf = null
      loadCreds()
    } catch (e) {
      fail(e)
    }
  }

  async function delCred(c: Credential) {
    if (!confirm(`Delete credential "${c.name}"?`)) return
    await api('DELETE', `/api/credentials/${c.id}`).catch(fail)
    loadCreds()
  }

  async function delKnown(k: Known) {
    if (!confirm(`Forget the host key of ${k.host}:${k.port}? The next connection will ask you to trust it again.`)) return
    await api('DELETE', `/api/known_hosts?host=${encodeURIComponent(k.host)}&port=${k.port}`).catch(fail)
    loadKnown()
  }
</script>

<Modal title="Settings" {onclose} wide>
  <section>
    <h3>Password</h3>
    <form class="form" onsubmit={changePassword}>
      <label>Current password <input type="password" bind:value={pw.old} required autocomplete="current-password" /></label>
      <div class="row">
        <label class="grow">New password <input type="password" bind:value={pw.new} required minlength="8" autocomplete="new-password" /></label>
        <label class="grow">Confirm <input type="password" bind:value={pw.confirm} required autocomplete="new-password" /></label>
      </div>
      <div class="row end"><button class="primary">Change password</button></div>
    </form>
  </section>

  <section>
    <h3>Two-factor authentication (TOTP)</h3>
    {#if totp}
      <form class="form" onsubmit={disableTotp}>
        <p class="muted">Enabled. Enter your password to disable it.</p>
        <div class="row">
          <label class="grow">Password <input type="password" bind:value={totpPw} required autocomplete="current-password" /></label>
          <button>Disable TOTP</button>
        </div>
      </form>
    {:else if totpSetup}
      <form class="form" onsubmit={enableTotp}>
        <p class="muted">Add this to your authenticator app, then enter the code it shows.</p>
        <dl class="kv">
          <dt>Secret</dt>
          <dd><code>{totpSetup.secret}</code> <button type="button" class="icon" aria-label="Copy secret" onclick={() => copyText(totpSetup!.secret)}>⧉</button></dd>
          <dt>URI</dt>
          <dd><code class="wrap">{totpSetup.uri}</code> <button type="button" class="icon" aria-label="Copy URI" onclick={() => copyText(totpSetup!.uri)}>⧉</button></dd>
        </dl>
        <div class="row">
          <label class="grow">Code <input bind:value={totpCode} inputmode="numeric" autocomplete="one-time-code" pattern={'[0-9]{6}'} maxlength="6" required /></label>
          <button type="button" onclick={() => (totpSetup = null)}>Cancel</button>
          <button class="primary">Enable</button>
        </div>
      </form>
    {:else}
      <p class="muted">Disabled. <button onclick={startTotp}>Set up TOTP</button></p>
    {/if}
  </section>

  <section>
    <h3>Credentials</h3>
    {#if creds.length}
      <table>
        <tbody>
          {#each creds as c (c.id)}
            <tr>
              <td>{c.name}</td>
              <td class="muted">{c.kind}</td>
              <td class="pubkey">
                {#if c.publicKey}
                  <code title={c.publicKey}>{c.publicKey}</code>
                  <button class="icon" title="Copy public key" aria-label="Copy public key of {c.name}" onclick={() => copyText(c.publicKey)}>⧉</button>
                {/if}
              </td>
              <td class="row-actions always">
                <button onclick={() => (cf = { id: c.id, name: c.name, kind: c.kind, secret: '', passphrase: '' })}>Edit</button>
                <button onclick={() => delCred(c)}>Delete</button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    {:else}
      <p class="muted">No credentials.</p>
    {/if}
    {#if cf}
      <form class="form boxed" onsubmit={saveCred}>
        <div class="row">
          <label class="grow">Name <input bind:value={cf.name} required /></label>
          <label>
            Kind
            <select bind:value={cf.kind} disabled={!!cf.id}>
              <option value="key">Private key</option>
              <option value="password">Password</option>
            </select>
          </label>
        </div>
        {#if cf.kind === 'key'}
          <label>
            Private key (PEM){cf.id ? ', leave empty to keep' : ''}
            <textarea bind:value={cf.secret} rows="6" required={!cf.id} spellcheck="false" placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"></textarea>
          </label>
          <label>Passphrase (only for encrypted keys) <input type="password" bind:value={cf.passphrase} autocomplete="off" /></label>
        {:else}
          <label>
            Password{cf.id ? ', leave empty to keep' : ''}
            <input type="password" bind:value={cf.secret} required={!cf.id} autocomplete="off" />
          </label>
        {/if}
        <div class="row end">
          <button type="button" onclick={() => (cf = null)}>Cancel</button>
          <button class="primary">Save</button>
        </div>
      </form>
    {:else}
      <div class="row end"><button onclick={() => (cf = { name: '', kind: 'key', secret: '', passphrase: '' })}>+ Add credential</button></div>
    {/if}
  </section>

  <section>
    <h3>Known hosts</h3>
    {#if known.length}
      <table>
        <tbody>
          {#each known as k (`${k.host}:${k.port}`)}
            <tr>
              <td class="mono">{k.host}:{k.port}</td>
              <td class="muted">{k.keyType}</td>
              <td class="mono">{k.fingerprint}</td>
              <td class="muted">{new Date(k.firstSeen * 1000).toLocaleDateString()}</td>
              <td class="row-actions always"><button onclick={() => delKnown(k)}>Delete</button></td>
            </tr>
          {/each}
        </tbody>
      </table>
    {:else}
      <p class="muted">No trusted host keys yet.</p>
    {/if}
  </section>
</Modal>
