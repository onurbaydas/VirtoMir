<script lang="ts">
  // What a machine's journal keeps, and where.
  import { untrack } from 'svelte'
  import { cluster } from '../cluster.svelte'
  import { t } from '../i18n.svelte'
  import { copyPool, defaults, journals, type JournalView, type Settings } from '../journal'
  import { errorText } from '../reply'
  import Dialog from './Dialog.svelte'

  let { uuid, view, onclose, onsaved }: { uuid: string; view: JournalView; onclose: () => void; onsaved: () => void } = $props()

  function start(): Settings {
    const j = view.journal
    return j ? { mode: j.mode, pool: j.pool, keepHours: j.keepHours, maxGiB: j.maxGiB, intervalMinutes: j.intervalMinutes || 5, intervalSeconds: j.intervalSeconds || 60, enabled: j.enabled, copyTo: j.copyTo ?? '', copyPool: j.copyPool ?? '' } : defaults(view)
  }
  let s = $state(start())
  let busy = $state(false)
  let error = $state('')
  const others = $derived(cluster.members.filter((m) => m.id !== cluster.current?.id))
  let there = $state<string[] | null>(null)
  let thereError = $state('')
  const offered = $derived(there ?? (s.copyPool ? [s.copyPool] : []))
  $effect(() => {
    const host = s.copyTo
    there = null
    thereError = ''
    if (!host) return
    journals.poolsOf(host).then(
      (p) => {
        if (s.copyTo !== host) return
        there = p
        untrack(() => { if (!p.includes(s.copyPool ?? '')) s.copyPool = copyPool(p) })
      },
      (e) => { if (s.copyTo === host) thereError = errorText(e) },
    )
  })
  const between = (v: number, a: number, b: number) => Number.isInteger(v) && v >= a && v <= b
  const missing = $derived(
    !s.pool ? t('A started directory or NFS pool is needed for the journal.')
      : !between(s.keepHours, 1, 720) ? t('Keep between 1 and 720 hours.')
        : !between(s.maxGiB, 1, 65536) ? t('The size limit is between 1 and 65536 GiB.')
          : s.mode === 'ready' && !between(s.intervalSeconds ?? 0, 10, 3600) ? t('Save the memory every 10 to 3600 seconds.')
          : s.mode === 'interval' && !between(s.intervalMinutes, 1, 1440) ? t('The interval is between 1 and 1440 minutes.')
            : s.copyTo && !s.copyPool ? (there || thereError ? t('The other host has no started directory or NFS pool.') : t('Asking the other host for its pools…')) : '',
  )
  async function save() {
    busy = true
    error = ''
    try {
      await journals.save(uuid, $state.snapshot(s))
      onsaved()
      onclose()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<Dialog open title={t('Go back in time')} subtitle={t('What is kept, and where')} width={560} {onclose}>
  <div class="form">
    <label class="choice"><input type="radio" value="continuous" bind:group={s.mode} />
      <span><strong>{t('Every write')}</strong><small>{t('Any moment can be chosen. Each write of the machine waits until the journal has it, which makes writing somewhat slower.')}</small></span></label>
    <label class="choice" class:off={!view.interval}><input type="radio" value="interval" bind:group={s.mode} disabled={!view.interval} />
      <span><strong>{t('A state every few minutes')}</strong><small>{view.interval ? t('Writing stays as fast as it is, but only whole states can be chosen.') : t('Not possible: this needs all disks to be qcow2.')}</small></span></label>
    <label class="choice" class:off={!!view.noMemory}><input type="radio" value="ready" bind:group={s.mode} disabled={!!view.noMemory} />
      <span><strong>{t('Disks and memory, ready to run on')}</strong><small>{view.noMemory || t('When this host fails, the machine goes on elsewhere from its last saved moment instead of starting anew. It stands still for a moment each time.')}</small></span></label>
    {#if s.mode === 'ready'}
      <label class="ui-field"><span class="label">{t('Seconds between two states')}</span><input class="ui-input" type="number" min="10" max="3600" bind:value={s.intervalSeconds} />
        <span class="hint">{t('Each time the whole memory in use is written, and sent to the second copy. Everything since the last time is lost when the host fails.')}</span></label>
    {/if}
    {#if s.mode === 'interval'}
      <label class="ui-field"><span class="label">{t('Minutes between two states')}</span><input class="ui-input" type="number" min="1" max="1440" bind:value={s.intervalMinutes} /></label>
    {/if}
    <label class="ui-field"><span class="label">{t('Keep the journal in')}</span>
      <select class="ui-input" bind:value={s.pool} disabled={view.protected}>{#each view.pools as p (p)}<option>{p}</option>{/each}</select>
      <span class="hint">{t('Choose other storage than the disks are on. On an NFS pool, another host can make the machine again when this one fails.')}</span>
    </label>
    <div class="two">
      <label class="ui-field"><span class="label">{t('Hours to go back')}</span><input class="ui-input" type="number" min="1" max="720" bind:value={s.keepHours} /></label>
      <label class="ui-field"><span class="label">{t('At most, in GiB')}</span><input class="ui-input" type="number" min="1" max="65536" bind:value={s.maxGiB} /></label>
    </div>
    <p class="hint">{t('A full copy of the disks is kept besides. When the limit is reached, the oldest moments go first.')}</p>
    {#if others.length || s.copyTo}
      <div class="two">
        <label class="ui-field"><span class="label">{t('Second copy on')}</span>
          <select class="ui-input" bind:value={s.copyTo}><option value="">{t('No other host')}</option>{#each others as m (m.id)}<option value={m.id}>{m.name}</option>{/each}</select></label>
        {#if s.copyTo}<label class="ui-field"><span class="label">{t('In its pool')}</span>
          <select class="ui-input" bind:value={s.copyPool} disabled={!there?.length}>{#each offered as p (p)}<option>{p}</option>{/each}</select></label>{/if}
      </div>
      <p class="hint">{t('The other host gets everything the journal has, about a second later. When this host fails, the machine can be made there. It needs as much room as the journal here.')}{#if view.journal?.copyTo && view.journal.copyTo !== s.copyTo}{' '}{t('What the other host has so far stays there until you delete it under its Backups.')}{/if}</p>
      {#if thereError}<div class="ui-error-box">{thereError}</div>{/if}
    {/if}
    {#if view.protected}<label class="ui-switch"><input type="checkbox" bind:checked={s.enabled} /> {t('Keep recording')}</label>{/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </div>
  {#snippet footer()}
    {#if missing}<span class="hint">{missing}</span>{/if}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" disabled={busy || !!missing} onclick={save}>{view.protected ? t('Save') : t('Start recording')}</button>
  {/snippet}
</Dialog>

<style>
  .form { display: flex; flex-direction: column; gap: 12px; }
  .choice { display: flex; gap: 10px; align-items: flex-start; }
  .choice.off { opacity: 0.6; }
  .choice span { display: flex; flex-direction: column; gap: 2px; }
  .choice small, .hint { margin: 0; color: var(--text-3); font-size: 12.5px; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
</style>
