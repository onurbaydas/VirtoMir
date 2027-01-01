<script lang="ts" module>
  export type MoveTarget = { way: 'host' | 'virtomir' | 'cloud' | 'platform'; id: string }
</script>

<script lang="ts">
  // One place for every way out: another host, another VirtoMir, a cloud or another platform,
  // with what it takes and costs. The dialog of the chosen way does the rest.
  import { untrack } from 'svelte'
  import { errorText } from '../api'
  import { archives, type Remote } from '../archives'
  import { cluster } from '../cluster.svelte'
  import { electricityPerMonth, offerFor, type CloudOffer, type Needs } from '../destinations'
  import { cost, energy } from '../energy'
  import { hypervisors, hvName, MOVE_KINDS, type Hypervisor } from '../hypervisors'
  import { t } from '../i18n.svelte'
  import { COPY_CLOUDS, type CopyCloudKind } from '../imports'
  import { router } from '../router.svelte'
  import Dialog from './Dialog.svelte'

  interface Props {
    uuid: string
    name: string
    active: boolean
    /** Containers only move between hosts. */
    container: boolean
    needs: Needs
    onpick: (to: MoveTarget) => void
    onclose: () => void
  }
  let { uuid, name, active, container, needs, onpick, onclose }: Props = $props()

  let remotes = $state<Remote[] | null>(null)
  let hvs = $state<Hypervisor[] | null>(null)
  let offers = $state<Record<string, CloudOffer | string>>({})
  let here = $state('')
  let errors = $state<string[]>([])

  let hosts = $derived(cluster.members.filter((m) => m.id !== cluster.current?.id))
  let clouds = $derived((hvs ?? []).filter((h) => h.cloud))
  let platforms = $derived((hvs ?? []).filter((h) => MOVE_KINDS.includes(h.kind)))
  const copies = (h: Hypervisor) => COPY_CLOUDS.includes(h.kind as CopyCloudKind)

  const note = (e: unknown) => (errors = [...errors, errorText(e)])
  $effect(() => {
    untrack(() => {
      void electricity()
      if (container) return
      archives.remotes().then((r) => (remotes = r)).catch((e) => ((remotes = []), note(e)))
      hypervisors.list().then(ask).catch((e) => ((hvs = []), note(e)))
    })
  })
  function ask(list: Hypervisor[]) {
    hvs = list
    for (const h of list.filter((x) => x.cloud))
      hypervisors
        .options(h.id)
        .then((o) => (offers[h.id] = o.missing ? o.missing : offerFor(o, needs)))
        .catch((e) => (offers[h.id] = errorText(e)))
  }
  async function electricity() {
    try {
      const [e, s] = await Promise.all([energy.month(''), energy.settings()])
      const w = e.machines.find((m) => m.uuid === uuid)?.watts
      if (w && s.pricePerKWh) here = t('Its electricity here costs about {cost} a month.', { cost: cost(electricityPerMonth(w, s), s) })
    } catch {
      // Only an extra: without it the list is as useful.
    }
  }
</script>

{#snippet go(to: MoveTarget, problem = '')}
  <button class="ui-btn sm" disabled={!!problem} title={problem} onclick={() => onpick(to)}>{to.way === 'host' ? t('Move…') : t('Copy…')}</button>
{/snippet}

<Dialog open title={t('Move or copy {name}', { name })} subtitle={t('{cpus} vCPU, {memory} GiB memory, {disk} GiB disks', { cpus: needs.vcpus, memory: +(needs.memoryMiB / 1024).toFixed(1), disk: Math.ceil(needs.diskGiB) })} width={720} {onclose}>
  <div class="places">
    {#if hosts.length}
      <h3>{t('Hosts of this cluster')}</h3>
      {#each hosts as m (m.id)}
        <div class="place">
          <div><b>{m.name}</b><span>{!m.reachable ? t('It does not answer.') : active ? t('It keeps running and pauses only for a moment.') : t('Its disks are copied; it is off meanwhile.')}</span></div>
          {@render go({ way: 'host', id: m.id }, m.reachable ? '' : t('It does not answer.'))}
        </div>
      {/each}
    {/if}
    {#if !container}
      {#if clouds.length}
        <h3>{t('Clouds')}</h3>
        {#each clouds as h (h.id)}
          {@const o = offers[h.id]}
          <div class="place">
            <div><b>{hvName(h)}</b>
              {#if !o}<span>{t('Asking for prices…')}</span>
              {:else if typeof o === 'string'}<span>{o}</span>
              {:else if !o.size}<span>{t('No size in {region} is big enough.', { region: o.regionName })}</span>
              {:else}<span>{t('{size} in {region}: {cpus} vCPU, {memory} GiB', { size: o.size.name, region: o.regionName, cpus: o.size.vcpus, memory: +(o.size.memoryMiB / 1024).toFixed(1) })}{o.diskExtra ? ` · ${t('the disk costs extra')}` : ''}</span>{/if}
              {#if !copies(h)}<span>{t('VirtoMir cannot copy machines to this cloud; make a new one there.')}</span>{/if}
            </div>
            <div class="price">{#if o && typeof o !== 'string' && o.size}{#if o.unpriced}<span>{t('price unknown')}</span>{:else}<b>{o.size.monthly!.toFixed(2)} {o.currency}</b><span>{t('a month')}</span>{/if}{/if}</div>
            {#if copies(h)}{@render go({ way: 'cloud', id: h.name })}
            {:else}<a class="ui-btn sm" href={router.scoped('/hypervisors')} onclick={router.link}>{t('Open')}</a>{/if}
          </div>
        {/each}
      {/if}
      {#if platforms.length}
        <h3>{t('Other platforms')}</h3>
        {#each platforms as h (h.id)}
          <div class="place">
            <div><b>{hvName(h)}</b><span>{h.state === 'running' ? t('A copy, switched off, with a new address.') : t('It does not answer.')}</span></div>
            {@render go({ way: 'platform', id: h.id }, h.state === 'running' ? '' : t('It does not answer.'))}
          </div>
        {/each}
      {/if}
      {#if remotes?.length}
        <h3>{t('Other VirtoMir installations')}</h3>
        {#each remotes as r (r.name)}
          <div class="place"><div><b>{r.name}</b><span>{r.url.replace('https://', '')}</span></div>{@render go({ way: 'virtomir', id: r.name })}</div>
        {/each}
      {/if}
      {#if !hvs || !remotes}<p class="muted">{t('Loading…')}</p>{/if}
      <h3>{t('Somewhere new')}</h3>
      <div class="new">
        <button class="ui-btn sm" onclick={() => onpick({ way: 'virtomir', id: '' })}>{t('Another VirtoMir…')}</button>
        <button class="ui-btn sm" onclick={() => onpick({ way: 'cloud', id: '' })}>{t('A cloud…')}</button>
        <a class="ui-btn sm" href={router.scoped('/hypervisors#hosts')} onclick={router.link}>{t('Another platform…')}</a>
      </div>
    {/if}
    {#each errors as e, i (i)}<div class="ui-error-box">{e}</div>{/each}
    {#if here}<p class="hint">{here}</p>{/if}
    {#if clouds.length}<p class="hint">{t('Cloud prices are list prices for a month without traffic and tax, in the first region of the account. Currencies are not converted.')}</p>{/if}
    {#if !container}<p class="hint">{t('A copy leaves the machine here as it is. Switch this one off before you start the copy.')}</p>{/if}
  </div>
</Dialog>

<style>
  .places { display: flex; flex-direction: column; gap: 6px; }
  h3 { margin: 10px 0 2px; font-size: 13px; }
  .place { display: flex; align-items: center; gap: 14px; padding: 8px 0; border-top: 1px solid var(--border); }
  .place > div:first-child { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 2px; }
  .place span { color: var(--text-2); font-size: 12px; overflow-wrap: anywhere; }
  .price { display: flex; flex-direction: column; align-items: flex-end; white-space: nowrap; font-variant-numeric: tabular-nums; }
  .new { display: flex; flex-wrap: wrap; gap: 8px; }
  .hint { margin: 6px 0 0; color: var(--text-2); font-size: 12px; }
</style>
