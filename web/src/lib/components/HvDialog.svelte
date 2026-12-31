<script lang="ts" module>
  export type HvTask = 'change' | 'clone' | 'migrate' | 'import'
</script>

<script lang="ts">
  // What can be done with a machine on another platform beyond power: other hardware, a clone,
  // a move to another of its hosts, and a copy to this host.
  import { api, errorText } from '../api'
  import { hvNameFor, hypervisors, isCloud, price, type HypervisorKind, type HvChange, type HvDetail, type HvOptions } from '../hypervisors'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { live } from '../live.svelte'
  import { activePools } from '../media'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import Dialog from './Dialog.svelte'

  let { task, m, onclose, onchange }: { task: HvTask; m: HvDetail; onclose: () => void; onchange: () => void } = $props()
  const GiB = 1024 ** 3

  // The machine as it was when the dialog opened: the page behind goes on refreshing.
  // svelte-ignore state_referenced_locally
  const was = $state.snapshot(m) as HvDetail
  const ref = { hypervisor: was.hypervisor, id: was.id }
  const disks = was.disks.filter((d) => !d.readOnly && d.sizeBytes && ((d.source && !d.source.startsWith('disk-')) || !isCloud(was.hypervisor.split('@')[0] as HypervisorKind))) // a cloud's own disk grows with the size
  const sizeOf = (name: string) => Math.ceil((disks.find((d) => d.name === name)?.sizeBytes ?? 0) / GiB)

  let busy = $state(false)
  let error = $state('')
  let o = $state<HvOptions | null>(null)
  let pools = $state<{ name: string; free: number }[]>([])
  let nets = $state<string[]>([])

  const cloud = isCloud(was.hypervisor.split('@')[0] as HypervisorKind)
  let sizeName = $state(was.size ?? '')
  let vcpus = $state(was.vcpus)
  let memoryMiB = $state(was.memoryMiB)
  let disk = $state(disks[0]?.name ?? '')
  let size = $state(sizeOf(disks[0]?.name ?? ''))
  let addGiB = $state(0)
  let storage = $state('')
  let nic = $state(was.nics[0]?.name ?? '')
  let network = $state('')
  let taken = $derived((live.snapshot?.domains ?? []).map((d) => d.name))
  // svelte-ignore state_referenced_locally
  let name = $state(task === 'import' ? hvNameFor(was.name, (live.snapshot?.domains ?? []).map((d) => d.name)) : hvNameFor(`${was.name}-clone`, []))
  let node = $state(was.nodes?.[0] ?? '')
  let pool = $state('')
  let to = $state('')

  $effect(() => {
    if (task === 'change' && session.can('admin')) hypervisors.options(ref.hypervisor, cloud ? was.node : '').then((x) => ((o = x), (storage = x.storages[0]?.value ?? ''))).catch((e) => (error = errorText(e)))
    if (task === 'import') {
      Promise.all([activePools(), api.networks()]).then(([p, n]) => {
        pools = p.map((x) => ({ name: x.name, free: x.availableBytes ?? 0 })).sort((a, b) => b.free - a.free)
        pool = pools.find((x) => x.name === 'default')?.name ?? pools[0]?.name ?? ''
        nets = n.filter((x) => x.active).map((x) => x.name).sort((a, b) => Number(b === 'default') - Number(a === 'default'))
        to = nets[0] ? `network:${nets[0]}` : 'none'
      }).catch((e) => (error = errorText(e)))
    }
  })

  let wanted = $derived<HvChange>({
    ...(cloud && sizeName !== was.size ? { size: sizeName } : {}),
    ...(vcpus !== was.vcpus ? { vcpus } : {}),
    ...(memoryMiB !== was.memoryMiB ? { memoryMiB } : {}),
    ...(disk && size > sizeOf(disk) ? { growDisk: disk, growToGiB: size } : {}),
    ...(addGiB > 0 ? { addDiskGiB: addGiB, storage } : {}),
    ...(network ? { nic, network } : {}),
  })
  let problem = $derived.by(() => {
    if (task === 'change') {
      if (!(vcpus >= 1)) return t('At least one CPU.')
      if (!(memoryMiB >= 64)) return t('At least 64 MiB of memory.')
      if (disk && size < sizeOf(disk)) return t('A disk can only grow.')
      return Object.keys(wanted).length ? '' : t('Nothing is changed yet.')
    }
    if (task === 'migrate') return node ? '' : t('No other host to move it to.')
    if (!/^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$/.test(name)) return t('The name takes small letters, digits and dashes.')
    if (task === 'import' && taken.includes(name)) return t('A machine with this name exists already.')
    if (task === 'import' && !pool) return t('No storage pool is active on this host.')
    return ''
  })

  async function go() {
    if (problem || busy) return
    busy = true
    error = ''
    try {
      if (task === 'change') {
        await hypervisors.change(ref, $state.snapshot(wanted))
        toasts.push({ kind: 'info', title: t('{name} changed', { name: was.name }) })
        onchange()
      } else if (task === 'clone') track(await hypervisors.clone(ref, name), { success: t('{name} created', { name }), onSuccess: onchange })
      else if (task === 'migrate') track(await hypervisors.migrate(ref, node), { success: t('{name} is on {place}', { name: was.name, place: node }), onSuccess: onchange })
      else track(await hypervisors.importHere(ref, { name, pool, network: to }), { success: t('{name} is on this host', { name }), onSuccess: (j) => j.result && router.navigate(machineHref(j.result)) })
      onclose()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
  const TITLES: Record<HvTask, string> = { change: t('Change {name}', { name: was.name }), clone: t('Clone {name}', { name: was.name }), migrate: t('Move {name}', { name: was.name }), import: t('Copy {name} to this host', { name: was.name }) }
  const DO: Record<HvTask, string> = { change: t('Change'), clone: t('Clone'), migrate: t('Move'), import: t('Copy here') }
</script>

<Dialog open title={TITLES[task]} width={520} {onclose}>
  <form id="hv-task" class="deck-form" onsubmit={(e) => (e.preventDefault(), void go())}>
    {#if task === 'change'}
      {#if cloud}
        {#if o?.sizes}
          <label class="ui-field"><span class="label">{t('Size')}</span><select class="ui-input" bind:value={sizeName}>
            {#if !o.sizes.some((x) => x.name === was.size)}<option value={was.size ?? ''}>{was.size}</option>{/if}
            {#each o.sizes as x (x.name)}<option value={x.name}>{x.name} · {t('{n} CPUs', { n: x.vcpus })}, {formatBytes(x.memoryMiB * 1024 * 1024)}{x.monthly ? ` · ${t('{price} a month', { price: price(x.monthly, o.currency) })}` : ''}</option>{/each}
          </select><span class="hint">{was.state === 'running' ? t('Most clouds change the size only while the machine is off: shut it down first.') : t('The new price counts from then on.')}</span></label>
        {:else if session.can('admin') && !error}<p class="hint">{t('Loading…')}</p>{/if}
      {:else}<div class="row">
        <label class="ui-field"><span class="label">{t('CPUs')}</span><input class="ui-input" type="number" min="1" bind:value={vcpus} /></label>
        <label class="ui-field"><span class="label">{t('Memory (MiB)')}</span><input class="ui-input" type="number" min="64" step="any" bind:value={memoryMiB} /></label>
      </div>{/if}
      {#if disks.length}
        <div class="row">
          <label class="ui-field"><span class="label">{t('Disk')}</span><select class="ui-input" bind:value={disk} onchange={() => (size = sizeOf(disk))}>{#each disks as d (d.name)}<option value={d.name}>{d.name}</option>{/each}</select></label>
          <label class="ui-field"><span class="label">{t('Size (GiB)')}</span><input class="ui-input" type="number" min={sizeOf(disk)} bind:value={size} /></label>
        </div>
        <p class="hint">{t('A disk can only grow; the file system inside is enlarged in the machine.')}</p>
      {/if}
      {#if o && !cloud && session.can('admin')}
        <div class="row">
          <label class="ui-field"><span class="label">{t('New disk (GiB)')}</span><input class="ui-input" type="number" min="0" bind:value={addGiB} /></label>
          {#if addGiB > 0 && o.storages.length}<label class="ui-field"><span class="label">{t('Storage')}</span><select class="ui-input" bind:value={storage}>{#each o.storages as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>{/if}
        </div>
        {#if was.nics.length && o.networks.length}
          <div class="row">
            <label class="ui-field"><span class="label">{t('Adapter')}</span><select class="ui-input" bind:value={nic}>{#each was.nics as n (n.name)}<option value={n.name}>{n.name} · {n.network}</option>{/each}</select></label>
            <label class="ui-field"><span class="label">{t('Network')}</span><select class="ui-input" bind:value={network}><option value="">{t('as it is')}</option>{#each o.networks as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>
          </div>
        {/if}
      {/if}
      {#if was.state === 'running' && !cloud}<p class="hint">{t('While it runs, the platform may refuse some of this or use it only after a restart.')}</p>{/if}
    {:else if task === 'clone'}
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" bind:value={name} autocapitalize="off" spellcheck="false" /></label>
      <p class="hint">{t('A full copy on the same platform, switched off.')}</p>
    {:else if task === 'migrate'}
      <label class="ui-field"><span class="label">{t('To')}</span><select class="ui-input" bind:value={node}>{#each was.nodes ?? [] as n (n)}<option value={n}>{n}</option>{/each}</select></label>
      <p class="hint">{was.state === 'running' ? t('It keeps running while it moves.') : t('It is off and stays off.')}</p>
    {:else}
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" bind:value={name} autocapitalize="off" spellcheck="false" /></label>
      <div class="row">
        <label class="ui-field"><span class="label">{t('Storage')}</span><select class="ui-input" bind:value={pool}>{#each pools as p (p.name)}<option value={p.name}>{p.name} ({t('{size} free', { size: formatBytes(p.free) })})</option>{/each}</select></label>
        <label class="ui-field"><span class="label">{t('Network')}</span><select class="ui-input" bind:value={to}>{#each nets as n (n)}<option value={`network:${n}`}>{n}</option>{/each}<option value="none">{t('none')}</option></select></label>
      </div>
      <p class="hint">{t('It becomes a KVM machine here, switched off. The one over there stays as it is.')} {was.state === 'running' && !was.can.includes('backup') ? t('It has to be shut down first.') : ''}</p>
    {/if}
    {#if problem && task !== 'change'}<p class="hint">{problem}</p>{/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="hv-task" disabled={!!problem || busy} title={problem}>{DO[task]}</button>
  {/snippet}
</Dialog>
