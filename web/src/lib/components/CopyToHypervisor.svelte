<script lang="ts">
  // Copies a QEMU/KVM machine to another platform.
  import { errorText } from '../api'
  import { hvName, hvNameFor, hypervisors, MOVE_KINDS, type HvMachine, type HvOptions, type HvPlace, type Hypervisor } from '../hypervisors'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { router } from '../router.svelte'
  import Dialog from './Dialog.svelte'

  let { uuid, name, active, disks, place = '', onclose }: { uuid: string; name: string; active: boolean; disks: number; place?: string; onclose: () => void } = $props()

  let hvs = $state<Hypervisor[] | null>(null)
  let all = $state<HvMachine[]>([])
  let id = $state('')
  let o = $state<HvOptions | null>(null)
  let to = $state<HvPlace>({ name: '', network: '', storage: '', group: '' })
  let error = $state('')
  let busy = $state(false)
  let h = $derived(hvs?.find((x) => x.id === id))

  $effect(() => {
    Promise.all([hypervisors.list(), hypervisors.machines()])
      .then(([l, m]) => {
        all = m.items
        hvs = l.filter((x) => MOVE_KINDS.includes(x.kind) && x.state === 'running')
        id = (hvs.find((x) => x.id === place) ?? hvs[0])?.id ?? ''
      })
      .catch((e) => (error = errorText(e)))
  })
  async function load(which: string) {
    o = null
    if (!which) return
    error = ''
    try {
      const got = await hypervisors.options(which)
      if (which !== id) return
      const first = (xs: { value: string }[]) => xs[0]?.value ?? ''
      to = { name: hvNameFor(name, all.filter((m) => m.hypervisor === which).map((m) => m.name)), network: first(got.networks), storage: first(got.storages), group: first(got.groups) }
      o = got
    } catch (e) {
      if (which === id) error = errorText(e)
    }
  }
  $effect(() => void load(id))

  let problem = $derived.by(() => {
    if (!hvs) return t('Loading…')
    if (!hvs.length) return t('No platform that takes machines is connected: Proxmox VE, XCP-ng, Incus or KubeVirt.')
    if (!o) return error || t('Loading…')
    if (o.missing) return o.missing
    if (h?.kind === 'incus' && disks > 1) return t('Incus takes machines with one disk this way. This one has {n}: detach the others first.', { n: disks })
    if (!/^[a-z0-9]([a-z0-9-]{0,40}[a-z0-9])?$/.test(to.name)) return t('The name takes small letters, digits and dashes.')
    if (all.some((m) => m.hypervisor === id && m.name === to.name)) return t('A machine with this name exists already.')
    return ''
  })
  async function copy() {
    if (problem || busy || !h) return
    busy = true
    error = ''
    try {
      track(await hypervisors.copyTo(uuid, id, $state.snapshot(to)), { success: t('{name} is on {place}', { name: to.name, place: hvName(h) }) })
      onclose()
    } catch (e) {
      error = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<Dialog open title={t('Copy {name} to another platform', { name })} subtitle={t('The machine here stays as it is')} width={520} {onclose}>
  <form id="hv-copy" class="deck-form" onsubmit={(e) => (e.preventDefault(), void copy())}>
    {#if hvs && !hvs.length}
      <p>{t('No platform that takes machines is connected: Proxmox VE, XCP-ng, Incus or KubeVirt.')} <a href={router.scoped('/hypervisors#hosts')} onclick={router.link}>{t('Servers and platforms')}</a></p>
    {:else if hvs}
      <label class="ui-field"><span class="label">{t('To')}</span><select class="ui-input" bind:value={id}>{#each hvs as x (x.id)}<option value={x.id}>{hvName(x)}</option>{/each}</select></label>
      {#if o}
        <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" bind:value={to.name} autocapitalize="off" spellcheck="false" /></label>
        {#if o.groups.length > 1}<label class="ui-field"><span class="label">{h?.kind === 'incus' ? t('Project') : h?.kind === 'kubevirt' ? t('Namespace') : t('Host')}</span><select class="ui-input" bind:value={to.group}>{#each o.groups as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>{/if}
        {#if o.networks.length}<label class="ui-field"><span class="label">{t('Network')}</span><select class="ui-input" bind:value={to.network}>{#each o.networks as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>{/if}
        {#if o.storages.length}<label class="ui-field"><span class="label">{t('Storage')}</span><select class="ui-input" bind:value={to.storage}>{#each o.storages as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>{/if}
        <p class="hint">{active ? t('It keeps running: the disks are copied as they are at this moment, and the copy starts as after a power cut.') : t('The machine stays as it is; it cannot be started until the copy is made.')} {t('The copy is off and has one network adapter with a new address.')}</p>
      {/if}
      {#if problem && o}<p class="hint">{problem}</p>{/if}
    {/if}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
  </form>
  {#snippet footer()}
    <button class="ui-btn ghost" onclick={onclose}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="hv-copy" disabled={!!problem || busy} title={problem}>{t('Copy')}</button>
  {/snippet}
</Dialog>
