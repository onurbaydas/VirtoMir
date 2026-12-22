<script lang="ts">
  // Machines that do not run on this host's QEMU (ADR-0084): Incus, Cloud Hypervisor,
  // Firecracker, crosvm and KubeVirt next to it, Xen and bhyve on hosts of their own.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import Play from '@lucide/svelte/icons/play'
  import Square from '@lucide/svelte/icons/square'
  import Trash from '@lucide/svelte/icons/trash'
  import { errorText } from '../api'
  import { experimental, firstAction, hvHref, hvKey, hvName, hypervisors, KIND_NAMES, REMOTE_KINDS, type HvMachine, type HvAction, type Hypervisor, type HypervisorKind } from '../hypervisors'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import HvState from '../components/HvState.svelte'
  import HypervisorForm from '../components/HypervisorForm.svelte'

  let { tab }: { tab: string } = $props()
  const TABS = [{ id: '', label: t('Machines') }, { id: 'hypervisors', label: t('Hypervisors') }]
  let shown = $derived(TABS.some((x) => x.id === tab) ? tab : '')
  let admin = $derived(session.can('admin'))
  let operator = $derived(session.can('operator'))

  let all = $state<HvMachine[]>([])
  let errors = $state<Record<string, string>>({})
  let hvs = $state<Hypervisor[] | null>(null)
  let error = $state('')
  let busy = $state<Record<string, boolean>>({})
  let creating = $state(false)
  let ready = $derived((hvs ?? []).filter((h) => h.state === 'running'))
  let groups = $derived((hvs ?? []).map((h) => ({ h, items: all.filter((m) => m.hypervisor === h.id), error: errors[h.id] })).filter((g) => g.items.length || g.error || g.h.state === 'running'))

  async function load() {
    try {
      const [l, m] = await Promise.all([hypervisors.list(), hypervisors.machines()])
      hvs = l
      all = m.items
      errors = m.errors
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

  // ---- settings: another host, or the cluster with KubeVirt -------------------------------
  let form = $state<{ what: 'remote' | 'kubeconfig'; kind: HypervisorKind; name: string; address: string; token: string; kubeconfig: string } | null>(null)
  let saving = $state(false)
  let formError = $state('')
  const openForm = (what: 'remote' | 'kubeconfig', kind: HypervisorKind = 'xen') => ((formError = ''), (form = { what, kind, name: '', address: '', token: '', kubeconfig: '' }))
  // The name follows the address: root@xen-01.example.com is xen-01.
  let remoteName = $derived(form?.name || (form?.kind === 'incus' ? form.address || 'incus' : (form?.address.split('@')[1] ?? '')).split(/[.:]/)[0].toLowerCase())
  let formProblem = $derived(
    !form ? ''
    : form.what === 'kubeconfig' ? (form.kubeconfig.trim() ? '' : t('Paste the kubeconfig.'))
    : form.kind === 'incus' && !form.token.trim() ? t('Paste the token.')
    : form.kind !== 'incus' && !/^[^@\s]+@[^@\s]+$/.test(form.address.trim()) ? t('The address looks like root@xen-01.example.com.')
    : !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(remoteName) ? t('The name takes small letters, digits and dashes.') : '',
  )
  async function submit() {
    if (!form || formProblem || saving) return
    saving = true
    formError = ''
    try {
      if (form.what === 'remote') await hypervisors.addRemote({ kind: form.kind, name: remoteName, address: form.address.trim(), ...(form.kind === 'incus' ? { token: form.token.trim() } : {}) })
      else await hypervisors.setKubeconfig(form.kubeconfig)
      form = null
      toasts.push({ kind: 'info', title: t('Connected') })
      await load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      saving = false
    }
  }
  async function forget(h: Hypervisor) {
    try {
      await hypervisors.removeRemote(h.id)
      await load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not removed'), detail: errorText(e) })
    }
  }
</script>

<svelte:head><title>{t('Other hypervisors')} · VirtoMir</title></svelte:head>

<div class="deck">
  <header class="page-head">
    <div>
      <h1>{t('Other hypervisors')}</h1>
      <p class="lead">{t('Machines outside this host’s QEMU/KVM. They have power, console and, with Incus, snapshots; backups, hardware changes and live migration stay with QEMU/KVM machines.')}</p>
    </div>
    {#if admin && ready.length}<button class="ui-btn primary" onclick={() => (creating = true)}><Plus size={15} /> {t('New machine')}</button>{/if}
  </header>
  <nav class="tabs" aria-label={t('Other hypervisors')}>
    {#each TABS as x (x.id)}
      <button class:on={shown === x.id} aria-current={shown === x.id ? 'page' : undefined} onclick={() => router.navigate(`${location.pathname}${x.id ? '#' + x.id : ''}`)}>{x.label}</button>
    {/each}
  </nav>
  {#if error}<div class="ui-error-box">{error}</div>{/if}

  {#if !hvs}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else if shown === ''}
    {#each groups as g (g.h.id)}
      <section class="ui-panel card">
        <header class="card-head"><h3>{hvName(g.h)} {#if experimental(g.h.kind)}<span class="tag">{t('experimental')}</span>{/if}</h3></header>
        {#if g.error}<div class="ui-error-box">{g.error}</div>{/if}
        {#if g.items.length}
          <table class="t">
            <thead><tr><th>{t('Name')}</th><th>{t('State')}</th><th>{t('CPUs')}</th><th>{t('Memory')}</th><th>{t('Address')}</th><th></th></tr></thead>
            <tbody>
              {#each g.items as m (m.id)}
                {@const first = firstAction(m.state)}
                <tr>
                  <td><a href={router.scoped(hvHref(m))} onclick={router.link}><strong>{m.name}</strong></a> {#if m.type === 'container'}<span class="tag">{t('container')}</span>{/if}{#if m.group && m.group !== 'default'}<span class="tag">{m.group}</span>{/if}{#if m.image}<br /><span class="small muted">{m.image}</span>{/if}</td>
                  <td><HvState state={m.state} /></td>
                  <td class="mono small">{m.vcpus || t('no limit')}</td>
                  <td class="mono small">{m.memoryMiB ? formatBytes(m.memoryMiB * 1024 * 1024) : t('no limit')}</td>
                  <td class="mono small">{#each m.addresses.slice(0, 2) as a (a)}<div>{a}</div>{:else}<span class="muted">–</span>{/each}</td>
                  <td class="right-cell">
                    {#if operator && first === 'shutdown'}<ConfirmButton label={t('Shut down')} icon={Square} disabled={busy[hvKey(m)]} confirm={t('Shut down {name}', { name: m.name })} run={() => act(m, 'shutdown')} />
                    {:else if operator && first}<button class="ui-btn sm" disabled={busy[hvKey(m)]} onclick={() => act(m, first)}><Play size={13} /> {busy[hvKey(m)] ? t('Working…') : first === 'resume' ? t('Resume') : t('Start')}</button>{/if}
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        {:else if !g.error}<p class="muted">{t('No machines yet.')}</p>{/if}
      </section>
    {:else}
      <section class="ui-panel card">
        <p>{t('None of them is on this host. The Hypervisors tab says what each one needs.')}</p>
        <button class="ui-btn" onclick={() => router.navigate(`${location.pathname}#hypervisors`)}>{t('Hypervisors')}</button>
      </section>
    {/each}
  {:else}
    <div class="bar">
      <p class="lead">{t('Those of this host are found by themselves. Xen and bhyve usually run on a host of their own, and Incus may.')}</p>
      {#if admin}<button class="ui-btn" onclick={() => openForm('remote')}><Plus size={14} /> {t('Add another host')}</button>{/if}
    </div>
    <section class="ui-panel card">
      <table class="t">
        <thead><tr><th>{t('Hypervisor')}</th><th>{t('State')}</th><th>{t('Version')}</th><th></th></tr></thead>
        <tbody>
          {#each hvs as h (h.id)}
            <tr>
              <td><strong>{hvName(h)}</strong> {#if experimental(h.kind)}<span class="tag">{t('experimental')}</span>{/if}{#if h.address}<br /><span class="mono small muted">{h.address}</span>{/if}{#if h.message}<br /><span class="small muted message">{h.message}</span>{/if}</td>
              <td><span class="pill {h.state === 'running' ? '' : h.state === 'stopped' ? 'drop' : 'off'}">{h.state === 'running' ? t('ready') : h.state === 'stopped' ? t('does not answer') : t('not set up')}</span></td>
              <td class="mono small">{h.version ?? ''}</td>
              <td class="right-cell">
                {#if admin && h.id.includes('@')}<ConfirmButton label={t('Remove')} icon={Trash} confirm={t('Forget this host; its machines stay')} run={() => forget(h)} />
                {:else if admin && h.kind === 'kubevirt'}<button class="ui-btn sm" onclick={() => openForm('kubeconfig')}>{t('Choose the cluster')}</button>
                {:else if admin && h.state === 'missing' && REMOTE_KINDS.includes(h.kind)}<button class="ui-btn sm" onclick={() => openForm('remote', h.kind)}>{t('Add a host')}</button>{/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </section>
  {/if}
</div>

{#if creating}<HypervisorForm from={ready} {all} onclose={() => (creating = false)} oncreated={() => void load()} />{/if}

<Dialog open={!!form} title={form?.what === 'kubeconfig' ? t('Cluster with KubeVirt') : t('Add another host')} width={520} onclose={() => (form = null)}>
  {#if form}
    <form id="hv-host" class="deck-form" onsubmit={(e) => (e.preventDefault(), submit())}>
      {#if form.what === 'kubeconfig'}
        <label class="ui-field"><span class="label">kubeconfig</span>
          <textarea class="ui-input mono" rows="10" bind:value={form.kubeconfig} spellcheck="false" placeholder="kubectl config view --raw --flatten --minify"></textarea>
          <span class="hint">{t('With a token or a client certificate inside. VirtoMir keeps it on this host, readable by root only.')}</span></label>
      {:else}
        <label class="ui-field"><span class="label">{t('Hypervisor')}</span><select class="ui-input" bind:value={form.kind}>{#each REMOTE_KINDS as k (k)}<option value={k}>{KIND_NAMES[k]}</option>{/each}</select></label>
        {#if form.kind === 'incus'}
          <label class="ui-field"><span class="label">{t('Token')}</span><textarea class="ui-input mono" rows="4" bind:value={form.token} spellcheck="false"></textarea>
            <span class="hint">{t('Run this on the other host and paste what it prints:')} <code>incus config trust add virtomir</code>. {t('It must listen on the network:')} <code>incus config set core.https_address :8443</code></span></label>
          <label class="ui-field"><span class="label">{t('Address')} <span class="muted">{t('(optional)')}</span></span><input class="ui-input mono" bind:value={form.address} placeholder="incus-01.example.com:8443" autocapitalize="off" spellcheck="false" />
            <span class="hint">{t('The token knows it. Fill it in only when this host reaches the other one at another address.')}</span></label>
        {:else}<label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input mono" bind:value={form.address} placeholder="root@xen-01.example.com" autocapitalize="off" spellcheck="false" />
          <span class="hint">{t('This host’s root signs in with its SSH key, so that key has to be in the other host’s authorized_keys, and the host has to be known (ssh-copy-id does both).')}</span></label>{/if}
        <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" value={remoteName} oninput={(e) => form && (form.name = e.currentTarget.value)} autocapitalize="off" spellcheck="false" /></label>
      {/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (form = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="hv-host" disabled={!!formProblem || saving} title={formProblem}>{saving ? t('Connecting…') : t('Connect')}</button>
  {/snippet}
</Dialog>

<style>
  .message {
    display: inline-block;
    max-width: 70ch;
  }
</style>
