<script lang="ts">
  import { ui, api, ApiError } from './state.svelte'

  const setup = ui.view === 'setup'
  let password = $state('')
  let confirm = $state('')
  let code = $state('')
  let err = $state('')
  let busy = $state(false)
  let needTotp = $state(ui.totp)

  async function submit(e: SubmitEvent) {
    e.preventDefault()
    err = ''
    if (setup && password !== confirm) return (err = 'Passwords do not match')
    busy = true
    try {
      if (setup) await api('POST', '/api/auth/setup', { password })
      else await api('POST', '/api/auth/login', needTotp && code ? { password, totp: code } : { password })
      ui.view = 'main'
    } catch (e) {
      if (e instanceof ApiError && e.data.totp) needTotp = true
      err = e instanceof ApiError && e.status === 429 ? 'Too many attempts. Wait a minute and try again.' : (e as Error).message
    } finally {
      busy = false
    }
  }
</script>

<div class="center">
  <form class="card" onsubmit={submit}>
    <h1>Jumpdeck</h1>
    {#if setup}<p class="muted">First run: choose the password that protects this workspace. To recover an installation, set a temporary password here, then open Settings → Backup & restore.</p>{/if}
    {#if ui.view === 'reauth'}<p class="muted">Session expired. Log in to continue. Unsaved edits are still open; save them after logging in.</p>{/if}
    <label>
      Password
      <!-- svelte-ignore a11y_autofocus -->
      <input type="password" bind:value={password} required minlength={setup ? 8 : undefined} autocomplete={setup ? 'new-password' : 'current-password'} autofocus />
    </label>
    {#if setup}
      <label>Confirm password <input type="password" bind:value={confirm} required autocomplete="new-password" /></label>
    {/if}
    {#if needTotp && !setup}
      <label>
        Authenticator code
        <input bind:value={code} inputmode="numeric" autocomplete="one-time-code" pattern={'[0-9]{6}'} maxlength="6" required />
      </label>
    {/if}
    {#if err}<p class="error" role="alert">{err}</p>{/if}
    <button class="primary" disabled={busy}>{setup ? 'Set password' : 'Log in'}</button>
  </form>
</div>
