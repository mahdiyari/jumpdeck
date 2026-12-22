<script lang="ts">
  import { onMount } from 'svelte'
  import { trackViewport } from './viewport.svelte'
  import { ui, api } from './state.svelte'
  import Login from './Login.svelte'
  import Workspace from './Workspace.svelte'
  import HostKeyDialog from './HostKeyDialog.svelte'
  import AskDialog from './AskDialog.svelte'
  import Toasts from './Toasts.svelte'

  onMount(trackViewport)
  let bootError = $state('')

  function boot() {
    bootError = ''
    api<{ setup: boolean; authed: boolean; totp: boolean }>('GET', '/api/auth/state').then(
      (s) => {
        ui.totp = s.totp
        ui.view = !s.setup ? 'setup' : s.authed ? 'main' : 'login'
      },
      (e) => (bootError = e.message),
    )
  }
  boot()
</script>

{#if ui.view === 'main' || ui.view === 'reauth'}
  <Workspace />
{:else if ui.view === 'restored'}
  <div class="center">
    <div class="card">
      <h1>Backup restored</h1>
      <p>Jumpdeck is restarting. Use the password and authenticator from the time of the backup.</p>
      {#if ui.keyMismatch}<p class="warning">The unattended unlock key belongs to a different vault. Move it aside before logging in to generate a new key.</p>{/if}
      <button class="primary" onclick={() => location.reload()}>Continue to login</button>
    </div>
  </div>
{:else if ui.view === 'updating'}
  <div class="center">
    <div class="card" role="status">
      <h1>Updating</h1>
      <p>Jumpdeck is restarting. The login page opens when it's back.</p>
      <p class="muted">Usually a few seconds. If nothing happens for a minute, check Jumpdeck's log on the server.</p>
    </div>
  </div>
{:else if ui.view !== 'boot'}
  {#key ui.view}<Login />{/key}
{:else if bootError}
  <div class="center">
    <div class="card">
      <p class="error">Cannot reach Jumpdeck: {bootError}</p>
      <button onclick={boot}>Retry</button>
    </div>
  </div>
{/if}

{#if ui.view === 'reauth'}
  <!-- Keep editor buffers mounted, but make the workspace and any open dialogs inaccessible. -->
  <dialog class="reauth" aria-label="Log in again" oncancel={(e) => e.preventDefault()}
    {@attach (d) => { d.showModal(); return () => d.close() }}>
    <Login />
  </dialog>
{:else if ui.hostkeys[0]}
  {#key ui.hostkeys[0]}<HostKeyDialog item={ui.hostkeys[0]} />{/key}
{:else if ui.asks[0]}
  {#key ui.asks[0]}<AskDialog q={ui.asks[0]} />{/key}
{/if}
<Toasts />

<style>
  .reauth { width: 320px; border: 0; }
  .reauth :global(.card) { width: 100%; }
  .reauth::backdrop { background: var(--bg); }
</style>
