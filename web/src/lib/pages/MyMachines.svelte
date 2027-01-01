<script lang="ts">
  import { t } from '../i18n.svelte'
  import { live } from '../live.svelte'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import StatePill from '../components/StatePill.svelte'
  import MachineActions from '../components/MachineActions.svelte'
  import MyDesktops from '../components/MyDesktops.svelte'
  import BucketsDialog from '../components/BucketsDialog.svelte'
  import { storage } from '../storage'
  import Archive from '@lucide/svelte/icons/archive'
  import SquareTerminal from '@lucide/svelte/icons/square-terminal'

  /** The start page of somebody without a global role: the machines they were given. */
  let domains = $derived(live.snapshot?.domains ?? [])

  // The buckets of their projects; most have none, and then nothing about them is shown.
  let hasBuckets = $state(false)
  let desks = $state(0)
  let bucketsOpen = $state(false)
  $effect(() => {
    storage.buckets().then((r) => (hasBuckets = r.buckets.length > 0)).catch(() => {})
  })
</script>

<svelte:head><title>{t('My machines · VirtoMir')}</title></svelte:head>
<header class="page-head">
  <div>
    <h1>{t('My machines')}</h1>
    <p class="muted">{t('The machines an admin or a project gave you access to.')}</p>
  </div>
  {#if hasBuckets}<button class="ui-btn" onclick={() => (bucketsOpen = true)}><Archive size={15} /> {t('S3 buckets')}</button>{/if}
</header>
<BucketsDialog bind:open={bucketsOpen} />
<MyDesktops onloaded={(n) => (desks = n)} />

<section class="ui-panel">
  {#if !live.snapshot}
    <p class="muted pad">{t('Loading…')}</p>
  {:else}
    {#each domains as d (d.uuid)}
      <div class="row">
        <strong>{#if session.may(d.uuid, 'can_view')}<a href="/machines/{d.uuid}" onclick={router.link}>{d.name}</a>{:else}{d.name}{/if}</strong>
        <StatePill state={d.state} />
        <span class="acts">
          {#if session.may(d.uuid, 'can_console')}<a class="ui-btn sm" href="/console/{d.uuid}" target="_blank" rel="noopener"><SquareTerminal size={14} /> {t('Console')}</a>{/if}
          {#if session.may(d.uuid, 'can_operate')}<MachineActions {d} />{/if}
        </span>
      </div>
    {:else}
      <p class="muted pad">{desks ? t('No other machines.') : t('You have access to no machine yet. Ask an admin.')}</p>
    {/each}
  {/if}
</section>

<style>
  .row {
    display: flex;
    align-items: center;
    gap: 14px;
    padding: 12px 16px;
    border-bottom: 1px solid var(--border);
  }
  .acts {
    display: flex;
    gap: 8px;
    margin-left: auto;
  }
  .pad {
    padding: 24px 16px;
  }
</style>
