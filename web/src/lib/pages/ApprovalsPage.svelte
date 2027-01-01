<script lang="ts">
  // Approvals: what waits for a second person, rights that end by themselves, and the rules.
  import '../deck.css'
  import Check from '@lucide/svelte/icons/check'
  import Siren from '@lucide/svelte/icons/siren'
  import Undo from '@lucide/svelte/icons/undo-2'
  import X from '@lucide/svelte/icons/x'
  import { errorText } from '../api'
  import { approvals, endProblem, localInput, minutesLeft, needsAttention, STATE_LABEL, statePill, type AccessAsk, type Approval, type ApprovalPolicy, type TimedAccess } from '../approvals'
  import { ago } from '../format'
  import { t } from '../i18n.svelte'
  import { live } from '../live.svelte'
  import { permissions, RELATION_LABEL, relationHint, RELATIONS_OF, toggled, type Relation } from '../permissions'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'

  let { tab = '' }: { tab?: string } = $props()
  let admin = $derived(session.can('admin'))
  let now = $state(Date.now())
  let items = $state<Approval[] | null>(null)
  let enabled = $state(false)
  let timed = $state<TimedAccess[]>([])
  let asks = $state<AccessAsk[]>([])
  let policy = $state<ApprovalPolicy | null>(null)
  let error = $state('')

  async function load() {
    try {
      const [a, g] = await Promise.all([approvals.list(), approvals.timed()])
      items = a.approvals
      enabled = a.enabled
      timed = g.timed
      asks = g.asks
      error = ''
    } catch (e) {
      error = errorText(e)
    }
    now = Date.now()
  }
  async function loadPolicy() {
    try {
      policy = await approvals.policy()
      reset()
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    const timer = setInterval(() => void load(), 10_000)
    return () => clearInterval(timer)
  })
  $effect(() => {
    if (admin) void loadPolicy()
  })

  const kindTitle = (id: string) => t(policy?.all.find((k) => k.id === id)?.title ?? id)
  function left(until: string): string {
    const m = minutesLeft(until, now)
    return m < 90 ? t('{m} min left', { m }) : m < 48 * 60 ? t('{h} h left', { h: Math.round(m / 60) }) : t('{d} days left', { d: Math.round(m / 1440) })
  }

  // ---- One request --------------------------------------------------------------------------
  let shown = $state<Approval | null>(null)
  let reason = $state('')
  let glass = $state(false)
  let busy = $state(false)
  let formError = $state('')
  async function show(a: Approval) {
    reason = a.mine ? (a.note ?? '') : ''
    glass = false
    formError = ''
    try {
      shown = await approvals.get(a.id)
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not opened'), detail: errorText(e) })
    }
  }
  async function run(f: () => Promise<unknown>) {
    busy = true
    formError = ''
    try {
      await f()
      await load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }
  const decide = (what: 'approve' | 'refuse' | 'note' | 'break-glass' | 'acknowledge') =>
    run(async () => {
      if (!shown) return
      const r = await approvals.decide(shown, what, reason)
      if (r.state === 'failed') toasts.push({ kind: 'error', title: t('Approved, but it failed'), detail: r.error })
      else toasts.push({ kind: 'info', title: r.state === 'done' && what !== 'acknowledge' ? t('Done') : t('Saved') })
      shown = null
    })

  // ---- Rights for a limited time ------------------------------------------------------------
  let machines = $derived((live.snapshot?.domains ?? []).map((d) => ({ id: d.uuid, name: d.name })))
  let form = $state<{ ask: boolean; user: string; machine: string; relations: Relation[]; until: string; minutes: number; reason: string } | null>(null)
  let users = $state<string[]>([])
  async function open(ask: boolean) {
    formError = ''
    if (!ask) users = await permissions.subjects().then((s) => s.users, () => [])
    form = { ask, user: users[0] ?? '', machine: machines[0]?.id ?? '', relations: ['can_view', 'can_operate'], until: localInput(new Date(Date.now() + 4 * 3600e3)), minutes: 120, reason: '' }
  }
  let formProblem = $derived(
    !form ? '' : !form.machine ? t('There is no machine to choose.') : !form.relations.length ? t('Choose at least one permission.') : form.ask ? (form.reason.trim() ? '' : t('Say why.')) : !form.user.trim() ? t('Choose who gets it.') : t(endProblem(form.until)),
  )
  const submit = () =>
    run(async () => {
      if (!form || formProblem) return
      const object = { kind: 'machine' as const, id: form.machine }
      if (form.ask) await approvals.ask({ object, relations: form.relations, minutes: form.minutes, reason: form.reason.trim() })
      else await approvals.give({ subject: { kind: 'user', name: form.user.trim() }, object, relations: form.relations, until: new Date(form.until).toISOString() })
      toasts.push({ kind: 'info', title: form.ask ? t('Asked. An administrator decides.') : t('Given') })
      form = null
    })
  const DURATIONS: [number, string][] = [[30, '30 minutes'], [60, '1 hour'], [120, '2 hours'], [480, '8 hours'], [1440, '1 day'], [10080, '7 days']]
  const length = (m: number) => (m < 120 ? t('{m} min', { m }) : m < 2880 ? t('{h} h', { h: Math.round(m / 60) }) : t('{d} days', { d: Math.round(m / 1440) }))
  const does = (r: Relation[]) => r.map((x) => t(RELATION_LABEL[x])).join(', ')

  // ---- Rules --------------------------------------------------------------------------------
  let edit = $state({ enabled: false, kinds: [] as string[], hours: 24, approvers: [] as string[] })
  function reset() {
    if (policy) edit = { enabled: policy.enabled, kinds: policy.enabled || policy.kinds?.length ? [...(policy.kinds ?? [])] : ['machine', 'disk', 'backup', 'access'], hours: policy.hours || 24, approvers: [...(policy.approvers ?? [])] }
  }
  const flip = (l: string[], x: string) => (l.includes(x) ? l.filter((y) => y !== x) : [...l, x])
  let ruleProblem = $derived(!edit.enabled ? '' : policy?.why ? t(policy.why) : !edit.kinds.length ? t('Choose what needs approval.') : edit.approvers.length === 1 ? t('Choose at least two: nobody approves their own request.') : '')
  const save = () =>
    run(async () => {
      policy = await approvals.savePolicy(edit)
      reset()
      toasts.push({ kind: 'info', title: t('Saved') })
    })
  let waiting = $derived((items ?? []).filter(needsAttention).length)
</script>

<svelte:head><title>{t('Approvals · VirtoMir')}</title></svelte:head>

<header class="page-head">
  <div>
    <h1>{t('Approvals')}</h1>
    <p class="muted">{t('Powerful actions wait for a second person, and rights end by themselves.')}</p>
  </div>
</header>

<div class="deck">
  <nav class="tabs">
    <a href="/approvals" class:on={!['access', 'rules'].includes(tab)} onclick={router.link}>{t('Requests')}{#if waiting}<span class="tag">{waiting}</span>{/if}</a>
    <a href="/approvals#access" class:on={tab === 'access'} onclick={router.link}>{t('Limited rights')}{#if asks.length}<span class="tag">{asks.length}</span>{/if}</a>
    {#if admin}<a href="/approvals#rules" class:on={tab === 'rules'} onclick={router.link}>{t('Rules')}</a>{/if}
  </nav>

  {#if error}<div class="ui-error-box">{error}</div>{/if}

  {#if tab === 'access'}
    <div class="bar">
      <p class="muted">{t('Extra rights on one machine until a time you choose. They end on their own.')}</p>
      <div class="right">
        {#if admin}<button class="ui-btn primary" onclick={() => open(false)}>{t('Give a right')}</button>{:else}<button class="ui-btn primary" onclick={() => open(true)}>{t('Ask for a right')}</button>{/if}
      </div>
    </div>
    {#each asks as k (k.id)}
      <section class="ui-panel card">
        <div class="card-head">
          <div>
            <h3>{t('{user} asks: {what} on {name}', { user: k.user, what: does(k.relations), name: k.object.name ?? k.object.id ?? '' })}</h3>
            <p class="muted small">{t('For {time}', { time: length(k.minutes) })} · {ago(now - Date.parse(k.created))}</p>
            <p>{k.reason}</p>
          </div>
          <div class="right">
            {#if k.user === session.info?.user}
              <ConfirmButton label={t('Withdraw')} confirm={t('Withdraw it')} icon={Undo} run={() => approvals.answer(k.id, 'withdraw').then(load)} />
            {:else if admin}
              <ConfirmButton label={t('Refuse')} confirm={t('Refuse it')} icon={X} run={() => approvals.answer(k.id, 'refuse').then(load)} />
              <button class="ui-btn sm primary" disabled={busy} onclick={() => run(() => approvals.answer(k.id, 'give'))}><Check size={13} /> {t('Give')}</button>
            {/if}
          </div>
        </div>
      </section>
    {/each}
    {#if formError && !form}<div class="ui-error-box">{formError}</div>{/if}
    <section class="ui-panel card">
      {#if timed.length}
        <table class="t">
          <thead><tr><th>{t('Who')}</th><th>{t('What')}</th><th>{t('Machine')}</th><th>{t('Ends')}</th><th></th></tr></thead>
          <tbody>
            {#each timed as g (g.id)}
              <tr>
                <td>{g.subject.name}{#if g.by}<div class="muted small">{t('given by {user}', { user: g.by })}</div>{/if}</td>
                <td>{does(g.relations)}</td>
                <td>{g.object.name ?? g.object.id}</td>
                <td>{new Date(g.until).toLocaleString()}<div class="muted small">{left(g.until)}</div></td>
                <td class="right-cell"><ConfirmButton label={t('End now')} confirm={t('End it now')} icon={X} run={() => approvals.end(g.id).then(load)} /></td>
              </tr>
            {/each}
          </tbody>
        </table>
      {:else}
        <p class="muted">{t('Nobody has a right for a limited time now.')}</p>
      {/if}
    </section>
  {:else if tab === 'rules' && admin}
    {#if policy}
      <section class="ui-panel card">
        <label class="switch"><input type="checkbox" class="ui-switch" bind:checked={edit.enabled} disabled={!edit.enabled && !!policy.why} /> <strong>{t('Powerful actions need a second person')}</strong></label>
        {#if policy.why}<p class="problem">{t(policy.why)}</p>{/if}
        <p class="hint">{t('The request is kept exactly as it was sent. Another administrator looks at it and approves; it then runs once, with the rights the requester has at that moment. These rules hold on this host only: set them on every host of a cluster.')}</p>
        <div class="kinds">
          {#each policy.all as k (k.id)}
            <label><input type="checkbox" checked={k.always || edit.kinds.includes(k.id)} disabled={k.always || !edit.enabled} onchange={() => (edit.kinds = flip(edit.kinds, k.id))} /><span><strong>{t(k.title)}</strong><span class="muted small">{t(k.hint)}</span></span></label>
          {/each}
        </div>
        <label class="ui-field short"><span class="label">{t('A request waits for')}</span>
          <select class="ui-input" bind:value={edit.hours} disabled={!edit.enabled}>
            {#each [...new Set([1, 4, 24, 72, 168, edit.hours])].sort((a, b) => a - b) as h (h)}<option value={h}>{length(h * 60)}</option>{/each}
          </select>
        </label>
        <p class="label">{t('Who approves')}</p>
        <div class="right">
          {#each policy.admins as u (u)}<label class="who"><input type="checkbox" checked={edit.approvers.includes(u)} disabled={!edit.enabled} onchange={() => (edit.approvers = flip(edit.approvers, u))} /> {u}</label>{/each}
        </div>
        <p class="hint">{t('Nobody ticked: every administrator.')}</p>
        {#if ruleProblem}<p class="problem">{ruleProblem}</p>{/if}
        {#if formError}<div class="ui-error-box">{formError}</div>{/if}
        <div class="right"><button class="ui-btn primary" disabled={busy || !!ruleProblem} onclick={save}>{t('Save')}</button></div>
      </section>
    {:else if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else if items === null}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else}
    {#if !enabled}
      <section class="ui-panel card"><p class="muted">{t('Approvals are off: everything runs at once.')} {#if admin}<a href="/approvals#rules" onclick={router.link}>{t('Choose what needs a second person')}</a>{/if}</p></section>
    {/if}
    {#if items.length}
      <section class="ui-panel card">
        <table class="t">
          <thead><tr><th>{t('What')}</th><th>{t('Who')}</th><th>{t('When')}</th><th>{t('State')}</th><th></th></tr></thead>
          <tbody>
            {#each items as a (a.id)}
              <tr>
                <td><strong>{a.kinds.map(kindTitle).join(', ')}</strong>{#if a.object}<div>{a.object}</div>{/if}{#if a.note}<div class="muted small">{a.note}</div>{/if}</td>
                <td>{a.user}{#if a.token}<div class="muted small">{t('API token {name}', { name: a.token })}</div>{/if}</td>
                <td>{ago(now - Date.parse(a.created))}{#if a.state === 'waiting'}<div class="muted small">{left(a.expires)}</div>{/if}</td>
                <td>
                  <span class="pill {statePill(a.state)}">{t(STATE_LABEL[a.state] ?? a.state)}</span>{#if a.glass}<span class="pill drop">{a.seen ? t('Without approval, noted') : t('Without approval')}</span>{/if}
                  {#if a.by && !a.glass}<div class="muted small">{a.by}{a.answer ? `: ${a.answer}` : ''}</div>{/if}
                  {#if a.error}<div class="problem">{a.error}</div>{/if}
                </td>
                <td class="right-cell"><button class="ui-btn sm" onclick={() => show(a)}>{a.state === 'waiting' && !a.why ? t('Decide') : t('Details')}</button></td>
              </tr>
            {/each}
          </tbody>
        </table>
      </section>
    {:else if enabled}
      <p class="muted">{t('Nothing waits and nothing was asked for yet.')}</p>
    {/if}
  {/if}
</div>

<Dialog open={!!shown} title={shown ? shown.kinds.map(kindTitle).join(', ') : ''} subtitle={shown?.object} width={600} onclose={() => (shown = null)}>
  {#if shown}
    <div class="deck">
      <dl>
        <dt>{t('Who')}</dt><dd>{shown.user}{shown.token ? ` (${t('API token {name}', { name: shown.token })})` : ''}{shown.remote ? `, ${shown.remote}` : ''}</dd>
        {#if shown.note}<dt>{t('Why')}</dt><dd>{shown.note}</dd>{/if}
        <dt>{t('Request')}</dt><dd class="mono">{shown.method} {shown.path}</dd>
        <dt>{t('Fingerprint')}</dt><dd class="mono">{shown.fingerprint}</dd>
        {#if shown.answer}<dt>{t('Answer')}</dt><dd>{shown.by}: {shown.answer}</dd>{/if}
        {#if shown.error}<dt>{t('Error')}</dt><dd class="problem">{shown.error}</dd>{/if}
      </dl>
      {#if shown.body}<pre class="code">{shown.body}</pre><p class="hint">{t('Secrets are blanked out here; the fingerprint covers the whole request.')}</p>{/if}
      {#if shown.state === 'waiting' && (shown.mine || !shown.why)}
        <label class="ui-field"><span class="label">{glass ? t('Why it cannot wait') : shown.mine ? t('Why you want it') : t('Your reason')}</span><input class="ui-input" maxlength="500" bind:value={reason} /></label>
        {#if glass}<p class="problem">{t('It runs now, without a second person. Everybody who gets alerts is told, and it stays on this page until another administrator has taken note.')}</p>{/if}
      {:else if shown.state === 'waiting'}<p class="hint">{t(shown.why ?? '')}</p>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </div>
  {/if}
  {#snippet footer()}
    {#if shown?.state === 'waiting' && shown.mine}
      {#if glass}
        <button class="ui-btn ghost" onclick={() => (glass = false)}>{t('Back')}</button>
        <button class="ui-btn danger" disabled={busy || reason.trim().length < 10} title={reason.trim().length < 10 ? t('Say why, in at least 10 characters') : ''} onclick={() => decide('break-glass')}><Siren size={14} /> {t('Run it without approval')}</button>
      {:else}
        {#if admin}<button class="ui-btn ghost" onclick={() => ((glass = true), (reason = ''))}><Siren size={14} /> {t('It cannot wait…')}</button>{/if}
        <button class="ui-btn" disabled={busy} onclick={() => decide('refuse')}>{t('Withdraw')}</button>
        <button class="ui-btn primary" disabled={busy || !reason.trim()} title={reason.trim() ? '' : t('Say why.')} onclick={() => decide('note')}>{t('Save the reason')}</button>
      {/if}
    {:else if shown?.state === 'waiting' && !shown.why}
      <button class="ui-btn danger" disabled={busy || !reason.trim()} title={reason.trim() ? '' : t('Say why.')} onclick={() => decide('refuse')}><X size={14} /> {t('Refuse')}</button>
      <button class="ui-btn primary" disabled={busy} onclick={() => decide('approve')}><Check size={14} /> {t('Approve and run')}</button>
    {:else if shown?.glass && !shown.seen && !shown.mine && admin}
      <button class="ui-btn primary" disabled={busy} onclick={() => decide('acknowledge')}>{t('I have taken note')}</button>
    {:else}<button class="ui-btn" onclick={() => (shown = null)}>{t('Close')}</button>{/if}
  {/snippet}
</Dialog>

<Dialog open={!!form} title={form?.ask ? t('Ask for a right') : t('Give a right')} subtitle={t('It ends by itself')} onclose={() => (form = null)}>
  {#if form}
    <form id="timed" class="deck-form" onsubmit={(e) => (e.preventDefault(), submit())}>
      {#if !form.ask}
        <label class="ui-field"><span class="label">{t('Who')}</span><input class="ui-input" list="timed-users" bind:value={form.user} /></label>
        <datalist id="timed-users">{#each users as u (u)}<option value={u}></option>{/each}</datalist>
      {/if}
      <label class="ui-field"><span class="label">{t('Machine')}</span><select class="ui-input" bind:value={form.machine}>{#each machines as m (m.id)}<option value={m.id}>{m.name}</option>{/each}</select></label>
      <div class="kinds">
        {#each RELATIONS_OF.machine as r (r)}
          <label><input type="checkbox" checked={form.relations.includes(r)} onchange={() => form && (form.relations = toggled(form.relations, r))} /><span><strong>{t(RELATION_LABEL[r])}</strong><span class="muted small">{t(relationHint('machine', r))}</span></span></label>
        {/each}
      </div>
      {#if form.ask}
        <label class="ui-field"><span class="label">{t('For how long')}</span><select class="ui-input" bind:value={form.minutes}>{#each DURATIONS as [m, l] (m)}<option value={m}>{t(l)}</option>{/each}</select></label>
        <label class="ui-field"><span class="label">{t('Why')}</span><input class="ui-input" maxlength="500" bind:value={form.reason} /></label>
      {:else}
        <label class="ui-field"><span class="label">{t('Until')}</span><input class="ui-input" type="datetime-local" bind:value={form.until} /></label>
      {/if}
      {#if formProblem}<p class="problem">{formProblem}</p>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (form = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="timed" disabled={busy || !!formProblem} title={formProblem}>{form?.ask ? t('Ask') : t('Give')}</button>
  {/snippet}
</Dialog>

<style>
  .tabs .tag {
    line-height: 14px;
  }
  .kinds {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin: 12px 0;
  }
  .kinds label,
  .who,
  .switch {
    display: flex;
    gap: 8px;
    align-items: flex-start;
  }
  .kinds label > span {
    display: flex;
    flex-direction: column;
  }
  .muted.small {
    color: var(--text-3);
    font-size: 12px;
  }
  .short {
    max-width: 240px;
  }
  .label {
    margin: 12px 0 4px;
  }
</style>
