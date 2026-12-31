<script lang="ts">
  // One machine of another hypervisor or platform: overview with charts, screen, console,
  // snapshots, backups, access and its own definition.
  import '../deck.css'
  import ArrowLeft from '@lucide/svelte/icons/arrow-left'
  import Play from '@lucide/svelte/icons/play'
  import Square from '@lucide/svelte/icons/square'
  import RotateCw from '@lucide/svelte/icons/rotate-cw'
  import Pause from '@lucide/svelte/icons/pause'
  import Zap from '@lucide/svelte/icons/zap'
  import Trash from '@lucide/svelte/icons/trash'
  import Camera from '@lucide/svelte/icons/camera'
  import Copy from '@lucide/svelte/icons/copy'
  import Download from '@lucide/svelte/icons/download'
  import ExternalLink from '@lucide/svelte/icons/external-link'
  import MoveRight from '@lucide/svelte/icons/move-right'
  import SlidersHorizontal from '@lucide/svelte/icons/sliders-horizontal'
  import { api, errorText, type HistoryRange, type Project } from '../api'
  import { experimental, hvLines, hvRef, hypervisors, isCloud, KIND_NAMES, PLATFORM_KINDS, price, type HvAction, type HvCan, type HvDetail, type HypervisorKind } from '../hypervisors'
  import { ago, formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { live } from '../live.svelte'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import CloudFirewall from '../components/CloudFirewall.svelte'
  import BackupsPanel from '../components/BackupsPanel.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import ContainerShell from '../components/ContainerShell.svelte'
  import HistoryChart from '../components/HistoryChart.svelte'
  import HvDialog, { type HvTask } from '../components/HvDialog.svelte'
  import HvState from '../components/HvState.svelte'
  import PermissionsPanel from '../components/PermissionsPanel.svelte'
  import RangeTabs, { type Range } from '../components/RangeTabs.svelte'
  import VncConsole from '../components/VncConsole.svelte'

  let { hypervisor, id, tab }: { hypervisor: string; id: string; tab: string } = $props()
  let ref = $derived({ hypervisor, id })
  let kind = $derived(hypervisor.split('@')[0] as HypervisorKind)
  let m = $state<HvDetail | null>(null)
  let key = $derived(hvRef(ref))
  let cloud = $derived(isCloud(kind))
  let platform = $derived(cloud || (PLATFORM_KINDS as string[]).includes(kind))
  let admin = $derived(session.can('admin'))
  // The role, a right on this one machine, or being its owner.
  let edit = $derived(session.canManage({ uuid: key, owner: m?.owner }))
  let operator = $derived(session.can('operator') || edit || session.may(key, 'can_operate'))
  let mayBackup = $derived(session.can('operator') || session.may(key, 'can_backup'))
  let mayDelete = $derived(session.canDelete({ uuid: key, owner: m?.owner }))
  const has = (c: HvCan) => !!m?.can.includes(c)
  const since = (at: string) => ago(Date.now() - Date.parse(at))

  let error = $state('')
  let busy = $state(false)
  // A container's console is a root shell without a sign-in.
  let mayConsole = $derived(admin || (operator && m?.type !== 'container'))
  let TABS = $derived([
    { id: '', label: t('Overview') },
    ...(operator && has('screen') ? [{ id: 'screen', label: t('Screen') }] : []),
    ...(mayConsole && (m?.console || !platform) ? [{ id: 'console', label: t('Console') }] : []),
    ...(m?.canSnapshot ? [{ id: 'snapshots', label: t('Snapshots') }] : []),
    ...(has('backup') ? [{ id: 'backups', label: t('Backups') }] : []),
    ...(admin ? [{ id: 'access', label: t('Access') }] : []),
    ...(admin ? [{ id: 'definition', label: t('Definition') }] : []),
  ])
  let shown = $derived(TABS.some((x) => x.id === tab) ? tab : '')

  async function load() {
    try {
      m = await hypervisors.get(ref)
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void ref
    void load()
    const timer = setInterval(() => !document.hidden && !busy && void load(), cloud ? 30_000 : 5000) // clouds count requests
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
  const act = async (a: HvAction) => void (await change(() => hypervisors.action(ref, a)))
  async function remove() {
    busy = true
    try {
      await hypervisors.remove(ref)
      toasts.push({ kind: 'info', title: t('{name} deleted', { name: m?.name }) })
      router.navigate(router.scoped('/hypervisors'))
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not deleted'), detail: errorText(e) })
    } finally {
      busy = false
    }
  }

  let task = $state<HvTask | null>(null)
  let range = $state<HistoryRange>('1h')
  let projects = $state<Project[]>([])
  $effect(() => {
    if (admin) api.projects().then((p) => (projects = p)).catch(() => (projects = []))
  })
  // The platform's own console page, for those whose screen cannot be shown here.
  async function openLink() {
    const w = window.open('', '_blank')
    try {
      const url = await hypervisors.link(ref)
      if (!/^https?:\/\//.test(url)) throw new Error(t('The platform gave no address for its console.'))
      if (w) {
        w.opener = null
        w.location.href = url
      }
    } catch (e) {
      w?.close()
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }

  let snapName = $state('')
  let nextSnap = $derived.by(() => {
    let n = (m?.snapshots.length ?? 0) + 1
    while (m?.snapshots.some((s) => s.name === `snap-${n}`)) n++
    return `snap-${n}`
  })
  async function take() {
    const name = snapName.trim() || nextSnap
    if (await change(() => hypervisors.snapshot(ref, name), t('Snapshot {name} taken', { name }))) snapName = ''
  }
</script>

<svelte:head><title>{m?.name ?? t('Machine')} · VirtoMir</title></svelte:head>

<div class="deck">
  <a class="back" href={router.scoped('/hypervisors')} onclick={router.link}><ArrowLeft size={14} /> {t('Servers and platforms')}</a>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if !m}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else}
    {@const can = m.actions}
    {@const name = m.name}
    <header class="page-head">
      <div>
        <h1>{m.name}</h1>
        <p class="lead"><HvState state={m.state} /> <span class="tag">{KIND_NAMES[kind] ?? kind}</span>{#if experimental(kind, m.type)}<span class="tag">{t('experimental')}</span>{/if} {m.image ?? ''}</p>
      </div>
      <div class="right">
        {#if operator}
          {#if can.includes('start')}<button class="ui-btn primary" disabled={busy} onclick={() => act('start')}><Play size={14} /> {busy ? t('Working…') : t('Start')}</button>{/if}
          {#if can.includes('resume')}<button class="ui-btn primary" disabled={busy} onclick={() => act('resume')}><Play size={14} /> {t('Resume')}</button>{/if}
          {#if can.includes('shutdown')}<ConfirmButton size="md" label={t('Shut down')} icon={Square} disabled={busy} confirm={t('Shut down {name}', { name })} run={() => act('shutdown')} />{/if}
          {#if can.includes('reboot')}<ConfirmButton size="md" label={t('Restart')} icon={RotateCw} disabled={busy} confirm={t('Restart {name}', { name })} run={() => act('reboot')} />{/if}
          {#if can.includes('pause')}<button class="ui-btn ghost" disabled={busy} onclick={() => act('pause')}><Pause size={14} /> {t('Pause')}</button>{/if}
          {#if can.includes('poweroff')}<ConfirmButton size="md" label={t('Force off')} icon={Zap} disabled={busy} confirm={t('End it without letting it save')} run={() => act('poweroff')} />{/if}
        {/if}
        {#if mayDelete && has('delete') && (m.state === 'stopped' || m.state === 'failed')}<ConfirmButton size="md" label={t('Delete')} icon={Trash} disabled={busy} confirm={m.fixedAddress ? t('Delete {name} and its disk; its address stays and costs', { name }) : t('Delete {name} and its disk', { name })} run={remove} />{/if}
      </div>
    </header>

    <nav class="tabs" aria-label={m.name}>
      {#each TABS as x (x.id)}
        <button class:on={shown === x.id} aria-current={shown === x.id ? 'page' : undefined} onclick={() => router.navigate(`${location.pathname}${x.id ? '#' + x.id : ''}`)}>{x.label}</button>
      {/each}
    </nav>

    {#if shown === ''}
      <div class="more">
        {#if operator && has('link')}<button class="ui-btn sm" onclick={openLink}><ExternalLink size={14} /> {t('Its console')}</button>{/if}
        {#if edit && has('change')}<button class="ui-btn sm" disabled={busy} onclick={() => (task = 'change')}><SlidersHorizontal size={14} /> {t('Change')}</button>{/if}
        {#if admin && has('clone')}<button class="ui-btn sm" disabled={busy} onclick={() => (task = 'clone')}><Copy size={14} /> {t('Clone')}</button>{/if}
        {#if admin && has('migrate') && m.nodes?.length}<button class="ui-btn sm" disabled={busy} onclick={() => (task = 'migrate')}><MoveRight size={14} /> {t('Move')}</button>{/if}
        {#if admin && has('import') && !live.snapshot?.managerOnly}<button class="ui-btn sm" disabled={busy} onclick={() => (task = 'import')}><Download size={14} /> {t('Copy here')}</button>{/if}
      </div>
      <div class="grid">
        <section class="ui-panel card">
          <h3>{t('General')}</h3>
          <dl>
            <dt>{t('CPUs')}</dt><dd>{m.vcpus || t('no limit')}</dd>
            <dt>{t('Memory')}</dt><dd>{m.memoryMiB ? formatBytes(m.memoryMiB * 1024 * 1024) : t('no limit')}</dd>
            {#if cloud}<dt>{t('Size')}</dt><dd>{m.size}</dd><dt>{t('Costs')}</dt><dd>{m.monthly ? t('{price} a month', { price: price(m.monthly, m.currency) }) : t('not known')}</dd>
            {:else}<dt>{t('Starts with the host')}</dt><dd>{m.autostart ? t('yes') : t('no')}</dd>{/if}
            {#if m.group}<dt>{kind === 'incus' ? t('Project') : platform ? t('Group') : t('Namespace')}</dt><dd>{m.group}</dd>{/if}
            {#if m.node}<dt>{cloud ? t('Region') : t('Host')}</dt><dd>{m.node}</dd>{/if}
            {#if m.owner}<dt>{t('Owner')}</dt><dd>{m.owner}</dd>{/if}
            {#if m.created}<dt>{t('Created')}</dt><dd>{since(m.created)}</dd>{/if}
          </dl>
          {#if admin && projects.length}
            <label class="ui-field"><span class="label">{t('VirtoMir project')}</span>
              <select class="ui-input" value={m.project ?? ''} disabled={busy} onchange={(e) => void change(() => hypervisors.setProject(ref, e.currentTarget.value), t('Project changed'))}>
                <option value="">{t('none')}</option>{#each projects as p (p.id)}<option value={p.id}>{p.name}</option>{/each}
              </select></label>
          {/if}
        </section>
        <section class="ui-panel card">
          <h3>{t('Network')}</h3>
          <dl>
            {#each m.nics as n, i (i)}<dt>{n.name || t('Adapter')}</dt><dd>{n.network}{#if n.mac}<br /><span class="mono small muted">{n.mac}</span>{/if}</dd>{/each}
            <dt>{t('Address')}</dt><dd class="mono">{#each m.addresses as a (a)}<div>{a}</div>{:else}–{/each}</dd>
          </dl>
          {#if admin && has('address')}
            {#if m.fixedAddress}<p class="hint">{t('The public address stays its own. It keeps costing when the machine is deleted: give it back first.')}</p>
              <ConfirmButton label={t('Give the address back')} disabled={busy} confirm={t('The machine gets another one')} run={async () => void (await change(() => hypervisors.fixAddress(ref, false)))} />
            {:else}<p class="hint">{t('The public address may change when the machine is stopped.')}</p>
              <ConfirmButton label={t('Keep an address')} disabled={busy} confirm={t('Connections break if the cloud gives it a new one')} run={async () => void (await change(() => hypervisors.fixAddress(ref, true), t('The machine has an address that stays')))} />{/if}
          {/if}
        </section>
      </div>
      <section class="ui-panel card">
        <h3>{t('Disks')}</h3>
        <table class="t">
          <thead><tr><th>{t('Disk')}</th><th>{t('From')}</th><th>{t('Size')}</th><th></th></tr></thead>
          <tbody>
            {#each m.disks as d, i (i)}<tr><td class="mono">{d.name}</td><td class="mono small wrap">{d.source}</td><td class="mono small">{d.sizeBytes ? formatBytes(d.sizeBytes) : '–'}</td><td>{d.readOnly ? t('read-only') : ''}</td></tr>
            {:else}<tr><td colspan="4" class="muted">{t('none')}</td></tr>{/each}
          </tbody>
        </table>
      </section>
      {#if m.firewall}<CloudFirewall firewall={m.firewall} admin={admin && has('firewall')} {busy} onallow={(r) => change(() => hypervisors.allow(ref, r), t('Rule added'))} onrevoke={(rule) => change(() => hypervisors.revoke(ref, rule))} />{/if}
      {#if m.usage}
        {@const memory = m.memoryMiB}
        <div class="bar"><h3>{t('Charts')}</h3><RangeTabs bind:value={() => range as Range, (v) => v !== 'live' && (range = v)} live={false} /></div>
        <div class="grid">
          <section class="ui-panel card"><HistoryChart title={t('CPU and memory')} {range} unit="percent" lines={[{ key: 'cpu', label: t('CPU'), color: '--accent' }, { key: 'mem', label: t('Memory'), color: '--ok' }]}
            read={async (r) => hvLines(await hypervisors.history(ref, r), ['cpu', 'mem'], (v, k) => (k === 'mem' ? Math.min(100, (100 * v) / (memory || 1)) : v))} /></section>
          <section class="ui-panel card"><HistoryChart title={t('Disk')} {range} unit="bps" lines={[{ key: 'rd', label: t('Read'), color: '--accent' }, { key: 'wr', label: t('Write'), color: '--ok' }]} read={async (r) => hvLines(await hypervisors.history(ref, r), ['rd', 'wr'])} /></section>
          <section class="ui-panel card"><HistoryChart title={t('Network')} {range} unit="bps" lines={[{ key: 'in', label: t('In'), color: '--accent' }, { key: 'out', label: t('Out'), color: '--ok' }]} read={async (r) => hvLines(await hypervisors.history(ref, r), ['in', 'out'])} /></section>
        </div>
      {/if}
    {:else if shown === 'screen'}
      {#if m.state === 'running' || m.state === 'paused'}<VncConsole uuid={key} name={m.name} path={hypervisors.screenPath(ref)} />
      {:else}<section class="ui-panel card"><p class="muted">{t('The machine has to run for its screen.')}</p></section>{/if}
    {:else if shown === 'backups'}
      <div inert={!mayBackup}><BackupsPanel uuid={key} name={m.name} active={m.state === 'running'} platform={ref} snapshots={m.canSnapshot} /></div>
    {:else if shown === 'access'}
      <PermissionsPanel object={{ kind: 'machine', id: key, name: m.name }} />
    {:else if shown === 'console'}
      {#if m.console}<ContainerShell path={hypervisors.consolePath(ref)} console />
      {:else}<section class="ui-panel card"><p class="muted">{m.state === 'running' ? t('This machine has no serial console.') : t('The machine has to run for its console.')}</p></section>{/if}
    {:else if shown === 'snapshots'}
      <section class="ui-panel card">
        {#if operator}
          <form class="take" onsubmit={(e) => (e.preventDefault(), void take())}>
            <input class="ui-input mono" bind:value={snapName} placeholder={nextSnap} pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?" title={t('The name takes small letters, digits and dashes.')} aria-label={t('Name of the snapshot')} />
            <button class="ui-btn" disabled={busy}><Camera size={14} /> {t('Take a snapshot')}</button>
          </form>
        {/if}
        <table class="t">
          <thead><tr><th>{t('Snapshot')}</th><th>{t('Created')}</th><th></th></tr></thead>
          <tbody>
            {#each m.snapshots as s (s.name)}
              <tr>
                <td class="mono">{s.name}</td><td class="small">{s.created ? since(s.created) : ''}</td>
                <td class="right-cell">
                  {#if operator}<ConfirmButton label={t('Go back to it')} icon={RotateCw} disabled={busy} confirm={t('Lose everything since then')} run={async () => void (await change(() => hypervisors.revert(ref, s.name), t('Back at {name}', { name: s.name })))} />{/if}
                  {#if admin}<ConfirmButton label={t('Delete')} icon={Trash} disabled={busy} confirm={t('Delete this snapshot')} run={async () => void (await change(() => hypervisors.removeSnapshot(ref, s.name)))} />{/if}
                </td>
              </tr>
            {:else}<tr><td colspan="3" class="muted">{t('No snapshots yet.')}</td></tr>{/each}
          </tbody>
        </table>
      </section>
    {:else if shown === 'definition'}
      <p class="hint">{t('As the hypervisor keeps it, for reading. Change it with the hypervisor’s own tools; this page follows.')}</p>
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <pre class="code definition" tabindex="0">{m.definition}</pre>
    {/if}
  {/if}
</div>

{#if m && task}<HvDialog {task} {m} onclose={() => (task = null)} onchange={() => void load()} />{/if}

<style>
  .back {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    margin-bottom: 10px;
    color: var(--text-2);
    font-size: 13px;
  }
  .grid .card {
    margin-bottom: 0;
  }
  .grid {
    margin-bottom: 14px;
  }
  .more {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
    margin-bottom: 14px;
  }
  .more:empty {
    display: none;
  }
  .wrap {
    overflow-wrap: anywhere;
  }
  .take {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    margin-bottom: 12px;
  }
  .take input {
    max-width: 240px;
  }
  .definition {
    max-height: 65vh;
    overflow: auto;
  }
</style>
