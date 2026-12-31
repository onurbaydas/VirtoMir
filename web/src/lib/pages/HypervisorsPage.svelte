<script lang="ts">
  // Every machine in one list, whatever it runs on: this host's KVM machines, the other
  // hypervisors next to them (ADR-0084) and the servers of other platforms (ADR-0086).
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import Play from '@lucide/svelte/icons/play'
  import Square from '@lucide/svelte/icons/square'
  import Trash from '@lucide/svelte/icons/trash'
  import KeyRound from '@lucide/svelte/icons/key-round'
  import { errorText, type Domain, type HistoryRange } from '../api'
  import { CLOUD_KINDS, costOf, experimental, firstAction, hvHref, hvKey, hvLines, hvName, hypervisors, KIND_NAMES, price, SSH_KINDS, type Confirm, type HvAction, type HvHost, type HvMachine, type Hypervisor, type HypervisorKind } from '../hypervisors'
  import { ago, formatBytes, formatPercent } from '../format'
  import { imports, type Cloud } from '../imports'
  import { t } from '../i18n.svelte'
  import { live } from '../live.svelte'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import CloudForm from '../components/CloudForm.svelte'
  import AddServer from '../components/AddServer.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import HistoryChart from '../components/HistoryChart.svelte'
  import HvState from '../components/HvState.svelte'
  import HypervisorForm from '../components/HypervisorForm.svelte'
  import RangeTabs, { type Range } from '../components/RangeTabs.svelte'

  let { tab }: { tab: string } = $props()
  const TABS = [{ id: '', label: t('Machines') }, { id: 'hosts', label: t('Servers') }, { id: 'hypervisors', label: t('Hypervisors') }]
  let shown = $derived(TABS.some((x) => x.id === tab) ? tab : '')
  let admin = $derived(session.can('admin'))
  let operator = $derived(session.can('operator'))

  let all = $state<HvMachine[]>([])
  let errors = $state<Record<string, string>>({})
  let hvs = $state<Hypervisor[] | null>(null)
  let hosts = $state<HvHost[]>([])
  let error = $state('')
  let busy = $state<Record<string, boolean>>({})
  let creating = $state(false)
  // The top bar's New machine, on a host without machines of its own.
  $effect(() => {
    if (tab !== 'new' || !hvs) return
    if (admin && ready.length) creating = true
    router.navigate(location.pathname, { replace: true })
  })
  let adding = $state<{ kind: HypervisorKind | '' } | null>(null)
  let ready = $derived((hvs ?? []).filter((h) => h.state === 'running'))

  async function load() {
    try {
      const [l, m, h] = await Promise.all([hypervisors.list(), hypervisors.machines(), hypervisors.hosts()])
      hvs = l
      all = m.items
      errors = m.errors
      hosts = h
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void load()
    const timer = setInterval(() => !document.hidden && void load(), 5000)
    return () => clearInterval(timer)
  })

  // ---- the list ------------------------------------------------------------------------------
  interface Row {
    key: string
    name: string
    href: string
    /** Hypervisor ID; empty for this host's own machines. */
    on: string
    where: string
    kind: HypervisorKind
    state: HvMachine['state']
    vcpus: number
    memoryMiB: number
    cpu?: number
    memory?: number
    addresses: string[]
    note?: string
    tags: string[]
    hv?: HvMachine
  }
  const STATES: Partial<Record<Domain['state'], HvMachine['state']>> = { running: 'running', paused: 'paused', shutoff: 'stopped', crashed: 'failed' }
  let here = $derived(live.host?.hostname || t('This host'))
  let rows = $derived<Row[]>([
    ...(live.snapshot?.domains ?? []).map((d): Row => ({
      key: d.uuid, name: d.name, href: machineHref(d.uuid), on: '', where: here, kind: 'kvm', state: STATES[d.state] ?? 'unknown', vcpus: d.vcpus, memoryMiB: Math.round(d.maxMemoryKiB / 1024),
      cpu: d.state === 'running' ? d.cpuPercent : undefined, memory: d.guestMemUsedKiB && d.guestMemTotalKiB ? (100 * d.guestMemUsedKiB) / d.guestMemTotalKiB : undefined,
      addresses: [], tags: [...(d.template ? [t('template')] : []), ...(d.kind === 'container' ? [t('container')] : [])],
    })),
    ...all.map((m): Row => {
      const h = hvs?.find((x) => x.id === m.hypervisor)
      return {
        key: hvKey(m), name: m.name, href: router.scoped(hvHref(m)), on: m.hypervisor, where: [h?.name ?? m.hypervisor, m.node && m.node !== h?.name ? m.node : ''].filter(Boolean).join(' · '), kind: h?.kind ?? (m.hypervisor.split('@')[0] as HypervisorKind),
        state: m.state, vcpus: m.vcpus, memoryMiB: m.memoryMiB, cpu: m.usage?.cpuPercent, memory: m.usage?.memoryUsedMiB && m.memoryMiB ? Math.min(100, (100 * m.usage.memoryUsedMiB) / m.memoryMiB) : undefined,
        addresses: m.addresses, note: m.image, tags: [...(m.template ? [t('template')] : []), ...(m.type === 'container' ? [t('container')] : []), ...(m.group && m.group !== 'default' && m.group !== m.node ? [m.group] : [])], hv: m,
      }
    }),
  ])
  let search = $state('')
  let only = $state('')
  let kinds = $derived([...new Set(rows.map((r) => r.kind))].sort((a, b) => KIND_NAMES[a].localeCompare(KIND_NAMES[b])))
  let list = $derived.by(() => {
    const words = search.trim().toLowerCase().split(/\s+/).filter(Boolean)
    return rows
      .filter((r) => (!only || r.kind === only) && words.every((w) => [r.name, r.where, r.note ?? '', KIND_NAMES[r.kind], ...r.addresses, ...r.tags].some((x) => x.toLowerCase().includes(w))))
      .sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }))
  })
  let silent = $derived(Object.entries(errors).map(([id, e]) => ({ id, name: hvs?.find((h) => h.id === id)?.name ?? id, error: e, seen: hosts.find((h) => h.id === id)?.seen })))
  const since = (at: string) => ago(Date.now() - Date.parse(at))

  async function act(m: HvMachine, a: HvAction) {
    busy[hvKey(m)] = true
    try {
      await hypervisors.action(m, a)
      await load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    } finally {
      delete busy[hvKey(m)]
    }
  }

  // ---- servers -------------------------------------------------------------------------------
  let charts = $state('')
  let range = $state<HistoryRange>('1h')
  // A new password, or a certificate that was renewed.
  let signin = $state<{ host: Hypervisor; username: string; password: string; confirm: Confirm | null } | null>(null)
  // The cluster with KubeVirt.
  let kubeconfig = $state<string | null>(null)
  let saving = $state(false)
  let formError = $state('')

  async function save(fn: () => Promise<boolean>) {
    if (saving) return
    saving = true
    formError = ''
    try {
      if (!(await fn())) return
      signin = kubeconfig = null
      toasts.push({ kind: 'info', title: t('Connected') })
      await load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      saving = false
    }
  }
  const saveSignin = () => save(async () => {
    if (!signin) return false
    const r = await hypervisors.update(signin.host.id, { username: signin.username.trim(), password: signin.password, fingerprint: signin.confirm?.fingerprint ?? '' })
    if (r.confirm) signin.confirm = r.confirm
    return !r.confirm
  })
  const saveKubeconfig = () => save(async () => {
    await hypervisors.setKubeconfig(kubeconfig ?? '')
    return true
  })
  // The cloud account whose key is changed.
  let account = $state<{ was: Cloud; all: Cloud[] } | null>(null)
  async function editCloud(h: Hypervisor) {
    try {
      const clouds = await imports.clouds()
      const was = clouds.find((c) => c.name === h.name && c.kind === h.kind)
      if (was) account = { was, all: clouds }
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  let cost = $derived(costOf(all))
  async function forget(h: Hypervisor) {
    try {
      await (h.cloud ? imports.removeCloud(h.name) : hypervisors.removeRemote(h.id))
      await load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not removed'), detail: errorText(e) })
    }
  }
</script>

<svelte:head><title>{t('Servers and platforms')} · VirtoMir</title></svelte:head>

{#snippet share(v: number | undefined)}{#if v === undefined}<span class="muted">–</span>{:else}{formatPercent(v)} %{/if}{/snippet}

<div class="deck">
  <header class="page-head">
    <div>
      <h1>{t('Servers and platforms')}</h1>
      <p class="lead">{t('All machines in one list, whatever they run on. Add a server with its address and password; VirtoMir finds out which platform it is.')}</p>
    </div>
    <div class="right">
      {#if admin}<button class="ui-btn" onclick={() => (adding = { kind: '' })}><Plus size={15} /> {t('Add a server')}</button>{/if}
      {#if admin && ready.length}<button class="ui-btn primary" onclick={() => (creating = true)}><Plus size={15} /> {t('New machine')}</button>{/if}
    </div>
  </header>
  <nav class="tabs" aria-label={t('Servers and platforms')}>
    {#each TABS as x (x.id)}
      <button class:on={shown === x.id} aria-current={shown === x.id ? 'page' : undefined} onclick={() => router.navigate(`${location.pathname}${x.id ? '#' + x.id : ''}`)}>{x.label}</button>
    {/each}
  </nav>
  {#if error}<div class="ui-error-box">{error}</div>{/if}

  {#if !hvs}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else if shown === ''}
    {#each silent as s (s.id)}
      <div class="ui-error-box silent"><strong>{t('{name} does not answer', { name: s.name })}</strong>{#if s.seen} · {t('its machines as they were {ago}', { ago: since(s.seen) })}{/if}<br />{s.error}</div>
    {/each}
    <div class="filters">
      <input class="ui-input" type="search" bind:value={search} placeholder={t('Search by name, server or address')} aria-label={t('Search by name, server or address')} />
      {#if kinds.length > 1}
        <select class="ui-input" bind:value={only} aria-label={t('Platform')}><option value="">{t('All platforms')}</option>{#each kinds as k (k)}<option value={k}>{KIND_NAMES[k]}</option>{/each}</select>
      {/if}
      <span class="muted small">{t('{n} of {total}', { n: list.length, total: rows.length })}</span>
      {#if cost.sums.length}<span class="small" title={t('List prices of the machines in clouds, without traffic, taxes and discounts, if they run all the time.')}>{t('Clouds: about {sum} a month', { sum: cost.sums.join(' + ') })}{#if cost.unknown} <span class="muted">({t('{n} without a known price', { n: cost.unknown })})</span>{/if}</span>{/if}
    </div>
    <section class="ui-panel card wide">
      <table class="t">
        <thead><tr><th>{t('Name')}</th><th>{t('Server')}</th><th>{t('State')}</th><th>{t('CPUs')}</th><th>{t('Memory')}</th><th>{t('CPU use')}</th><th>{t('Memory use')}</th><th>{t('Address')}</th><th></th></tr></thead>
        <tbody>
          {#each list as r (r.key)}
            {@const first = r.hv && !r.hv.template ? firstAction(r.state) : null}
            <tr class:disabled={!!errors[r.on]}>
              <td><a href={r.href} onclick={router.link}><strong>{r.name}</strong></a>{#each r.tags as x (x)} <span class="tag">{x}</span>{/each}{#if r.note}<br /><span class="small muted">{r.note}</span>{/if}</td>
              <td>{r.where}<br /><span class="small muted">{KIND_NAMES[r.kind] ?? r.kind}{#if r.hv?.monthly} · {t('{price} a month', { price: price(r.hv.monthly, r.hv.currency) })}{/if}</span></td>
              <td>{#if errors[r.on]}<span class="pill off">{t('unreachable')}</span>{:else}<HvState state={r.state} />{/if}</td>
              <td class="mono small">{r.vcpus || t('no limit')}</td>
              <td class="mono small">{r.memoryMiB ? formatBytes(r.memoryMiB * 1024 * 1024) : t('no limit')}</td>
              <td class="mono small">{@render share(r.cpu)}</td>
              <td class="mono small">{@render share(r.memory)}</td>
              <td class="mono small">{#each r.addresses.slice(0, 2) as a (a)}<div>{a}</div>{:else}<span class="muted">–</span>{/each}</td>
              <td class="right-cell">
                {#if r.hv && operator && !errors[r.on]}
                  {@const m = r.hv}
                  {#if first === 'shutdown'}<ConfirmButton label={t('Shut down')} icon={Square} disabled={busy[r.key]} confirm={t('Shut down {name}', { name: m.name })} run={() => act(m, 'shutdown')} />
                  {:else if first}<button class="ui-btn sm" disabled={busy[r.key]} onclick={() => act(m, first)}><Play size={13} /> {busy[r.key] ? t('Working…') : first === 'resume' ? t('Resume') : t('Start')}</button>{/if}
                {/if}
              </td>
            </tr>
          {:else}<tr><td colspan="9" class="muted">{rows.length ? t('Nothing matches.') : t('No machines yet.')}</td></tr>{/each}
        </tbody>
      </table>
    </section>
  {:else if shown === 'hosts'}
    {#if hosts.length}<div class="bar"><p class="lead">{t('VirtoMir looks at them every half minute, so changes made with their own tools show up here too.')}</p><RangeTabs bind:value={() => range as Range, (v) => v !== 'live' && (range = v)} live={false} /></div>{/if}
    {#each hosts as h (h.id)}
      {@const bill = h.cloud ? costOf(all.filter((m) => m.hypervisor === h.id)) : null}
      <section class="ui-panel card">
        <header class="card-head">
          <div>
            <h3>{h.name} <span class="tag">{KIND_NAMES[h.kind]}</span>{#if experimental(h.kind)}<span class="tag">{t('experimental')}</span>{/if}</h3>
            <span class="small muted"><span class="mono">{h.address}</span>{#if h.product || h.version} · {h.product ?? ''} {h.version ?? ''}{/if} · {t('{n} of {total} running', { n: h.running, total: h.machines })}{#if bill?.sums.length} · {t('about {sum} a month', { sum: bill.sums.join(' + ') })}{/if}</span>
          </div>
          {#if admin}<div class="right">
            {#if h.cloud}<button class="ui-btn sm" onclick={() => void editCloud(h)}><KeyRound size={13} /> {t('Sign-in')}</button>{:else if h.kind !== 'incus' && !SSH_KINDS.includes(h.kind)}<button class="ui-btn sm" onclick={() => ((formError = ''), (signin = { host: h, username: '', password: '', confirm: null }))}><KeyRound size={13} /> {t('Sign-in')}</button>{/if}
            <ConfirmButton label={t('Remove')} icon={Trash} confirm={t('Forget this host; its machines stay')} run={() => forget(h)} />
          </div>{/if}
        </header>
        {#if h.error}<div class="ui-error-box">{h.error}{#if h.seen}<br />{t('Last seen {ago}.', { ago: since(h.seen) })}{/if}</div>{/if}
        {#if h.nodes.length}
          <table class="t">
            <thead><tr><th>{t('Host')}</th><th>{t('State')}</th><th>{t('CPUs')}</th><th>{t('Memory')}</th><th>{t('CPU use')}</th><th>{t('Memory use')}</th><th>{t('Machines')}</th><th></th></tr></thead>
            <tbody>
              {#each h.nodes as n (n.name)}
                {@const key = `${h.id}/${n.name}`}
                <tr>
                  <td><strong>{n.name}</strong>{#if n.version}<br /><span class="small muted">{n.version}</span>{/if}</td>
                  <td><span class="pill {n.state === 'online' ? '' : n.state === 'maintenance' ? 'warn' : 'drop'}">{n.state === 'online' ? t('online') : n.state === 'maintenance' ? t('maintenance') : t('offline')}</span></td>
                  <td class="mono small">{n.cpus || '–'}</td>
                  <td class="mono small">{n.memoryMiB ? formatBytes(n.memoryMiB * 1024 * 1024) : '–'}</td>
                  <td class="mono small">{@render share(n.usage?.cpuPercent)}</td>
                  <td class="mono small">{@render share(n.usage && n.memoryMiB ? (100 * n.usage.memoryUsedMiB) / n.memoryMiB : undefined)}</td>
                  <td class="mono small">{n.machines}</td>
                  <td class="right-cell"><button class="ui-btn sm" aria-expanded={charts === key} onclick={() => (charts = charts === key ? '' : key)}>{t('Charts')}</button></td>
                </tr>
                {#if charts === key}
                  <tr><td colspan="8">
                    <HistoryChart title={t('CPU and memory')} {range} unit="percent" lines={[{ key: 'cpu', label: t('CPU'), color: '--accent' }, { key: 'mem', label: t('Memory'), color: '--ok' }]}
                      read={async (r) => hvLines(await hypervisors.nodeHistory(h.id, n.name, r), ['cpu', 'mem'], (v, k) => (k === 'mem' ? (100 * v) / (n.memoryMiB || 1) : v))} />
                  </td></tr>
                {/if}
              {/each}
            </tbody>
          </table>
        {/if}
        {#if h.stores.length}
          <h4>{t('Storage')}</h4>
          <div class="stores">
            {#each h.stores as s, i (i)}
              {@const used = s.totalBytes ? (100 * s.usedBytes) / s.totalBytes : 0}
              <div><span class="mono small">{s.name}</span> <span class="small muted">{[s.type, s.node].filter(Boolean).join(' · ')}</span>
                <div class="meter" class:full={used > 90}><span style:width="{Math.min(100, used)}%"></span></div>
                <span class="small muted">{t('{free} free of {total}', { free: formatBytes(Math.max(0, s.totalBytes - s.usedBytes)), total: formatBytes(s.totalBytes) })}</span></div>
            {/each}
          </div>
        {/if}
      </section>
    {:else}
      <section class="ui-panel card">
        <p>{t('No other server yet. Proxmox VE, VMware, Hyper-V, XCP-ng, oVirt, Nutanix, OpenStack, Incus and plain KVM hosts can be added, and accounts of public clouds.')}</p>
        {#if admin}<button class="ui-btn primary" onclick={() => (adding = { kind: '' })}><Plus size={14} /> {t('Add a server')}</button>{:else}<p class="muted">{session.why('admin')}</p>{/if}
      </section>
    {/each}
  {:else}
    <p class="lead below">{t('Other hypervisors of this host are found by themselves. Those of other servers are under Servers.')}</p>
    <section class="ui-panel card">
      <table class="t">
        <thead><tr><th>{t('Hypervisor')}</th><th>{t('State')}</th><th>{t('Version')}</th><th></th></tr></thead>
        <tbody>
          {#each hvs.filter((h) => !h.id.includes('@')) as h (h.id)}
            <tr>
              <td><strong>{hvName(h)}</strong> {#if experimental(h.kind)}<span class="tag">{t('experimental')}</span>{/if}{#if h.message}<br /><span class="small muted message">{h.message}</span>{/if}</td>
              <td><span class="pill {h.state === 'running' ? '' : h.state === 'stopped' ? 'drop' : 'off'}">{h.state === 'running' ? t('ready') : h.state === 'stopped' ? t('does not answer') : t('not set up')}</span></td>
              <td class="mono small">{h.version ?? ''}</td>
              <td class="right-cell">
                {#if admin && h.kind === 'kubevirt'}<button class="ui-btn sm" onclick={() => ((formError = ''), (kubeconfig = ''))}>{t('Choose the cluster')}</button>
                {:else if admin && h.state === 'missing' && ['incus', 'xen', 'bhyve', 'ch'].includes(h.kind)}<button class="ui-btn sm" onclick={() => (adding = { kind: h.kind })}>{t('Add a host')}</button>{/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </section>
  {/if}
</div>

{#if creating}<HypervisorForm from={ready} {all} onclose={() => (creating = false)} oncreated={() => void load()} />{/if}
{#if adding}<AddServer have={hvs ?? []} first={adding.kind} onclose={() => (adding = null)} onadded={() => void load()} />{/if}

<Dialog open={!!account} title={t('Sign-in of {name}', { name: account?.was.name })} width={520} onclose={() => (account = null)}>
  {#if account}<CloudForm kinds={CLOUD_KINDS} was={account.was} have={account.all} onsaved={() => ((account = null), toasts.push({ kind: 'info', title: t('Connected') }), void load())} oncancel={() => (account = null)} />{/if}
</Dialog>

<Dialog open={!!signin} title={t('Sign-in of {name}', { name: signin?.host.name })} width={460} onclose={() => (signin = null)}>
  {#if signin}
    <form id="hv-signin" class="deck-form" onsubmit={(e) => (e.preventDefault(), void saveSignin())}>
      {#if signin.confirm}
        <p>{t('This server shows another certificate than before. If nobody renewed it, something else is answering.')}</p>
        <code class="print">{signin.confirm.fingerprint}</code>
      {:else}
        <label class="ui-field"><span class="label">{t('User name')}</span><input class="ui-input mono" bind:value={signin.username} placeholder={t('as before')} autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
        <label class="ui-field"><span class="label">{t('Password')}</span><input class="ui-input" type="password" bind:value={signin.password} placeholder={t('as before')} autocomplete="new-password" /></label>
        <p class="hint">{t('Leave both empty when only its certificate was renewed.')}</p>
      {/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (signin = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="hv-signin" disabled={saving}>{saving ? t('Connecting…') : signin?.confirm ? t('Trust the new certificate') : t('Connect')}</button>
  {/snippet}
</Dialog>

<Dialog open={kubeconfig !== null} title={t('Cluster with KubeVirt')} width={520} onclose={() => (kubeconfig = null)}>
  {#if kubeconfig !== null}
    <form id="hv-kube" class="deck-form" onsubmit={(e) => (e.preventDefault(), kubeconfig?.trim() && void saveKubeconfig())}>
      <label class="ui-field"><span class="label">kubeconfig</span>
        <textarea class="ui-input mono" rows="10" bind:value={kubeconfig} spellcheck="false" placeholder="kubectl config view --raw --flatten --minify"></textarea>
        <span class="hint">{t('With a token or a client certificate inside. VirtoMir keeps it on this host, readable by root only.')}</span></label>
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (kubeconfig = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="hv-kube" disabled={!kubeconfig?.trim() || saving} title={kubeconfig?.trim() ? '' : t('Paste the kubeconfig.')}>{saving ? t('Connecting…') : t('Connect')}</button>
  {/snippet}
</Dialog>

<style>
  .message {
    display: inline-block;
    max-width: 70ch;
  }
  .below {
    margin-bottom: 14px;
  }
  .silent {
    margin-bottom: 10px;
  }
  .filters {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    margin-bottom: 12px;
  }
  .filters input {
    flex: 0 1 320px;
  }
  .filters select {
    width: auto;
  }
  .wide {
    overflow-x: auto;
  }
  h4 {
    margin: 14px 0 6px;
    font-size: 13px;
  }
  .stores {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
    gap: 12px;
  }
  .meter.full > span {
    background: var(--danger);
  }
  .print {
    overflow-wrap: anywhere;
    font-size: 13px;
  }
</style>
