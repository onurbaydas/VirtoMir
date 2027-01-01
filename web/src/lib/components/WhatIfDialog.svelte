<script lang="ts">
  // "What happens if I switch this off?": a calculation from the current state; nothing is
  // switched off and nothing can be started from here.
  import { untrack } from 'svelte'
  import { api, errorText } from '../api'
  import { cluster } from '../cluster.svelte'
  import { capacity, say, whatIf, type Capacity, type Fate, type Target, type WhatIf } from '../diagnose'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { list } from '../reply'
  import Dialog from './Dialog.svelte'

  interface Props { open?: boolean; kind?: Target['kind']; name?: string }
  let { open = $bindable(false), kind = 'host', name = '' }: Props = $props()

  const MiB = 1024 * 1024
  let what = $state<Target['kind']>('host')
  let host = $state('')
  let item = $state('')
  let planned = $state(false)
  let pools = $state.raw<string[]>([])
  let networks = $state.raw<string[]>([])
  let result = $state.raw<WhatIf | null>(null)
  let enough = $state.raw<Capacity | null>(null)
  let error = $state('')
  let busy = $state(false)
  let asked = 0

  let hosts = $derived(cluster.clustered ? cluster.members.map((m) => ({ id: m.id, name: m.name })) : [{ id: '', name: t('this host') }])
  let names = $derived(what === 'pool' ? pools : networks)
  let missing = $derived(what === 'host' || item ? '' : what === 'pool' ? t('Pick a storage pool first.') : t('Pick a network first.'))

  // Filled in when it opens, from the page it was opened on.
  $effect(() => {
    if (!open) return
    // untrack: pages and the member list are polled, and a new copy must not undo what was picked.
    untrack(() => {
      what = kind
      item = name
      host = cluster.clustered ? (cluster.current?.id ?? hosts[0].id) : ''
    })
    planned = false
    result = enough = null
    error = ''
    asked++
    busy = false
  })
  $effect(() => {
    if (!open) return
    const of = cluster.clustered && host ? host : undefined
    void (async () => {
      try {
        const [p, n] = await Promise.all([api.poolsOn(of), api.get<{ networks?: { name: string }[] }>(of ? `/api/v1/hosts/${of}/networks` : '/api/v1/networks')])
        pools = p.map((x) => x.name)
        networks = list(n.networks).map((x) => x.name)
        if (!names.includes(item)) item = what === kind && names.includes(name) ? name : names.length === 1 ? names[0] : ''
      } catch (e) {
        pools = networks = []
        error = errorText(e)
      }
    })()
  })

  async function run(f: () => Promise<void>) {
    busy = true
    error = ''
    result = enough = null
    try {
      await f()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
  const simulate = () =>
    run(async () => {
      const mine = ++asked
      const r = await whatIf({ kind: what, host, name: what === 'host' ? '' : item, planned })
      if (mine === asked) result = r
    })
  const check = () =>
    run(async () => {
      const mine = ++asked
      const r = await capacity()
      if (mine === asked) enough = r
    })
</script>

{#snippet fates(title: string, of: Fate[])}
  {#if of.length}
    <h3>{title} <span class="num">({of.length})</span></h3>
    <ul>
      {#each of as f (f.uuid)}
        <li><strong>{f.name}</strong>{#if f.to} → {f.to}{/if}: {say(f.why)}{#if f.backup} <span class="dim">{t('Newest backup still there: {time}', { time: new Date(f.backup).toLocaleString() })}</span>{/if}</li>
      {/each}
    </ul>
  {/if}
{/snippet}
{#snippet notes(title: string, of: { t: string; v?: Record<string, string> }[])}
  {#if of.length}<h3>{title}</h3><ul>{#each of as m, i (i)}<li>{say(m)}</li>{/each}</ul>{/if}
{/snippet}

<Dialog bind:open title={t('What happens if…')} subtitle={`${t('beta')} · ${t('Calculated from the current state. Nothing is switched off.')}`} width={720}>
  <div class="ask">
    <label class="ui-field"><span>{t('What fails')}</span>
      <select class="ui-input" bind:value={what} onchange={() => { item = ''; result = null }}>
        <option value="host">{t('A host')}</option><option value="pool">{t('A storage pool')}</option><option value="network">{t('A network')}</option>
      </select></label>
    {#if what === 'host' || hosts.length > 1}
      <label class="ui-field"><span>{t('Host')}</span>
        <select class="ui-input" bind:value={host}>{#each hosts as h (h.id)}<option value={h.id}>{h.name}</option>{/each}</select></label>
    {/if}
    {#if what !== 'host'}
      <label class="ui-field"><span>{what === 'pool' ? t('Storage pool') : t('Network')}</span>
        <select class="ui-input" bind:value={item}><option value="" disabled>{t('Pick one')}</option>{#each names as n (n)}<option value={n}>{n}</option>{/each}</select></label>
    {:else}
      <label class="check"><input type="checkbox" bind:checked={planned} /> {t('I move the machines away first')}</label>
    {/if}
  </div>

  <div aria-live="polite">
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    {#if result}
      <p class="sum">{say(result.summary)}</p>
      {#if result.quorum}
        <p class:bad={!result.quorum.kept}>{result.quorum.kept ? t('The hosts that are left keep the majority: {votes} of {total} votes.', { ...result.quorum }) : t('The hosts that are left lose the majority: {votes} of {total} votes, {need} are needed.', { ...result.quorum })}</p>
      {/if}
      {@render fates(t('Stops'), list(result.stops))}
      {@render fates(t('Goes on elsewhere'), list(result.moves))}
      {@render fates(t('Loses a network'), list(result.cut))}
      {@render notes(t('No longer reachable'), list(result.services))}
      {@render notes(t('Backups and replication'), list(result.backups))}
      {#if list(result.hosts).length}
        <h3>{t('Free memory on the other hosts')}</h3>
        <ul>{#each result.hosts as h (h.id)}<li>{h.name}: <span class="num">{formatBytes(h.freeNowMiB * MiB)} → {formatBytes(h.freeMiB * MiB)}</span></li>{/each}</ul>
      {/if}
      {#if result.next}<p class:bad={!result.next.fits}>{result.next.fits ? t('After that, one more host may die and its machines still fit.') : t('After that there is no room for the death of {host} as well.', { host: result.next.host })}</p>{/if}
      {@render notes(t('What would help'), list(result.advice))}
      {#if list(result.off).length}<p class="dim">{t('Switched off already, so not affected now: {names}', { names: result.off.join(', ') })}</p>{/if}
    {/if}
    {#if enough}
      <p class="sum">{say(enough.summary)}</p>
      <ul>
        {#each list(enough.hosts) as d (d.hostId)}
          <li><strong>{d.host}</strong>: {d.fits ? t('{n} machines with {size} of memory fit on the others.', { n: d.machines, size: formatBytes(d.memMiB * MiB) }) : t('{size} are missing; no room for {names}.', { size: formatBytes(d.shortMiB * MiB), names: list(d.noRoom).join(', ') })}{#if list(d.stay).length} <span class="dim">{t('Cannot move in any case: {names}', { names: d.stay.map((f) => f.name).join(', ') })}</span>{/if}</li>
        {/each}
      </ul>
    {/if}
    {#if list((result ?? enough)?.silent).length}<p class="bad">{t('No answer from {hosts}; they are not part of this calculation.', { hosts: (result ?? enough)!.silent.join(', ') })}</p>{/if}
  </div>

  {#snippet footer()}
    {#if missing}<span class="dim">{missing}</span>{/if}
    <button class="ui-btn" disabled={busy} onclick={check}>{t('Is it enough when any one host dies?')}</button>
    <button class="ui-btn primary" disabled={busy || !!missing} onclick={simulate}>{busy ? t('Working…') : t('Show what happens')}</button>
  {/snippet}
</Dialog>

<style>
  .ask { display: flex; flex-wrap: wrap; gap: 12px; align-items: flex-end; margin-bottom: 12px; }
  .check { display: flex; gap: 6px; align-items: center; font-size: 13px; padding-bottom: 8px; }
  .sum { font-weight: 600; margin: 8px 0; }
  .bad { color: var(--danger); }
  .dim { color: var(--text-3); font-size: 12.5px; }
  h3 { font-size: 13px; margin: 14px 0 4px; }
  ul { margin: 0; padding-left: 18px; font-size: 13px; color: var(--text-2); }
</style>
