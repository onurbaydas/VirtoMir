<script lang="ts">
  // Environments: copy several machines as one, copies for branches, changes tried on a copy.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import FlaskConical from '@lucide/svelte/icons/flask-conical'
  import { api, errorText, type Domain, type Job } from '../api'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import EnvForm from '../components/EnvForm.svelte'
  import EnvTrial from '../components/EnvTrial.svelte'
  import { envs, maxCopies, maxHours, wayIn, type CopyRequest, type CopyState, type EnvCopy, type Environment, type EnvsReply, type Outcome, type Trial, type TrialState } from '../envs'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { list } from '../reply'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  let data = $state<EnvsReply | null>(null)
  let machines = $state<Domain[]>([])
  let error = $state('')
  let tab = $state<'envs' | 'trials'>('envs')
  let admin = $derived(session.can('admin'))

  async function load() {
    try {
      data = await envs.all()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void load()
    api.get<{ domains?: Domain[] | null }>('/api/v1/domains').then((r) => (machines = list(r.domains)), () => {})
    const id = setInterval(() => !document.hidden && void load(), 5000)
    return () => clearInterval(id)
  })
  async function act(f: () => Promise<unknown>, done = '') {
    try {
      await f()
      if (done) toasts.push({ kind: 'info', title: done })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    void load()
  }
  const follow = (j: Job, success: string) => {
    track(j, { success, onSuccess: () => void load(), onFailure: () => void load() })
    void load()
  }

  const STATE: Record<CopyState, [string, string]> = { creating: [t('being made'), 'warn'], ready: [t('ready'), ''], unwell: [t('a check failed'), 'warn'], failed: [t('failed'), 'drop'], deleting: [t('deleting'), 'off'], stuck: [t('not cleaned up yet'), 'drop'] }
  const TRIAL: Record<TrialState, [string, string]> = { running: [t('on the copy'), 'warn'], passed: [t('passed on the copy'), ''], failed: [t('failed'), 'drop'], applying: [t('on the real machine'), 'warn'], applied: [t('made'), ''], reverted: [t('taken back'), 'off'] }
  const CHANGE = { packages: t('All updates'), 'os-upgrade': t('New release'), script: t('Script'), size: t('CPUs and memory') }
  const KIND = { system: t('System'), kernel: t('Kernel'), package: t('Package'), service: t('Service'), failed: t('Failed service'), port: t('Port') }
  const HOW: Record<string, string> = { overlay: t('linked to the template'), reflink: t('shares unchanged blocks'), live: t('full copy, taken while running'), full: t('full copy') }
  const when = (s?: string) => (s ? new Date(s).toLocaleString() : '')
  const mine = (c: EnvCopy) => admin || c.owner === session.info?.user
  const host = location.hostname

  let edit = $state<Environment | null>(null)
  const fresh = (): Environment => ({ id: '', name: '', members: [], limits: { maxCopies: 3, perUser: 0, maxHours: 168 }, operators: false })
  let trying = $state(false)
  let secret = $state<{ secret: string; url: string } | null>(null)
  const newSecret = (e: Environment) =>
    act(async () => {
      const r = await envs.secret(e.id)
      secret = { secret: r.secret, url: location.origin + r.path }
    })

  let copying = $state<{ env: Environment; q: CopyRequest; busy: boolean; error: string } | null>(null)
  const openCopy = (env: Environment) => (copying = { env, q: { name: '', hours: Math.min(8, maxHours(env)), linked: true, internet: false, forwards: [] }, busy: false, error: '' })
  async function copy(ev: SubmitEvent) {
    ev.preventDefault()
    const c = copying!
    c.busy = true
    c.error = ''
    try {
      const r = await envs.copy(c.env.id, $state.snapshot(c.q) as CopyRequest)
      copying = null
      follow(r.job, t('{name} is ready', { name: r.copy.name }))
    } catch (e) {
      c.error = errorText(e)
      c.busy = false
    }
  }
  let way = $state<{ copy: EnvCopy; machine: string; port: number; local: boolean } | null>(null)
  let real = $state<{ trial: Trial; autoRevert: boolean } | null>(null)
  const makeReal = () =>
    act(async () => {
      const { trial, autoRevert } = real!
      real = null
      const r = await envs.apply(trial.id, autoRevert)
      follow(r.job, t('The change is made on {name}', { name: trial.machineName }))
    })
</script>

<svelte:head><title>{t('Environments')} · VirtoMir</title></svelte:head>

{#snippet results(title: string, o: Outcome)}
  <details open={!!list(o.problems).length}>
    <summary>{title} <span class="muted small">{when(o.finished)}{o.by ? ` · ${o.by}` : ''}</span></summary>
    {#each list(o.problems) as p (p)}<p class="problem">{p}</p>{/each}
    {#each list(o.after) as r, i (i)}<div class="small"><span class="pill" class:drop={!r.ok}>{r.ok ? t('OK') : t('failed')}</span> {r.check} <span class="muted">{r.detail}</span></div>{/each}
    {#if o.compared}
      {#if list(o.diff).length}
        <table class="t"><thead><tr><th>{t('What')}</th><th>{t('Name')}</th><th>{t('Before')}</th><th>{t('After')}</th></tr></thead>
          <tbody>{#each list(o.diff).slice(0, 100) as d (d.kind + d.name)}<tr><td>{KIND[d.kind] ?? d.kind}</td><td>{d.name}{#if d.bad} <span class="pill warn">{t('look at this')}</span>{/if}</td><td>{d.before === 'yes' ? t('there') : (d.before ?? '–')}</td><td>{d.after === 'yes' ? t('there') : (d.after ?? '–')}</td></tr>{/each}</tbody></table>
        {#if list(o.diff).length > 100 || o.more}<p class="hint">{t('{n} more differences', { n: list(o.diff).length - Math.min(100, list(o.diff).length) + (o.more ?? 0) })}</p>{/if}
      {:else}<p class="hint">{t('Packages, services and ports are as before.')}</p>{/if}
    {:else}<p class="hint">{t('The inside of the system could not be compared.')}</p>{/if}
    {#if o.output}<details><summary class="small">{t('Output')}</summary><pre class="code">{o.output}</pre></details>{/if}
  </details>
{/snippet}

<div class="deck">
  <header class="page-head"><div><h1>{t('Environments')}</h1><p class="lead"><span class="pill warn">{t('experimental')}</span> {t('Copy machines that belong together as one. The copy has the same addresses on a network of its own, so nothing in it has to be set up again.')}</p></div>
    {#if admin && data}<div class="bar"><button class="ui-btn" onclick={() => (trying = true)}><FlaskConical size={14} /> {t('Try a change')}</button><button class="ui-btn primary" onclick={() => (edit = fresh())}><Plus size={14} /> {t('New environment')}</button></div>{/if}</header>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if data}
    <div class="tabs"><button class:on={tab === 'envs'} onclick={() => (tab = 'envs')}>{t('Environments')}</button><button class:on={tab === 'trials'} onclick={() => (tab = 'trials')}>{t('Tried changes')} {data.trials.length || ''}</button></div>
    {#if tab === 'envs'}
      {#each data.environments as e (e.id)}
        <div class="ui-panel card">
          <div class="card-head"><div><h3>{e.name}</h3><span class="muted small">{e.description}</span></div>
            <div class="right">
              {#if admin || (e.operators && session.can('operator'))}<button class="ui-btn primary" onclick={() => openCopy(e)}>{t('Copy…')}</button>{/if}
              {#if admin}<button class="ui-btn" onclick={() => (edit = e)}>{t('Edit')}</button><ConfirmButton label={t('Delete')} confirm={t('Delete? The machines stay')} run={() => act(() => envs.remove(e.id))} />{/if}
            </div></div>
          <p class="small">{[...e.members.map((m) => m.name), ...(e.project ? [t('the machines of a project')] : []), ...(e.profile ? [t('the machines with a profile')] : [])].join(', ')}</p>
          <p class="hint">{t('At most {n} copies, {h} hours each', { n: maxCopies(e), h: maxHours(e) })}</p>
          {#if e.hook?.enabled}
            <p class="small">{t('A copy for each pushed branch of {repo}', { repo: e.hook.repo })} {#if e.hook.branches}<code>{e.hook.branches}</code>{/if}
              {#if !data.secrets[e.id]}<span class="pill warn">{t('needs its secret')}</span>{/if}
              {#if admin}{#if data.secrets[e.id]}<ConfirmButton label={t('New webhook secret')} confirm={t('Replace it? The old one stops working')} run={() => newSecret(e)} />{:else}<button class="ui-btn" onclick={() => newSecret(e)}>{t('Make the webhook secret')}</button>{/if}{/if}</p>
          {/if}
        </div>
      {:else}<div class="ui-panel card"><p>{t('No environment yet. Choose the machines of an application, and copy them together for a test.')}</p></div>{/each}

      {#if data.copies.length}<h3>{t('Copies')}</h3>{/if}
      {#each data.copies as c (c.id)}
        <div class="ui-panel card">
          <div class="card-head"><div><h3>{c.name} <span class="pill {STATE[c.state][1]}">{STATE[c.state][0]}</span></h3>
              <span class="muted small">{c.environmentName} · {c.owner}{c.point ? ` · ${t('from {time}', { time: when(c.point) })}` : ''}{c.branch ? ` · ${c.branch} ${c.commit?.slice(0, 8) ?? ''}` : ''}</span></div>
            {#if mine(c)}<div class="right">
              {#if c.state === 'creating'}<button class="ui-btn" onclick={() => act(() => envs.cancel(c.id))}>{t('Stop')}</button>{/if}
              {#if c.state === 'ready' || c.state === 'unwell'}
                <button class="ui-btn" onclick={() => (way = { copy: c, machine: c.machines[0]?.source ?? '', port: 80, local: false })}>{t('Open a port')}</button>
                {#if c.expires}<button class="ui-btn" onclick={() => act(() => envs.extend(c.id, 8), t('Extended by 8 hours'))}>{t('8 hours more')}</button>{/if}
              {/if}
              {#if ['ready', 'unwell', 'stuck', 'failed'].includes(c.state)}<ConfirmButton label={t('Delete')} confirm={t('Delete its machines and disks?')} run={() => act(async () => follow(await envs.removeCopy(c.id), t('{name} deleted', { name: c.name })))} />{/if}
            </div>{/if}</div>
          {#if c.message}<p class="problem">{c.message}</p>{/if}
          {#if c.expires && c.state !== 'failed'}<p class="small">{t('Deleted by itself on {time}', { time: when(c.expires) })}</p>{/if}
          {#each c.forwards as f (f.hostPort ?? f.port)}
            <p class="small"><code>{wayIn(f, host)}</code> → {c.machines.find((m) => m.source === f.machine)?.sourceName}:{f.port} {#if f.error}<span class="pill drop">{f.error}</span>{/if}
              {#if mine(c)}<button class="ui-btn" onclick={() => act(() => envs.close(c.id, f.hostPort!))}>{t('Close')}</button>{/if}</p>
          {/each}
          <details><summary class="small">{t('Machines and log')}</summary>
            <table class="t"><thead><tr><th>{t('Machine')}</th><th>{t('Address')}</th><th>{t('Disks')}</th></tr></thead>
              <tbody>{#each c.machines as m (m.name)}<tr><td>{#if m.uuid}<a href={machineHref(m.uuid, 'console')}>{m.name}</a>{:else}{m.name}{/if}{#each list(m.notes) as n (n)}<div class="hint">{n}</div>{/each}</td><td>{m.nics.map((n) => n.address).filter(Boolean).join(', ') || '–'}</td><td>{HOW[m.how ?? ''] ?? '–'}</td></tr>{/each}</tbody></table>
            {#each c.checks as r, i (i)}<div class="small"><span class="pill" class:drop={!r.ok}>{r.ok ? t('OK') : t('failed')}</span> {r.machine}: {r.check} <span class="muted">{r.detail}</span></div>{/each}
            {#each c.log as l, i (i)}<div class="small" class:problem={l.bad}>{new Date(l.at).toLocaleTimeString()} {l.text}</div>{/each}
          </details>
        </div>
      {/each}
    {:else}
      {#each data.trials as x (x.id)}
        <div class="ui-panel card">
          <div class="card-head"><div><h3>{x.machineName}: {CHANGE[x.change.kind]} <span class="pill {TRIAL[x.state][1]}">{TRIAL[x.state][0]}</span></h3><span class="muted small">{x.owner} · {when(x.created)}</span></div>
            {#if admin}<div class="right">
              {#if x.state === 'passed'}<button class="ui-btn primary" onclick={() => (real = { trial: x, autoRevert: true })}>{t('Do it on the real one')}</button>{/if}
              {#if x.real?.snapshot && (x.state === 'applied' || x.state === 'failed')}<ConfirmButton label={t('Take it back')} confirm={t('Go back? What was written since is lost')} run={() => act(() => envs.revert(x.id), t('{name} is as before', { name: x.machineName }))} />{/if}
              {#if x.state !== 'running' && x.state !== 'applying'}<ConfirmButton label={t('Remove from the list')} confirm={t('Remove?')} run={() => act(() => envs.removeTrial(x.id))} />{/if}
            </div>{/if}</div>
          {#if x.message}<p class="problem">{x.message}</p>{/if}
          {#if x.tried}{@render results(t('On the copy'), x.tried)}{/if}
          {#if x.real?.finished && !x.real.finished.startsWith('0001')}{@render results(t('On the real machine'), x.real)}{/if}
        </div>
      {:else}<div class="ui-panel card"><p>{t('Nothing tried yet. Updates, a new release, a script or another size can be tried on a copy first.')}</p></div>{/each}
    {/if}
  {/if}
</div>

{#if edit}<EnvForm env={edit} {machines} onclose={() => (edit = null)} onsaved={() => ((edit = null), void load())} />{/if}
{#if trying && data}<EnvTrial {machines} environments={data.environments} onclose={() => (trying = false)} onstarted={(j, name) => ((trying = false), (tab = 'trials'), follow(j, t('The change passed on a copy of {name}', { name })))} />{/if}
{#if copying}
  {@const q = copying.q}
  <Dialog open title={t('Copy {name}', { name: copying.env.name })} subtitle={t('The machines go on running. They stand still for a moment while the copy begins.')} onclose={() => (copying = null)}>
    <form id="env-copy" class="deck-form" onsubmit={copy}>
      <label class="ui-field"><span>{t('Name (optional)')}</span><input class="ui-input" bind:value={q.name} pattern="[a-z0-9][a-z0-9\-]*" maxlength="31" placeholder="test" /></label>
      <label class="ui-field"><span>{t('Delete it after (hours)')}</span><input class="ui-input" type="number" min={admin ? 0 : 1} max={maxHours(copying.env)} bind:value={q.hours} /></label>
      {#if admin}<p class="hint">{t('0 keeps it until somebody deletes it.')}</p>{/if}
      <label><input type="checkbox" bind:checked={q.linked} /> {t('Share unchanged blocks where the storage can (fast and small)')}</label>
      <label><input type="checkbox" bind:checked={q.internet} /> {t('Let the copy fetch from the internet through a proxy')}</label>
      <p class="hint">{t('The copy reaches neither the real machines nor your network. Programs in it that send mail or call other services get no answer.')}</p>
      {#if copying.error}<div class="ui-error-box">{copying.error}</div>{/if}
    </form>
    {#snippet footer()}<button class="ui-btn" onclick={() => (copying = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="env-copy" disabled={copying?.busy}>{t('Copy')}</button>{/snippet}
  </Dialog>
{/if}
{#if way}
  <Dialog open title={t('Open a port')} subtitle={t('A TCP port of this host leads to a machine of the copy.')} onclose={() => (way = null)}>
    <form id="env-way" class="deck-form" onsubmit={(ev) => { ev.preventDefault(); const { copy: c, ...f } = way!; way = null; void act(() => envs.open(c.id, f)) }}>
      <label class="ui-field"><span>{t('Machine')}</span><select class="ui-input" bind:value={way.machine}>{#each way.copy.machines as m (m.source)}<option value={m.source}>{m.sourceName}</option>{/each}</select></label>
      <label class="ui-field"><span>{t('Port in the machine')}</span><input class="ui-input" type="number" min="1" max="65535" bind:value={way.port} required /></label>
      <label><input type="checkbox" bind:checked={way.local} /> {t('Only from this host itself')}</label>
      <p class="hint">{t("The port on the host is chosen by itself. The host's firewall may have to let it through.")}</p>
    </form>
    {#snippet footer()}<button class="ui-btn" onclick={() => (way = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="env-way">{t('Open')}</button>{/snippet}
  </Dialog>
{/if}
{#if secret}
  <Dialog open title={t('Webhook')} subtitle={t('Enter both at GitHub or GitLab. The secret is shown only now.')} width={620} onclose={() => (secret = null)}>
    <div class="deck-form">
      <label class="ui-field"><span>{t('Address')}</span><input class="ui-input mono" readonly value={secret.url} /></label>
      <label class="ui-field"><span>{t('Secret')}</span><input class="ui-input mono" readonly value={secret.secret} /></label>
      <p class="hint">{t('Content type: application/json. Event: push.')}</p>
    </div>
    {#snippet footer()}<button class="ui-btn primary" onclick={() => (secret = null)}>{t('Close')}</button>{/snippet}
  </Dialog>
{/if}
{#if real}
  <Dialog open title={t('Change {name} now?', { name: real.trial.machineName })} subtitle={t('The same change, now on the real machine. A snapshot is taken first.')} onclose={() => (real = null)}>
    <div class="deck-form">
      <label><input type="checkbox" bind:checked={real.autoRevert} /> {t('Go back to the snapshot by itself when a check fails')}</label>
      {#if real.trial.change.restart || real.trial.change.kind === 'size' || real.trial.change.kind === 'os-upgrade'}<p class="hint">{t('The machine restarts for this.')}</p>{/if}
      <p class="hint">{t('Going back loses what the machine wrote after the snapshot.')}</p>
    </div>
    {#snippet footer()}<button class="ui-btn" onclick={() => (real = null)}>{t('Cancel')}</button><button class="ui-btn primary" onclick={makeReal}>{t('Do it on the real one')}</button>{/snippet}
  </Dialog>
{/if}
