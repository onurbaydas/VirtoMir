<script lang="ts">
  // Journals of machines whose host failed, seen on shared storage. Shows nothing without any.
  import { ago } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { exact, journals, type ForeignJournal, type Journal } from '../journal'
  import { session } from '../session.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import JournalMachineDialog from './JournalMachineDialog.svelte'

  let foreign = $state<ForeignJournal[]>([])
  let taken = $state<Journal[]>([])
  let making = $state<Journal | null>(null)
  async function load() {
    try {
      const [f, all] = await Promise.all([journals.foreign(), journals.all()])
      foreign = f
      taken = all.filter((j) => j.from)
    } catch {
      // A host without it has no such list.
    }
  }
  $effect(() => void load())
  async function runOn(j: Journal) {
    track(await journals.runOn(j.uuid), { success: t('{name} runs on here', { name: j.name }), onSuccess: load })
  }
  async function take(f: ForeignJournal) {
    track(await journals.take(f.pool, f.uuid), { success: t('{name}: the journal belongs to this host now', { name: f.name }), onSuccess: load })
  }
</script>

{#if foreign.length || taken.length}
  <section class="ui-panel card">
    <h2>{t('Recorded machines of other hosts')} <span class="tag">{t('experimental')}</span></h2>
    <p class="muted">{t('If such a host has failed, its machines can be made again here, as they were at its last moment or earlier. Be sure that the host is off.')}</p>
    {#each foreign as f (f.pool + f.uuid)}
      <div class="row">
        <strong>{f.name}</strong><span class="muted">{f.copy ? t('from {host}, copy in {pool}', { host: f.host, pool: f.pool }) : t('on {host}, journal in {pool}', { host: f.host, pool: f.pool })}{#if f.seen}{' '}· {t('last seen {when}', { when: ago(Date.now() - Date.parse(f.seen)) })}{/if}</span>
        <ConfirmButton label={t('Take over')} confirm={t('{host} is off', { host: f.host })} disabled={!session.can('admin') || (f.copy && !f.complete)} title={f.copy && !f.complete ? t('The first copy is not complete.') : session.why('admin')} failure={t('Could not take it over')} run={() => take(f)} />
        {#if f.copy}<ConfirmButton label={t('Delete the copy')} confirm={t('Delete every kept moment')} disabled={!session.can('admin')} title={session.why('admin')} failure={t('Could not delete the copy')} run={() => journals.dropCopy(f.pool, f.uuid).then(load)} />{/if}
      </div>
    {/each}
    {#each taken as j (j.uuid)}
      <div class="row">
        <strong>{j.name}</strong><span class="muted">{t('taken over from {host}', { host: j.from ?? '' })}</span>
        {#if j.timeline.memory}<ConfirmButton label={t('Let it run on here')} confirm={t('{host} is off', { host: j.from ?? '' })} disabled={!session.can('admin')} title={session.why('admin')} failure={t('Could not let it run on')} run={() => runOn(j)} />
          <span class="muted">{t('from {time}', { time: exact(j.timeline.memory) })}</span>{/if}
        <button class="ui-btn sm" disabled={!session.can('admin') || !j.timeline.spans.length} title={session.why('admin')} onclick={() => (making = j)}>{t('Make the machine here…')}</button>
        <ConfirmButton label={t('Delete the journal')} confirm={t('Delete every kept moment')} disabled={!session.can('admin')} title={session.why('admin')} failure={t('Could not delete the journal')} run={() => journals.remove(j.uuid, true).then(load)} />
      </div>
    {/each}
  </section>
{/if}
{#if making}<JournalMachineDialog uuid={making.uuid} name={making.name} lost onclose={() => (making = null)} ondone={load} />{/if}

<style>
  .card { padding: 16px 18px; margin-bottom: 14px; }
  h2 { margin: 0 0 4px; font-size: 14.5px; font-weight: 600; }
  .muted { margin: 0; color: var(--text-3); font-size: 12.5px; }
  .tag { padding: 1px 8px; border: 1px solid currentColor; border-radius: 99px; font-size: 11.5px; font-weight: 500; color: var(--warn); }
  .row { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; padding: 8px 0; border-top: 1px solid var(--border); margin-top: 8px; }
</style>
