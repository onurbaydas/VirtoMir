<script lang="ts">
  import { t } from '../i18n.svelte'
  import { ent, type ZFSReplica } from '../enterprise'
  import { errorText } from '../api'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import { track } from '../jobs'
  import { machineHref } from '../router.svelte'
  import Play from '@lucide/svelte/icons/play'
  import ArrowRightLeft from '@lucide/svelte/icons/arrow-right-left'

  /** Machines other members replicate here, and starting them from the copy. */
  let { onchange }: { onchange?: () => void } = $props()

  let list = $state<ZFSReplica[]>([])
  let error = $state('')
  let busy = $state('')
  /** Machines whose unreachable source the user says is off. */
  let off = $state<Record<string, boolean>>({})

  async function load() {
    try {
      list = await ent.zfsReplicas()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    const iv = setInterval(load, 10_000)
    return () => clearInterval(iv)
  })

  /** Why the machine cannot be started here now ('' when it can). */
  function blocked(r: ZFSReplica): string {
    if (!session.can('admin')) return session.why('admin')
    if (r.here) return t('It is on this host already.')
    if (r.missing.length) return t('Disk {disks} is not replicated here.', { disks: r.missing.join(', ') })
    if (r.source === 'running') return t('It still runs on {host}: shut it down there first, or migrate it.', { host: r.sourceName })
    if (r.source === 'unreachable' && !off[r.uuid]) return t('{host} does not answer: confirm that it is off.', { host: r.sourceName })
    return ''
  }

  async function run(r: ZFSReplica, what: 'start' | 'reverse') {
    busy = r.uuid
    try {
      const job = what === 'start' ? await ent.startZFSReplica(r.uuid, !!off[r.uuid]) : await ent.reverseZFSReplica(r.uuid)
      track(job, {
        success: what === 'start' ? t('{name} runs from its copy now', { name: r.name }) : t('{name} is replicated back to {host} now', { name: r.name, host: r.sourceName }),
        onSuccess: () => {
          void load()
          onchange?.()
        },
      })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Could not do it'), detail: errorText(e) })
    } finally {
      busy = ''
    }
  }

  const SOURCE = { running: 'runs on {host}', stopped: 'shut off on {host}', gone: 'no longer on {host}', unreachable: '{host} does not answer' }
</script>

{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if list.length}
  <section class="replicas">
    <h3>{t('Copies of machines from other hosts')}</h3>
    <p class="muted">{t('If a host fails, its machine can start here from the last copy. What it wrote after that copy is lost.')}</p>
    {#each list as r (r.uuid)}
      {@const why = blocked(r)}
      <div class="rep ui-panel">
        <div class="main">
          <strong>{#if r.here}<a href={machineHref(r.uuid)}>{r.name}</a>{:else}{r.name}{/if}</strong>
          <span class="muted">{t(SOURCE[r.source], { host: r.sourceName })}</span>
          {#if r.disks.length}<span class="muted">{t('Last copy: {time}', { time: new Date(Math.min(...r.disks.map((d) => Date.parse(d.synced)))).toLocaleString() })}</span>{/if}
        </div>
        {#if r.source === 'unreachable' && !r.here && session.can('admin')}
          <label class="ui-switch"><input type="checkbox" bind:checked={off[r.uuid]} /> {t('{host} is off, or cut from the network and storage', { host: r.sourceName })}</label>
        {/if}
        <div class="acts">
          {#if !r.here}
            <button class="ui-btn sm" disabled={!!why || busy === r.uuid} onclick={() => run(r, 'start')}><Play size={14} /> {t('Start from the copy')}</button>
            {#if why}<span class="muted">{why}</span>{/if}
          {:else if r.started && !r.reversed}
            {@const no = r.source === 'unreachable' ? t('{host} does not answer yet.', { host: r.sourceName }) : r.source === 'running' ? t('Shut it down on {host} first.', { host: r.sourceName }) : ''}
            <button class="ui-btn sm" disabled={!!no || !session.can('admin') || busy === r.uuid} onclick={() => run(r, 'reverse')}><ArrowRightLeft size={14} /> {t('Replicate back to {host}', { host: r.sourceName })}</button>
            <span class="muted">{no || t('The old copy on {host} is overwritten.', { host: r.sourceName })}</span>
          {/if}
        </div>
      </div>
    {/each}
  </section>
{/if}

<style>
  .replicas {
    display: flex;
    flex-direction: column;
    gap: 8px;
    margin-top: 16px;
  }
  .rep {
    display: flex;
    flex-direction: column;
    gap: 8px;
    padding: 12px;
  }
  .main,
  .acts {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
  }
  h3,
  p {
    margin: 0;
  }
</style>
