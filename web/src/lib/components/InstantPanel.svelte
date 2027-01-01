<script lang="ts">
  // Machines that run from a backup, suspicious backups, and the proofs (docs/instant.md).
  import Plus from '@lucide/svelte/icons/plus'
  import Trash from '@lucide/svelte/icons/trash'
  import { api, errorText, type Job } from '../api'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { checkLabel, instant, newPlan, planProblem, PRESETS, senseReason, type BackupLook, type InstantOverview, type ProofMachine, type ProofPlan } from '../instant'
  import { track } from '../jobs'
  import { list } from '../reply'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import BackupDatabases from './BackupDatabases.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let data = $state<InstantOverview | null>(null)
  const load = () =>
    instant
      .overview()
      .then((r) => (data = r))
      .catch(() => (data = null)) // an older host in the cluster does not have this
  $effect(() => {
    void router.host
    void load()
    const timer = setInterval(load, 10_000)
    return () => clearInterval(timer)
  })

  const when = (s: string) => new Date(s).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })
  let admin = $derived(session.can('admin'))
  let suspects = $derived((data?.senses ?? []).filter((s) => s.state === 'suspicious'))
  let learning = $derived((data?.senses ?? []).filter((s) => s.state === 'learning').length)
  let look = $state<BackupLook | null>(null)
  let shown = $state('') // the proof that is unfolded

  const RESULT: Record<string, string> = { passed: t('passed'), failed: t('failed'), unclear: t('unclear') }
  const STATE: Record<string, string> = {
    starting: t('starting'),
    running: t('runs from the backup'),
    moving: t('moving out of the backup'),
    moved: t('stands alone'),
    discarding: t('being deleted'),
  }

  async function job(start: () => Promise<Job>, success: string) {
    try {
      track(await start(), { success, onSuccess: load, onFailure: load })
      await load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Could not start'), detail: errorText(e) })
    }
  }
  async function sense(on: boolean) {
    if (!data) return
    try {
      data.settings = await instant.saveSettings({ ...data.settings, senseOff: !on })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) })
      await load()
    }
  }

  // ---- A plan ---------------------------------------------------------------------------
  let plan = $state<ProofPlan | null>(null)
  let choices = $state<{ uuid: string; name: string }[]>([])
  let recovery = $state<{ id: string; name: string; bootGroups?: { order: number; vms?: { vmUuid: string; sourceName: string }[] }[] }[]>([])
  let error = $state('')
  let busy = $state(false)
  async function edit(p: ProofPlan) {
    plan = $state.snapshot(p) as ProofPlan
    plan.recovery ??= ''
    error = ''
    try {
      const all = list((await api.backups()).backups).filter((b) => !(b as { kind?: string }).kind && !b.foreign)
      choices = [...new Map(all.map((b) => [b.domainUuid, { uuid: b.domainUuid, name: b.domain }])).values()].sort((a, b) => a.name.localeCompare(b.name))
    } catch (e) {
      error = errorText(e)
    }
    recovery = list((await api.get<{ plans?: typeof recovery | null }>('/api/v1/dr/plans').catch((): { plans?: typeof recovery | null } => ({}))).plans)
  }
  function useRecovery() {
    if (!plan) return
    const r = recovery.find((x) => x.id === plan!.recovery)
    if (!r) return
    const old = plan.machines
    plan.machines = [...list(r.bootGroups)]
      .sort((a, b) => a.order - b.order)
      .flatMap((g) => list(g.vms))
      .map((v) => old.find((m) => m.uuid === v.vmUuid) ?? { uuid: v.vmUuid, name: v.sourceName, checks: [] })
  }
  function toggle(c: { uuid: string; name: string }) {
    if (!plan) return
    plan.machines = plan.machines.some((m) => m.uuid === c.uuid) ? plan.machines.filter((m) => m.uuid !== c.uuid) : [...plan.machines, { ...c, checks: [] }]
  }
  function add(m: ProofMachine, e: Event) {
    const el = e.currentTarget as HTMLSelectElement
    if (el.value === 'service') m.checks.push({ kind: 'service', name: '' })
    else if (el.value === 'port') m.checks.push({ kind: 'port', port: undefined })
    else if (el.value) m.checks.push({ ...PRESETS[Number(el.value)].check })
    el.value = ''
  }
  let problem = $derived(plan ? planProblem(plan) : '')
  async function save(e: SubmitEvent) {
    e.preventDefault()
    if (!plan || problem || busy) return
    busy = true
    try {
      await instant.savePlan(plan)
      plan = null
      await load()
    } catch (err) {
      error = errorText(err)
    } finally {
      busy = false
    }
  }
  const DAYS = [t('Sunday'), t('Monday'), t('Tuesday'), t('Wednesday'), t('Thursday'), t('Friday'), t('Saturday')]
</script>

{#if data}
  {#each suspects as s (s.uuid)}
    {@const m = s.measures.find((x) => x.verdict === 'suspicious' && !x.fine)}
    {@const clean = s.measures.find((x) => x.backup === s.lastClean)}
    <section class="ui-panel card bad" role="alert">
      <h2>{t('{name}: a backup looks as if the machine had been encrypted', { name: s.name })}</h2>
      {#if m}
        <p>{when(m.created)}: {senseReason(m)}</p>
        <p>
          {clean ? t('The last clean backup is from {time}. It is kept from deletion until this is settled.', { time: when(clean.created) }) : t('There is no clean backup before it in the list.')}
          {t('Ransomware looks like this, but so does a disk that was just encrypted on purpose. Look at the machine before you restore.')}
        </p>
        <ConfirmButton label={t('It is fine')} confirm={t('Sure? Nobody will warn about it again')} disabled={!admin} title={session.why('admin')} failure={t('Not saved')} run={async () => { await instant.fine(s.uuid, m.backup); await load() }} />
      {/if}
    </section>
  {/each}

  {#if data.sessions.length}
    <section class="ui-panel card">
      <h2>{t('Machines started from backups')}</h2>
      {#each data.sessions as s (s.id)}
        <div class="row">
          <div class="grow">
            <a href={machineHref(s.machine.uuid)} onclick={router.link}>{s.machine.name}</a>
            <span class="hint">{STATE[s.state]} · {t('{name}, backup of {time}', { name: s.machine.domain, time: when(s.machine.created) })}{s.readySec ? ` · ${t('ran after {n} s', { n: Math.max(1, Math.round(s.readySec)) })}` : ''}</span>
            {#each s.machine.notes as n (n)}<span class="hint">{n}</span>{/each}
            {#if s.error}<span class="hint err">{s.error}</span>{/if}
            {#if s.untouched === false}<span class="hint err">{t('The backup\'s files are not as they were before. Verify the backup.')}</span>{/if}
          </div>
          {#if s.state === 'running'}
            <button class="ui-btn sm" disabled={!admin} title={session.why('admin') || t('Copies about {size} into pool {pool} while the machine runs', { size: formatBytes(s.machine.needBytes), pool: s.machine.pool })} onclick={() => job(() => instant.move(s.id), t('{name} stands alone now', { name: s.machine.name }))}>{t('Move to its pool')}</button>
            <ConfirmButton label={t('Throw away')} confirm={t('Delete the machine and what it wrote?')} disabled={!admin} title={session.why('admin')} run={async () => { await instant.discard(s.id); await load() }} />
          {:else if s.state === 'moved'}
            <button class="ui-btn sm ghost" disabled={!admin} title={session.why('admin')} onclick={() => instant.discard(s.id).then(load).catch((e) => toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) }))}>{t('Clear')}</button>
          {/if}
        </div>
      {/each}
    </section>
  {/if}

  {#if data.looks.some((x) => x.found.length)}
    <section class="ui-panel card">
      <h2>{t('Backups that are open for their databases')}</h2>
      {#each data.looks.filter((x) => x.found.length) as s (s.id)}
        <div class="row">
          <div class="grow">
            <strong>{s.machine.domain}</strong>
            <span class="hint">{t('{name}, backup of {time}', { name: s.found.flatMap((f) => f.databases.map((d) => d.name)).join(', '), time: when(s.machine.created) })}{s.until ? ` · ${t('thrown away at {time}', { time: when(s.until) })}` : ''}</span>
          </div>
          <button class="ui-btn sm" disabled={!admin} title={session.why('admin')} onclick={() => (look = s)}>{t('Databases…')}</button>
        </div>
      {/each}
    </section>
  {/if}
  {#if look}<BackupDatabases {look} onclose={() => { look = null; void load() }} />{/if}

  <section class="ui-panel card">
    <header>
      <div>
        <h2>{t('Proof that backups work')} <span class="exp">{t('experimental')}</span></h2>
        <p class="hint">{t('Backups are started together in networks that lead nowhere, asked whether their services answer, photographed and deleted again.')}</p>
      </div>
      <button class="ui-btn" disabled={!admin} title={session.why('admin')} onclick={() => edit(newPlan())}><Plus size={14} /> {t('Plan a proof')}</button>
    </header>
    {#each data.plans as p (p.id)}
      <div class="row">
        <div class="grow">
          <strong>{p.name}</strong>
          <span class="hint">{p.machines.map((m) => m.name).join(', ')} · {p.enabled && p.nextRun ? t('next {time}', { time: when(p.nextRun) }) : t('only by hand')}</span>
        </div>
        <button class="ui-btn sm" disabled={!admin} title={session.why('admin')} onclick={() => job(() => instant.runPlan(p.id), t('{name}: the backups were proven', { name: p.name }))}>{t('Run now')}</button>
        <button class="ui-btn sm ghost" disabled={!admin} title={session.why('admin')} onclick={() => edit(p)}>{t('Edit')}</button>
        <ConfirmButton label={t('Delete')} confirm={t('Delete the plan?')} icon={Trash} disabled={!admin} title={session.why('admin')} run={async () => { await instant.removePlan(p.id); await load() }} />
      </div>
    {/each}
    {#each data.proofs.slice(0, 12) as p (p.id)}
      <div class="row">
        <button class="grow fold" aria-expanded={shown === p.id} onclick={() => (shown = shown === p.id ? '' : p.id)}>
          <span class="tag {p.result}">{RESULT[p.result]}</span> {p.name} <span class="hint">{when(p.started)}</span>
        </button>
        {#if session.can('operator')}<a class="ui-btn sm ghost" href={instant.reportURL(p.id)} download>{t('Report')}</a>{/if}
      </div>
      {#if shown === p.id}
        {#each p.machines as g, n (n)}
          <div class="guest">
            <p><span class="tag {g.result}">{RESULT[g.result]}</span> <strong>{g.name}</strong>: {g.reason}{#if g.os}<span class="hint">{' · ' + g.os}</span>{/if}</p>
            {#each g.checks as c, i (i)}
              <p class="hint"><span class="tag {c.unknown ? 'unclear' : c.ok ? 'passed' : 'failed'}">{c.unknown ? t('not checked') : c.ok ? t('passed') : t('failed')}</span> {checkLabel(c)}{c.detail ? `: ${c.detail}` : ''}</p>
            {/each}
            {#if g.screen && session.can('operator')}<img src={instant.screenURL(p.id, n)} alt={t('The screen of {name}', { name: g.name })} loading="lazy" />{/if}
          </div>
        {/each}
      {/if}
    {/each}
  </section>

  <section class="ui-panel card">
    <label class="sense">
      <span class="ui-switch"><input type="checkbox" checked={!data.settings.senseOff} disabled={!admin} onchange={(e) => sense(e.currentTarget.checked)} /></span>
      <span class="grow">
        <strong>{t('Watch for ransomware')}</strong>
        <span class="hint">{t('Each new backup is compared with the machine\'s own past: how much changed, and whether it looks encrypted now. A hint, not a virus scanner.')}</span>
        {#if !data.settings.senseOff && learning}<span class="hint">{t('Still learning what is normal for {n} machines; it takes six backups of each.', { n: learning })}</span>{/if}
      </span>
    </label>
  </section>
{/if}

<Dialog open={plan !== null} title={plan?.id ? t('Edit the proof') : t('Plan a proof')} width={640} onclose={() => (plan = null)}>
  {#if plan}
    <form id="proof-form" class="form" onsubmit={save}>
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={plan.name} maxlength="100" required /></label>
      <div class="line">
        <label class="inline"><input type="checkbox" bind:checked={plan.enabled} /> {t('Run by itself')}</label>
        <select class="ui-input" bind:value={plan.every} disabled={!plan.enabled} aria-label={t('How often')}>
          <option value="monthly">{t('every month')}</option>
          <option value="weekly">{t('every week')}</option>
        </select>
        {#if plan.every === 'monthly'}
          <select class="ui-input" bind:value={plan.day} disabled={!plan.enabled} aria-label={t('Day of the month')}>
            {#each Array.from({ length: 28 }, (_, i) => i + 1) as d (d)}<option value={d}>{t('on day {d}', { d })}</option>{/each}
          </select>
        {:else}
          <select class="ui-input" bind:value={plan.weekday} disabled={!plan.enabled} aria-label={t('Weekday')}>
            {#each DAYS as d, i (i)}<option value={i}>{d}</option>{/each}
          </select>
        {/if}
        <input class="ui-input" type="time" bind:value={plan.at} disabled={!plan.enabled} required aria-label={t('Time')} />
      </div>
      {#if recovery.length}
        <label class="ui-field">
          <span class="label">{t('Machines and order')}</span>
          <select class="ui-input" bind:value={plan.recovery} onchange={useRecovery}>
            <option value="">{t('Picked here')}</option>
            {#each recovery as r (r.id)}<option value={r.id}>{t('Recovery plan {name}', { name: r.name })}</option>{/each}
          </select>
        </label>
      {/if}
      {#if !plan.recovery}
        <div class="ui-field">
          <span class="label">{t('Machines, in the order they start')}</span>
          <div class="chips">
            {#each choices as c (c.uuid)}
              {@const n = plan.machines.findIndex((m) => m.uuid === c.uuid)}
              <button type="button" class="ui-btn sm" class:primary={n >= 0} aria-pressed={n >= 0} onclick={() => toggle(c)}>{n >= 0 ? `${n + 1}. ` : ''}{c.name}</button>
            {/each}
          </div>
          {#if !choices.length}<span class="hint">{t('No machine has a backup that can be started yet.')}</span>{/if}
        </div>
      {/if}
      {#each plan.machines as m (m.uuid)}
        <fieldset>
          <legend>{m.name}</legend>
          {#each m.checks as c, i (i)}
            <div class="line">
              {#if c.kind === 'service'}
                <span>{t('Service')}</span><input class="ui-input grow" bind:value={c.name} placeholder="postgresql" aria-label={t('Service')} />
              {:else}
                <span>{c.kind === 'port' ? t('Port') : c.tls ? 'HTTPS' : 'HTTP'}</span>
                <input class="ui-input port" type="number" min="1" max="65535" bind:value={c.port} aria-label={t('Port')} />
                {#if c.kind === 'http'}
                  <input class="ui-input" bind:value={c.path} placeholder="/" aria-label={t('Path')} />
                  <input class="ui-input grow" bind:value={c.text} placeholder={t('The page contains… (optional)')} aria-label={t('The page contains… (optional)')} maxlength="200" />
                {/if}
              {/if}
              <button type="button" class="ui-btn sm ghost" aria-label={t('Remove')} onclick={() => m.checks.splice(i, 1)}><Trash size={14} /></button>
            </div>
          {/each}
          <select class="ui-input add" onchange={(e) => add(m, e)} aria-label={t('Add a check')}>
            <option value="">{t('Add a check')}</option>
            <option value="service">{t('A service runs')}</option>
            <option value="port">{t('Something listens on a port')}</option>
            {#each PRESETS as p, i (i)}<option value={String(i)}>{p.label}</option>{/each}
          </select>
        </fieldset>
      {/each}
      <p class="hint">{t('Checks run inside the machine through its guest agent. Without checks, the proof is that its system came up.')}</p>
      {#if error}<div class="ui-error-box">{error}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    {#if problem}<span class="missing">{problem}</span>{/if}
    <button class="ui-btn ghost" onclick={() => (plan = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="proof-form" disabled={busy || !!problem}>{t('Save')}</button>
  {/snippet}
</Dialog>

<style>
  .card {
    padding: 14px 16px;
    margin-bottom: 14px;
  }
  header,
  .row,
  .line,
  .sense {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  header {
    justify-content: space-between;
  }
  h2 {
    margin: 0 0 4px;
    font-size: 15px;
  }
  p {
    margin: 4px 0;
    font-size: 13px;
  }
  .row {
    padding: 8px 2px;
    border-top: 1px solid var(--border);
  }
  .row a:not(.ui-btn) {
    color: var(--text);
    font-weight: 600;
  }
  .grow {
    flex: 1;
    min-width: 0;
  }
  .row .hint,
  .sense .hint {
    display: block;
  }
  .hint {
    color: var(--text-3);
    font-size: 12px;
  }
  .fold {
    padding: 0;
    border: 0;
    background: none;
    color: var(--text);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .err,
  .bad h2,
  .tag.failed {
    color: var(--danger);
  }
  .bad {
    border-color: var(--danger);
  }
  .exp,
  .tag.unclear {
    color: var(--warn);
  }
  .exp {
    font-size: 11px;
  }
  .tag {
    padding: 0 7px;
    border-radius: var(--radius-sm);
    background: var(--surface-2);
    font-size: 11px;
  }
  .tag.passed {
    color: var(--ok);
  }
  .guest {
    padding: 4px 12px 10px;
  }
  .guest img {
    display: block;
    max-width: min(100%, 520px);
    margin-top: 6px;
    border: 1px solid var(--border);
  }
  .form {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .line {
    flex-wrap: wrap;
    margin-bottom: 6px;
  }
  .line .ui-input {
    width: auto;
  }
  .line .port {
    width: 92px;
  }
  .inline {
    display: flex;
    align-items: center;
    gap: 6px;
  }
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  fieldset {
    margin: 0;
    padding: 8px 12px;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
  }
  legend {
    padding: 0 6px;
    font-weight: 600;
    font-size: 13px;
  }
  .add {
    width: auto;
  }
  .missing {
    flex: 1;
    align-self: center;
    color: var(--on-metal-head);
    font-size: 12px;
  }
</style>
