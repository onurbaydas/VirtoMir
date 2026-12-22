<script lang="ts">
  // One machine of another hypervisor: overview, console, snapshots and its own definition.
  import '../deck.css'
  import ArrowLeft from '@lucide/svelte/icons/arrow-left'
  import Play from '@lucide/svelte/icons/play'
  import Square from '@lucide/svelte/icons/square'
  import RotateCw from '@lucide/svelte/icons/rotate-cw'
  import Pause from '@lucide/svelte/icons/pause'
  import Zap from '@lucide/svelte/icons/zap'
  import Trash from '@lucide/svelte/icons/trash'
  import Camera from '@lucide/svelte/icons/camera'
  import { errorText } from '../api'
  import { experimental, hypervisors, KIND_NAMES, type HvAction, type HvDetail, type HypervisorKind } from '../hypervisors'
  import { ago, formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import ContainerShell from '../components/ContainerShell.svelte'
  import HvState from '../components/HvState.svelte'

  let { hypervisor, id, tab }: { hypervisor: string; id: string; tab: string } = $props()
  let ref = $derived({ hypervisor, id })
  let kind = $derived(hypervisor.split('@')[0] as HypervisorKind)
  let admin = $derived(session.can('admin'))
  let operator = $derived(session.can('operator'))
  const since = (at: string) => ago(Date.now() - Date.parse(at))

  let m = $state<HvDetail | null>(null)
  let error = $state('')
  let busy = $state(false)
  // A container's console is a root shell without a sign-in.
  let mayConsole = $derived(admin || (operator && m?.type !== 'container'))
  let TABS = $derived([
    { id: '', label: t('Overview') },
    ...(mayConsole ? [{ id: 'console', label: t('Console') }] : []),
    ...(m?.canSnapshot ? [{ id: 'snapshots', label: t('Snapshots') }] : []),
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
  <a class="back" href={router.scoped('/hypervisors')} onclick={router.link}><ArrowLeft size={14} /> {t('Other hypervisors')}</a>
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
        {#if admin && (m.state === 'stopped' || m.state === 'failed')}<ConfirmButton size="md" label={t('Delete')} icon={Trash} disabled={busy} confirm={t('Delete {name} and its disk', { name })} run={remove} />{/if}
      </div>
    </header>

    <nav class="tabs" aria-label={m.name}>
      {#each TABS as x (x.id)}
        <button class:on={shown === x.id} aria-current={shown === x.id ? 'page' : undefined} onclick={() => router.navigate(`${location.pathname}${x.id ? '#' + x.id : ''}`)}>{x.label}</button>
      {/each}
    </nav>

    {#if shown === ''}
      <div class="grid">
        <section class="ui-panel card">
          <h3>{t('General')}</h3>
          <dl>
            <dt>{t('CPUs')}</dt><dd>{m.vcpus || t('no limit')}</dd>
            <dt>{t('Memory')}</dt><dd>{m.memoryMiB ? formatBytes(m.memoryMiB * 1024 * 1024) : t('no limit')}</dd>
            <dt>{t('Starts with the host')}</dt><dd>{m.autostart ? t('yes') : t('no')}</dd>
            {#if m.group}<dt>{kind === 'incus' ? t('Project') : t('Namespace')}</dt><dd>{m.group}</dd>{/if}
            {#if m.created}<dt>{t('Created')}</dt><dd>{since(m.created)}</dd>{/if}
          </dl>
        </section>
        <section class="ui-panel card">
          <h3>{t('Network')}</h3>
          <dl>
            {#each m.nics as n, i (i)}<dt>{n.name || t('Adapter')}</dt><dd>{n.network}{#if n.mac}<br /><span class="mono small muted">{n.mac}</span>{/if}</dd>{/each}
            <dt>{t('Address')}</dt><dd class="mono">{#each m.addresses as a (a)}<div>{a}</div>{:else}–{/each}</dd>
          </dl>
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
