<script lang="ts">
  // Hardware health: what will probably fail, how urgent it is, and emptying the host before.
  import '../deck.css'
  import RefreshCw from '@lucide/svelte/icons/refresh-cw'
  import MoveRight from '@lucide/svelte/icons/move-right'
  import { errorText } from '../api'
  import { ago, formatKiB } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { chartPoints, keyOf, resilience, type Evacuation, type HostHealth, type Point, type Urgency } from '../resilience'
  import { session } from '../session.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import EnergyPanel from '../components/EnergyPanel.svelte'
  import HostPowerCard from '../components/HostPowerCard.svelte'

  const URGENCY: Record<Urgency, { label: string; pill: string }> = {
    now: { label: t('Act now'), pill: 'drop' },
    days: { label: t('Within days'), pill: 'drop' },
    weeks: { label: t('Within weeks'), pill: 'warn' },
    watch: { label: t('Keep an eye on it'), pill: 'off' },
  }
  const METRIC: Record<string, string> = {
    failing: t('Reports a failure'), temperature: t('Temperature'), wear: t('Writes used up'), warning: t('Warnings'), spare: t('Spare blocks'), media: t('Read errors'),
    reallocated: t('Replaced sectors'), unreadable: t('Unreadable sectors'), pending: t('Unreadable sectors'), uncorrectable: t('Lost sectors'), cable: t('Transfer errors'),
    corrected: t('Corrected errors'), uncorrected: t('Uncorrected errors'), fan: t('Fan speed'), alarm: t('Alarm'), supply: t('Power supply'), state: t('State'),
    degraded: t('Missing disks'), errors: t('Errors'), packets: t('Packets'), drops: t('Times the link went down'),
  }
  const unit = (m: string) => (m === 'temperature' ? ' °C' : m === 'wear' || m === 'spare' ? ' %' : m === 'fan' ? ' RPM' : '')

  let h = $state<HostHealth | null>(null)
  let error = $state('')
  let looking = $state(false)
  let plan = $state<Evacuation | null>(null)
  let planning = $state(false)
  let open = $state('')
  let points = $state<Point[]>([])
  let admin = $derived(session.can('admin'))
  let shown = $derived(h?.readings.filter((r) => !['failing', 'alarm', 'packets', 'supply', 'state', 'warning'].includes(r.metric)) ?? [])

  async function run(f: () => Promise<HostHealth>) {
    try {
      h = await f()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void run(resilience.health)
  })

  async function look() {
    looking = true
    await run(resilience.look)
    looking = false
  }
  async function makePlan() {
    planning = true
    try {
      plan = await resilience.evacuation()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
    planning = false
  }
  async function evacuate() {
    const job = await resilience.evacuate()
    plan = null
    track(job, { success: t('This host is empty') })
  }
  async function show(key: string) {
    open = open === key ? '' : key
    points = []
    if (!open) return
    try {
      const p = await resilience.history(key)
      if (open === key) points = p
    } catch (e) {
      error = errorText(e)
    }
  }
</script>

<div class="deck">
  <header class="page-head">
    <div>
      <h1>{t('Health')}</h1>
      <p class="lead">{t("What this host's disks, memory, fans, power supplies and links say about themselves, and what will probably fail next. Experimental: the limits come from data sheets and have not been tried on many servers.")}</p>
    </div>
    <button class="ui-btn sm" disabled={looking || !admin} title={session.why('admin')} onclick={look}><RefreshCw size={14} /> {looking ? t('Looking…') : t('Look now')}</button>
  </header>

  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if h}
    <section class="ui-panel card">
      <div class="card-head">
        <h3>{t('Findings')}</h3>
        <span class="muted small">{Date.parse(h.at) > 0 ? t('Looked {ago}', { ago: ago(Date.now() - Date.parse(h.at)) }) : t('Not looked yet')}</span>
      </div>
      {#each h.findings as f (f.id)}
        <div class="finding">
          <span class="pill {URGENCY[f.urgency].pill}">{URGENCY[f.urgency].label}</span>
          <div>
            <p>{f.text}</p>
            <p class="muted small">{t('Since {when}', { when: new Date(f.since).toLocaleString() })}{f.hostAtRisk ? ` · ${t('the whole host is at risk')}` : ''}</p>
          </div>
        </div>
      {:else}
        <p class="muted">{h.readings.length ? t('Nothing points to a failure.') : t('This host has no readings yet.')}</p>
      {/each}
    </section>

    <section class="ui-panel card">
      <h3>{t('Move the machines away')}</h3>
      {#if !h.clustered}
        <p class="muted">{t('This host is not in a cluster, so its machines have nowhere to go. Add a second host under Cluster.')}</p>
      {:else}
        <p class="muted">{t('Running machines move to the other hosts without being switched off. It only starts when every one of them has room.')}</p>
        <label class="ui-switch">
          <input type="checkbox" checked={h.settings.autoEvacuate} disabled={!admin} onchange={(e) => run(() => resilience.saveHealth(e.currentTarget.checked))} />
          <span>{t('Do this by itself when the host is failing now (after two looks, at most once a day)')}</span>
        </label>
        {#if h.refused}<div class="ui-error-box">{t('The host should be emptied but cannot: {why}', { why: h.refused })}</div>{/if}
        {#if plan}
          {#each plan.problems as p (p)}<div class="ui-error-box">{p}</div>{/each}
          {#if plan.moves.length}
            <table class="t">
              <thead><tr><th>{t('Machine')}</th><th>{t('Memory')}</th><th>{t('Goes to')}</th></tr></thead>
              <tbody>
                {#each plan.moves as m (m.vmUuid)}<tr><td>{m.vmName}</td><td>{formatKiB(m.memKiB)}</td><td>{m.targetHostName}</td></tr>{/each}
              </tbody>
            </table>
          {/if}
          {#if plan.stays.length}<p class="small">{t('These stay here:')} {plan.stays.join('; ')}</p>{/if}
        {/if}
        <div class="actions">
          <button class="ui-btn sm" disabled={planning} onclick={makePlan}>{planning ? t('Checking…') : t('Show where they would go')}</button>
          {#if plan}
            <ConfirmButton label={t('Move them now')} confirm={t('Move {n} machines?', { n: plan.moves.length })} icon={MoveRight} run={evacuate}
              disabled={!admin || !!plan.job || !!plan.problems.length || !plan.moves.length} title={session.why('admin')} failure={t('The machines were not moved')} />
            {#if plan.job}<span class="muted small">{t('This host is being emptied already.')}</span>
            {:else if plan.problems.length}<span class="muted small">{t('Free memory on another host first.')}</span>
            {:else if !plan.moves.length}<span class="muted small">{t('No running machine can move.')}</span>{/if}
          {/if}
        </div>
      {/if}
    </section>

    <HostPowerCard />
    <EnergyPanel />

    {#if shown.length}
      <section class="ui-panel card">
        <h3>{t('Readings')}</h3>
        <table class="t">
          <thead><tr><th>{t('Part')}</th><th>{t('Reading')}</th><th>{t('Value')}</th><th></th></tr></thead>
          <tbody>
            {#each shown as r (keyOf(r))}
              <tr>
                <td>{r.name}</td>
                <td>{METRIC[r.metric] ?? r.metric}</td>
                <td class="num">{Math.round(r.value * 10) / 10}{unit(r.metric)}{r.limit && r.limit !== 100 ? ` / ${Math.round(r.limit)}` : ''}</td>
                <td><button class="ui-btn sm ghost" aria-expanded={open === keyOf(r)} onclick={() => show(keyOf(r))}>{t('History')}</button></td>
              </tr>
              {#if open === keyOf(r)}
                <tr><td colspan="4">
                  {#if points.length > 1}
                    <svg viewBox="0 0 600 60" preserveAspectRatio="none" role="img" aria-label={t('History')}><polyline points={chartPoints(points, 600, 60)} /></svg>
                    <p class="muted small">{new Date(points[0].t).toLocaleDateString()} – {new Date(points[points.length - 1].t).toLocaleDateString()}</p>
                  {:else}<p class="muted small">{t('The history begins with the second look.')}</p>{/if}
                </td></tr>
              {/if}
            {/each}
          </tbody>
        </table>
      </section>
    {/if}

    {#if h.sources.length}
      <section class="ui-panel card">
        <h3>{t('Where this comes from')}</h3>
        {#each h.sources as s (s.name)}
          <p><span class="pill" class:off={!s.ok}>{s.ok ? t('read') : t('not read')}</span> {s.name}{s.note ? `: ${s.note}` : ''}
            {#if s.package}<span class="muted">{t('Install the package {name} on this host to read it.', { name: s.package })}</span>{/if}</p>
        {/each}
      </section>
    {/if}
  {:else if !error}
    <p class="muted">{t('Loading…')}</p>
  {/if}
</div>

<style>
  .finding {
    display: flex;
    gap: 12px;
    align-items: baseline;
    padding: 8px 0;
    border-top: 1px solid var(--border);
  }
  .finding .pill {
    flex: none;
  }
  p {
    margin: 0 0 6px;
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
    margin-top: 12px;
  }
  .num {
    font-variant-numeric: tabular-nums;
  }
  svg {
    display: block;
    width: 100%;
    height: 60px;
    color: var(--text-2);
  }
  polyline {
    fill: none;
    stroke: currentColor;
    stroke-width: 1.5;
    vector-effect: non-scaling-stroke;
  }
</style>
