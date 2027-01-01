<script lang="ts">
  // A new machine from a moment of a journal, next to the original or in place of a lost one.
  import { api } from '../api'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { exact, journals } from '../journal'
  import { errorText } from '../reply'
  import Dialog from './Dialog.svelte'

  /** at: empty for the newest state. lost: the original's host failed. */
  let { uuid, name, at, lost = false, onclose, ondone }: { uuid: string; name: string; at?: string; lost?: boolean; onclose: () => void; ondone?: () => void } = $props()

  let pools = $state<string[]>([])
  let pool = $state('')
  // svelte-ignore state_referenced_locally
  let newName = $state(lost ? name : `${name}-${new Date(at ?? Date.now()).toTimeString().slice(0, 5).replace(':', '')}`)
  // svelte-ignore state_referenced_locally
  let keep = $state(lost)
  let off = $state(false)
  let connected = $state(false)
  let busy = $state(false)
  let error = $state('')
  $effect(() => {
    api.pools().then((l) => {
      pools = l.filter((p) => p.active).map((p) => p.name)
      pool ||= pools.includes('default') ? 'default' : (pools[0] ?? '')
    }, (e) => (error = errorText(e)))
  })
  const missing = $derived(!newName.trim() ? t('Give the machine a name.') : !pool ? t('There is no started storage pool.') : keep && !off ? t('Confirm that the original is off.') : '')

  async function go() {
    busy = true
    error = ''
    try {
      const job = await journals.machine(uuid, { at, name: newName.trim(), pool, keepIdentity: keep, sourceOff: keep && off, disconnected: !keep && !connected })
      track(job, { success: t('{name} is ready. Look at it, then start it.', { name: newName }), onSuccess: ondone })
      onclose()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<Dialog open title={t('New machine from this moment')} subtitle={at ? exact(at) : t('The newest state')} {onclose}>
  <div class="form">
    <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={newName} maxlength="60" /></label>
    <label class="ui-field"><span class="label">{t('Storage pool')}</span>
      <select class="ui-input" bind:value={pool}>{#each pools as p (p)}<option>{p}</option>{/each}</select>
    </label>
    <label class="ui-switch"><input type="checkbox" bind:checked={keep} /> {t('It takes the place of the original: same identity and network addresses')}</label>
    {#if keep}
      <label class="ui-switch"><input type="checkbox" bind:checked={off} /> {t('The original is off and will not start again')}</label>
      <p class="hint">{t('VirtoMir cannot see that by itself. Two running copies with one identity damage each other.')}</p>
    {:else}
      <label class="ui-switch"><input type="checkbox" bind:checked={connected} /> {t('Connect it to the network')}</label>
      {#if connected}<p class="hint">{t('It believes it is the original and may use the same address. Without the network you can look at it safely.')}</p>{/if}
    {/if}
    <p class="hint">{t('It starts as after a power cut: programs repair what they were writing.')}</p>
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </div>
  {#snippet footer()}
    {#if missing}<span class="hint">{missing}</span>{/if}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" disabled={busy || !!missing} onclick={go}>{t('Make the machine')}</button>
  {/snippet}
</Dialog>

<style>
  .form { display: flex; flex-direction: column; gap: 12px; }
  .hint { margin: 0; color: var(--text-3); font-size: 12.5px; }
</style>
