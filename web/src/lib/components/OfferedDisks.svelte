<script lang="ts">
  // Disks of this host for other computers over NVMe/TCP (ADR-0123): made, offered and connected in one step.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import { api, errorText, type Pool } from '../api'
  import { cluster } from '../cluster.svelte'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { copy } from '../machine'
  import { exportsApi, freeName, parseOthers, type Export, type ExportAccess, type HostAddress } from '../nvmeexports'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'

  let { onchange }: { onchange?: () => void } = $props()
  let admin = $derived(session.can('admin'))
  let list = $state<Export[] | null>(null)
  let addresses = $state<HostAddress[]>([])
  let pools = $state<Pool[]>([])
  let error = $state('')
  let open = $state(false)
  let busy = $state(false)
  let access = $state<Record<string, ExportAccess[]>>({})

  let name = $state('')
  let pool = $state('')
  let sizeGiB = $state(100)
  let address = $state('')
  let members = $state<string[]>([])
  let othersText = $state('')
  let others = $derived(parseOthers(othersText))
  let hosts = $derived(cluster.members.filter((m) => m.id !== cluster.current?.id))
  let free = $derived(pools.find((p) => p.name === pool)?.availableBytes ?? 0)
  const KINDS = ['dir', 'fs', 'netfs', 'logical', 'zfs']
  let missing = $derived(
    !pools.length ? t('This host has no started pool whose volumes can be offered.')
      : !addresses.length ? t('This host has no address other computers could reach.')
        : !/^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$/.test(name) ? t('Give it a name of letters, digits and dashes.')
          : list?.some((e) => e.name === name) ? t('There is a disk of this name already.')
            : !(sizeGiB >= 1) ? t('Say how big it is to be.')
              : sizeGiB * 2 ** 30 > free ? t('The pool has only {free} free.', { free: formatBytes(free) })
                : others.wrong.length ? t('“{text}” is not an NVMe name; it starts with nqn.', { text: others.wrong[0] })
                  : !members.length && !others.others.length ? t('Choose who may connect.') : '',
  )

  async function load() {
    try {
      const [e, p] = await Promise.all([exportsApi.all(), api.pools()])
      list = e.exports
      addresses = e.addresses
      pools = p.filter((x) => x.active && KINDS.includes(x.type))
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => void load())
  function start() {
    name = freeName((list ?? []).map((e) => e.name))
    const here = pools.filter((p) => p.type !== 'netfs') // a network share can be used there directly
    pool = (here.length ? here : pools).reduce<Pool | undefined>((a, b) => (b.availableBytes > (a?.availableBytes ?? -1) ? b : a), undefined)?.name ?? ''
    address = addresses[0]?.address ?? ''
    members = hosts.length === 1 ? [hosts[0].id] : []
    othersText = ''
    open = true
  }
  async function create(e: SubmitEvent) {
    e.preventDefault()
    busy = true
    try {
      const r = await exportsApi.create({ name, pool, sizeGiB, address, members, others: others.others })
      for (const f of r.failed) toasts.push({ kind: 'error', title: t('{host} could not connect', { host: f.host }), detail: f.error })
      if (!r.failed.length) toasts.push({ kind: 'info', title: t('{name} is offered', { name }), detail: members.length ? t('The chosen hosts are connected; make a pool on the disk there.') : undefined })
      open = false
      if (others.others.length) await show(r.made)
      await load()
      onchange?.()
    } catch (err) {
      toasts.push({ kind: 'error', title: t('Could not offer the disk'), detail: errorText(err) })
    } finally {
      busy = false
    }
  }
  async function show(e: Export) {
    access[e.id] = await exportsApi.access(e.id)
  }
  const remove = async (e: Export, volume: boolean) => {
    await exportsApi.remove(e.id, volume)
    await load()
    onchange?.()
  }
  const toggle = (id: string) => (members = members.includes(id) ? members.filter((m) => m !== id) : [...members, id])
</script>

<h3 class="sub">{t('Disks this host offers')}</h3>
{#if error}<div class="ui-error-box">{error}</div>{/if}
<p class="muted small">{t('A volume of this host that other computers use as if the disk were in them. Each has to know a secret, but the data is not encrypted on the way: use a network of your own.')}</p>
{#each list ?? [] as e (e.id)}
  <section class="ui-panel card">
    <header class="card-head">
      <div>
        <h3>{e.name} <span class="pill" class:warn={!e.live}>{e.live ? t('offered') : t('not offered')}</span></h3>
        <p class="muted small">{formatBytes(e.sizeBytes)} · {e.pool}/{e.volume} · <span class="mono">{e.address}:{e.port}</span></p>
        <p class="small">{t('For')}: {e.guests.map((g) => g.name || g.nqn).join(', ')}</p>
      </div>
      {#if admin}
        <div class="acts">
          {#if e.guests.some((g) => !g.member)}<button class="ui-btn sm ghost" onclick={() => show(e).catch((x) => toasts.push({ kind: 'error', title: t('Could not read it'), detail: errorText(x) }))}>{t('How to connect')}</button>{/if}
          <ConfirmButton label={t('Stop offering')} confirm={t('Disconnect it everywhere, keep the volume')} failure={t('Still offered')} run={() => remove(e, false)} />
          <ConfirmButton label={t('Delete')} confirm={t('Delete the disk and everything on it')} failure={t('Not deleted')} run={() => remove(e, true)} />
        </div>
      {/if}
    </header>
    {#each access[e.id] ?? [] as a (a.nqn)}
      <p class="small">{t('As root on {name}:', { name: a.name || a.nqn })} <code>{a.command}</code> <button class="ui-btn sm" onclick={() => copy(a.command, t('Command'))}>{t('Copy')}</button></p>
    {/each}
  </section>
{:else}
  {#if list && !open}<p class="muted">{t('None.')}</p>{/if}
{/each}

{#if admin && list && !open}
  <button class="ui-btn" onclick={start}><Plus size={14} /> {t('Offer a disk')}</button>
{:else if open}
  <form class="ui-panel card" onsubmit={create}>
    <div class="grid">
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={name} /></label>
      <label class="ui-field"><span class="label">{t('Pool')}</span>
        <select class="ui-input" bind:value={pool}>{#each pools as p (p.name)}<option value={p.name}>{t('{name} ({free} free)', { name: p.name, free: formatBytes(p.availableBytes) })}</option>{/each}</select></label>
      <label class="ui-field"><span class="label">{t('Size (GiB)')}</span><input class="ui-input" type="number" min="1" bind:value={sizeGiB} /></label>
      <label class="ui-field"><span class="label">{t('On the network')}</span>
        <select class="ui-input" bind:value={address}>{#each addresses as a (a.address)}<option value={a.address}>{a.address} ({a.interface})</option>{/each}</select></label>
    </div>
    {#if hosts.length}
      <p class="label">{t('Hosts that get the disk')}</p>
      {#each hosts as m (m.id)}<label class="check"><input type="checkbox" checked={members.includes(m.id)} onchange={() => toggle(m.id)} /> {m.name}</label>{/each}
    {/if}
    {#if members.length + others.others.length > 1}<p class="warn-text small">{t('Several computers at once destroy an ordinary file system, LVM or ZFS. Only choose more than one for software made for shared disks.')}</p>{/if}
    <details open={!hosts.length}>
      <summary>{t('Other computers')}</summary>
      <label class="ui-field"><span class="label">{t('Their NVMe names, one a line (in /etc/nvme/hostnqn there)')}</span>
        <textarea class="ui-input mono" rows="2" bind:value={othersText} placeholder="nqn.2014-08.org.nvmexpress:uuid:…"></textarea></label>
    </details>
    <div class="foot">
      <button class="ui-btn primary" class:busy disabled={busy || !!missing}>{busy ? t('Setting it up…') : t('Offer the disk')}</button>
      <button class="ui-btn ghost" type="button" onclick={() => (open = false)}>{t('Cancel')}</button>
      {#if missing}<span class="muted small">{missing}</span>{/if}
    </div>
  </form>
{/if}

<style>
  .sub { margin: 22px 0 6px; }
  .acts, .foot { display: flex; flex-wrap: wrap; gap: 8px; align-items: center; }
  .foot { margin-top: 12px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); gap: 10px; margin-bottom: 10px; }
  .check { display: inline-flex; gap: 6px; align-items: center; margin-right: 14px; }
  .warn-text { color: var(--warn); }
  details { margin-top: 10px; }
  code { overflow-wrap: anywhere; }
</style>
