<script lang="ts">
  // Machines from another platform, a desktop hypervisor's folder or a public cloud: where they are, which ones, and what their networks become here (ADR-0085).
  import '../deck.css'
  import ArrowLeft from '@lucide/svelte/icons/arrow-left'
  import CloudAccounts from '../components/CloudAccounts.svelte'
  import { api, errorText, type Pool } from '../api'
  import { ent } from '../enterprise'
  import { addFingerprint, diskBytes, guessNetwork, IMPORT_NAMES, importName, imports, importWay, networksOf, type CloudKind, type ImportableMachine, type ImportConnection, type ImportKind, type ImportRequest } from '../imports'
  import { formatBytes } from '../format'
  import { hvName, hypervisors, type Hypervisor } from '../hypervisors'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { live } from '../live.svelte'
  import { activePools } from '../media'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  let { kind }: { kind: ImportKind } = $props()
  let admin = $derived(session.can('admin'))
  const way = $derived(importWay(kind))
  // What people see of a source of each kind.
  const ADDRESS: Partial<Record<ImportKind, string>> = {
    proxmox: 'root@pve-01.example.com', hyperv: 'Administrator@hyperv-01.example.com', libvirt: 'root@kvm-01.example.com',
    xen: 'xcp-01.example.com', ovirt: 'engine.example.com', nutanix: 'prism.example.com:9440', openstack: 'https://cloud.example.com:5000/v3',
    vmx: '/srv/vmware', virtualbox: '/srv/VirtualBox VMs', parallels: '/srv/parallels', utm: '/srv/utm', vma: '/var/lib/vz/dump', xva: '/srv/xva', 'hyperv-export': '/srv/hyperv',
  }
  const PACK: Partial<Record<ImportKind, string>> = { vmx: '.vmwarevm', parallels: '.pvm', utm: '.utm' }

  // ---- 1: the source --------------------------------------------------------------------
  let address = $state('')
  // svelte-ignore state_referenced_locally
  let username = $state(({ xen: 'root', ovirt: 'admin@internal', nutanix: 'admin' } as Partial<Record<ImportKind, string>>)[kind] ?? '')
  let password = $state('')
  let region = $state('')
  let account = $state('')
  let fingerprint = $state('')
  let trusted = $state('')
  let reading = $state(false)
  let error = $state('')
  let conn = $derived<ImportConnection>(
    way === 'cloud' || way === 'hypervisor' ? { kind, address: '', account }
    : {
        kind,
        address: address.trim(),
        ...(way === 'signin' ? { username: username.trim(), password, fingerprint: trusted } : {}),
        ...(kind === 'openstack' && region.trim() ? { region: region.trim() } : {}),
      },
  )
  let problem = $derived(
    way === 'hypervisor' ? (account ? '' : t('Choose a hypervisor.'))
    : way === 'cloud' ? (account ? '' : t('Choose an account, or add one.'))
    : !address.trim() ? t('Fill in the address.')
    : way === 'signin' && (!username.trim() || !password) ? t('Fill in the user and the password.') : '',
  )
  let found = $state<ImportableMachine[] | null>(null)
  // What was read belongs to the source it was read from.
  let readFrom = $state<ImportConnection | null>(null)

  async function read(trust = '') {
    if (problem || reading) return
    if (trust) trusted = addFingerprint(trusted, trust)
    reading = true
    error = ''
    fingerprint = ''
    try {
      const c = { ...conn }
      const r = await imports.inventory(c)
      if (r.fingerprint) {
        fingerprint = r.fingerprint
        return
      }
      found = r.machines
      readFrom = c
      chosen = {}
      names = {}
      systems = {}
    } catch (e) {
      error = errorText(e)
    } finally {
      reading = false
    }
  }
  // ---- A folder sent from this computer ---------------------------------------------------
  let sent = $state<number | null>(null)
  let abort: AbortController | null = null
  async function upload(file: File | undefined) {
    if (!file || sent !== null) return
    error = ''
    sent = 0
    abort = new AbortController()
    try {
      address = await imports.upload(file, pool, (f) => (sent = f), abort.signal)
      sent = null
      await read()
    } catch (e) {
      error = errorText(e)
    } finally {
      sent = null
      abort = null
    }
  }

  function another() {
    found = null
    readFrom = null
  }

  let others = $state<Hypervisor[]>([])
  $effect(() => {
    if (way !== 'hypervisor') return
    hypervisors.list()
      .then((all) => {
        others = all.filter((h) => h.kind === kind && h.state === 'running')
        account = others[0]?.id ?? ''
      })
      .catch((e) => (error = errorText(e)))
  })

  // ---- 2: which machines, and what they become ------------------------------------------
  let chosen = $state<Record<string, boolean>>({})
  let names = $state<Record<string, string>>({})
  let systems = $state<Record<string, ImportRequest['os'] | ''>>({})
  let networks = $state<Record<string, string>>({})
  let pools = $state<Pool[]>([])
  let pool = $state('')
  let places = $state<string[]>([])
  $effect(() => {
    activePools()
      .then((p) => {
        pools = p.filter((x) => x.type === 'dir' || x.type === 'netfs')
        pool = (pools.find((x) => x.name === 'default') ?? pools[0])?.name ?? ''
      })
      .catch((e) => (error = errorText(e)))
    Promise.all([api.networks(), ent.interfaces().catch(() => [])])
      .then(([n, i]) => (places = [...n.filter((x) => x.active).map((x) => `network:${x.name}`), ...i.filter((x) => x.kind === 'bridge' && !x.name.startsWith('virbr')).map((x) => `bridge:${x.name}`)]))
      .catch((e) => (error = errorText(e)))
  })
  let picked = $derived((found ?? []).filter((m) => chosen[m.id] && !m.blocked))
  let used = $derived(networksOf(picked))
  let here = $derived((live.snapshot?.domains ?? []).map((d) => d.name))
  // Every name is free here and used once.
  let nameOf = $derived.by(() => {
    const out: Record<string, string> = {}
    const taken = [...here]
    for (const m of picked) taken.push((out[m.id] = names[m.id]?.trim() || importName(m.name, taken)))
    return out
  })
  const systemOf = (m: ImportableMachine) => systems[m.id] || m.os
  const placeOf = (n: string) => networks[n] ?? guessNetwork(n, places)
  const placeName = (p: string) => (p.startsWith('bridge:') ? t('Bridge {name}', { name: p.slice(7) }) : p.slice(8))
  let free = $derived(pools.find((p) => p.name === pool)?.availableBytes ?? 0)
  let need = $derived(picked.reduce((n, m) => n + diskBytes(m), 0))
  let stop = $derived.by(() => {
    if (!picked.length) return t('Tick the machines to bring over.')
    if (!pool) return t('No started directory or NFS pool to import into. Create or start one under Storage first.')
    const all = picked.map((m) => nameOf[m.id])
    const odd = all.find((n) => !/^[A-Za-z0-9][A-Za-z0-9._+-]*$/.test(n))
    if (odd !== undefined) return t('The name {name} has characters VirtoMir does not take.', { name: odd })
    const twice = all.find((n, i) => all.indexOf(n) !== i || here.includes(n))
    if (twice) return t('A machine named {name} exists already.', { name: twice })
    const unknown = picked.find((m) => !systemOf(m))
    if (unknown) return t('Say which system runs in {name}.', { name: unknown.name })
    return ''
  })

  let sending = $state(false)
  async function start() {
    if (stop || !readFrom || sending) return
    sending = true
    try {
      for (const m of picked) {
        const name = nameOf[m.id]
        const job = await imports.start({ ...readFrom, machine: m.id, name, pool, os: systemOf(m) as ImportRequest['os'], networks: Object.fromEntries(networksOf([m]).map((n) => [n, placeOf(n)])) })
        const only = picked.length === 1
        track(job, { success: t('{name} imported. Check its settings, then start it.', { name }), onSuccess: (j) => only && j.result && router.route.name === 'platform-import' && router.navigate(machineHref(j.result)) })
        chosen[m.id] = false
      }
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not imported'), detail: errorText(e) })
    } finally {
      sending = false
    }
  }
</script>

<svelte:head><title>{t('Import · VirtoMir')}</title></svelte:head>

<div class="deck">
  <a class="back" href={router.scoped('/machines/import')} onclick={router.link}><ArrowLeft size={14} /> {t('Import a machine')}</a>
  <header class="page-head">
    <div>
      <h1>{t('From {platform}', { platform: IMPORT_NAMES[kind] })}</h1>
      <p class="lead"><span class="tag">{t('experimental')}</span> {t('Copies machines that are switched off. The originals are only read, and the copies stay off until you start them.')}</p>
    </div>
  </header>
  {#if !admin}<div class="ui-error-box">{session.why('admin')}</div>{/if}

  {#if !found}
    <section class="ui-panel card">
      <h3>{t('Where they are')}</h3>
      <form class="deck-form source" onsubmit={(e) => (e.preventDefault(), void read())}>
        {#if way === 'cloud'}
          <CloudAccounts kind={kind as CloudKind} bind:account />
        {:else if way === 'hypervisor'}
          <label class="ui-field"><span class="label">{t('Hypervisor')}</span>
            <select class="ui-input" bind:value={account} disabled={!others.length}>{#each others as h (h.id)}<option value={h.id}>{hvName(h)}</option>{/each}</select>
            <span class="hint">{others.length ? t('Those that are connected here.') : t('None is connected yet.')} <a href={router.scoped('/hypervisors#hypervisors')} onclick={router.link}>{t('Servers and platforms')}</a></span></label>
        {:else if way === 'files'}
          <label class="ui-field"><span class="label">{t('Folder on this host')}</span><input class="ui-input mono" bind:value={address} placeholder={ADDRESS[kind]} autocapitalize="off" spellcheck="false" />
            <span class="hint">{kind === 'vma' ? t('The folder with the vzdump files; mount the share or copy them there. Every backup is one line in the list.')
              : kind === 'xva' ? t('The folder with the .xva files that XenCenter, Xen Orchestra or xe vm-export wrote.')
              : t('The folder Export… in Hyper-V Manager wrote, with Virtual Machines and Virtual Hard Disks in it, or the one above it.')}</span></label>
        {:else if way === 'folder'}
          <label class="ui-field"><span class="label">{t('Send it from this computer')}</span>
            <input class="ui-input" type="file" accept=".zip,.tar,.tgz,.gz,.zst" disabled={!admin || !pool || sent !== null || reading} onchange={(e) => void upload(e.currentTarget.files?.[0])} />
            <span class="hint">{PACK[kind] ? t('Shut the machine down, then pack its folder ({ext} on a Mac: right-click, Compress) as a zip or tar.', { ext: PACK[kind] ?? '' }) : t('Shut the machine down, then pack its folder as a zip or tar.')} {t('It goes to pool {pool}, and is deleted once it is imported, or after a day.', { pool: pool || '–' })}</span></label>
          {#if sent !== null}
            <div class="sending"><progress value={sent} max="1"></progress><span class="hint">{sent < 1 ? t('Uploading… {pct} %', { pct: Math.round(sent * 100) }) : t('Unpacking…')}</span>{#if sent < 1}<button type="button" class="ui-btn sm ghost" onclick={() => abort?.abort()}>{t('Cancel')}</button>{/if}</div>
          {/if}
          <label class="ui-field"><span class="label">{t('Or a folder on this host')}</span><input class="ui-input mono" bind:value={address} placeholder={ADDRESS[kind]} autocapitalize="off" spellcheck="false" />
            <span class="hint">{t('Copy the machines’ folders there first, or mount the share they are on. Split disks and snapshots are fine.')}</span></label>
        {:else if way === 'signin'}
          <label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input mono" bind:value={address} oninput={() => ((trusted = ''), (fingerprint = ''))} placeholder={ADDRESS[kind]} autocapitalize="off" spellcheck="false" />
            <span class="hint">{kind === 'xen' ? t('The host itself, or the master of its pool; not Xen Orchestra.')
              : kind === 'ovirt' ? t('The engine, not one of its hosts.')
              : kind === 'nutanix' ? t('Prism Central, or Prism Element of the cluster.')
              : t('The Identity address (auth_url), as in the openrc file Horizon offers under API Access.')}</span></label>
          <div class="row">
            <label class="ui-field"><span class="label">{kind === 'openstack' ? t('Application credential ID') : t('User')}</span><input class="ui-input" bind:value={username} autocapitalize="off" spellcheck="false" autocomplete="off" />{#if kind === 'openstack'}<span class="hint">{t('Horizon makes one under Identity → Application Credentials.')}</span>{/if}</label>
            <label class="ui-field"><span class="label">{kind === 'openstack' ? t('Its secret') : t('Password')}</span><input class="ui-input" type="password" bind:value={password} autocomplete="off" /><span class="hint">{t('It is not kept.')}</span></label>
          </div>
          {#if kind === 'openstack'}<label class="ui-field"><span class="label">{t('Region')} <span class="opt">{t('(optional)')}</span></span><input class="ui-input mono" bind:value={region} autocapitalize="off" spellcheck="false" /><span class="hint">{t('Only when the cloud has several.')}</span></label>{/if}
        {:else}
          <label class="ui-field"><span class="label">{t('Address')}</span><input class="ui-input mono" bind:value={address} placeholder={ADDRESS[kind]} autocapitalize="off" spellcheck="false" />
            <span class="hint">{t('This host’s root signs in with its SSH key, so that key has to be in the other host’s authorized_keys, and the host has to be known (ssh-copy-id does both).')}
              {#if kind === 'hyperv'}{t('On Windows that is C:\\ProgramData\\ssh\\administrators_authorized_keys, and the OpenSSH Server feature has to run.')}{/if}
              {#if kind === 'libvirt'}{t('This is also the way for HPE VM Essentials: name the host its machines are on.')}{/if}</span></label>
        {/if}
        {#if fingerprint}
          <div class="trust">
            <p>{t('No authority this host trusts signed the certificate. Compare its SHA-256 fingerprint with the one the server’s own console shows:')}</p>
            <code>{fingerprint}</code>
            <button type="button" class="ui-btn" disabled={reading} onclick={() => read(fingerprint)}>{t('It is the same: connect')}</button>
          </div>
        {/if}
        {#if error}<div class="ui-error-box">{error}</div>{/if}
        <div><button class="ui-btn primary" disabled={!admin || !!problem || reading} title={problem}>{reading ? t('Reading…') : t('Show the machines')}</button></div>
      </form>
    </section>
  {:else}
    <section class="ui-panel card">
      <header class="card-head"><h3>{readFrom?.account || readFrom?.address}</h3><button class="ui-btn sm ghost" onclick={another}>{t('Another source')}</button></header>
      <table class="t">
        <thead><tr><th></th><th>{t('Machine')}</th><th>{t('CPUs')}</th><th>{t('Memory')}</th><th>{t('Disks')}</th><th>{t('Name here')}</th><th>{t('System')}</th></tr></thead>
        <tbody>
          {#each found as m (m.id)}
            <tr class:off={!!m.blocked}>
              <td><input type="checkbox" bind:checked={chosen[m.id]} disabled={!!m.blocked} aria-label={m.name} /></td>
              <td><strong>{m.name}</strong> {#if m.uefi}<span class="tag">UEFI</span>{/if}{#if m.blocked}<br /><span class="small problem">{m.blocked}</span>{:else if chosen[m.id]}{#each m.notes as n (n)}<br /><span class="small muted">{n}</span>{/each}{/if}</td>
              <td class="mono small">{m.vcpus}</td>
              <td class="mono small">{formatBytes(m.memoryMiB * 1024 * 1024)}</td>
              <td class="mono small">{m.disks.length ? `${m.disks.length} · ${diskBytes(m) ? formatBytes(diskBytes(m)) : '?'}` : '–'}</td>
              <td>{#if chosen[m.id] && !m.blocked}<input class="ui-input mono name" value={nameOf[m.id]} oninput={(e) => (names[m.id] = e.currentTarget.value)} aria-label={t('Name here')} spellcheck="false" />{/if}</td>
              <td>{#if chosen[m.id] && !m.blocked}<select class="ui-input" value={systemOf(m)} onchange={(e) => (systems[m.id] = e.currentTarget.value as ImportRequest['os'])} aria-label={t('System')}>{#if !m.os}<option value="" disabled>{t('choose')}</option>{/if}<option value="linux">Linux</option><option value="windows">Windows</option><option value="other">{t('Other')}</option></select>{/if}</td>
            </tr>
          {:else}<tr><td colspan="7" class="muted">{t('There are no machines here.')}</td></tr>{/each}
        </tbody>
      </table>
    </section>
    <section class="ui-panel card">
      <h3>{t('What they become')}</h3>
      <form class="deck-form source" onsubmit={(e) => (e.preventDefault(), void start())}>
        <label class="ui-field"><span class="label">{t('Disks go to')}</span>
          <select class="ui-input" bind:value={pool}>{#each pools as p (p.name)}<option value={p.name}>{p.name} · {t('{size} free', { size: formatBytes(p.availableBytes) })}</option>{/each}</select>
          {#if need > free && picked.length}<span class="hint">{t('Full, these disks take {need}. Empty space is not copied, but it has to be there when the machines fill it.', { need: formatBytes(need) })}</span>{/if}</label>
        {#each used as n (n)}
          <label class="ui-field"><span class="label">{t('Network {name} becomes', { name: n })}</span>
            <select class="ui-input" value={placeOf(n)} onchange={(e) => (networks[n] = e.currentTarget.value)}>{#each places as p (p)}<option value={p}>{placeName(p)}</option>{/each}<option value="none">{t('no adapter')}</option></select></label>
        {/each}
        {#if stop}<p class="hint">{stop}</p>{/if}
        <div><button class="ui-btn primary" disabled={!admin || !!stop || sending} title={stop}>{picked.length > 1 ? t('Import {n} machines', { n: picked.length }) : t('Import')}</button></div>
      </form>
    </section>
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
  .source {
    max-width: 640px;
  }
  .trust {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 8px;
    padding: 10px 12px;
    border: 1px solid var(--border-strong);
    font-size: 13px;
  }
  .trust p {
    margin: 0;
  }
  .trust code {
    overflow-wrap: anywhere;
  }
  .sending {
    display: flex;
    align-items: center;
    gap: 10px;
  }
  .sending progress {
    flex: 1;
    accent-color: var(--accent);
  }
  .opt {
    color: var(--text-3);
    font-weight: 400;
  }
  .off strong {
    color: var(--text-3);
  }
  .name {
    min-width: 150px;
  }
</style>
