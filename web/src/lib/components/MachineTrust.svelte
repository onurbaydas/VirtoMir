<script lang="ts">
  // The proof of a confidential machine (ADR-0122), shown on the hardware tab.
  import { errorText } from '../api'
  import { attestation, partNames, type MachineTrust } from '../attestation'
  import '../deck.css'
  import { t } from '../i18n.svelte'
  import { session } from '../session.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  let { uuid, name, kind, active }: { uuid: string; name: string; kind: string; active: boolean } = $props()
  let m = $state<MachineTrust | null>(null)
  let error = $state('')
  let busy = $state(false)
  let able = $derived(kind === 'sev-snp' || kind === 'tdx')

  async function check() {
    busy = true
    error = ''
    try {
      m = await attestation.machine(uuid)
    } catch (e) {
      m = null
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<div class="deck"><section class="ui-panel card">
  <h3>{t('Proof of protection')} <span class="tag">{t('experimental')}</span></h3>
  {#if !able}
    <p class="muted">{t('The memory is encrypted, but this kind of protection has no report a machine could show. AMD SEV-SNP and Intel TDX have one.')}</p>
  {:else}
    <p class="muted">{t('The processor signs for this machine that its memory is encrypted, that the host cannot look in, and what it was started from. The signature is checked with the certificates of AMD or Intel.')}</p>
    {#if m}
      <p>
        <span class="pill {m.state === 'trusted' ? '' : 'drop'}">{m.state === 'trusted' ? t('Trusted') : m.state === 'changed' ? t('Changed') : t('No proof')}</span>
        {#if m.state === 'changed'}{t('Genuine, but something else was started: {parts}.', { parts: partNames(m.parts) })}
        {:else if m.state === 'failed'}{m.why}
        {:else if m.first}{t('Genuine. This is the first check; later ones are compared with it.')}
        {:else}{t('Genuine, and started from the same as before.')}{/if}
      </p>
      {#if m.proven}
        <p class="muted small">{m.proven.kind} · {t('firmware')} <code>{m.proven.parts.firmware?.slice(0, 24)}…</code>{#if m.proven.parts.kernel}{' '}· {t('kernel or its command line')} <code>{m.proven.parts.kernel.slice(0, 24)}…</code>{/if}</p>
        {#each m.proven.warnings as w (w)}<p class="muted small">{w}</p>{/each}
      {/if}
    {/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    <div class="row">
      <button class="ui-btn" disabled={busy || !active || !session.can('operator')} title={active ? session.why('operator') : t('The machine has to run.')} onclick={check}>{busy ? t('Checking…') : t('Check now')}</button>
      {#if m?.state === 'changed' && m.digest}
        {@const digest = m.digest}
        <ConfirmButton label={t('Accept')} confirm={t('This change was ours')} disabled={!session.can('admin')} title={session.why('admin')} failure={t('Could not accept it')} run={async () => { m = await attestation.acceptMachine(uuid, digest) }} />
      {/if}
    </div>
    <p class="muted small">{t('This host checks here. Who does not trust the host checks from another computer:')} <code>virtomir attest machine {name}</code></p>
  {/if}
</section></div>

<style>
  p { margin: 0 0 8px; }
  .row { display: flex; gap: 8px; margin-bottom: 8px; }
  code { overflow-wrap: anywhere; }
</style>
