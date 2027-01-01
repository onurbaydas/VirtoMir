<script lang="ts">
  // The boot trust tab of the compliance page (ADR-0122): what the other hosts proved.
  import RefreshCw from '@lucide/svelte/icons/refresh-cw'
  import { errorText } from '../api'
  import { attestation, differences, verdict, type Attestation, type HostTrust, type Trust } from '../attestation'
  import '../deck.css'
  import { ago } from '../format'
  import { t } from '../i18n.svelte'
  import { copy } from '../machine'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  let v = $state<Attestation | null>(null)
  let error = $state('')
  let busy = $state(false)
  const STATES: Record<Trust, { label: string; cls: string }> = {
    trusted: { label: t('Trusted'), cls: '' },
    changed: { label: t('Changed'), cls: 'drop' },
    other: { label: t('Another TPM'), cls: 'drop' },
    failed: { label: t('No proof'), cls: 'drop' },
    none: { label: t('No TPM'), cls: 'off' },
    unmeasured: { label: t('Not measured'), cls: 'off' },
    unreachable: { label: t('Not reachable'), cls: 'warn' },
  }
  const COMMAND = 'virtomir attest'

  async function load(now = false) {
    busy = true
    try {
      v = now ? await attestation.check() : await attestation.get()
      error = ''
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
  $effect(() => void load())
  async function accept(h: HostTrust) {
    const r = await attestation.accept(h)
    v = r.attestation
    if (r.failed.length) toasts.push({ kind: 'error', title: t('Not accepted by {hosts}', { hosts: r.failed.map((f) => f.host).join(', ') }), detail: r.failed.map((f) => f.error).join('; ') })
    else toasts.push({ kind: 'info', title: t('{name}: accepted', { name: h.name }) })
  }
</script>

{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if v}
  <div class="deck"><section class="ui-panel card">
    <div class="head">
      <h2>{t('What the hosts started')} <span class="tag">{t('experimental')}</span></h2>
      {#if !v.alone}<button class="ui-btn" disabled={busy || !session.can('operator')} title={session.why('operator')} onclick={() => load(true)}><RefreshCw size={14} /> {t('Check now')}</button>{/if}
    </div>
    <p class="muted">{t('A TPM writes down which firmware, boot loader and kernel a host started, and signs it. The hosts check each other every ten minutes; a change raises an alert.')}</p>
    {#if v.alone}
      <p>{t('This host is in no cluster, and a host cannot judge itself. Check it from your own computer with the command-line client, which remembers what it saw:')}</p>
      <p><code>{COMMAND}</code> <button class="ui-btn sm" onclick={() => copy(COMMAND, t('Command'))}>{t('Copy')}</button></p>
    {:else}
      <p class="muted small">{t('As seen by {host}. Open VirtoMir on another host to see what it thinks of this one.', { host: v.host })}</p>
      {#each v.hosts as h (h.id)}
        {@const d = differences(h)}
        <div class="host">
          <span class="pill {STATES[h.state]?.cls}">{STATES[h.state]?.label ?? h.state}</span>
          <div>
            <strong>{h.name}</strong>
            <p>{verdict(h)}</p>
            {#if h.state === 'changed'}<p class="muted">{t('Normal after an update of the firmware or kernel, or a change of its settings. If nobody did that, find out before you accept it.')}</p>{/if}
            {#if d.now.length || d.before.length || d.other.length}
              <ul>
                {#each d.now as l (l)}<li><span class="muted">{t('Now')}:</span> <code>{l}</code></li>{/each}
                {#each d.before as l (l)}<li><span class="muted">{t('Before')}:</span> <code>{l}</code></li>{/each}
                {#each d.other as l (l)}<li><span class="muted">{t('Same name, other contents')}:</span> <code>{l}</code></li>{/each}
              </ul>
            {/if}
            <p class="muted small">
              {t('checked {when}', { when: ago(Date.now() - Date.parse(h.at)) })}{#if h.state !== 'trusted' && h.good}{' '}· {t('last trusted {when}', { when: ago(Date.now() - Date.parse(h.good)) })}{/if}{#if h.secureBoot === 'on'}{' '}· {t('Secure Boot on')}{:else if h.secureBoot === 'off'}{' '}· {t('Secure Boot off')}{/if}{#if h.maker}{' '}· TPM: {h.maker}{/if}
            </p>
          </div>
          {#if (h.state === 'changed' || h.state === 'other') && h.digest}
            <ConfirmButton label={t('Accept')} confirm={t('This change was ours')} disabled={!session.can('admin')} title={session.why('admin')} failure={t('Could not accept it')} run={() => accept(h)} />
          {/if}
        </div>
      {:else}
        <p class="muted">{t('The other hosts are asked within a minute.')}</p>
      {/each}
    {/if}
    <p class="muted small">{v.noTpm ? t('{host} itself: no TPM 2.0 that can be used, so it can prove nothing to others.', { host: v.host }) : t('{host} itself has a TPM and answers the others.', { host: v.host })}</p>
  </section></div>
{:else if !error}
  <p class="muted">{t('Loading…')}</p>
{/if}

<style>
  p { margin: 0 0 6px; }
  .head { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 10px; }
  .host { display: grid; grid-template-columns: 110px 1fr auto; gap: 12px; align-items: start; padding: 12px 0; border-top: 1px solid var(--border); }
  .host .pill { justify-self: start; }
  ul { margin: 0 0 6px; padding-left: 18px; }
  code { overflow-wrap: anywhere; }
  @media (max-width: 600px) { .host { grid-template-columns: 1fr; gap: 6px; } }
</style>
