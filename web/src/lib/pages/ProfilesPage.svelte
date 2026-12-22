<script lang="ts">
  // Profiles: settings that many machines share, changed in one place.
  import Plus from '@lucide/svelte/icons/plus'
  import Pencil from '@lucide/svelte/icons/pencil'
  import Trash from '@lucide/svelte/icons/trash'
  import SlidersHorizontal from '@lucide/svelte/icons/sliders-horizontal'
  import { api, errorText, poolFills, type Pool, type VNetwork } from '../api'
  import { changeText, firewallFor, openPorts, profileID, profiles, profileSummary, type Profile, type ProfileResult } from '../profiles'
  import { plural } from '../format'
  import { t } from '../i18n.svelte'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'

  let items = $state<Profile[] | null>(null)
  let error = $state('')
  let networks = $state<VNetwork[]>([])
  let pools = $state<Pool[]>([])
  let machines = $state<Record<string, ProfileResult[]>>({})
  let admin = $derived(session.can('admin'))

  async function load() {
    try {
      items = await profiles.list()
      error = ''
      for (const p of items) profiles.machines(p.id).then((m) => (machines[p.id] = m)).catch(() => {})
    } catch (e) {
      error = errorText(e)
      items ??= []
    }
  }
  $effect(() => {
    void load()
    api.networks().then((n) => (networks = n)).catch(() => {})
    api.pools().then((p) => (pools = p.filter((x) => x.active && poolFills(x)))).catch(() => {})
  })
  const pending = (id: string) => (machines[id] ?? []).filter((m) => m.changes.length > 0)

  // ---- Editor ----------------------------------------------------------------------------
  type Form = {
    old?: Profile
    name: string
    description: string
    vcpus: number | null
    memGiB: number | null
    cpuLimit: number | null
    cpuWeight: number | null
    autostart: '' | 'on' | 'off'
    nets: { name: string; to: string; mbps: number | null }[]
    disks: { name: string; pool: string; sizeGiB: number }[]
    firewall: '' | 'on' | 'off'
    ports: string
    ha: string
    user: string
    packages: string
    keys: string
  }
  let form = $state<Form | null>(null)
  let busy = $state(false)
  let formError = $state('')
  const text = (v?: string[]) => (v ?? []).join('\n')
  function edit(p?: Profile) {
    formError = ''
    form = {
      old: p, name: p?.name ?? '', description: p?.description ?? '', vcpus: p?.vcpus || null, memGiB: p?.memoryMiB ? p.memoryMiB / 1024 : null,
      cpuLimit: p?.cpuLimit || null, cpuWeight: p?.cpuWeight || null, autostart: p?.autostart === undefined ? '' : p.autostart ? 'on' : 'off',
      nets: (p?.networks ?? []).map((n) => ({ name: n.name, to: n.network ? 'n:' + n.network : 'b:' + n.bridge, mbps: n.inMbps || null })),
      disks: (p?.disks ?? []).map((d) => ({ name: d.name, pool: d.pool, sizeGiB: d.sizeGiB })),
      firewall: p?.firewall ? (p.firewall.enabled ? 'on' : 'off') : '', ports: openPorts(p?.firewall) || (p?.firewall ? '' : '22'),
      ha: p?.ha ? (p.ha.enabled ? p.ha.priority || 'normal' : 'off') : '',
      user: p?.cloudInit?.user ?? '', packages: (p?.cloudInit?.packages ?? []).join(' '), keys: text(p?.cloudInit?.sshKeys),
    }
  }
  const nextName = (base: string, used: string[]) => {
    let n = 1
    while (used.includes(`${base}${n}`)) n++
    return `${base}${n}`
  }
  let problem = $derived.by(() => {
    if (!form) return ''
    if (!form.name.trim()) return t('Give the profile a name.')
    if (form.nets.some((n) => !n.to)) return t('Pick where each adapter goes.')
    if (form.disks.some((d) => !d.pool || !(d.sizeGiB >= 1))) return t('Each disk needs a pool and a size.')
    const names = [...form.nets, ...form.disks].map((x) => x.name)
    if (names.some((n) => !/^[a-z0-9][a-z0-9-]*[a-z0-9]$/.test(n))) return t('Short names have at least two lower-case letters, digits or dashes.')
    if (new Set(names).size !== names.length) return t('Every adapter and disk needs a name of its own.')
    return ''
  })
  function built(f: Form): Profile {
    const packages = f.packages.split(/[\s,]+/).filter(Boolean)
    const sshKeys = f.keys.split('\n').map((k) => k.trim()).filter(Boolean)
    return {
      id: f.old?.id ?? profileID(f.name, (items ?? []).map((p) => p.id)),
      name: f.name.trim(), description: f.description.trim() || undefined,
      vcpus: f.vcpus || undefined, memoryMiB: f.memGiB ? Math.round(f.memGiB * 1024) : undefined, cpuLimit: f.cpuLimit || undefined, cpuWeight: f.cpuWeight || undefined,
      autostart: f.autostart === '' ? undefined : f.autostart === 'on',
      networks: f.nets.map((n) => {
        const old = f.old?.networks?.find((o) => o.name === n.name)
        return { ...old, name: n.name, network: n.to.startsWith('n:') ? n.to.slice(2) : undefined, bridge: n.to.startsWith('b:') ? n.to.slice(2) : undefined, inMbps: n.mbps || undefined, outMbps: n.mbps || undefined }
      }),
      disks: f.disks.map((d) => ({ ...f.old?.disks?.find((o) => o.name === d.name), ...d })),
      firewall: f.firewall === '' ? undefined : f.firewall === 'off' ? { enabled: false, defaultIn: 'accept', defaultOut: 'accept', antiSpoof: false, rules: [] } : firewallFor(f.ports, f.old?.firewall),
      ha: f.ha === '' ? undefined : { enabled: f.ha !== 'off', priority: f.ha === 'off' ? undefined : f.ha },
      cloudInit: f.user || packages.length || sshKeys.length ? { user: f.user || undefined, packages, sshKeys } : undefined,
    }
  }
  async function save() {
    if (!form || problem) return
    busy = true
    formError = ''
    try {
      const p = built(form)
      await (form.old ? profiles.save(p) : profiles.create(p))
      form = null
      await load()
      if ((await profiles.machines(p.id)).some((m) => m.changes.length)) await review(p)
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }

  // ---- What it changes on its machines ------------------------------------------------------
  let reviewing = $state<Profile | null>(null)
  let results = $state<ProfileResult[] | null>(null)
  async function review(p: Profile) {
    results = null
    reviewing = p
    machines[p.id] = await profiles.machines(p.id)
  }
  async function apply() {
    if (!reviewing) return
    busy = true
    try {
      results = await profiles.apply(reviewing.id)
      const failed = results.filter((r) => r.errors?.length)
      toasts.push({ kind: failed.length ? 'warn' : 'info', title: failed.length ? t('Not every machine took all of it') : t('{name} applied to {n} machines', { name: reviewing.name, n: results.length }) })
      machines[reviewing.id] = await profiles.machines(reviewing.id)
      if (!failed.length && !results.some((r) => r.appliesOnNextBoot)) reviewing = null
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not applied'), detail: errorText(e) })
    } finally {
      busy = false
    }
  }
</script>

<header class="page-head">
  <div>
    <h1>{t('Profiles')}</h1>
    <p class="muted">{t('Settings that many machines share. Change a profile and its machines follow.')}</p>
  </div>
  {#if admin}<button class="ui-btn primary" onclick={() => edit()}><Plus size={14} /> {t('New profile')}</button>{/if}
</header>

{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if items === null}
  <p class="muted">{t('Loading…')}</p>
{:else if items.length === 0}
  <section class="ui-panel empty">
    <SlidersHorizontal size={22} />
    <p>{t('No profiles yet. For example: the same network, limits and firewall for all web servers.')}</p>
  </section>
{:else}
  <div class="cards">
    {#each items as p (p.id)}
      {@const ms = machines[p.id] ?? []}
      <section class="ui-panel card">
        <h2>{p.name}</h2>
        {#if p.description}<p class="muted">{p.description}</p>{/if}
        <div class="chips">{#each profileSummary(p) as c, i (i)}<span class="chip">{c}</span>{/each}</div>
        <p class="who">
          {#each ms.slice(0, 6) as m, i (m.uuid + i)}{i ? ', ' : ''}{#if m.uuid}<a href={machineHref(m.uuid)} onclick={router.link}>{m.name}</a>{:else}{m.name}{/if}{:else}<span class="muted">{t('No machine has it yet. Give it to one on its page: Advanced → Profiles.')}</span>{/each}{#if ms.length > 6}{' '}{t('and {n} more', { n: ms.length - 6 })}{/if}
        </p>
        {#if pending(p.id).length}
          <p class="pending">{t('{machines} differ from it.', { machines: plural(pending(p.id).length, 'machine') })} <button class="ui-btn sm" disabled={!admin} onclick={() => void review(p)}>{t('Review and apply')}</button></p>
        {/if}
        {#if admin}
          <div class="acts">
            <button class="ui-btn sm ghost" onclick={() => edit(p)}><Pencil size={13} /> {t('Edit')}</button>
            <ConfirmButton label={t('Delete')} icon={Trash} confirm={t('Delete this profile')} disabled={ms.length > 0} title={ms.length ? t('Take it off its machines first') : ''} run={async () => { await profiles.remove(p.id); await load() }} />
          </div>
        {/if}
      </section>
    {/each}
  </div>
{/if}

<Dialog open={!!form} title={form?.old ? t('Edit {name}', { name: form.old.name }) : t('New profile')} subtitle={t('What you leave empty stays as each machine has it')} width={600} onclose={() => (form = null)}>
  {#if form}
    <form id="profile" class="form" onsubmit={(e) => (e.preventDefault(), save())}>
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={form.name} placeholder={t('Web servers')} required /></label>
      <label class="ui-field"><span class="label">{t('Description')}</span><input class="ui-input" bind:value={form.description} /></label>
      <div class="two">
        <label class="ui-field"><span class="label">{t('Virtual CPUs')}</span><input class="ui-input" type="number" min="1" max="512" bind:value={form.vcpus} /></label>
        <label class="ui-field"><span class="label">{t('Memory (GiB)')}</span><input class="ui-input" type="number" min="0.25" step="0.25" bind:value={form.memGiB} /></label>
        <label class="ui-field"><span class="label">{t('CPU limit (% of one host CPU, per vCPU)')}</span><input class="ui-input" type="number" min="1" max="100" bind:value={form.cpuLimit} /></label>
        <label class="ui-field"><span class="label">{t('CPU weight')}</span><input class="ui-input" type="number" min="2" max="10000" bind:value={form.cpuWeight} /></label>
        <label class="ui-field"><span class="label">{t('Start with the host')}</span>
          <select class="ui-input" bind:value={form.autostart}><option value="">{t('as each machine has it')}</option><option value="on">{t('Yes')}</option><option value="off">{t('No')}</option></select></label>
        <label class="ui-field"><span class="label">{t('High availability')}</span>
          <select class="ui-input" bind:value={form.ha}><option value="">{t('as each machine has it')}</option><option value="off">{t('Off')}</option><option value="low">{t('Low priority')}</option><option value="normal">{t('Normal priority')}</option><option value="high">{t('High priority')}</option><option value="critical">{t('Critical')}</option></select></label>
      </div>

      <fieldset>
        <legend>{t('Network adapters')}</legend>
        {#each form.nets as n, i (i)}
          <div class="line">
            <input class="ui-input mono short" bind:value={n.name} aria-label={t('Name')} />
            <select class="ui-input" bind:value={n.to} aria-label={t('Network')}>
              {#each networks as x (x.name)}<option value={'n:' + x.name}>{x.name}</option>{/each}
              {#if n.to.startsWith('b:') || !networks.some((x) => 'n:' + x.name === n.to)}<option value={n.to}>{n.to.slice(2)}</option>{/if}
            </select>
            <input class="ui-input short" type="number" min="0" bind:value={n.mbps} placeholder={t('Mbit/s, no limit')} aria-label={t('Traffic limit (Mbit/s)')} />
            <button type="button" class="ui-btn sm ghost" title={t('Remove')} onclick={() => form!.nets.splice(i, 1)}><Trash size={13} /></button>
          </div>
        {/each}
        <button type="button" class="ui-btn sm" disabled={!networks.length} onclick={() => form!.nets.push({ name: nextName('net', form!.nets.map((n) => n.name)), to: 'n:' + (networks.find((n) => n.name === 'default') ?? networks[0]).name, mbps: null })}><Plus size={13} /> {t('Adapter')}</button>
      </fieldset>

      <fieldset>
        <legend>{t('Extra disks')}</legend>
        {#each form.disks as d, i (i)}
          <div class="line">
            <input class="ui-input mono short" bind:value={d.name} aria-label={t('Name')} />
            <select class="ui-input" bind:value={d.pool} aria-label={t('Storage pool')}>{#each pools as p (p.name)}<option value={p.name}>{p.name}</option>{/each}</select>
            <input class="ui-input short" type="number" min="1" bind:value={d.sizeGiB} aria-label={t('Size (GiB)')} /> GiB
            <button type="button" class="ui-btn sm ghost" title={t('Remove')} onclick={() => form!.disks.splice(i, 1)}><Trash size={13} /></button>
          </div>
        {/each}
        <button type="button" class="ui-btn sm" disabled={!pools.length} onclick={() => form!.disks.push({ name: nextName('data', form!.disks.map((d) => d.name)), pool: (pools.find((p) => p.name === 'default') ?? pools[0]).name, sizeGiB: 20 })}><Plus size={13} /> {t('Disk')}</button>
        {#if form.old?.disks?.length}<p class="muted small">{t('A disk you take out here stays on the machines that have it: there may be data on it.')}</p>{/if}
      </fieldset>

      <div class="two">
        <label class="ui-field"><span class="label">{t('Firewall')}</span>
          <select class="ui-input" bind:value={form.firewall}><option value="">{t('as each machine has it')}</option><option value="off">{t('Off')}</option><option value="on">{t('Only these ports come in')}</option></select></label>
        {#if form.firewall === 'on'}
          <label class="ui-field"><span class="label">{t('Open TCP ports')}</span><input class="ui-input mono" bind:value={form.ports} placeholder="22, 80, 443" /></label>
        {/if}
      </div>

      <details>
        <summary>{t('For new machines (cloud-init)')}</summary>
        <div class="form">
          <label class="ui-field"><span class="label">{t('User')}</span><input class="ui-input mono" bind:value={form.user} /></label>
          <label class="ui-field"><span class="label">{t('Packages to install')}</span><input class="ui-input mono" bind:value={form.packages} placeholder="nginx htop" /></label>
          <label class="ui-field"><span class="label">{t('SSH public keys, one per line')}</span><textarea class="ui-input mono" rows="3" bind:value={form.keys}></textarea></label>
        </div>
      </details>
      {#if problem}<p class="muted">{problem}</p>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (form = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="profile" disabled={!!problem || busy}>{t('Save')}</button>
  {/snippet}
</Dialog>

<Dialog open={!!reviewing} title={t('Apply {name}', { name: reviewing?.name ?? '' })} subtitle={t('Running machines take what they can at once, the rest at their next start')} width={560} onclose={() => (reviewing = null)}>
  {#if reviewing}
    {#each results ?? pending(reviewing.id) as m, i (m.uuid + i)}
      <div class="machine">
        <strong>{m.name}</strong> {#if m.host}<span class="muted small">{m.host}</span>{/if}
        <ul>
          {#each m.changes as c, j (j)}<li>{changeText(c)}</li>{/each}
          {#if m.appliesOnNextBoot}<li class="muted">{t('Part of it counts from its next start.')}</li>{/if}
          {#each m.errors ?? [] as e, j (j)}<li class="bad">{e}</li>{/each}
        </ul>
      </div>
    {:else}
      <p class="muted">{t('Every machine is as the profile says.')}</p>
    {/each}
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={() => (reviewing = null)}>{results ? t('Close') : t('Later')}</button>
    {#if !results}<button class="ui-btn primary" disabled={busy || !reviewing || !pending(reviewing.id).length} onclick={() => void apply()}>{t('Apply to {machines}', { machines: plural(reviewing ? pending(reviewing.id).length : 0, 'machine') })}</button>{/if}
  {/snippet}
</Dialog>

<style>
  .muted { color: var(--text-3); margin: 0; font-size: 13px; }
  .page-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 16px; margin-bottom: 18px; }
  h1 { margin: 0 0 4px; font-size: 22px; }
  .small { font-size: 12px; }
  .empty { display: flex; flex-direction: column; align-items: center; gap: 8px; padding: 36px; color: var(--text-3); text-align: center; }
  .cards { display: grid; grid-template-columns: repeat(auto-fill, minmax(320px, 1fr)); gap: 14px; }
  .card { display: flex; flex-direction: column; gap: 10px; padding: 16px 18px; }
  .card h2 { margin: 0; font-size: 15px; }
  .chips { display: flex; flex-wrap: wrap; gap: 6px; }
  .chip { padding: 2px 8px; border-radius: 999px; background: var(--surface-2); font-size: 12px; }
  .who { margin: 0; font-size: 13px; }
  .pending { display: flex; align-items: center; gap: 8px; margin: 0; color: var(--warn); font-size: 13px; }
  .acts { display: flex; gap: 6px; margin-top: auto; }
  .form { display: flex; flex-direction: column; gap: 12px; }
  .two { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  fieldset { display: flex; flex-direction: column; gap: 8px; align-items: flex-start; margin: 0; padding: 0; border: 0; }
  legend { margin-bottom: 6px; color: var(--text-2); font-size: 12.5px; font-weight: 550; }
  .line { display: flex; gap: 8px; align-items: center; width: 100%; font-size: 13px; }
  .short { max-width: 130px; }
  summary { cursor: pointer; font-size: 13px; }
  details .form { margin-top: 10px; }
  .machine { margin-bottom: 12px; font-size: 13.5px; }
  .machine ul { margin: 4px 0 0; padding-left: 18px; }
  .bad { color: var(--danger); }
  @media (max-width: 640px) { .two { grid-template-columns: 1fr; } }
</style>
