<script lang="ts">
  // Who talks to whom, rules proposed from it, segments by tag, and why something does not get
  // through. Changes are trials: a bar above every tab asks whether to keep them.
  import '../deck.css'
  import { traffic, type Overview } from '../flows'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import TrafficAttacks from '../components/TrafficAttacks.svelte'
  import TrafficMap from '../components/TrafficMap.svelte'
  import TrafficRules from '../components/TrafficRules.svelte'
  import TrafficSegments from '../components/TrafficSegments.svelte'
  import TrafficWhy from '../components/TrafficWhy.svelte'

  let { tab = '' }: { tab?: string } = $props()
  const TABS = $derived([
    { key: 'map', label: t('Who talks to whom') },
    { key: 'rules', label: t('Proposed rules') },
    { key: 'segments', label: t('Segments') },
    { key: 'attacks', label: t('Attacks') },
    { key: 'why', label: t('Why does it not get through?') },
  ])
  let view = $derived(TABS.some((x) => x.key === tab) ? tab : 'map')
  const go = (k: string) => router.navigate(`/traffic${k === 'map' ? '' : '#' + k}`, { replace: true })

  let o = $state<Overview | null>(null)
  let error = $state('')
  let trialError = $state('')
  let busy = $state(false)
  let now = $state(Date.now())
  // The daemon's own count, so a clock that is wrong here does not matter.
  let ends = $state(0)
  let left = $derived(o?.trial ? Math.max(0, Math.round((ends - now) / 1000)) : 0)
  function take(x: Overview) {
    o = x
    now = Date.now()
    ends = now + (x.trial?.seconds ?? 0) * 1000
  }
  async function load() {
    try {
      take(await traffic.overview())
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    const poll = setInterval(() => void load(), 20_000)
    return () => clearInterval(poll)
  })
  let waiting = $derived(!!o?.trial)
  $effect(() => {
    if (!waiting) return
    const tick = setInterval(() => {
      now = Date.now()
      if (now > ends + 1500 && (now - ends) % 5000 < 1000) void load()
    }, 1000)
    return () => clearInterval(tick)
  })
  async function end(keep: boolean) {
    busy = true
    try {
      take(await traffic.endTrial(keep))
      trialError = ''
    } catch (e) {
      trialError = errorText(e)
      await load()
    } finally {
      busy = false
    }
  }
</script>

<div class="deck">
  <header class="page-head"><div><h1>{t('Traffic')}</h1><p class="lead">{t('Who talks to whom on this host, and who may. Experimental.')}</p></div></header>

  {#if o?.trial}
    <section class="ui-panel card trial" role="status">
      <div>
        <strong>{left ? t('On trial for {n} more seconds: {what}', { n: left, what: o.trial.what }) : t('The old state is being put back: {what}', { what: o.trial.what })}</strong>
        <p class="muted">{t('Check that everything still works. If nobody keeps it, it undoes itself.')}</p>
        {#if o.trial.error || trialError}<p class="bad">{o.trial.error || trialError}</p>{/if}
      </div>
      <div class="right">
        <button class="ui-btn" disabled={busy || !session.can('admin')} title={session.why('admin')} onclick={() => end(false)}>{t('Undo now')}</button>
        <button class="ui-btn primary" disabled={busy || !left || !session.can('admin')} title={session.why('admin')} onclick={() => end(true)}>{t('Keep it')}</button>
      </div>
    </section>
  {:else if trialError}<div class="ui-error-box">{trialError}</div>{/if}

  <div class="tabs" role="tablist">{#each TABS as x (x.key)}<button role="tab" aria-selected={view === x.key} class:on={view === x.key} onclick={() => go(x.key)}>{x.label}</button>{/each}</div>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if o}
    {#if view === 'map'}<TrafficMap {o} onchange={take} />
    {:else if view === 'rules'}<TrafficRules {o} onchange={take} />
    {:else if view === 'segments'}<TrafficSegments {o} onchange={take} reload={load} />
    {:else if view === 'attacks'}<TrafficAttacks />
    {:else}<TrafficWhy {o} />{/if}
  {/if}
</div>

<style>
  .trial { display: flex; justify-content: space-between; align-items: center; gap: 14px; flex-wrap: wrap; border-color: var(--warn); }
  .trial p { margin: 4px 0 0; font-size: 13px; }
  .bad { color: var(--danger); }
</style>
