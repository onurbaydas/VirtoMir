<script lang="ts">
  // New machine on another hypervisor. Everything comes from lists the hypervisor gave; the name
  // follows the image.
  import { errorText } from '../api'
  import { hvName, hvNameFor, hvProblem, hypervisors, imagesFor, experimental, price, PLATFORM_KINDS, type HvMachine, type HvOptions, type HvSize, type HvSpec, type Hypervisor } from '../hypervisors'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { live } from '../live.svelte'
  import { toasts } from '../toast.svelte'
  import Dialog from './Dialog.svelte'

  let { from, all, onclose, oncreated }: { from: Hypervisor[]; all: HvMachine[]; onclose: () => void; oncreated: () => void } = $props()

  // svelte-ignore state_referenced_locally
  let id = $state(from[0]?.id ?? '')
  let h = $derived(from.find((x) => x.id === id))
  let platform = $derived(!!h && (PLATFORM_KINDS as string[]).includes(h.kind))
  let o = $state<HvOptions | null>(null)
  let error = $state('')
  let typedName = $state('')
  let s = $state<HvSpec>({ size: '', name: '', type: '', image: '', kernel: '', vcpus: 2, memoryMiB: 2048, diskGiB: 20, network: '', storage: '', group: '', sshKey: '', autostart: false, start: true })

  async function load(which: string, region = '') {
    o = null
    error = ''
    try {
      const got = await hypervisors.options(which, region)
      if (which !== id || (region && region !== s.group)) return
      const first = (xs: { value: string }[]) => xs[0]?.value ?? ''
      Object.assign(s, { type: first(got.types), kernel: first(got.kernels), network: first(got.networks), storage: first(got.storages), group: got.region || first(got.groups), autostart: false })
      if (got.sizes) {
        // The smallest with 2 GiB is enough to start with; it can be changed later.
        s.size = (got.sizes.find((x) => x.memoryMiB >= 2000 && x.arch !== 'arm64') ?? got.sizes[0])?.name ?? ''
        s.diskGiB = Math.max(20, got.minDiskGiB ?? 0)
      }
      s.image = (imagesFor(got, s.type, s.size).find((i) => /debian|ubuntu/i.test(i.label)) ?? imagesFor(got, s.type, s.size)[0])?.value ?? ''
      o = got
    } catch (e) {
      if (which === id) error = errorText(e)
    }
  }
  $effect(() => void load(id))
  let images = $derived(o ? imagesFor(o, s.type, s.size) : [])
  let size = $derived(o?.sizes?.find((x) => x.name === s.size))
  const sizeText = (x: HvSize) => `${x.name} · ${t('{n} CPUs', { n: x.vcpus })}, ${formatBytes(x.memoryMiB * 1024 * 1024)}${x.diskGiB ? `, ${x.diskGiB} GiB` : ''}${x.arch === 'arm64' ? ' · ARM' : ''}${x.monthly ? ` · ${t('{price} a month', { price: price(x.monthly, o?.currency) })}` : ''}`
  $effect(() => {
    if (o && !images.some((i) => i.value === s.image)) s.image = images[0]?.value ?? ''
  })
  const TYPES: Record<string, string> = { vm: t('Virtual machine'), container: t('System container'), microvm: t('MicroVM (Linux only)'), hvm: t('HVM (any system)'), pv: t('PV (Linux that boots with pygrub)') }

  let taken = $derived(all.filter((m) => m.hypervisor === id).map((m) => m.name))
  let name = $derived(typedName || hvNameFor(s.image === 'none' ? '' : (images.find((i) => i.value === s.image)?.label ?? ''), taken))
  // The machine runs on this host unless the hypervisor is on another one.
  let host = $derived(h?.address ? { memoryMiB: 0, cpus: 0 } : { memoryMiB: Math.floor((live.host?.memoryKiB ?? 0) / 1024), cpus: live.host?.cpus ?? 0 })
  let spec = $derived<HvSpec>({ ...s, name, vcpus: size?.vcpus ?? (Number(s.vcpus) || 0), memoryMiB: size?.memoryMiB ?? (Number(s.memoryMiB) || 0), diskGiB: Number(s.diskGiB) || 0, sshKey: o?.sshKey ? s.sshKey.trim() : '', start: s.start || (h?.kind === 'kubevirt' && s.autostart) })
  let problem = $derived.by(() => {
    if (!o) return t('Loading…')
    if (o.missing) return o.missing
    switch (hvProblem(spec, o, taken, host)) {
      case 'name': return t('The name takes small letters, digits and dashes, at most 30.')
      case 'taken': return t('A machine with this name exists already.')
      case 'image': return t('Choose an image.')
      case 'size': return t('Choose a size.')
      case 'mindisk': return t('The disk needs at least {n} GiB.', { n: o.minDiskGiB })
      case 'nokey': return t('Paste your public SSH key: without one nobody could sign in.')
      case 'cpus': return host.cpus ? t('This host has {n} CPUs.', { n: host.cpus }) : t('At least one CPU.')
      case 'memory': return host.memoryMiB ? t('The memory is between 64 MiB and what this host has ({n} MiB).', { n: host.memoryMiB }) : t('At least 64 MiB of memory.')
      case 'disk': return t('The disk size is not usable.')
      case 'key': return t('This is not a public SSH key. It is one line, like ssh-ed25519 AAAA… name.')
      case 'network': return t('Choose a network.')
    }
    return ''
  })

  let busy = $state(false)
  async function send(fn: () => Promise<void>) {
    busy = true
    try {
      await fn()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    } finally {
      busy = false
    }
  }
  const create = () => !problem && !busy && send(async () => {
    track(await hypervisors.create(id, spec), { success: t('{name} created', { name }), onSuccess: oncreated, onFailure: oncreated })
    onclose()
  })
  const prepare = () => send(async () => {
    const which = id
    track(await hypervisors.prepare(which), { success: t('Ready for a new machine'), onSuccess: () => which === id && void load(which) })
  })
</script>

<Dialog open title={t('New machine')} width={640} {onclose}>
  <form id="hv-new" class="deck-form" onsubmit={(e) => (e.preventDefault(), create())}>
    <label class="ui-field"><span class="label">{t('Hypervisor')}</span>
      <select class="ui-input" bind:value={id}>{#each from as x (x.id)}<option value={x.id}>{hvName(x)}{experimental(x.kind) ? ` (${t('experimental')})` : ''}</option>{/each}</select>
    </label>
    {#if error}<div class="ui-error-box">{error}</div>
    {:else if !o}<p class="hint">{t('Loading…')}</p>
    {:else}
      {#if o.download}
        <div class="offer"><span>{o.download}</span><button type="button" class="ui-btn" disabled={busy} onclick={prepare}>{t('Do it')}</button></div>
      {/if}
      {#if !o.missing}
        {#if o.regional}
          <label class="ui-field"><span class="label">{t('Region')}</span><select class="ui-input" bind:value={s.group} onchange={() => void load(id, s.group)}>{#each o.groups as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>
        {/if}
        {#if o.sizes}
          <label class="ui-field"><span class="label">{t('Size')}</span><select class="ui-input" bind:value={s.size}>{#each o.sizes as x (x.name)}<option value={x.name}>{sizeText(x)}</option>{/each}</select>
            <span class="hint">{size?.monthly ? t('List price without traffic, taxes and discounts{disk}. It costs money until you delete it, also while it is switched off at most clouds.', { disk: o.chooseDisk ? t(', disk and address not included') : '' }) : t('Its price is not known here; look it up in the cloud before you create it.')}</span></label>
        {/if}
        <div class="row">
          {#if o.types.length > 1}
            <label class="ui-field"><span class="label">{t('Kind')}</span><select class="ui-input" bind:value={s.type}>{#each o.types as c (c.value)}<option value={c.value}>{TYPES[c.value] ?? c.label}{h?.kind === 'incus' && experimental('incus', c.value) ? ` (${t('experimental')})` : ''}</option>{/each}</select></label>
          {/if}
          <label class="ui-field"><span class="label">{t('Image')}</span><select class="ui-input" bind:value={s.image}>{#each images as c (c.value)}<option value={c.value}>{c.value === 'none' ? t('none: an empty disk') : c.label}</option>{/each}</select></label>
          {#if o.kernels.length > 1}
            <label class="ui-field"><span class="label">{t('Kernel')}</span><select class="ui-input" bind:value={s.kernel}>{#each o.kernels as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>
          {/if}
        </div>
        <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" value={name} oninput={(e) => (typedName = e.currentTarget.value)} autocapitalize="off" spellcheck="false" /></label>
        <div class="row">
          {#if !o.sizes}<label class="ui-field"><span class="label">{t('CPUs')}</span><input class="ui-input" type="number" min="1" max={host.cpus || undefined} bind:value={s.vcpus} /></label>
          <label class="ui-field"><span class="label">{t('Memory (MiB)')}</span><input class="ui-input" type="number" min="64" step="any" max={host.memoryMiB || undefined} bind:value={s.memoryMiB} /></label>{/if}
          {#if !o.sizes || o.chooseDisk}<label class="ui-field"><span class="label">{t('Disk (GiB)')}</span><input class="ui-input" type="number" min={o.minDiskGiB ?? 1} bind:value={s.diskGiB} /></label>{/if}
        </div>
        <div class="row">
          {#if o.networks.length}<label class="ui-field"><span class="label">{t('Network')}</span><select class="ui-input" bind:value={s.network}>{#each o.networks as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>{/if}
          {#if o.storages.length}<label class="ui-field"><span class="label">{t('Storage')}</span><select class="ui-input" bind:value={s.storage}>{#each o.storages as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>{/if}
          {#if o.groups.length && !o.regional}<label class="ui-field"><span class="label">{platform ? t('Host') : t('Namespace')}</span><select class="ui-input" bind:value={s.group}>{#each o.groups as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>{/if}
        </div>
        {#if o.sshKey}
          <label class="ui-field"><span class="label">{t('Public SSH key')}{#if !o.sshKeyNeeded} <span class="muted">{t('(optional)')}</span>{/if}</span>
            <input class="ui-input mono" bind:value={s.sshKey} placeholder="ssh-ed25519 AAAA…" spellcheck="false" />
            <span class="hint">{t('For signing in over the network. Cloud images have no password.')}</span></label>
        {:else}<p class="hint">{t('The image decides who may sign in: an SSH key or a password cannot be added here.')}</p>{/if}
        {#if o.autostart}<label class="ui-switch"><input type="checkbox" bind:checked={s.autostart} /> {t('Start it with the host')}</label>{/if}
        <label class="ui-switch"><input type="checkbox" checked={spec.start} disabled={h?.kind === 'kubevirt' && s.autostart} onchange={(e) => (s.start = e.currentTarget.checked)} /> {t('Start it now')}</label>
      {/if}
      {#if problem}<p class="problem">{problem}</p>{/if}
    {/if}
  </form>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="hv-new" disabled={!!problem || !!error || busy} title={problem}>{t('Create')}</button>
  {/snippet}
</Dialog>

<style>
  .offer {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 10px 12px;
    border: 1px solid var(--border-strong);
    font-size: 13px;
  }
</style>
