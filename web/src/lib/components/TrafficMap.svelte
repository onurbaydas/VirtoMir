<script lang="ts">
  // Who talks to whom: a map, and the same as a table. Choosing somebody on the map narrows both.
  import { formatBytes, plural } from '../format'
  import { curve, missingText, partyName, placeOf, service, trafficMap, traffic, type Flow, type Overview } from '../flows'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { session } from '../session.svelte'

  let { o, onchange }: { o: Overview; onchange: (o: Overview) => void } = $props()

  let days = $state(7)
  let byTag = $state(false)
  let flows = $state<Flow[] | null>(null)
  let names = $state<Record<string, string>>({})
  let error = $state('')
  let busy = $state(false)
  let chosen = $state('')
  let search = $state('')
  let all = $state(false)
  $effect(() => {
    const d = days
    traffic.flows(d).then((r) => {
      if (d !== days) return
      flows = r.flows
      names = r.names
      error = ''
    }).catch((e) => (error = errorText(e)))
  })
  const place = (p: string) => placeOf(p, o.tags, byTag)
  let map = $derived(trafficMap(flows ?? [], names, o.tags, byTag))
  let at = $derived(new Map(map.nodes.map((n) => [n.id, n])))
  const near = (id: string) => !chosen || chosen === id || map.edges.some((e) => (e.from === chosen && e.to === id) || (e.to === chosen && e.from === id))
  let rows = $derived(
    (flows ?? []).filter((f) => {
      if (chosen === 'rest' ? at.has(place(f.from)) && at.has(place(f.to)) : chosen && place(f.from) !== chosen && place(f.to) !== chosen) return false
      const s = search.trim().toLowerCase()
      return !s || `${partyName(f.from, names)} ${partyName(f.to, names)} ${service(f)}`.toLowerCase().includes(s)
    }),
  )
  let shown = $derived(all ? rows : rows.slice(0, 50))
  const when = (s: string) => new Date(s).toLocaleString()

  async function change(fn: () => Promise<Overview>) {
    busy = true
    try {
      onchange(await fn())
      error = ''
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
  const pick = (id: string) => (chosen = chosen === id ? '' : id)
</script>

{#if o.missing.length}
  <section class="ui-panel card">
    {#each o.missing as m (m.id)}
      <div class="miss">
        <span>{missingText(m)}{#if m.detail}<span class="muted small"> {m.detail}</span>{/if}</span>
        {#if m.id === 'bridge'}
          <button class="ui-btn sm" disabled={busy || !session.can('admin')} title={session.why('admin') || t('tcpdump reads the packets that open a connection, and changes nothing.')} onclick={() => change(() => traffic.settings({ ...o.settings, sniff: true }))}>{t('See them too')}</button>
        {:else if m.id === 'bytes'}
          <button class="ui-btn sm" disabled={busy || !session.can('admin')} title={session.why('admin')} onclick={() => change(traffic.countBytes)}>{t('Count bytes')}</button>
        {/if}
      </div>
    {/each}
  </section>
{/if}
{#if error}<div class="ui-error-box">{error}</div>{/if}

<div class="bar">
  <div class="right">
    <select class="ui-input" bind:value={days} aria-label={t('Period')}>
      <option value={1}>{t('Last day')}</option><option value={7}>{t('Last 7 days')}</option><option value={28}>{t('Last 28 days')}</option>
    </select>
    {#if o.tags.length}<label class="ui-switch"><input type="checkbox" bind:checked={byTag} onchange={() => (chosen = '')} /> {t('Group by tag')}</label>{/if}
    {#if o.settings.sniff}<label class="ui-switch" title={session.why('admin')}><input type="checkbox" checked disabled={busy || !session.can('admin')} onchange={() => change(() => traffic.settings({ ...o.settings, sniff: false }))} /> {t('Connections inside bridges')}</label>{/if}
  </div>
  <div class="right">
    {#if chosen}<button class="ui-btn sm" onclick={() => (chosen = '')}>{t('Show everybody')}</button>{/if}
    <input class="ui-input" type="search" bind:value={search} placeholder={t('Name, address or port')} aria-label={t('Search')} />
  </div>
</div>

{#if flows && !flows.length}
  <section class="ui-panel card"><h3>{t('Nothing seen yet')}</h3><p class="muted">{t('Connections are read every 20 seconds. Come back in a minute.')}</p></section>
{:else if flows}
  <section class="ui-panel card map">
    <svg viewBox="0 0 920 460" role="group" aria-label={t('Who talks to whom')}>
      <defs><marker id="tip" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="9" markerHeight="9" markerUnits="userSpaceOnUse" orient="auto"><path d="M0 0L8 4L0 8z" /></marker></defs>
      {#each map.edges as e (e.from + ' ' + e.to)}
        {@const a = at.get(e.from)}{@const b = at.get(e.to)}
        {#if a && b}
          <path class="edge" class:dim={chosen && chosen !== e.from && chosen !== e.to} d={curve(a, b)} stroke-width={e.width} marker-mid="url(#tip)">
            <title>{a.label} → {b.label}: {e.services.slice(0, 6).join(', ')}{e.services.length > 6 ? ' …' : ''} · {plural(e.conns, 'connection')}{e.bytes ? ` · ${formatBytes(e.bytes)}` : ''}</title>
          </path>
        {/if}
      {/each}
      {#each map.nodes as n (n.id)}
        <g class="node {n.kind}" class:dim={!near(n.id)} class:on={chosen === n.id} transform="translate({n.x} {n.y})" role="button" tabindex="0" aria-pressed={chosen === n.id} aria-label={n.label}
          onclick={() => pick(n.id)} onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), pick(n.id))}>
          <rect x="-62" y="-15" width="124" height="30" rx="4" />
          <text text-anchor="middle" dominant-baseline="central">{n.label.length > 17 ? n.label.slice(0, 16) + '…' : n.label}</text>
          <title>{n.label}</title>
        </g>
      {/each}
    </svg>
  </section>
  <section class="ui-panel card scroll">
    <table class="t">
      <thead><tr><th>{t('From')}</th><th>{t('To')}</th><th>{t('Service')}</th><th class="right-cell">{t('Connections')}</th><th class="right-cell">{t('Amount')}</th><th>{t('First seen')}</th><th>{t('Last seen')}</th></tr></thead>
      <tbody>
        {#each shown as f (`${f.from} ${f.to} ${f.protocol} ${f.port}`)}
          <tr>
            <td>{partyName(f.from, names)}</td><td>{partyName(f.to, names)}</td><td class="mono">{service(f)}</td>
            <td class="right-cell">{f.conns}{#if f.unanswered}<span class="tag danger" title={t('Nobody answered these.')}>{t('{n} unanswered', { n: f.unanswered })}</span>{/if}</td>
            <td class="right-cell">{f.bytes ? formatBytes(f.bytes) : '–'}</td><td>{when(f.first)}</td><td>{when(f.last)}</td>
          </tr>
        {:else}<tr><td colspan="7" class="muted">{t('Nothing matches.')}</td></tr>{/each}
      </tbody>
    </table>
    {#if rows.length > shown.length}<button class="ui-btn sm" onclick={() => (all = true)}>{t('Show all {n}', { n: rows.length })}</button>{/if}
  </section>
{/if}
{#if o.counters.length}
  <section class="ui-panel card scroll">
    <h3>{t('How much, without whom')}</h3>
    <table class="t">
      <thead><tr><th>{t('Machine')}</th><th class="right-cell">{t('Received')}</th><th class="right-cell">{t('Sent')}</th></tr></thead>
      <tbody>{#each o.counters as c (c.machine)}<tr><td>{c.name}</td><td class="right-cell">{formatBytes(c.in)}</td><td class="right-cell">{formatBytes(c.out)}</td></tr>{/each}</tbody>
    </table>
  </section>
{/if}

<style>
  .miss { display: flex; justify-content: space-between; align-items: center; gap: 12px; padding: 6px 0; font-size: 13px; }
  .bar .ui-input { width: auto; }
  .scroll { overflow-x: auto; }
  .map { overflow-x: auto; }
  svg { display: block; width: 100%; min-width: 640px; }
  .edge { fill: none; stroke: var(--accent); opacity: 0.45; }
  .edge:hover { opacity: 1; }
  .dim { opacity: 0.12; }
  marker path { fill: var(--accent); }
  .node { cursor: pointer; }
  .node rect { fill: var(--surface); stroke: var(--border); stroke-width: 1.5; }
  .node:hover rect, .node.on rect, .node:focus-visible rect { stroke: var(--accent); stroke-width: 2.5; }
  .node:focus-visible { outline: none; }
  .node.outside rect { stroke: var(--warn); }
  .node.tag rect { stroke: var(--ok); }
  .node text { fill: var(--text); font-size: 13px; }
  .mono { font-family: var(--font-mono); }
</style>
