<script lang="ts">
  // "Go back in time" on the machine page: a slider over every moment its journal has.
  import History from '@lucide/svelte/icons/history'
  import X from '@lucide/svelte/icons/x'
  import { cluster } from '../cluster.svelte'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { bars, copyText, exact, journals, momentFor, range, segments, stateText, tone, type Colo, type JournalView } from '../journal'
  import { errorText } from '../reply'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import GoBackSettings from './GoBackSettings.svelte'
  import JournalMachineDialog from './JournalMachineDialog.svelte'

  let { uuid, name, active, onchange }: { uuid: string; name: string; active: boolean; onchange?: () => void } = $props()

  let view = $state<JournalView | null>(null)
  let error = $state('')
  let now = $state(Date.now())
  /** Chosen time in ms; null follows the newest state. */
  let chosen = $state<number | null>(null)
  /** A bookmark's own time, which is finer than a millisecond. */
  let mark = $state('')
  let settings = $state(false)
  let making = $state(false)
  let label = $state('')
  let colo = $state<Colo | null>(null)

  async function load() {
    try {
      view = await journals.of(uuid)
      now = Date.now()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void uuid
    void load()
    const timer = setInterval(load, 3000)
    return () => clearInterval(timer)
  })

  const admin = $derived(session.can('admin'))
  const j = $derived(view?.journal)
  const copyHost = $derived(cluster.members.find((m) => m.id === j?.copyTo)?.name ?? t('the other host'))
  const spans = $derived(j?.timeline.spans ?? [])
  const r = $derived(range(spans, now))
  const moment = $derived(r ? momentFor(spans, chosen ?? r.to, now) : null)
  const at = $derived(mark || (chosen === null || moment === null ? undefined : new Date(moment).toISOString()))
  const where = (ms: number) => (r ? Math.min(100, Math.max(0, ((ms - r.from) / Math.max(1, r.to - r.from)) * 100)) : 0)

  function pick(ms: number) {
    mark = ''
    chosen = !r || ms >= r.to ? null : Math.max(r.from, ms)
  }
  const step = (ms: number) => pick((moment ?? now) + ms)
  /** For the exact field: local time with seconds. */
  const local = (ms: number) => new Date(ms - new Date(ms).getTimezoneOffset() * 60e3).toISOString().slice(0, 19)

  async function bookmark() {
    try {
      await journals.bookmark(uuid, label.trim(), at)
      label = ''
      await load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Could not add the bookmark'), detail: errorText(e) })
    }
  }
  async function back() {
    if (moment === null) return
    track(await journals.back(uuid, at ?? new Date(moment).toISOString()), {
      success: t('{name} is back at that moment. Its disks from before are kept.', { name }),
      onSuccess: () => { void load(); onchange?.() },
    })
  }
  async function undo() {
    await journals.undo(uuid)
    await load()
    onchange?.()
  }
  async function remove(data: boolean) {
    await journals.remove(uuid, data)
    chosen = null
    await load()
  }
</script>

<section class="ui-panel card">
  <header class="head">
    <div>
      <h2><History size={16} /> {t('Go back in time')} <span class="tag warn">{t('experimental')}</span></h2>
      <p class="muted">{t('Keeps what the machine writes, so its disks can be had as they were at a moment you choose.')}</p>
    </div>
    {#if j}
      <div class="acts">
        <span class="tag {tone(j.state)}">{stateText(j)}</span>
        <button class="ui-btn sm" disabled={!admin} title={session.why('admin')} onclick={() => (settings = true)}>{t('Settings')}</button>
      </div>
    {/if}
  </header>

  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if !view}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else if !j}
    <div class="acts">
      <button class="ui-btn primary" disabled={!admin || !!view.why || !view.pools.length} title={session.why('admin')} onclick={() => (settings = true)}>{t('Start recording…')}</button>
      {#if view.why}<span class="muted">{view.why}</span>
      {:else if !view.pools.length}<span class="muted">{t('A started directory or NFS pool is needed for the journal.')}</span>{/if}
    </div>
  {:else}
    {#if j.error}<div class="ui-error-box">{j.error}{#if j.state === 'waiting'} {t('The machine runs on without protection; VirtoMir tries again by itself.')}{/if}</div>{/if}
    {#if j.copy}{#if j.copy.state === 'broken'}<div class="ui-error-box">{copyText(j.copy, copyHost, now)}</div>{:else}<p class="muted">{copyText(j.copy, copyHost, now)}</p>{/if}{/if}
    {#if j.sameStorage && !j.copyTo}<p class="note">{t('The journal is on the same storage as the disks: it helps against mistakes, not against a failed disk.')}</p>{/if}

    {#if r && moment !== null}
      <div class="line">
        <div class="bars" aria-hidden="true">{#each bars(j.timeline, 80, now) as b, i (i)}<i style:height="{b * 100}%"></i>{/each}</div>
        <div class="track" aria-hidden="true">
          {#each segments(spans, now) as s, i (i)}<i style:left="{s.left}%" style:width="{s.width}%"></i>{/each}
          {#each j.timeline.bookmarks as b (b.id)}<b style:left="{where(Date.parse(b.at))}%"></b>{/each}
        </div>
        <input type="range" min={r.from} max={r.to} step="1" value={chosen ?? r.to} aria-label={t('Moment to go back to')} aria-valuetext={exact(moment)} oninput={(e) => pick(+e.currentTarget.value)} />
        <div class="ends"><span>{exact(r.from)}</span><span>{spans.some((s) => s.open) ? t('now') : exact(r.to)}</span></div>
      </div>
      <div class="acts">
        <button class="ui-btn sm" onclick={() => step(-60e3)}>{t('−1 min')}</button>
        <button class="ui-btn sm" onclick={() => step(-1e3)}>{t('−1 s')}</button>
        <input class="ui-input when" type="datetime-local" step="1" value={local(moment)} aria-label={t('Exact time')} onchange={(e) => { const v = Date.parse(e.currentTarget.value); if (!Number.isNaN(v)) pick(v) }} />
        <button class="ui-btn sm" disabled={chosen === null} onclick={() => step(1e3)}>{t('+1 s')}</button>
        <button class="ui-btn sm" disabled={chosen === null} onclick={() => step(60e3)}>{t('+1 min')}</button>
        <button class="ui-btn sm ghost" disabled={chosen === null} onclick={() => { mark = ''; chosen = null }}>{t('Newest')}</button>
      </div>
      <p class="moment">{t('You get the state of {time}', { time: mark ? exact(mark) : exact(moment) })}{#if chosen !== null && !mark && Math.abs(moment - chosen) > 1000}<span class="muted"> {t('(the last one kept before the time you chose)')}</span>{/if}</p>

      <div class="acts">
        <button class="ui-btn primary" disabled={!admin} title={session.why('admin')} onclick={() => (making = true)}>{t('New machine from this moment…')}</button>
        <ConfirmButton size="md" label={t('Put this machine back')} confirm={t('Yes, go back to that moment')} disabled={!admin || active || chosen === null} title={session.why('admin')} failure={t('Could not go back')} run={back} />
        {#if active}<span class="muted">{t('To put it back, shut the machine down first.')}</span>
        {:else if chosen === null}<span class="muted">{t('To put it back, choose an earlier moment.')}</span>{/if}
      </div>
      {#if j.undo}
        <div class="acts">
          <span class="muted">{t('Its disks were exchanged on {time}; those from before are kept.', { time: exact(j.undo.at) })}</span>
          <ConfirmButton label={t('Undo')} confirm={t('Use the disks from before')} disabled={!admin || active} title={active ? t('Shut the machine down first.') : session.why('admin')} failure={t('Could not undo')} run={undo} />
        </div>
      {/if}

      <div class="marks">
        {#each j.timeline.bookmarks as b (b.id)}
          <span class="mark"><button onclick={() => { chosen = Date.parse(b.at); mark = b.at }} title={exact(b.at)}>{b.name}</button>
            {#if admin}<button aria-label={t('Delete the bookmark {name}', { name: b.name })} onclick={() => journals.dropBookmark(uuid, b.id).then(load, (e) => toasts.push({ kind: 'error', title: t('Could not delete the bookmark'), detail: errorText(e) }))}><X size={12} /></button>{/if}</span>
        {/each}
        {#if admin}
          <form class="acts" onsubmit={(e) => { e.preventDefault(); void bookmark() }}>
            <input class="ui-input" placeholder={t('Before the update')} aria-label={t('Name of the bookmark')} maxlength="100" bind:value={label} />
            <button class="ui-btn sm" disabled={!label.trim()} title={label.trim() ? '' : t('Give the bookmark a name.')}>{t('Bookmark this moment')}</button>
          </form>
        {/if}
      </div>
    {:else if j.state === 'off'}
      <p class="muted">{t('Nothing is kept yet: recording begins when the machine starts.')}</p>
    {:else}
      <p class="muted">{t('Nothing to go back to yet: the first copy has to finish.')}</p>
    {/if}

    <details ontoggle={(e) => { if (e.currentTarget.open && !colo) journals.colo().then((c) => (colo = c), () => {}) }}>
      <summary>{t('How exact it is, and what it takes')}</summary>
      <ul class="muted">
        <li>{j.mode === 'continuous' ? t('Every single write is a moment of its own, in the same order on all disks.') : j.mode === 'ready' ? t('One moment every {n} seconds; what was written in between cannot be chosen.', { n: j.intervalSeconds ?? 60 }) : t('One moment every {n} minutes; what was written in between cannot be chosen.', { n: j.intervalMinutes })}</li>
        {#if j.state === 'live'}<li>{t('If this host loses power now, the journal lacks the last {n} ms.', { n: j.timeline.lagMs })}</li>{/if}
        <li>{t('Journal: {log}, full copy: {base}, in pool {pool}.', { log: formatBytes(j.timeline.logBytes), base: formatBytes(j.timeline.baseBytes), pool: j.pool })}</li>
        {#if j.timeline.memory}<li>{t('The memory of {time} is kept too ({size}): on another host the machine can run on from there.', { time: exact(j.timeline.memory), size: formatBytes(j.timeline.memoryBytes ?? 0) })}</li>
        {:else}<li>{t('Only disks are kept, not the memory: a machine starts as after a power cut.')}</li>{/if}
        <li>{t('If the journal is too slow or gone, the machine is not held up: recording stops, an alert says so, and the disks are compared later.')}</li>
        {#if colo}<li>{t('Keeping a second machine in step with every moment of this one (COLO) is not offered.')} {colo.complete ? t('QEMU {v} here has the parts for it, but VirtoMir does not use them.', { v: colo.version }) : t('QEMU {v} here lacks parts for it, too.', { v: colo.version })}</li>{/if}
      </ul>
      {#if admin}
        <div class="acts">
          <ConfirmButton label={t('Stop, keep the journal')} confirm={t('Stop recording')} failure={t('Could not stop')} run={() => remove(false)} />
          <ConfirmButton label={t('Stop and delete the journal')} confirm={t('Delete every kept moment')} failure={t('Could not delete the journal')} run={() => remove(true)} />
        </div>
      {/if}
    </details>
  {/if}
</section>

{#if settings && view}<GoBackSettings {uuid} {view} onclose={() => (settings = false)} onsaved={load} />{/if}
{#if making}<JournalMachineDialog {uuid} {name} {at} onclose={() => (making = false)} ondone={onchange} />{/if}

<style>
  .card { padding: 16px 18px; margin-top: 14px; display: flex; flex-direction: column; gap: 12px; }
  .head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; flex-wrap: wrap; }
  h2 { display: flex; align-items: center; gap: 8px; margin: 0 0 4px; font-size: 14.5px; font-weight: 600; }
  .muted { margin: 0; color: var(--text-3); font-size: 12.5px; }
  .note { margin: 0; padding: 8px 10px; border-left: 3px solid var(--warn); background: var(--surface-2); font-size: 12.5px; }
  .tag { padding: 1px 8px; border: 1px solid currentColor; border-radius: 99px; font-size: 11.5px; font-weight: 500; color: var(--text-2); }
  .tag.ok { color: var(--ok); }
  .tag.warn { color: var(--warn); }
  .tag.drop { color: var(--danger); }
  .acts { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .when { width: 210px; }
  .marks input { width: 220px; }
  .moment { margin: 0; font-size: 13.5px; font-weight: 500; font-variant-numeric: tabular-nums; }
  .bars { display: flex; align-items: flex-end; gap: 1px; height: 34px; }
  .bars i { flex: 1; background: var(--accent); opacity: 0.35; }
  .track { position: relative; height: 6px; background: var(--surface-2); border-radius: 3px; }
  .track i { position: absolute; top: 0; bottom: 0; background: var(--accent); border-radius: 3px; }
  .track b { position: absolute; top: -3px; width: 2px; height: 12px; background: var(--warn); }
  .line input { width: 100%; margin: 4px 0 0; accent-color: var(--accent); }
  .ends { display: flex; justify-content: space-between; color: var(--text-3); font-size: 11.5px; font-variant-numeric: tabular-nums; }
  .marks { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
  .mark { display: inline-flex; border: 1px solid var(--border-strong); border-radius: 99px; overflow: hidden; }
  .mark button { display: inline-flex; align-items: center; padding: 3px 9px; border: 0; background: none; color: var(--text-2); font: inherit; font-size: 12.5px; cursor: pointer; }
  .mark button:hover { background: var(--surface-2); }
  summary { cursor: pointer; font-size: 12.5px; color: var(--text-2); }
  ul { margin: 8px 0 12px; padding-left: 18px; line-height: 1.6; }
</style>
