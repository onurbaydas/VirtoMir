<script lang="ts">
  // Application checks of one machine: what has to work, and what happens when it does not.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import Trash from '@lucide/svelte/icons/trash'
  import { errorText } from '../api'
  import { ago } from '../format'
  import { t } from '../i18n.svelte'
  import { missing, newCheck, newWatch, resilience, type AppChecks, type AppHealth, type CheckKind, type Step, type Watch } from '../resilience'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  /** machines: those it may depend on (of the same host). */
  let { uuid, machines }: { uuid: string; machines: { uuid: string; name: string }[] } = $props()

  const KIND: Record<CheckKind, string> = { tcp: t('A port is open'), http: t('A web address answers'), service: t('A service runs (guest agent)'), heartbeat: t('The application gives a heartbeat (guest agent)') }
  const HEALTH: Record<AppHealth, { label: string; pill: string }> = {
    '': { label: t('Not looked yet'), pill: 'off' }, ok: { label: t('Works'), pill: '' }, failing: { label: t('Not answering'), pill: 'warn' },
    down: { label: t('Down'), pill: 'drop' }, unknown: { label: t('Unknown'), pill: 'off' }, quiet: { label: t('Paused'), pill: 'off' },
  }
  const STEP: Record<Step, string> = { service: t('service restarted'), machine: t('machine restarted'), move: t('moved to another host'), 'give-up': t('given up') }
  const MISSING = { check: t('Add at least one check.'), port: t('A port is between 1 and 65535.'), service: t('Enter the name of the service, such as postgresql.'), path: t('The path begins with / and has no spaces.'), beat: t('A heartbeat needs a name without spaces.') }

  let v = $state<AppChecks | null>(null)
  let w = $state<Watch | null>(null)
  let error = $state('')
  let saving = $state(false)
  let admin = $derived(session.can('admin'))
  let lacks = $derived(w ? missing(w) : '')
  let others = $derived(machines.filter((m) => m.uuid !== uuid))

  function take(r: AppChecks) {
    v = r
    if (!r.watch) {
      w = null
      return
    }
    const { uuid: _, done: __, ...rest } = r.watch
    w = { ...rest, checks: rest.checks.map((c) => ({ ...c })), dependsOn: [...rest.dependsOn] }
  }
  $effect(() => {
    const id = uuid
    resilience.appChecks(id).then((r) => id === uuid && take(r)).catch((e) => (error = errorText(e)))
    // Only the state is refreshed: what is being typed stays.
    const timer = setInterval(() => {
      resilience.appChecks(id).then((r) => id === uuid && v && (v = r)).catch(() => {})
    }, 15_000)
    return () => clearInterval(timer)
  })

  async function save() {
    if (!w) return
    saving = true
    error = ''
    try {
      take(await resilience.saveAppChecks(uuid, w))
      toasts.push({ kind: 'info', title: t('Application checks saved') })
    } catch (e) {
      error = errorText(e)
    } finally {
      saving = false
    }
  }
  async function remove() {
    await resilience.deleteAppChecks(uuid)
    take({ watch: null, state: null, clustered: v?.clustered ?? false })
  }
</script>

<section class="ui-panel card deck">
  <div class="card-head">
    <h3>{t('Application checks')}</h3>
    {#if v?.watch}
      {@const s = HEALTH[v.watch.enabled ? (v.state?.health ?? '') : 'quiet']}
      <span class="pill {s.pill}">{s.label}</span>
    {/if}
  </div>
  <p class="muted">{t('Looks whether the application in this machine works, not only the machine. When it stops, the service is restarted first, then the machine, then it moves to another host. Nothing happens while a job such as a backup runs on this host. Experimental.')}</p>
  {#if error}<div class="ui-error-box">{error}</div>{/if}

  {#if v?.state}
    {#if v.state.note}<p>{v.state.note}</p>{/if}
    {#if v.state.gaveUp}<div class="ui-error-box">{t('Every allowed step was tried. Somebody has to look at it; it starts over when the application works again or the checks are saved.')}</div>{/if}
    <p class="small muted">{t('Looked {ago}', { ago: ago(Date.now() - Date.parse(v.state.at)) })}</p>
  {/if}
  {#if v?.watch?.done?.length}
    <p class="small">{t('In the last day:')} {v.watch.done.map((d) => `${new Date(d.at).toLocaleTimeString()} ${STEP[d.step]}`).join(', ')}</p>
  {/if}

  {#if v && !w}
    <button class="ui-btn sm" disabled={!admin} title={session.why('admin')} onclick={() => (w = newWatch())}><Plus size={14} /> {t('Set up checks')}</button>
  {:else if w}
    <form onsubmit={(e) => (e.preventDefault(), save())}>
      <label class="ui-switch"><input type="checkbox" bind:checked={w.enabled} /> <span>{t('Check this machine')}</span></label>
      {#each w.checks as c, i (i)}
        <div class="row">
          <select class="ui-input" aria-label={t('Kind of check')} value={c.kind} onchange={(e) => (w!.checks[i] = newCheck(e.currentTarget.value as CheckKind))}>
            {#each Object.entries(KIND) as [k, label] (k)}<option value={k}>{label}</option>{/each}
          </select>
          {#if c.kind === 'tcp' || c.kind === 'http'}
            <input class="ui-input short" type="number" min="1" max="65535" aria-label={t('Port')} bind:value={c.port} />
          {/if}
          {#if c.kind === 'http'}
            <input class="ui-input" aria-label={t('Path')} bind:value={c.path} />
            <label class="ui-switch"><input type="checkbox" checked={!!c.tls} onchange={(e) => { c.tls = e.currentTarget.checked; if (c.tls && c.port === 80) c.port = 443; else if (!c.tls && c.port === 443) c.port = 80 }} /> <span>HTTPS</span></label>
          {:else if c.kind === 'service' || c.kind === 'heartbeat'}
            <input class="ui-input" aria-label={t('Name')} placeholder={c.kind === 'service' ? 'postgresql' : 'app'} bind:value={c.name} />
          {/if}
          <button type="button" class="ui-btn sm ghost" aria-label={t('Remove')} onclick={() => w!.checks.splice(i, 1)}><Trash size={14} /></button>
        </div>
        {#if c.kind === 'heartbeat'}<p class="small muted">{t('The application runs this at least every {n} seconds:', { n: c.maxAgeSec ?? 120 })} <code>mkdir -p /run/virtomir/heartbeat && touch /run/virtomir/heartbeat/{c.name}</code></p>{/if}
      {/each}
      {#if w.checks.length < 10}<button type="button" class="ui-btn sm" onclick={() => w!.checks.push(newCheck('tcp'))}><Plus size={14} /> {t('Add a check')}</button>{/if}

      <h3>{t('When it stops working')}</h3>
      <label class="ui-field"><span class="label">{t('1. Restart this service (empty: skip; Linux guests with the guest agent)')}</span><input class="ui-input" placeholder="postgresql" bind:value={w.service} /></label>
      <label class="ui-switch"><input type="checkbox" bind:checked={w.restartMachine} /> <span>{t('2. Restart the machine (at most 3 times a day)')}</span></label>
      <label class="ui-switch"><input type="checkbox" bind:checked={w.move} disabled={!v?.clustered && !w.move} /> <span>{t('3. Move it to another host (at most once a day)')}{v?.clustered ? '' : ` · ${t('needs a cluster')}`}</span></label>

      <details>
        <summary>{t('Timing and dependencies')}</summary>
        <div class="row">
          <label class="ui-field"><span class="label">{t('Look every (seconds)')}</span><input class="ui-input short" type="number" min="10" max="3600" bind:value={w.everySec} /></label>
          <label class="ui-field"><span class="label">{t('Failures in a row')}</span><input class="ui-input short" type="number" min="2" max="20" bind:value={w.failures} /></label>
          <label class="ui-field"><span class="label">{t('Time to start (seconds)')}</span><input class="ui-input short" type="number" min="30" max="3600" bind:value={w.bootSec} /></label>
        </div>
        {#if others.length}
          <p>{t('It needs these machines; while one of them is down, nothing is done here:')}</p>
          <div class="row">
            {#each others as m (m.uuid)}<label><input type="checkbox" value={m.uuid} bind:group={w.dependsOn} /> {m.name}</label>{/each}
          </div>
        {/if}
      </details>

      <div class="row">
        <button class="ui-btn primary sm" disabled={saving || !!lacks || !admin} title={session.why('admin')}>{saving ? t('Saving…') : t('Save')}</button>
        {#if v?.watch}<ConfirmButton label={t('Remove the checks')} confirm={t('Stop checking this machine?')} run={remove} disabled={!admin} />
        {:else}<button type="button" class="ui-btn sm ghost" onclick={() => (w = null)}>{t('Cancel')}</button>{/if}
        {#if lacks}<span class="small muted">{MISSING[lacks]}</span>{/if}
      </div>
    </form>
  {/if}
</section>

<style>
  .card {
    display: grid;
    gap: 10px;
    padding: 14px 16px;
  }
  .card > :global(.ui-btn) {
    justify-self: start;
  }
  form {
    display: grid;
    gap: 10px;
    justify-items: start;
  }
  .row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px 12px;
  }
  .short {
    width: 110px;
  }
  p {
    margin: 0 0 8px;
  }
  code {
    overflow-wrap: anywhere;
  }
</style>
