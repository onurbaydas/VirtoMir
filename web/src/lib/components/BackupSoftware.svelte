<script lang="ts">
  // Other backup software (Bareos, commercial products) reads the machines through the backup
  // API: a token for it, and what it reads right now.
  import Copy from '@lucide/svelte/icons/copy'
  import { api, errorText } from '../api'
  import { copy } from '../machine'
  import { t } from '../i18n.svelte'
  import { list } from '../reply'
  import { formatBytes } from '../format'
  import { toasts } from '../toast.svelte'
  import { session } from '../session.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  interface Session {
    id: string
    machine: string
    uuid: string
    client: string
    started: string
    live: boolean
    incremental: boolean
    disks: { target: string; sizeBytes: number }[]
  }
  let sessions = $state<Session[]>([])
  const load = () =>
    api
      .get<{ sessions?: Session[] | null }>('/api/v1/backup-sessions')
      .then((r) => (sessions = list(r.sessions)))
      .catch(() => (sessions = []))
  $effect(() => {
    void load()
    const timer = setInterval(load, 10_000)
    return () => clearInterval(timer)
  })

  let open = $state(false)
  let name = $state('')
  let secret = $state('')
  let fingerprint = $state('')
  let busy = $state(false)
  let error = $state('')
  function start() {
    name = 'backup'
    secret = error = ''
    open = true
  }
  async function create(e: SubmitEvent) {
    e.preventDefault()
    busy = true
    error = ''
    try {
      secret = (await api.createToken(name, 'backup', 0)).secret
      fingerprint = (await api.get<{ fingerprint?: string }>('/api/v1/tokens').catch(() => ({ fingerprint: '' }))).fingerprint ?? ''
    } catch (err) {
      error = errorText(err)
    } finally {
      busy = false
    }
  }
  async function end(s: Session) {
    try {
      await api.delete(`/api/v1/domains/${s.uuid}/backup-sessions/${s.id}?result=failed`)
      toasts.push({ kind: 'info', title: t('Reading of {name} stopped', { name: s.machine }) })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not stopped'), detail: errorText(e) })
    }
    await load()
  }
</script>

<section class="ui-panel card">
  <header>
    <div>
      <h2>{t('Other backup software')}</h2>
      <p class="hint">
        {t('Bareos and other products can read the machines through the backup API: whole disks, or only what changed since the last time.')}
        <a href="https://github.com/onurbaydas/VirtoMir/blob/main/docs/backup-products.md" target="_blank" rel="noopener">{t('Which products, and how')}</a>
      </p>
    </div>
    <button class="ui-btn" disabled={!session.info?.user} title={session.info?.user ? '' : t('Tokens need sign-in to be on.')} onclick={start}>{t('Create a backup token')}</button>
  </header>
  {#each sessions as s (s.id)}
    <div class="row">
      <span><strong>{s.machine}</strong> <span class="hint">{t('read by {client}', { client: s.client })} · {s.incremental ? t('only changes') : formatBytes(list(s.disks).reduce((n, d) => n + d.sizeBytes, 0))}</span></span>
      <ConfirmButton label={t('Stop')} confirm={t('Stop it?')} run={() => end(s)} />
    </div>
  {/each}
</section>

<Dialog {open} title={secret ? t('The backup token') : t('Create a backup token')} onclose={() => (open = false)} width={520}>
  {#if secret}
    <p>{t('Copy it now — VirtoMir only keeps a hash and cannot show it again.')}</p>
    <div class="secret mono">{secret}</div>
    <button class="ui-btn" onclick={() => copy(secret, 'Token')}><Copy size={14} /> {t('Copy token')}</button>
    {#if fingerprint}<p class="hint">{t('SHA-256 of this host\'s certificate, if the product asks for it:')}</p><div class="secret mono">{fingerprint}</div>{/if}
  {:else}
    <form id="backup-token" onsubmit={create}>
      <label class="ui-field">
        <span class="label">{t('Name')}</span>
        <input class="ui-input" bind:value={name} required maxlength="64" />
      </label>
      <p class="hint">{t('It can read the disks of every machine and restore them as new ones, nothing else. Give each product its own token: its name keeps their records of changes apart.')}</p>
      {#if error}<div class="ui-error-box">{error}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    {#if secret}
      <button class="ui-btn primary" onclick={() => (open = false)}>{t('Done')}</button>
    {:else}
      <button class="ui-btn ghost" onclick={() => (open = false)}>{t('Cancel')}</button>
      <button class="ui-btn primary" form="backup-token" disabled={busy || !name.trim()}>{t('Create token')}</button>
    {/if}
  {/snippet}
</Dialog>

<style>
  header,
  .row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
  }
  h2 {
    margin: 0 0 4px;
    font-size: 15px;
  }
  .row {
    padding: 8px 2px;
    margin-top: 10px;
    border-top: 1px solid var(--border);
  }
  .secret {
    margin: 10px 0;
    padding: 10px 12px;
    overflow-wrap: anywhere;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
    background: var(--surface-2);
  }
</style>
