<script lang="ts">
  // The operating system of one server, in sections (ADR-0087).
  import { session } from '../session.svelte'
  import '../deck.css'
  import ArrowLeft from '@lucide/svelte/icons/arrow-left'
  import type { Component } from 'svelte'
  import { errorText } from '../api'
  import PermissionsPanel from '../components/PermissionsPanel.svelte'
  import AddOverSSH from '../components/server/AddOverSSH.svelte'
  import ContainerPage from './ContainerPage.svelte'
  import ContainersPage from './ContainersPage.svelte'
  import ContainerShell from '../components/ContainerShell.svelte'
  import Cron from '../components/server/Cron.svelte'
  import Databases from '../components/server/Databases.svelte'
  import Files from '../components/server/Files.svelte'
  import Firewall from '../components/server/Firewall.svelte'
  import Logs from '../components/server/Logs.svelte'
  import NetServices from '../components/server/NetServices.svelte'
  import Network from '../components/server/Network.svelte'
  import Packages from '../components/server/Packages.svelte'
  import Processes from '../components/server/Processes.svelte'
  import Projects from '../components/server/Projects.svelte'
  import RunBox from '../components/server/RunBox.svelte'
  import Security from '../components/server/Security.svelte'
  import Services from '../components/server/Services.svelte'
  import Shares from '../components/server/Shares.svelte'
  import Software from '../components/server/Software.svelte'
  import Storage from '../components/server/Storage.svelte'
  import SystemPanel from '../components/server/System.svelte'
  import Users from '../components/server/Users.svelte'
  import { t } from '../i18n.svelte'
  import { machineHref, router } from '../router.svelte'
  import { servers, Srv, type ServerRow, type System } from '../servers.svelte'

  let { id, tab }: { id: string; tab: string } = $props()
  // svelte-ignore state_referenced_locally
  const s = new Srv(id)
  let row = $state<ServerRow | null>(null)
  let error = $state('')
  let signIn = $state(false)
  let at = $derived(tab.split('/')[0])
  let rest = $derived(tab.slice(at.length + 1))
  const GROUPS: { label: string; items: [string, string][] }[] = [
    { label: t('System'), items: [['', t('Overview')], ['services', t('Services')], ['processes', t('Processes')], ['logs', t('Logs')], ['packages', t('Packages')], ['users', t('Users')], ['cron', t('Schedules')], ['files', t('Files')], ['shell', t('Shell')]] },
    { label: t('Disks and network'), items: [['storage', t('Disks')], ['network', t('Network')], ['firewall', t('Firewall')], ['security', t('Security')]] },
    { label: t('Applications'), items: [['containers', t('Containers')], ['projects', t('Compose projects')], ['software', t('Software and websites')], ['databases', t('Databases')], ['shares', t('Shared folders')], ['vpn', 'VPN'], ['dns', 'DNS'], ['mail', t('Mail')], ['directory', t('Directories')]] },
  ]
  // Windows answers these; the rest is Linux only.
  const WINDOWS = ['', 'services', 'processes', 'logs', 'packages', 'shell']
  // What a right on this server alone covers.
  const LIMITED = $derived(session.operatesServer(id) ? ['', 'services', 'processes', 'logs', 'packages'] : ['', 'services', 'packages'])
  let groups = $derived(!session.can('admin') ? [{ label: GROUPS[0].label, items: GROUPS[0].items.filter(([x]) => LIMITED.includes(x)) }] : s.windows ? [{ label: GROUPS[0].label, items: GROUPS[0].items.filter(([x]) => WINDOWS.includes(x)) }] : GROUPS)
  let known = $derived(groups.some((g) => g.items.some(([x]) => x === at)))
  const PLAIN: Record<string, Component<{ s: Srv }>> = { processes: Processes, users: Users, cron: Cron, storage: Storage, network: Network, firewall: Firewall, shares: Shares, projects: Projects }
  let Plain = $derived(PLAIN[at])

  async function load() {
    try {
      const l = await servers.list()
      if (l.off) return void (error = t('Managing operating systems is turned off on this host.'))
      row = l.servers.find((x) => x.id === id) ?? null
      if (!row) return void (error = t('There is no such server.'))
      s.name = row.name
      if (!row.way || (row.kind === 'machine' && row.state !== 'running' && row.way === 'agent')) return void (error = row.way ? t('The machine is not running.') : t('Running programs through the guest agent is turned off on this host. Sign in over SSH instead.'))
      s.system = await s.get<System>('/system')
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    void s.loadTrial()
  })

  // A change that waits to be confirmed: counted down here, undone by the server itself.
  let left = $state(0)
  let moved = $state('')
  $effect(() => {
    if (!s.trial?.pending) return
    const end = Date.now() + (s.trial.seconds ?? 0) * 1000
    left = s.trial.seconds ?? 0
    const id = setInterval(() => {
      left = Math.max(0, Math.round((end - Date.now()) / 1000))
      if (!left) {
        clearInterval(id)
        s.trial = null
        setTimeout(() => void s.loadTrial(), 4000)
      }
    }, 1000)
    return () => clearInterval(id)
  })
  let ending = $state(false)
  async function end(keep: boolean) {
    ending = true
    if (await s.change(() => s.post('/trial', { keep, address: keep ? moved.trim() : '' }), keep ? t('Kept') : t('Undone'))) {
      s.trial = null
      moved = ''
      void load()
    }
    ending = false
  }
</script>

<svelte:head><title>{row?.name ?? t('Server')} · VirtoMir</title></svelte:head>

<div class="deck">
  <a class="back small" href={router.scoped('/servers')} onclick={router.link}><ArrowLeft size={14} /> {t('Operating systems')}</a>
  <header class="page-head"><div><h1>{row?.name ?? '…'}</h1>
    <p class="lead">{s.system?.os ?? ''} {#if row}<span class="tag">{row.way === 'ssh' ? row.address ? `SSH ${row.user}@${row.address}` : 'SSH' : row.way === 'agent' ? t('guest agent') : t('this host')}</span>{/if}</p></div>
    <div class="right">{#if row?.kind === 'machine'}<a class="ui-btn sm" href={machineHref(row.id.slice(3))} onclick={router.link}>{t('Its machine page')}</a>{/if}</div></header>

  {#if s.trial?.pending && session.can('admin')}
    <div class="ui-panel card trial" role="alert">
      <p><strong>{t('Does the server still answer as you want?')}</strong> {s.trial.what} · {t('undone by itself in {n} s', { n: left })}</p>
      {#if row?.way === 'ssh'}<label class="small">{t('If its address changed, the new one:')} <input class="ui-input mono" bind:value={moved} placeholder={row.address} /></label>{/if}
      <div class="right"><button class="ui-btn primary" disabled={ending} onclick={() => end(true)}>{t('Keep it')}</button><button class="ui-btn" disabled={ending} onclick={() => end(false)}>{t('Undo now')}</button></div>
    </div>
  {/if}
  {#if error}
    <div class="ui-error-box">{error} <button class="ui-btn sm ghost" onclick={load}>{t('Try again')}</button>
      {#if row?.kind === 'machine' && row.way !== 'ssh' && session.can('admin')}<button class="ui-btn sm" onclick={() => (signIn = true)}>{t('Sign in over SSH')}</button>{/if}</div>
  {:else if !s.system}<p class="muted">{t('Loading…')}</p>
  {:else}
    <div class="split">
      <nav class="side" aria-label={t('Sections')}>
        {#each groups as g (g.label)}<p class="small muted">{g.label}</p>{#each g.items as [x, label] (x)}<a class:on={at === x} aria-current={at === x ? 'page' : undefined} href={s.href(x)} onclick={router.link}>{label}</a>{/each}{/each}
      </nav>
      <select class="ui-input jump" value={at} onchange={(e) => router.navigate(s.href(e.currentTarget.value))} aria-label={t('Sections')}>{#each groups as g (g.label)}<optgroup label={g.label}>{#each g.items as [x, label] (x)}<option value={x}>{label}</option>{/each}</optgroup>{/each}</select>
      <div class="main">
        {#if !known}<p class="muted">{t('This is not available on this server.')}</p>
        {:else if at === ''}<SystemPanel {s} reload={load} />{#if session.can('admin') && row && row.kind !== 'host'}<PermissionsPanel object={{ kind: 'server', id: row.id, name: row.name }} />{/if}
        {:else if at === 'services'}<Services {s} open={rest} />
        {:else if at === 'logs'}<Logs {s} unit={rest} />
        {:else if at === 'packages'}<Packages {s} reload={load} />
        {:else if at === 'files'}<Files {s} path={rest ? '/' + rest : ''} />
        {:else if at === 'security'}<Security {s} view={rest} />
        {:else if at === 'software'}<Software {s} view={rest} />
        {:else if at === 'databases'}<Databases {s} engine={rest} />
        {:else if at === 'containers'}
          {@const p = rest.split('/')}
          {#if ['docker', 'podman', 'containerd'].includes(p[0]) && p[1]}{#key p[0] + p[1]}<ContainerPage engine={p[0]} id={p[1]} tab={p[2] ?? ''} server={id} />{/key}{:else}<ContainersPage tab={rest} server={id} />{/if}
        {:else if at === 'shell'}
          {#if row?.way === 'agent'}
            <div class="ui-panel card"><p>{t('The guest agent runs commands, but has no terminal. For a real shell, sign in over SSH once.')}</p><button class="ui-btn sm primary" onclick={() => (signIn = true)}>{t('Sign in over SSH')}</button></div>
            <RunBox {s} />
          {:else}<ContainerShell path={s.path('/shell')} />{/if}
        {:else if Plain}<Plain {s} />
        {:else}{#key at}<NetServices {s} what={at} view={rest} />{/key}{/if}
      </div>
    </div>
  {/if}
</div>
{#if signIn && row}<AddOverSSH vm={row.id.slice(3)} name={row.name} address={(s.system?.addresses ?? [])[0]?.split('/')[0] ?? ''} onclose={() => (signIn = false)} onadded={() => ((signIn = false), void load())} />{/if}

<style>
  .back { display: inline-flex; gap: 6px; align-items: center; margin-bottom: 8px; }
  .split { display: grid; grid-template-columns: 170px minmax(0, 1fr); gap: 20px; }
  .side { display: flex; flex-direction: column; position: sticky; top: 12px; align-self: start; }
  .side p { margin: 12px 0 4px; }
  .side a { padding: 5px 8px; color: var(--text); text-decoration: none; border-left: 2px solid transparent; }
  .side a:hover { background: var(--accent-soft); }
  .side a.on { border-color: var(--accent); font-weight: 600; background: var(--accent-soft); }
  .jump { display: none; }
  .trial { border-color: var(--warn); }
  @media (max-width: 900px) {
    .split { grid-template-columns: minmax(0, 1fr); gap: 12px; }
    .side { display: none; }
    .jump { display: block; }
  }
</style>
