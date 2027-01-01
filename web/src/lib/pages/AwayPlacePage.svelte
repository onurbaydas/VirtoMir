<script lang="ts">
  // One place of "Containers elsewhere": a host's containers, or a cluster.
  import ArrowLeft from '@lucide/svelte/icons/arrow-left'
  import { away, isAway, type AwayPlace } from '../away'
  import AwayCluster from '../components/AwayCluster.svelte'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import ContainerPage from './ContainerPage.svelte'
  import ContainersPage from './ContainersPage.svelte'

  let { id, tab = '' }: { id: string; tab?: string } = $props()
  let place = $state<AwayPlace | null>(null)
  let error = $state('')
  $effect(() => {
    void router.host
    const mine = id
    void (async () => {
      try {
        const found = isAway(mine) ? (await away.state()).places.find((p) => p.id === mine) : (await away.clusters()).clusters.find((p) => p.id === mine)
        if (mine !== id) return
        place = found ?? null
        error = found ? '' : t('There is no such place.')
      } catch (e) {
        error = errorText(e)
      }
    })()
  })
  let at = $derived(tab.split('/'))
</script>

<svelte:head><title>{place?.name ?? t('Containers elsewhere')} · VirtoMir</title></svelte:head>

<div class="deck">
  <a class="back small" href={router.scoped('/away')} onclick={router.link}><ArrowLeft size={14} /> {t('Containers elsewhere')}</a>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if place}
    <header class="page-head"><div><h1>{place.name}</h1><p class="lead">{place.kind === 'kubernetes' ? (place.cloud ?? 'Kubernetes') : place.kind === 'podman' ? 'Podman' : 'Docker'} · <span class="mono">{place.address}</span>{#if place.region} · {place.region}{/if}</p></div></header>
    {#if place.kind === 'kubernetes'}<AwayCluster {id} {tab} />
    {:else if (at[0] === 'docker' || at[0] === 'podman') && at[1]}{#key at[1]}<ContainerPage engine={at[0]} id={at[1]} tab={at[2] ?? ''} server={id} />{/key}
    {:else}<ContainersPage {tab} server={id} />{/if}
  {:else if !error}<p class="muted">{t('Loading…')}</p>{/if}
</div>
