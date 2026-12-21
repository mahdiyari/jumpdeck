<script lang="ts">
  import Modal from './Modal.svelte'
  import Icon from './Icon.svelte'
  import { dismiss, retry, transferState } from './transfers.svelte'

  let { onclose }: { onclose: () => void } = $props()
  const icons = { Upload: 'upload', Download: 'download', Copy: 'copy', Move: 'scissors' } as const
  const ordered = $derived([...transferState.running, ...transferState.items.filter((t) => t.status !== 'Active')])
</script>

<Modal title="Transfers" {onclose}>
  {#if ordered.length}
    <div class="summary">
      <span role="status" class="muted">{transferState.active} active · {transferState.failed} failed</span>
      <button class="link" disabled={ordered.length === transferState.active} title="Remove all finished transfers, including failed and cancelled ones" onclick={() => dismiss()}>Clear history</button>
    </div>
    <ul>
      {#each ordered as t (t)}
        {@const title = `${t.kind} ${t.label}`}
        <li>
          <div class="heading">
            <Icon name={icons[t.kind]} />
            <strong>{title}</strong>
            <div class="actions">
              {#if t.status === 'Active'}
                <button aria-label="Cancel {title}" onclick={t.cancel}>Cancel</button>
              {:else}
                {#if t.status !== 'Completed'}<button aria-label="Retry {title}" onclick={() => retry(t)}>Retry</button>{/if}
                <button class="icon" aria-label="Dismiss {title}" title="Remove from history" onclick={() => dismiss(t)}><Icon name="x" size={14} /></button>
              {/if}
            </div>
          </div>
          <div class="route mono"><span class="sr">From </span>{t.source} <span class="muted" aria-hidden="true">→</span> <span class="sr">to </span>{t.destination}</div>
          {#if t.status === 'Active'}
            <div class="meter">
              {#if t.frac === undefined}
                <progress aria-label={title}></progress>
              {:else}
                <progress aria-label={title} value={t.frac} max="1"></progress>
              {/if}
              {#if t.item}<span>{t.item}</span>
              {:else if t.frac !== undefined}<span>{Math.round(t.frac * 100)}%</span>{/if}
            </div>
          {/if}
          <div class="muted">
            <span class:complete={t.status === 'Completed'} class:error={t.status === 'Failed'} class:active={t.status === 'Active'}>
              {t.kind === 'Download' && t.status === 'Completed' ? 'Sent to browser' : t.status}
            </span>
            {#if t.step} · {t.frac === 1 && t.status === 'Active' ? 'Finishing…' : t.step}{/if}
          </div>
          {#if t.error}<div class="error" role="alert">{t.error}</div>{/if}
        </li>
      {/each}
    </ul>
  {:else}
    <p class="muted">No transfers yet. Upload, download, copy or move files in any workspace to see them here.</p>
  {/if}
</Modal>

<style>
  .summary, .heading, .actions, .meter { display: flex; align-items: center; gap: 8px; }
  .summary, .heading { flex-wrap: wrap; }
  .actions { margin-left: auto; }
  .summary { justify-content: space-between; padding-bottom: 6px; }
  ul { list-style: none; padding: 0; margin: 0; }
  li { padding: 10px 0; border-top: 1px solid var(--line); overflow-wrap: anywhere; }
  li:last-child { padding-bottom: 0; }
  strong { flex: 1 1 16ch; min-width: 0; }
  .route { margin: 4px 0; white-space: pre-wrap; }
  .meter { font-variant-numeric: tabular-nums; }
  progress { flex: 1; min-width: 0; accent-color: var(--accent); }
  :global(:root:is([data-compact], [data-touch])) .meter { flex-wrap: wrap; gap: 0; }
  :global(:root:is([data-compact], [data-touch])) progress { flex-basis: 100%; }
  .active { color: var(--accent); }
  .complete { color: var(--ok); }
</style>
