<script lang="ts">
  import { tick } from 'svelte'
  import { ui, api, ApiError } from './state.svelte'
  import { viewport } from './viewport.svelte'
  import { HTTPS_GUIDE, MANUAL } from './util'

  const setup = ui.view === 'setup'
  let password = $state('')
  let confirm = $state('')
  let code = $state('')
  let setupCode = $state('')
  let err = $state('')
  let busy = $state(false)
  let needTotp = $state(ui.totp)
  let codeField = $state<HTMLInputElement>()!

  // The last choice in this browser. Not in prefs: another open window would write its old value back.
  const KEEP = 'jd.keepSignedIn'
  const savedKeep = () => localStorage.getItem(KEEP) !== 'false'
  let keep = $state(savedKeep())

  async function submit(e: SubmitEvent) {
    e.preventDefault()
    if (busy) return
    err = ''
    if (setup && password !== confirm) return (err = 'Passwords do not match')
    busy = true
    try {
      if (setup) await api('POST', '/api/auth/setup', { password, keep, code: setupCode })
      else await api('POST', '/api/auth/login', needTotp && code ? { password, keep, totp: code } : { password, keep })
      ui.view = 'main'
    } catch (e) {
      err = e instanceof ApiError && e.status === 429 ? 'Too many attempts. Wait a minute and try again.' : (e as Error).message
      if (e instanceof ApiError && e.data.totp) {
        needTotp = true
        await tick()
        codeField.focus()
        codeField.select()
      }
    } finally {
      busy = false
    }
  }
</script>

<svelte:window onstorage={() => (keep = savedKeep())} />

<div class="center">
  <form class="card" method="post" onsubmit={submit} aria-busy={busy}>
    <h1>Jumpdeck</h1>
    <!-- The vault has one account; give password managers a stable name across setup and login. -->
    <input hidden name="username" autocomplete="username" value="Jumpdeck" />
    {#if !isSecureContext}<p class="warning">This page isn't using HTTPS. On a network you don't trust, others could read your password. <a href={HTTPS_GUIDE} target="_blank" rel="noreferrer">Set up HTTPS</a></p>{/if}
    {#if setup}
      <p class="muted">First run: enter the setup code from Jumpdeck's log and choose the password that protects this workspace. To recover an installation, set a temporary password here, then open Settings → Backup & restore.</p>
      <label>
        Setup code
        <!-- svelte-ignore a11y_autofocus -->
        <input class="mono" name="setup-code" bind:value={setupCode} required autocomplete="off" autocapitalize="characters" spellcheck="false" enterkeyhint="next" autofocus={!viewport.handheld} />
        <span>Shown by <code>docker compose logs</code>, <code>docker logs jumpdeck</code> or <code>journalctl -u jumpdeck</code>.</span>
      </label>
    {/if}
    {#if ui.view === 'reauth'}<p class="muted">Session expired. Log in to continue. Unsaved edits are still open; save them after logging in.</p>{/if}
    <label>
      Password
      <!-- svelte-ignore a11y_autofocus -->
      <input type="password" name="password" bind:value={password} required minlength={setup ? 8 : undefined}
        autocomplete={setup ? 'new-password' : 'current-password'} enterkeyhint={setup || needTotp ? 'next' : 'go'} autofocus={!setup && !viewport.handheld} />
    </label>
    {#if setup}
      <label>Confirm password <input type="password" name="confirm-password" bind:value={confirm} required autocomplete="new-password" enterkeyhint="go" /></label>
    {/if}
    {#if needTotp && !setup}
      <label>
        Authenticator code
        <input name="totp" bind:this={codeField} bind:value={code} inputmode="numeric" autocomplete="one-time-code" enterkeyhint="go" pattern={'[0-9]{6}'} maxlength="6" required />
        <span><a href="{MANUAL}#lost-authenticator" target="_blank" rel="noreferrer">Lost your authenticator?</a></span>
      </label>
    {/if}
    <label class="check"><input type="checkbox" checked={keep} onchange={(e) => localStorage.setItem(KEEP, String((keep = e.currentTarget.checked)))} aria-describedby="keep-hint" /> Keep me signed in</label>
    <p class="muted" id="keep-hint">{keep ? 'Until you log out or Jumpdeck restarts. Untick on devices you don’t trust.' : 'Until you close the browser, or after 7 days without use. On a shared device, log out: some browsers reopen signed in.'}</p>
    {#if err}<p class="error" role="alert">{err}</p>{/if}
    <button class="primary" disabled={busy}>{setup ? 'Set password' : 'Log in'}</button>
  </form>
</div>
