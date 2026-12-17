<script lang="ts">
  import { ui, api } from './state.svelte'
  import Login from './Login.svelte'
  import Workspace from './Workspace.svelte'
  import HostKeyDialog from './HostKeyDialog.svelte'
  import AskDialog from './AskDialog.svelte'
  import Toasts from './Toasts.svelte'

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

{#if ui.view === 'main'}
  <Workspace />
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

{#if ui.hostkeys[0]}
  {#key ui.hostkeys[0]}<HostKeyDialog item={ui.hostkeys[0]} />{/key}
{:else if ui.asks[0]}
  {#key ui.asks[0]}<AskDialog q={ui.asks[0]} />{/key}
{/if}
<Toasts />
