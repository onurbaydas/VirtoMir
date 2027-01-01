<script lang="ts">
  // Work for this host's own GPUs: a server for language models, and a queue of jobs.
  import '../deck.css'
  import { gpuwork, type ModelState } from '../gpuwork'
  import GPUJobsPanel from '../components/GPUJobsPanel.svelte'
  import ModelServerPanel from '../components/ModelServerPanel.svelte'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'

  let { tab = '' }: { tab?: string } = $props()
  const TABS = [
    { key: 'models', label: t('Language models') },
    { key: 'jobs', label: t('GPU jobs') },
  ]
  let view = $derived(TABS.some((x) => x.key === tab) ? tab : 'models')
  const go = (k: string) => router.navigate(`/gpu-work${k === 'models' ? '' : '#' + k}`, { replace: true })

  let m = $state<ModelState | null>(null)
  let error = $state('')
  async function load() {
    try {
      m = await gpuwork.models()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    if (view !== 'models') return
    void load()
    const poll = setInterval(() => !document.hidden && void load(), 4000)
    return () => clearInterval(poll)
  })
</script>

<svelte:head><title>{t('Models and GPU jobs')} · VirtoMir</title></svelte:head>

<div class="deck">
  <header class="page-head"><div><h1>{t('Models and GPU jobs')}</h1><p class="lead"><span class="pill warn">{t('experimental')}</span> {t('Work for the GPUs this host keeps for itself: language models for your programs, and jobs that wait for a free card.')}</p></div></header>
  <div class="tabs">{#each TABS as x (x.key)}<button class:on={view === x.key} onclick={() => go(x.key)}>{x.label}</button>{/each}</div>
  {#if view === 'models'}
    {#if error}<div class="ui-error-box">{error}</div>{/if}
    {#if m}<ModelServerPanel {m} reload={load} />{/if}
  {:else}<GPUJobsPanel />{/if}
</div>
