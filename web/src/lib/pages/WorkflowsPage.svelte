<script lang="ts">
  // Workflows: steps in order, started by hand, at a time, by an alert or by another system.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText, type AlertKind } from '../api'
  import { t } from '../i18n.svelte'
  import { live } from '../live.svelte'
  import { toasts } from '../toast.svelte'
  import { stepText, TEMPLATES, workflowProblem, workflows, type RunState, type When, type Workflow, type WorkflowView } from '../workflows'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import WorkflowSteps from '../components/WorkflowSteps.svelte'

  let all = $state<WorkflowView[] | null>(null)
  let error = $state('')
  let busyRun = $derived((all ?? []).some((w) => w.runs.some((r) => !r.finished)))
  async function load() {
    try {
      all = await workflows.all()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    const iv = setInterval(load, busyRun ? 2000 : 15_000)
    return () => clearInterval(iv)
  })
  const why = (e: unknown) => toasts.push({ kind: 'error', title: t('Could not do it'), detail: errorText(e) })
  async function act(f: () => Promise<unknown>) {
    try {
      await f()
    } catch (e) {
      why(e)
    }
    void load()
  }

  const nameOf = (id: string) => live.snapshot?.domains?.find((d) => d.uuid.toLowerCase() === id.toLowerCase())?.name ?? id.slice(0, 8)
  const ALERTS: Partial<Record<AlertKind, string>> = {
    'vm.down': t('Autostart machine not running'), 'vm.crashed': t('Machine crashed'), 'vm.cpu': t('Machine CPU high'), 'vm.anomaly': t('Machine behaves unusually'), 'backup.failed': t('Backup failed'), 'vm.attack': t('Machine may be broken into'), 'host.trust': t('Another host cannot be trusted'),
    'pool.free': t('Pool almost full'), 'host.cpu': t('Host CPU high'), 'host.mem': t('Host memory high'), 'server.down': t('Watched server does not answer'), 'server.service': t('A service of a watched server failed'),
  }
  const DAYS = [t('Sunday'), t('Monday'), t('Tuesday'), t('Wednesday'), t('Thursday'), t('Friday'), t('Saturday')]
  function whenText(w: When): string {
    if (w.kind === 'time') return w.every === 'hours' ? t('every {h} h', { h: w.hours ?? 6 }) : w.every === 'weekly' ? `${DAYS[w.weekday ?? 0]} ${w.at}` : t('daily at {at}', { at: w.at ?? '' })
    if (w.kind === 'alert') return t('on alert: {what}', { what: (w.alerts ?? []).map((a) => ALERTS[a] ?? a).join(', ') })
    return w.kind === 'call' ? t('when another system calls') : t('by hand')
  }
  const STATE: Record<RunState, string> = { running: t('running'), waiting: t('waits for you'), done: t('done'), failed: t('failed'), stopped: t('stopped'), skipped: t('skipped') }
  const byAlert = (w: Workflow) => [...w.steps, ...w.onFailure].some((s) => s.machines?.includes('trigger'))

  // ---- Editor ------------------------------------------------------------------------------
  let choosing = $state(false)
  let form = $state<Workflow | null>(null)
  let busy = $state(false)
  let formError = $state('')
  let missing = $derived(form ? workflowProblem(form) : '')
  function edit(w: Workflow) {
    const { id, name, enabled, when, steps, onFailure } = $state.snapshot(w) as Workflow
    form = { id, name, enabled, when: { every: 'daily', hours: 6, at: '02:00', weekday: 0, alerts: [], machines: [], ...when }, steps, onFailure }
    formError = ''
    choosing = false
  }
  async function save() {
    if (!form) return
    busy = true
    formError = ''
    try {
      const w = $state.snapshot(form) as Workflow
      const { kind, every, hours, at, weekday, alerts, machines } = w.when
      w.when = kind === 'time' ? { kind, every, hours, at, weekday } : kind === 'alert' ? { kind, alerts, machines } : { kind }
      if (kind !== 'alert') for (const s of [...w.steps, ...w.onFailure]) if (s.machines) s.machines = s.machines.filter((m) => m !== 'trigger')
      await workflows.save(w)
      form = null
      void load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }

  let secret = $state<{ url: string; secret: string } | null>(null)
  async function newSecret(w: WorkflowView) {
    const r = await workflows.secret(w.id)
    secret = { url: location.origin + r.path, secret: r.secret }
    void load()
  }
</script>

<div class="deck page">
  <header class="page-head">
    <div>
      <h1>{t('Workflows')}</h1>
      <p class="lead">{t('Put steps in order once: snapshot, command, restart, check, message. Start them by hand, at a time, or when an alert opens; when a step fails, the rest is not done.')}</p>
    </div>
  </header>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if all}
    <div class="bar">
      <p class="muted">{all.length ? '' : t('No workflow yet.')}</p>
      <div class="right"><button class="ui-btn primary sm" onclick={() => (choosing = true)}><Plus size={14} /> {t('New workflow')}</button></div>
    </div>
    {#each all as w (w.id)}
      {@const now = w.runs.find((r) => !r.finished)}
      <div class="card ui-panel">
        <div class="card-head">
          <div class="who"><strong>{w.name}</strong><span class="tag">{whenText(w.when)}</span>{#if !w.enabled && w.when.kind !== 'manual'}<span class="pill off">{t('off')}</span>{/if}
            {#if w.runs[0]}<span class="pill" class:warn={!!now} class:drop={w.runs[0].state === 'failed'} class:off={w.runs[0].state === 'stopped'}>{STATE[w.runs[0].state]}</span>{/if}
          </div>
          <div class="right">
            {#if now}<ConfirmButton label={t('Stop')} confirm={t('Stop it now')} run={() => act(() => workflows.stop(now.id))} />
            {:else}<ConfirmButton label={t('Run now')} confirm={t('Yes, run it')} disabled={byAlert(w)} title={byAlert(w) ? t('It works on the machine an alert is about, so only an alert can start it.') : undefined} run={() => act(() => workflows.run(w.id))} />{/if}
            <button class="ui-btn sm" onclick={() => edit(w)}>{t('Edit')}</button>
            <ConfirmButton label={t('Delete')} confirm={t('Delete it and its history')} disabled={!!now} run={() => act(() => workflows.remove(w.id))} />
          </div>
        </div>
        {#if now}
          <ol class="steps">
            {#each now.steps as s, i (i)}
              {#if !s.onFailure || s.state}<li class="small"><span class="pill" class:warn={s.state === 'running' || s.state === 'waiting'} class:drop={s.state === 'failed'} class:off={!s.state || s.state === 'skipped'}>{s.state ? STATE[s.state] : t('next')}</span> {stepText(s.step, nameOf)}{#if s.output}<pre>{s.output}</pre>{/if}</li>{/if}
            {/each}
          </ol>
          {#if now.state === 'waiting'}
            <div class="answer"><button class="ui-btn primary" onclick={() => act(() => workflows.answer(now.id, true))}>{t('Go on')}</button><button class="ui-btn" onclick={() => act(() => workflows.answer(now.id, false))}>{t('No, end it as failed')}</button></div>
          {/if}
        {:else}
          <ol class="steps">{#each w.steps as s, i (i)}<li class="small">{i + 1}. {stepText(s, nameOf)}</li>{/each}</ol>
          {#if w.onFailure.length}<p class="muted small">{t('When a step fails: {what}', { what: w.onFailure.map((s) => stepText(s, nameOf)).join(' · ') })}</p>{/if}
          {#if w.next}<p class="muted small">{t('Next: {time}', { time: new Date(w.next).toLocaleString() })}</p>{/if}
        {/if}
        {#if w.when.kind === 'call'}
          <ConfirmButton label={w.hasSecret ? t('Make a new secret') : t('Make the secret')} confirm={w.hasSecret ? t('The old one stops working') : t('Make it now')} run={() => act(() => newSecret(w))} />
        {/if}
        {#if w.runs.some((r) => r.finished)}
          <details><summary>{t('Earlier runs')}</summary>
            {#each w.runs.filter((r) => r.finished) as r (r.id)}
              <details class="run"><summary><span class="pill" class:drop={r.state === 'failed'} class:off={r.state === 'stopped'}>{STATE[r.state]}</span> {new Date(r.started).toLocaleString()} · {r.by}</summary>
                <ol class="steps">{#each r.steps as s, i (i)}{#if s.state && !(s.onFailure && s.state === 'skipped')}<li class="small"><span class="pill" class:drop={s.state === 'failed'} class:off={s.state === 'skipped' || s.state === 'stopped'}>{STATE[s.state]}</span> {stepText(s.step, nameOf)}{#if s.output}<pre>{s.output}</pre>{/if}</li>{/if}{/each}</ol>
              </details>
            {/each}
          </details>
        {/if}
      </div>
    {/each}
  {:else if !error}
    <p class="muted">{t('Loading…')}</p>
  {/if}
</div>

<Dialog open={choosing} title={t('New workflow')} subtitle={t('Choose where to start; everything can be changed.')} width={560} onclose={() => (choosing = false)}>
  <div class="choices">
    {#each TEMPLATES as x (x.title)}<button class="ui-panel" onclick={() => edit(x.make())}><strong>{x.title}</strong><span>{x.hint}</span></button>{/each}
  </div>
</Dialog>
<Dialog open={!!form} title={form?.id ? t('Edit workflow') : t('New workflow')} width={720} onclose={() => (form = null)}>
  {#if form}
    <div class="deck-form form">
      <label class="ui-field"><span>{t('Name')}</span><input class="ui-input" bind:value={form.name} /></label>
      <div class="row">
        <label class="ui-field"><span>{t('Starts')}</span><select class="ui-input" bind:value={form.when.kind}><option value="manual">{t('by hand')}</option><option value="time">{t('at a time')}</option><option value="alert">{t('on an alert')}</option><option value="call">{t('when another system calls')}</option></select></label>
        {#if form.when.kind === 'time'}
          <label class="ui-field"><span>{t('How often')}</span><select class="ui-input" bind:value={form.when.every}><option value="daily">{t('Daily')}</option><option value="weekly">{t('Weekly')}</option><option value="hours">{t('Every few hours')}</option></select></label>
          {#if form.when.every === 'hours'}<label class="ui-field"><span>{t('Hours')}</span><select class="ui-input" bind:value={form.when.hours}>{#each [1, 2, 3, 4, 6, 8, 12] as h (h)}<option value={h}>{h}</option>{/each}</select></label>
          {:else}
            {#if form.when.every === 'weekly'}<label class="ui-field"><span>{t('Weekday')}</span><select class="ui-input" bind:value={form.when.weekday}>{#each DAYS as d, i (i)}<option value={i}>{d}</option>{/each}</select></label>{/if}
            <label class="ui-field"><span>{t('At')}</span><input class="ui-input" type="time" bind:value={form.when.at} /></label>
          {/if}
        {/if}
      </div>
      {#if form.when.kind === 'alert'}
        <fieldset><legend>{t('When one of these opens')}</legend>{#each Object.entries(ALERTS) as [k, n] (k)}<label><input type="checkbox" value={k} bind:group={form.when.alerts} /> {n}</label>{/each}</fieldset>
        <fieldset><legend>{t('Only for these machines (none chosen: any)')}</legend>{#each (live.snapshot?.domains ?? []).filter((d) => !d.template) as d (d.uuid)}<label><input type="checkbox" value={d.uuid} bind:group={form.when.machines} /> {d.name}</label>{/each}</fieldset>
        <p class="hint">{t('The alert has to be switched on under Alerts. The same alert starts it at most once in ten minutes.')}</p>
      {/if}
      {#if form.when.kind !== 'manual'}<label class="ui-switch"><input type="checkbox" bind:checked={form.enabled} /> {t('Starts by itself')}</label>{/if}
      <h3>{t('Steps')}</h3>
      <WorkflowSteps bind:steps={form.steps} alert={form.when.kind === 'alert'} label={t('Add a step…')} />
      <h3>{t('When a step fails')}</h3>
      <WorkflowSteps bind:steps={form.onFailure} alert={form.when.kind === 'alert'} label={t('Add a step for failures…')} />
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </div>
  {/if}
  {#snippet footer()}
    <span>{missing}</span>
    <button class="ui-btn primary" disabled={!!missing || busy} onclick={save}>{t('Save')}</button>
  {/snippet}
</Dialog>
{#if secret}
  <Dialog open title={t('Let another system start it')} subtitle={t('The secret is shown only now.')} width={620} onclose={() => (secret = null)}>
    <div class="deck-form">
      <label class="ui-field"><span>{t('Command')}</span><textarea class="ui-input mono" rows="3" readonly value={`curl -X POST -H 'X-VirtoMir-Secret: ${secret.secret}' ${secret.url}`}></textarea></label>
    </div>
    {#snippet footer()}<button class="ui-btn primary" onclick={() => (secret = null)}>{t('Close')}</button>{/snippet}
  </Dialog>
{/if}

<style>
  .card {
    margin: 12px 0;
  }
  .who {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
  }
  .steps {
    list-style: none;
    margin: 6px 0;
    padding: 0;
    display: grid;
    gap: 4px;
  }
  pre {
    margin: 4px 0 4px 12px;
    max-height: 180px;
    overflow: auto;
    white-space: pre-wrap;
    font: 12px var(--font-mono);
    color: var(--text-2);
  }
  .answer {
    display: flex;
    gap: 8px;
    margin: 8px 0;
  }
  summary {
    cursor: pointer;
    color: var(--text-2);
    font-size: 13px;
  }
  .run {
    margin: 6px 0 0 12px;
  }
  .choices {
    display: grid;
    gap: 10px;
  }
  .choices button {
    display: grid;
    gap: 2px;
    padding: 10px 14px;
    text-align: left;
    color: var(--text);
    cursor: pointer;
  }
  .choices span {
    color: var(--text-2);
    font-size: 12.5px;
  }
  fieldset {
    display: flex;
    flex-wrap: wrap;
    gap: 6px 14px;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
  }
</style>
