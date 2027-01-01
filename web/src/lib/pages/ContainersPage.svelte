<script lang="ts">
  // Containers of this host in one place (ADR-0083): applications on Docker, Podman and
  // containerd, and LXC system containers, which are machines and open on the machine page.
  // The engines keep the truth: what is done with their own tools shows up here by itself.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import Download from '@lucide/svelte/icons/download'
  import Trash from '@lucide/svelte/icons/trash'
  import Play from '@lucide/svelte/icons/play'
  import Square from '@lucide/svelte/icons/square'
  import RotateCw from '@lucide/svelte/icons/rotate-cw'
  import Sparkles from '@lucide/svelte/icons/brush-cleaning'
  import { errorText } from '../api'
  import {
    actionsFor, changeable, containerHref, containersHref, containersOf, ENGINE_NAMES, keyOf, portText, stacks,
    type Container, type ContainerAction, type ContainerImage, type ContainerNetwork, type ContainerStats, type ContainerVolume, type Engine, type EngineID,
  } from '../containers'
  import { isAway } from '../away'
  import { ago, formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { live } from '../live.svelte'
  import { machineHref, router } from '../router.svelte'
  import { Srv } from '../servers.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import ContainerForm from '../components/ContainerForm.svelte'
  import ContainerState from '../components/ContainerState.svelte'
  import Dialog from '../components/Dialog.svelte'
  import EveryContainer from '../components/server/EveryContainer.svelte'
  import InstallFeature from '../components/InstallFeature.svelte'

  // server: the containers of another server, shown inside its page (ADR-0087).
  let { tab, server = '' }: { tab: string; server?: string } = $props()
  // svelte-ignore state_referenced_locally
  const containers = containersOf(server)
  const TABS = [
    { id: '', label: t('Containers') },
    { id: 'images', label: t('Images') },
    { id: 'volumes', label: t('Volumes') },
    { id: 'networks', label: t('Networks') },
    { id: 'engines', label: t('Engines') },
    // svelte-ignore state_referenced_locally
    ...(!server && session.can('admin') ? [{ id: 'everywhere', label: t('All servers') }] : []),
  ]
  let shown = $derived(TABS.some((x) => x.id === tab) ? tab : '')
  let admin = $derived(session.can('admin'))
  let operator = $derived(session.can('operator'))

  let engines = $state<Engine[] | null>(null)
  let all = $state<Container[]>([])
  let stats = $state<Record<string, ContainerStats>>({})
  let images = $state<ContainerImage[] | null>(null)
  let volumes = $state<ContainerVolume[] | null>(null)
  let networks = $state<ContainerNetwork[] | null>(null)
  let partial = $state<Record<string, string>>({})
  let error = $state('')
  let search = $state('')
  let only = $state<'' | EngineID | 'lxc'>('')
  let creating = $state(false)

  let running = $derived((engines ?? []).filter((e) => e.state === 'running'))
  let writable = $derived(running.filter((e) => !e.readOnly))
  let lxc = $derived((server ? [] : (live.snapshot?.domains ?? [])).filter((d) => d.kind === 'container'))
  const canChange = (engine: EngineID) => writable.some((e) => e.id === engine)

  // One round at a time; an answer for a host that is no longer shown is dropped.
  let round = 0
  async function load() {
    const mine = ++round
    try {
      const e = await containers.engines()
      const c = e.some((x) => x.state === 'running') ? await containers.list() : { items: [], errors: {} }
      const extra =
        shown === 'images' ? await containers.images() : shown === 'volumes' ? await containers.volumes() : shown === 'networks' ? await containers.networks() : null
      if (mine !== round) return
      engines = e
      all = c.items
      partial = { ...c.errors, ...extra?.errors }
      if (shown === 'images') images = extra!.items as ContainerImage[]
      if (shown === 'volumes') volumes = extra!.items as ContainerVolume[]
      if (shown === 'networks') networks = extra!.items as ContainerNetwork[]
      error = ''
    } catch (e) {
      if (mine === round) error = errorText(e)
    }
  }
  async function loadStats() {
    if (shown !== '' || !all.some((c) => c.state === 'running')) return
    try {
      const r = await containers.stats()
      stats = Object.fromEntries(r.items.map((s) => [keyOf(s), s]))
    } catch {
      // The list says when an engine is gone; the numbers just stay empty.
    }
  }
  $effect(() => {
    void router.host
    engines = null
    images = volumes = networks = null
    all = []
    stats = {}
  })
  $effect(() => {
    void router.host
    void shown
    void load().then(loadStats)
    const id = setInterval(() => {
      if (!document.hidden) void load().then(loadStats)
    }, 5000)
    return () => {
      clearInterval(id)
      round++
    }
  })

  const matches = (engine: string, ...texts: (string | undefined)[]) =>
    (!only || only === engine) && (!search.trim() || texts.some((x) => x?.toLowerCase().includes(search.trim().toLowerCase())))
  let groups = $derived(stacks(all.filter((c) => matches(c.engine, c.name, c.image, c.stack, ...c.ports.map(portText)))))
  let machines = $derived(lxc.filter((d) => matches('lxc', d.name)))

  let busy = $state<Record<string, boolean>>({})
  const LABELS: Record<ContainerAction, string> = {
    start: t('Start'), stop: t('Stop'), restart: t('Restart'), pause: t('Pause'), unpause: t('Resume'), kill: t('Force off'),
  }
  async function act(cs: Container[], action: ContainerAction) {
    for (const c of cs) busy[keyOf(c)] = true
    const results = await Promise.allSettled(cs.map((c) => containers.action(c, action)))
    results.forEach((r, i) => {
      if (r.status === 'rejected') toasts.push({ kind: 'error', title: t('{name}: not done', { name: cs[i].name }), detail: errorText(r.reason) })
    })
    await load()
    for (const c of cs) delete busy[keyOf(c)]
    void loadStats()
  }
  const stackCan = (cs: Container[], action: ContainerAction) => cs.filter((c) => changeable(c) && actionsFor(c.state).includes(action))

  async function change(fn: () => Promise<unknown>, done: string): Promise<boolean> {
    try {
      await fn()
      toasts.push({ kind: 'info', title: done })
      return true
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
      return false
    } finally {
      await load()
    }
  }
  async function prune(e: Engine, what: 'containers' | 'images' | 'volumes' | 'networks') {
    await change(async () => {
      const r = await containers.prune(e.id, what)
      if (r.freedBytes > 0) toasts.push({ kind: 'info', title: t('{size} freed', { size: formatBytes(r.freedBytes) }) })
    }, t('Cleaned up'))
  }

  // One small dialog serves the three things that are made from a name.
  let form = $state<{ what: 'image' | 'volume' | 'network'; engine: EngineID; name: string; subnet: string; internal: boolean } | null>(null)
  const openForm = (what: 'image' | 'volume' | 'network') => (form = { what, engine: writable[0].id, name: '', subnet: '', internal: false })
  let formProblem = $derived(
    !form ? ''
    : form.what === 'image' ? (/^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$/.test(form.name.trim()) ? '' : t('Say which image to download, for example nginx.'))
    : !/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(form.name) ? t('The name takes letters, digits, dots, dashes and underscores.')
    : form.subnet && !/^[0-9a-fA-F.:]+\/\d+$/.test(form.subnet) ? t('A subnet looks like 10.89.0.0/24.') : '',
  )
  async function submit() {
    if (!form || formProblem) return
    const f = form
    if (f.what === 'image') {
      try {
        track(await containers.pull(f.engine, f.name.trim()), { success: t('{name} downloaded', { name: f.name.trim() }), onSuccess: () => void load() })
        form = null
      } catch (e) {
        toasts.push({ kind: 'error', title: t('Not downloaded'), detail: errorText(e) })
      }
      return
    }
    const ok = await change(
      () => (f.what === 'volume' ? containers.createVolume(f.engine, f.name) : containers.createNetwork(f.engine, { name: f.name, subnet: f.subnet, internal: f.internal })),
      t('{name} created', { name: f.name }),
    )
    if (ok) form = null
  }
  const FORM_TITLE = { image: t('Download an image'), volume: t('New volume'), network: t('New container network') }
  const missingText: Record<EngineID, string> = {
    docker: t('Docker is not installed on this host.'),
    podman: t('Podman is not installed on this host.'),
    containerd: t('containerd is not installed on this host. Docker brings it along.'),
  }
</script>

<svelte:head>{#if !server}<title>{t('Containers · VirtoMir')}</title>{/if}</svelte:head>

{#snippet installOn(e: Engine)}
  <p class="small muted">{t('Not installed on this server.')}</p>
  <button class="ui-btn sm" onclick={() => new Srv(server).job(`/software/${e.id}/install`, {}, t('{name} installed', { name: e.name }), () => void load())}>{t('Install {name}', { name: e.name })}</button>
{/snippet}
{#snippet engineTag(id: EngineID)}{#if running.length > 1}<span class="tag first">{ENGINE_NAMES[id]}</span>{/if}{/snippet}
{#snippet usedBy(names: string[])}{#if names.length}{names.join(', ')}{:else}<span class="muted">{t('nothing')}</span>{/if}{/snippet}

<div class="deck">
  <header class={server ? 'bar' : 'page-head'}>
    <div>
      {#if server}<h2>{t('Containers')}</h2>{:else}<h1>{t('Containers')}</h1>{/if}
      <p class="lead">{isAway(server) ? t('Used through its API: what is started here runs there.') : server ? t('Applications on Docker, Podman and containerd inside this server') : t('Applications on Docker, Podman and containerd, next to the LXC system containers of this host. What you do with their own tools shows up here too.')}</p>
    </div>
    {#if admin && writable.length}<button class="ui-btn primary" onclick={() => (creating = true)}><Plus size={14} /> {t('New container')}</button>{/if}
  </header>

  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#each Object.entries(partial) as [id, why] (id)}
    <div class="ui-error-box">{t('{engine} did not answer: {why}', { engine: ENGINE_NAMES[id as EngineID] ?? id, why })}</div>
  {/each}

  <nav class="tabs" aria-label={t('Containers')}>
    {#each TABS as x (x.id)}
      <button class:on={shown === x.id} aria-current={shown === x.id ? 'page' : undefined} onclick={() => router.navigate(containersHref(server, x.id))}>{x.label}</button>
    {/each}
  </nav>

  {#if shown === 'everywhere'}
    <EveryContainer />
  {:else if engines === null}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else if shown === 'engines' || (shown !== '' && !running.length)}
    <div class="grid">
      {#each engines as e (e.id)}
        <section class="ui-panel card">
          <h3>{e.name}&nbsp;
            {#if e.state === 'running'}<span class="pill">{t('running')}</span>{:else if e.state === 'stopped'}<span class="pill warn">{t('not running')}</span>{:else}<span class="pill off">{t('not installed')}</span>{/if}
            {#if e.version}<span class="tag">{e.version}</span>{/if}
          </h3>
          {#if e.state === 'running'}
            <p class="small">{t('{n} containers, {r} running', { n: all.filter((c) => c.engine === e.id).length, r: all.filter((c) => c.engine === e.id && c.state === 'running').length })}</p>
            {#if e.readOnly}<p class="small muted">{t('nerdctl is not installed: containerd’s containers are listed, but changing them needs it.')}</p>{/if}
          {:else if isAway(server)}<p class="small">{e.message}</p>
          {:else if e.state === 'stopped'}
            <p class="small">{t('Installed but not running. Starting it also makes it start with the host.')}</p>
            {#if admin}<button class="ui-btn sm primary" onclick={() => change(() => containers.startEngine(e.id), t('{engine} started', { engine: e.name }))}><Play size={13} /> {t('Start {engine}', { engine: e.name })}</button>{/if}
          {:else if e.id === 'containerd'}
            <p class="small muted">{missingText.containerd}</p>
          {:else}
            {#if server}{@render installOn(e)}{:else}<InstallFeature feature={e.id} missing={missingText[e.id]} everywhere={false} oninstalled={() => void load()} />{/if}
          {/if}
          {#if admin && canChange(e.id)}
            <h4>{t('Clean up')}</h4>
            <div class="right">
              <ConfirmButton label={t('Stopped containers')} icon={Sparkles} confirm={t('Remove every container that is not running')} run={() => prune(e, 'containers')} />
              <ConfirmButton label={t('Unused images')} icon={Sparkles} confirm={t('Remove every image no container uses')} run={() => prune(e, 'images')} />
              <ConfirmButton label={t('Unused networks')} icon={Sparkles} confirm={t('Remove every network no container uses')} run={() => prune(e, 'networks')} />
              <ConfirmButton label={t('Unused volumes')} icon={Sparkles} confirm={t('Delete the DATA of every volume no container uses')} run={() => prune(e, 'volumes')} />
            </div>
          {/if}
        </section>
      {/each}
    </div>
  {:else if shown === ''}
    {#if all.length + lxc.length > 0}
      <div class="bar filter">
        <input class="ui-input" type="search" bind:value={search} placeholder={t('Search by name, image or port…')} aria-label={t('Search containers')} />
        {#if running.length + (lxc.length ? 1 : 0) > 1}
          <select class="ui-input" bind:value={only} aria-label={t('Engine')}>
            <option value="">{t('All engines')}</option>
            {#each running as e (e.id)}<option value={e.id}>{e.name}</option>{/each}
            {#if lxc.length}<option value="lxc">LXC</option>{/if}
          </select>
        {/if}
      </div>
    {/if}

    {#if !running.length}
      <div class="grid">
        {#each engines.filter((e) => e.id !== 'containerd') as e (e.id)}
          <section class="ui-panel card">
            <h3>{e.name}</h3>
            <p class="small muted">{e.id === 'docker' ? t('The most common engine; what most guides are written for.') : t('Works without a daemon of its own and takes the same images.')}</p>
            {#if isAway(server)}<p class="small">{e.message}</p>
            {:else if e.state === 'stopped'}
              {#if admin}<button class="ui-btn sm primary" onclick={() => change(() => containers.startEngine(e.id), t('{engine} started', { engine: e.name }))}><Play size={13} /> {t('Start {engine}', { engine: e.name })}</button>{:else}<p class="small">{t('Installed but not running.')}</p>{/if}
            {:else}
              {#if server}{@render installOn(e)}{:else}<InstallFeature feature={e.id as 'docker' | 'podman'} missing={missingText[e.id]} everywhere={false} oninstalled={() => void load()} />{/if}
            {/if}
          </section>
        {/each}
      </div>
    {:else if !all.length && !lxc.length}
      <section class="ui-panel card">
        <p class="muted">{t('No containers yet.')} {#if admin && writable.length}{t('New container starts one from an image such as nginx or grafana/grafana.')}{/if}</p>
      </section>
    {/if}

    {#each groups as g (g.engine + g.stack)}
      {@const start = stackCan(g.items, 'start')}
      {@const stop = stackCan(g.items, 'stop')}
      {@const restart = stackCan(g.items, 'restart')}
      <section class="ui-panel card">
        <header class="card-head">
          <h3>{g.stack || (groups.length > 1 ? t('On their own') : t('Application containers'))} {#if g.stack}<span class="tag">Compose</span>{/if}
            <span class="muted small">{t('{r} of {n} running', { r: g.items.filter((c) => c.state === 'running').length, n: g.items.length })}</span></h3>
          {#if g.stack && operator && canChange(g.engine)}
            <div class="right">
              {#if start.length}<button class="ui-btn sm" onclick={() => act(start, 'start')}><Play size={13} /> {t('Start all')}</button>{/if}
              {#if restart.length}<ConfirmButton label={t('Restart all')} icon={RotateCw} confirm={t('Restart {n} containers', { n: restart.length })} run={() => act(restart, 'restart')} />{/if}
              {#if stop.length}<ConfirmButton label={t('Stop all')} icon={Square} confirm={t('Stop {n} containers', { n: stop.length })} run={() => act(stop, 'stop')} />{/if}
            </div>
          {/if}
        </header>
        <table class="t">
          <thead><tr><th>{t('Name')}</th><th>{t('State')}</th><th>{t('CPU')}</th><th>{t('Memory')}</th><th>{t('Ports')}</th><th></th></tr></thead>
          <tbody>
            {#each g.items as c (keyOf(c))}
              {@const s = stats[keyOf(c)]}
              {@const first = actionsFor(c.state)[0]}
              <tr>
                <td>{@render engineTag(c.engine)}<a href={router.scoped(containerHref(c, '', server))} onclick={router.link}><strong>{c.name}</strong></a><br /><span class="mono small muted">{c.image}</span></td>
                <td><ContainerState {c} /></td>
                <td class="mono small">{c.state === 'running' && s?.cpuPercent != null ? `${s.cpuPercent.toFixed(1)}%` : '–'}</td>
                <td class="mono small">{c.state === 'running' && s ? formatBytes(s.memoryBytes) : '–'}</td>
                <td class="mono small">{#each c.ports as p, i (i)}<div>{portText(p)}</div>{:else}<span class="muted">–</span>{/each}</td>
                <td class="right-cell">
                  {#if operator && changeable(c) && canChange(c.engine)}
                    {#if first === 'stop'}
                      <ConfirmButton label={LABELS.stop} icon={Square} disabled={busy[keyOf(c)]} confirm={t('Stop {name}', { name: c.name })} run={() => act([c], 'stop')} />
                    {:else}
                      <button class="ui-btn sm" disabled={busy[keyOf(c)]} onclick={() => act([c], first)}><Play size={13} /> {busy[keyOf(c)] ? t('Working…') : LABELS[first]}</button>
                    {/if}
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </section>
    {/each}

    {#if machines.length}
      <section class="ui-panel card">
        <header class="card-head"><h3>{t('System containers')} <span class="tag">LXC</span></h3></header>
        <table class="t">
          <thead><tr><th>{t('Name')}</th><th>{t('State')}</th><th>{t('CPU')}</th><th>{t('Memory')}</th></tr></thead>
          <tbody>
            {#each machines as d (d.uuid)}
              <tr>
                <td><a href={machineHref(d.uuid)} onclick={router.link}><strong>{d.name}</strong></a></td>
                <td><span class="pill {d.state === 'running' ? '' : 'off'}">{d.state === 'running' ? t('running') : t('stopped')}</span></td>
                <td class="mono small">{d.state === 'running' ? `${(d.cpuPercent ?? 0).toFixed(1)}%` : '–'}</td>
                <td class="mono small">{d.state === 'running' && d.guestMemUsedKiB ? formatBytes(d.guestMemUsedKiB * 1024) : '–'}</td>
              </tr>
            {/each}
          </tbody>
        </table>
        <p class="hint">{t('They hold a whole system and are managed like machines: console, snapshots, backups and hardware are on their page.')}</p>
      </section>
    {/if}
  {:else if shown === 'images'}
    <div class="bar"><p class="lead">{t('What containers are made from. Removing one that is in use is refused.')}</p>
      {#if admin && writable.length}<button class="ui-btn" onclick={() => openForm('image')}><Download size={14} /> {t('Download an image')}</button>{/if}</div>
    <section class="ui-panel card">
      <table class="t">
        <thead><tr><th>{t('Image')}</th><th>{t('Size')}</th><th>{t('Built')}</th><th>{t('Used by')}</th><th></th></tr></thead>
        <tbody>
          {#each images ?? [] as i (i.engine + i.id)}
            <tr>
              <td>{@render engineTag(i.engine)}{#each i.tags as tag (tag)}<div class="mono">{tag}</div>{:else}<span class="mono muted">{i.id.slice(0, 12)}</span>{/each}</td>
              <td class="mono small">{formatBytes(i.sizeBytes)}</td>
              <td class="small">{i.created ? ago(Date.now() - Date.parse(i.created)) : ''}</td>
              <td class="small">{@render usedBy(i.usedBy)}</td>
              <td class="right-cell">{#if admin && !i.usedBy.length && canChange(i.engine)}<ConfirmButton label={t('Remove')} icon={Trash} confirm={t('Remove this image')} run={() => change(() => containers.removeImage(i), t('Image removed'))} />{/if}</td>
            </tr>
          {:else}<tr><td colspan="5" class="muted">{images ? t('No images yet.') : t('Loading…')}</td></tr>{/each}
        </tbody>
      </table>
    </section>
  {:else if shown === 'volumes'}
    <div class="bar"><p class="lead">{t('Data that outlives its container. Deleting a volume deletes the data.')}</p>
      {#if admin && writable.length}<button class="ui-btn" onclick={() => openForm('volume')}><Plus size={14} /> {t('New volume')}</button>{/if}</div>
    <section class="ui-panel card">
      <table class="t">
        <thead><tr><th>{t('Volume')}</th><th>{t('On this host')}</th><th>{t('Used by')}</th><th></th></tr></thead>
        <tbody>
          {#each volumes ?? [] as v (v.engine + v.name)}
            <tr>
              <td>{@render engineTag(v.engine)}<span class="mono name">{v.name}</span></td>
              <td class="mono small name">{v.path}</td>
              <td class="small">{@render usedBy(v.usedBy)}</td>
              <td class="right-cell">{#if admin && !v.usedBy.length && canChange(v.engine)}<ConfirmButton label={t('Delete')} icon={Trash} confirm={t('Delete the volume and its data')} run={() => change(() => containers.removeVolume(v), t('Volume deleted'))} />{/if}</td>
            </tr>
          {:else}<tr><td colspan="4" class="muted">{volumes ? t('No volumes yet.') : t('Loading…')}</td></tr>{/each}
        </tbody>
      </table>
    </section>
  {:else if shown === 'networks'}
    <div class="bar"><p class="lead">{t('Containers on the same network reach each other by name. These are the engines’ own networks, not the machines’.')}</p>
      {#if admin && writable.length}<button class="ui-btn" onclick={() => openForm('network')}><Plus size={14} /> {t('New container network')}</button>{/if}</div>
    <section class="ui-panel card">
      <table class="t">
        <thead><tr><th>{t('Network')}</th><th>{t('Kind')}</th><th>{t('Subnet')}</th><th>{t('Gateway')}</th><th></th></tr></thead>
        <tbody>
          {#each networks ?? [] as n (n.engine + n.name)}
            <tr>
              <td>{@render engineTag(n.engine)}<span class="mono">{n.name}</span> {#if n.internal}<span class="tag">{t('internal')}</span>{/if}</td>
              <td class="small">{n.driver}</td>
              <td class="mono small">{n.subnet ?? ''}</td>
              <td class="mono small">{n.gateway ?? ''}</td>
              <td class="right-cell">{#if n.builtIn}<span class="muted small">{t('built in')}</span>{:else if admin && canChange(n.engine)}<ConfirmButton label={t('Remove')} icon={Trash} confirm={t('Remove this network')} run={() => change(() => containers.removeNetwork(n), t('Network removed'))} />{/if}</td>
            </tr>
          {:else}<tr><td colspan="5" class="muted">{networks ? t('No networks yet.') : t('Loading…')}</td></tr>{/each}
        </tbody>
      </table>
    </section>
  {/if}
</div>

{#if creating}<ContainerForm {server} engines={writable} {all} onclose={() => (creating = false)} oncreated={() => void load()} />{/if}

<Dialog open={!!form} title={form ? FORM_TITLE[form.what] : ''} width={460} onclose={() => (form = null)}>
  {#if form}
    <form id="ct-small" class="deck-form" onsubmit={(e) => (e.preventDefault(), submit())}>
      <label class="ui-field"><span class="label">{form.what === 'image' ? t('Image') : t('Name')}</span>
        <input class="ui-input mono" bind:value={form.name} placeholder={form.what === 'image' ? 'nginx' : form.what === 'volume' ? 'data' : 'shop'} required autocapitalize="off" spellcheck="false" /></label>
      {#if writable.length > 1}
        <label class="ui-field"><span class="label">{t('Engine')}</span><select class="ui-input" bind:value={form.engine}>{#each writable as e (e.id)}<option value={e.id}>{e.name}</option>{/each}</select></label>
      {/if}
      {#if form.what === 'network'}
        <label class="ui-field"><span class="label">{t('Subnet')} <span class="muted">{t('(optional)')}</span></span><input class="ui-input mono" bind:value={form.subnet} placeholder={t('a free one')} /></label>
        {#if form.engine !== 'containerd'}<label class="ui-switch"><input type="checkbox" bind:checked={form.internal} /> {t('Internal: no way out to the network')}</label>{/if}
      {/if}
      {#if formProblem && form.name}<p class="problem">{formProblem}</p>{/if}
    </form>
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (form = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="ct-small" disabled={!!formProblem} title={formProblem}>{form?.what === 'image' ? t('Download') : t('Create')}</button>
  {/snippet}
</Dialog>

<style>
  h4 {
    margin: 14px 0 6px;
    font-size: 12.5px;
    color: var(--text-2);
  }
  .filter {
    justify-content: flex-start;
  }
  .filter input {
    max-width: 340px;
  }
  .filter select {
    width: auto;
  }
  .name {
    overflow-wrap: anywhere;
  }
</style>
