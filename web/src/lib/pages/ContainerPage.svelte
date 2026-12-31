<script lang="ts">
  // One application container: what it is, its log, a shell and the settings that can change.
  import '../deck.css'
  import ArrowLeft from '@lucide/svelte/icons/arrow-left'
  import Copy from '@lucide/svelte/icons/copy'
  import Play from '@lucide/svelte/icons/play'
  import Square from '@lucide/svelte/icons/square'
  import RotateCw from '@lucide/svelte/icons/rotate-cw'
  import Pause from '@lucide/svelte/icons/pause'
  import Zap from '@lucide/svelte/icons/zap'
  import Trash from '@lucide/svelte/icons/trash'
  import Download from '@lucide/svelte/icons/download'
  import { errorText } from '../api'
  import { actionsFor, changeable, containerHref, containersHref, containersOf, ENGINE_NAMES, joinCommand, keyOf, portText, type Container, type ContainerAction, type ContainerDetail, type ContainerStats, type Engine, type EngineID } from '../containers'
  import { ago, formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { live } from '../live.svelte'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import ContainerForm from '../components/ContainerForm.svelte'
  import ContainerShell from '../components/ContainerShell.svelte'
  import ContainerState from '../components/ContainerState.svelte'

  let { engine, id, tab, server = '' }: { engine: string; id: string; tab: string; server?: string } = $props()
  // svelte-ignore state_referenced_locally
  const containers = containersOf(server)
  let admin = $derived(session.can('admin'))
  let operator = $derived(session.can('operator'))
  const since = (at: string) => ago(Date.now() - Date.parse(at))
  let ref = $derived({ engine, id })
  let TABS = $derived([
    { id: '', label: t('Overview') },
    ...(operator ? [{ id: 'logs', label: t('Log') }] : []),
    ...(admin ? [{ id: 'shell', label: t('Shell') }, { id: 'settings', label: t('Settings') }] : []),
  ])
  let shown = $derived(TABS.some((x) => x.id === tab) ? tab : '')

  let c = $state<ContainerDetail | null>(null)
  let info = $state<Engine | null>(null)
  let stats = $state<ContainerStats | null>(null)
  let error = $state('')
  let busy = $state(false)
  let writable = $derived(!!c && changeable(c) && !!info && !info.readOnly)

  async function load() {
    try {
      const got = await containers.get(ref)
      c = got
      error = ''
      stats = got.state === 'running' ? ((await containers.stats().catch(() => null))?.items.find((s) => keyOf(s) === keyOf(got)) ?? null) : null
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void ref
    void containers.engines().then((es) => (info = es.find((e) => e.id === engine) ?? null)).catch(() => {})
    void load()
    const timer = setInterval(() => !document.hidden && !busy && void load(), 5000)
    return () => clearInterval(timer)
  })

  async function change(fn: () => Promise<unknown>, done = ''): Promise<boolean> {
    busy = true
    try {
      await fn()
      if (done) toasts.push({ kind: 'info', title: done })
      await load()
      return true
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
      return false
    } finally {
      busy = false
    }
  }
  const act = (a: ContainerAction) => change(() => containers.action(ref, a))
  async function remove() {
    if (await removeNow()) router.navigate(containersHref(server))
  }
  async function removeNow() {
    busy = true
    try {
      await containers.remove(ref, c?.state === 'running' || c?.state === 'paused' || c?.state === 'restarting')
      toasts.push({ kind: 'info', title: t('{name} removed', { name: c?.name }) })
      return true
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not removed'), detail: errorText(e) })
      return false
    } finally {
      busy = false
    }
  }

  // ---- log ----------------------------------------------------------------------------------
  let log = $state('')
  let logError = $state('')
  let tail = $state(500)
  let stamps = $state(false)
  let follow = $state(true)
  let box = $state<HTMLPreElement>()
  // Colours and cursor moves mean nothing in a text box.
  // eslint-disable-next-line no-control-regex
  const plain = (s: string) => s.replace(/\x1b\[[0-9;?]*[ -/]*[@-~]/g, '').replace(/\r\n/g, '\n')
  $effect(() => {
    if (shown !== 'logs') return
    const [n, ts] = [tail, stamps]
    let stopped = false
    const read = async () => {
      try {
        const text = plain(await containers.logs(ref, n, ts))
        if (stopped) return
        const atEnd = !box || box.scrollHeight - box.scrollTop - box.clientHeight < 40
        logError = ''
        if (text !== log) {
          log = text
          if (atEnd) requestAnimationFrame(() => box && (box.scrollTop = box.scrollHeight))
        }
      } catch (e) {
        if (!stopped) logError = errorText(e)
      }
    }
    void read()
    const timer = follow ? setInterval(() => !document.hidden && void read(), 2000) : undefined
    return () => {
      stopped = true
      clearInterval(timer)
    }
  })
  function saveLog() {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([log], { type: 'text/plain' }))
    a.download = `${c?.name ?? 'container'}.log`
    a.click()
    URL.revokeObjectURL(a.href)
  }

  // ---- settings -----------------------------------------------------------------------------
  let form = $state<{ restart: string; memoryMiB: number | null; cpus: number | null } | null>(null)
  $effect(() => {
    if (shown !== 'settings') form = null
    else if (!form && c) form = { restart: c.restart, memoryMiB: c.memoryMiB || null, cpus: c.cpus || null }
  })
  let hostMiB = $derived(Math.floor((live.host?.memoryKiB ?? 0) / 1024))
  let problem = $derived.by(() => {
    if (!form || !c) return ''
    const [m, n] = [Number(form.memoryMiB) || 0, Number(form.cpus) || 0]
    if ((!m && c.memoryMiB) || (!n && c.cpus)) return t('A limit can be changed but not lifted. Raise it, or use “New one like this” without it.')
    if (m && (m < 6 || (hostMiB && m > hostMiB))) return t('The memory limit is between 6 MiB and what this host has ({n} MiB).', { n: hostMiB })
    if (n < 0 || (live.host?.cpus && n > live.host.cpus)) return t('This host has {n} CPUs.', { n: live.host?.cpus ?? 0 })
    return ''
  })
  const save = () => form && !problem && change(() => containers.settings(ref, { restart: form!.restart, memoryMiB: Number(form!.memoryMiB) || 0, cpus: Number(form!.cpus) || 0 }), t('Settings saved'))

  let like = $state<{ all: Container[]; engines: Engine[] } | null>(null)
  async function another() {
    try {
      const [l, es] = await Promise.all([containers.list(), containers.engines()])
      like = { all: l.items, engines: es.filter((e) => e.state === 'running' && !e.readOnly) }
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Could not load the choices'), detail: errorText(e) })
    }
  }
</script>

<svelte:head><title>{c?.name ?? t('Container')} · VirtoMir</title></svelte:head>

<div class="deck">
  <a class="back" href={router.scoped(containersHref(server))} onclick={router.link}><ArrowLeft size={14} /> {t('Containers')}</a>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if !c}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else}
    {@const can = actionsFor(c.state)}
    <header class="page-head">
      <div>
        <h1>{c.name}</h1>
        <p class="lead"><ContainerState {c} /> <span class="tag">{ENGINE_NAMES[c.engine as EngineID]}</span> <span class="mono">{c.image}</span>{#if c.stack} · {t('part of {stack}', { stack: c.stack })}{/if}</p>
      </div>
      {#if writable}
        <div class="right">
          {#if operator}
            {#if can.includes('start')}<button class="ui-btn primary" disabled={busy} onclick={() => act('start')}><Play size={14} /> {busy ? t('Working…') : t('Start')}</button>{/if}
            {#if can.includes('unpause')}<button class="ui-btn primary" disabled={busy} onclick={() => act('unpause')}><Play size={14} /> {t('Resume')}</button>{/if}
            {#if can.includes('restart')}<ConfirmButton size="md" label={t('Restart')} icon={RotateCw} disabled={busy} confirm={t('Restart {name}', { name: c.name })} run={() => act('restart')} />{/if}
            {#if can.includes('stop')}<ConfirmButton size="md" label={t('Stop')} icon={Square} disabled={busy} confirm={t('Stop {name}', { name: c.name })} run={() => act('stop')} />{/if}
            {#if can.includes('pause')}<button class="ui-btn ghost" disabled={busy} onclick={() => act('pause')}><Pause size={14} /> {t('Pause')}</button>{/if}
            {#if can.includes('kill')}<ConfirmButton size="md" label={t('Force off')} icon={Zap} disabled={busy} confirm={t('End it without letting it save')} run={() => act('kill')} />{/if}
          {/if}
          {#if admin}
            <button class="ui-btn ghost" onclick={another}><Copy size={14} /> {t('New one like this')}</button>
            <ConfirmButton size="md" label={t('Remove')} icon={Trash} disabled={busy} confirm={t('Remove it; named volumes stay')} run={remove} />
          {/if}
        </div>
      {/if}
    </header>

    {#if c.managedBy === 'kubernetes'}<p class="note">{t('This container belongs to Kubernetes, which would undo changes made here. Use kubectl or the Kubernetes page.')}</p>
    {:else if c.managedBy === 'ceph'}<p class="note">{t('This is a Ceph daemon. It is managed on the Ceph page; stopping or removing it here could lose data.')}</p>
    {:else if c.managedBy === 'systemd'}<p class="note">{t('A systemd unit ({unit}) starts this container. It may start it again after a stop, and recreate it without changes made here.', { unit: c.labels.PODMAN_SYSTEMD_UNIT ?? '' })}</p>{/if}

    <nav class="tabs" aria-label={c.name}>
      {#each TABS as x (x.id)}
        <button class:on={shown === x.id} aria-current={shown === x.id ? 'page' : undefined} onclick={() => router.navigate(containerHref(ref, x.id, server))}>{x.label}</button>
      {/each}
    </nav>

    {#if shown === ''}
      {#if c.state === 'running'}
        <div class="grid stats">
          <section class="ui-panel card"><span class="muted small">{t('CPU')}</span><p class="big">{stats?.cpuPercent != null ? `${stats.cpuPercent.toFixed(1)}%` : '–'}</p><span class="muted small">{c.cpus ? t('limit: {what}', { what: `${c.cpus} CPU` }) : t('100% is one CPU')}</span></section>
          <section class="ui-panel card"><span class="muted small">{t('Memory')}</span><p class="big">{stats ? formatBytes(stats.memoryBytes) : '–'}</p><span class="muted small">{c.memoryMiB ? t('limit: {what}', { what: formatBytes(c.memoryMiB * 1024 * 1024) }) : t('no limit')}</span></section>
          <section class="ui-panel card"><span class="muted small">{t('Network since it started')}</span><p class="big">{stats ? `↓ ${formatBytes(stats.rxBytes)}` : '–'}</p><span class="muted small">{stats ? `↑ ${formatBytes(stats.txBytes)}` : ''}</span></section>
          <section class="ui-panel card"><span class="muted small">{t('Processes')}</span><p class="big">{stats?.pids ?? '–'}</p></section>
        </div>
      {/if}
      <div class="grid">
        <section class="ui-panel card">
          <h3>{t('General')}</h3>
          <dl>
            <dt>{t('Started')}</dt><dd>{c.started ? since(c.started) : t('never')}</dd>
            {#if c.state !== 'running' && c.finished}<dt>{t('Stopped')}</dt><dd>{since(c.finished)} ({t('code {code}', { code: c.exitCode ?? 0 })})</dd>{/if}
            <dt>{t('Created')}</dt><dd>{c.created ? since(c.created) : '–'}</dd>
            <dt>{t('Command')}</dt><dd class="mono small wrap">{joinCommand(c.command)}</dd>
            {#if c.user}<dt>{t('User')}</dt><dd class="mono">{c.user}</dd>{/if}
            <dt>ID</dt><dd class="mono small wrap">{c.id}</dd>
          </dl>
          {#if c.privileged}<p class="problem">{t('Privileged: it can do anything root on this host can.')}</p>{/if}
        </section>
        <section class="ui-panel card">
          <h3>{t('Network')}</h3>
          <dl>
            {#each c.networks as n (n.name)}<dt>{n.name}</dt><dd class="mono">{n.address || '–'}</dd>{/each}
            <dt>{t('Ports')}</dt><dd class="mono">{#if c.hostNetwork}{t('the host’s own')}{:else}{#each c.ports as p, i (i)}<div>{portText(p)}</div>{:else}–{/each}{/if}</dd>
          </dl>
        </section>
      </div>
      <section class="ui-panel card">
        <h3>{t('Storage')}</h3>
        <table class="t">
          <thead><tr><th>{t('In the container')}</th><th>{t('Kind')}</th><th>{t('From')}</th><th></th></tr></thead>
          <tbody>
            {#each c.mounts as m (m.target)}<tr><td class="mono">{m.target}</td><td>{m.type === 'volume' ? t('Volume') : m.type === 'bind' ? t('Host folder') : m.type}</td><td class="mono small wrap">{m.source}</td><td>{m.readOnly ? t('read-only') : ''}</td></tr>
            {:else}<tr><td colspan="4" class="muted">{t('None: everything it writes is gone when it is removed.')}</td></tr>{/each}
          </tbody>
        </table>
      </section>
      <section class="ui-panel card">
        <h3>{t('Environment variables')}</h3>
        {#if !admin}<p class="hint">{t('The values are shown to admins only: they often hold passwords.')}</p>{/if}
        <pre class="code">{c.env.join('\n') || t('none')}</pre>
        {#if Object.keys(c.labels).length}
          <details><summary>{t('Labels ({n})', { n: Object.keys(c.labels).length })}</summary><pre class="code">{Object.entries(c.labels).sort().map(([k, v]) => `${k}=${v}`).join('\n')}</pre></details>
        {/if}
      </section>
    {:else if shown === 'logs'}
      <div class="bar log-bar">
        <div class="right">
          <select class="ui-input" bind:value={tail} aria-label={t('How much')}>{#each [100, 500, 2000, 10000] as n (n)}<option value={n}>{t('last {n} lines', { n })}</option>{/each}</select>
          <label class="ui-switch"><input type="checkbox" bind:checked={follow} /> {t('Follow')}</label>
          <label class="ui-switch"><input type="checkbox" bind:checked={stamps} /> {t('Times')}</label>
        </div>
        <button class="ui-btn sm" onclick={saveLog} disabled={!log}><Download size={13} /> {t('Save as a file')}</button>
      </div>
      {#if logError}<div class="ui-error-box">{logError}</div>{/if}
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <pre class="code log" bind:this={box} tabindex="0" aria-label={t('Log')}>{log || (logError ? '' : t('Nothing written yet.'))}</pre>
    {:else if shown === 'shell'}
      {#if c.state === 'running' && !info?.readOnly}<ContainerShell path={containers.shellPath({ engine, id })} />
      {:else}<section class="ui-panel card"><p class="muted">{t('The container has to run for a shell.')}</p></section>{/if}
    {:else if shown === 'settings' && form}
      <section class="ui-panel card narrow">
        <form class="deck-form" onsubmit={(e) => (e.preventDefault(), save())}>
          <label class="ui-field"><span class="label">{t('Restart')}</span>
            <select class="ui-input" bind:value={form.restart} disabled={!writable}>
              <option value="unless-stopped">{t('Always, unless I stop it')}</option>
              <option value="always">{t('Always')}</option>
              <option value="on-failure">{t('Only after a failure')}</option>
              <option value="no">{t('Never')}</option>
            </select>
          </label>
          <div class="row">
            <label class="ui-field"><span class="label">{t('Memory limit (MiB)')}</span><input class="ui-input" type="number" min="6" bind:value={form.memoryMiB} placeholder={t('no limit')} disabled={!writable} /></label>
            <label class="ui-field"><span class="label">{t('CPU limit')}</span><input class="ui-input" type="number" min="0.01" step="any" bind:value={form.cpus} placeholder={t('no limit')} disabled={!writable} /></label>
          </div>
          <p class="hint">{t('These apply at once, without a restart. Image, ports, storage and variables are fixed when a container is made: use “New one like this” to change them.')}</p>
          {#if problem}<p class="problem">{problem}</p>{/if}
          <div><button class="ui-btn primary" disabled={!writable || busy || !!problem} title={problem}>{t('Save')}</button></div>
        </form>
      </section>
    {/if}
  {/if}
</div>

{#if like && c}<ContainerForm {server} engines={like.engines} all={like.all} like={c} onclose={() => (like = null)} oncreated={() => router.navigate(containersHref(server))} />{/if}

<style>
  .back {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    margin-bottom: 10px;
    color: var(--text-2);
    font-size: 13px;
  }
  .note {
    margin: 0 0 14px;
    padding: 10px 12px;
    border: 1px solid color-mix(in srgb, var(--warn) 45%, transparent);
    background: color-mix(in srgb, var(--warn) 8%, var(--surface));
  }
  .grid.stats {
    grid-template-columns: repeat(auto-fit, minmax(160px, 1fr));
  }
  .grid .card {
    margin-bottom: 0;
  }
  .wrap {
    overflow-wrap: anywhere;
  }
  .narrow {
    max-width: 560px;
  }
  .log-bar {
    align-items: center;
  }
  .log-bar select {
    width: auto;
  }
  .log {
    height: 60vh;
    overflow: auto;
    background: var(--bg-elev);
  }
  summary {
    cursor: pointer;
    color: var(--text-2);
    font-size: 13px;
  }
</style>
