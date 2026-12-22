<script lang="ts">
  // A libvirt container's limits, rights and program (#65).
  import Save from '@lucide/svelte/icons/save'
  import RefreshCw from '@lucide/svelte/icons/refresh-cw'
  import { api, errorText, type ContainerSet } from '../api'
  import { t } from '../i18n.svelte'
  import { parseEnv, splitCommand } from '../newmachine'
  import { list } from '../reply'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  let { uuid, name, active, onsaved }: { uuid: string; name: string; active: boolean; onsaved: () => void } = $props()
  let set = $state<ContainerSet | null>(null)
  let memGiB = $state(1)
  let env = $state('')
  let command = $state('')
  let had = $state('')
  let error = $state('')
  let busy = $state(false)
  let log = $state<string | null>(null)
  let admin = $derived(session.can('admin'))

  async function load() {
    try {
      const s = await api.containerSet(uuid)
      set = { ...s, gpus: list(s.gpus), hostGpus: list(s.hostGpus) }
      memGiB = s.memoryMiB / 1024
      env = Object.entries(s.app?.env ?? {}).map(([k, v]) => `${k}=${v}`).join('\n')
      command = (s.app?.command ?? []).map((x) => (/[\s"']/.test(x) ? JSON.stringify(x) : x)).join(' ')
      had = state()
      error = ''
      if (s.app && session.can('operator')) void loadLog()
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void uuid
    void load()
  })
  async function loadLog() {
    try {
      log = await api.containerLog(uuid)
    } catch (e) {
      log = errorText(e)
    }
  }
  const state = () => JSON.stringify([$state.snapshot(set), memGiB, env, command])
  let problem = $derived.by(() => {
    if (!set) return ''
    if (!(set.cpus >= 1) || set.cpus > set.hostCpus) return t('The host has {n} CPUs; choose 1 to {n}.', { n: set.hostCpus })
    if (!(memGiB * 1024 >= 64) || (set.hostMemoryMiB && memGiB * 1024 > set.hostMemoryMiB)) return t('Memory: between 64 MiB and the host\'s {n} GiB.', { n: Math.floor(set.hostMemoryMiB / 1024) })
    if (set.app && parseEnv(env) === null) return t('Write each variable as NAME=value, one per line.')
    return ''
  })
  let dirty = $derived(set !== null && state() !== had)

  async function save() {
    if (!set || problem) return
    busy = true
    try {
      const words = splitCommand(command)
      const r = await api.saveContainerSet(uuid, {
        ...$state.snapshot(set), memoryMiB: Math.round(memGiB * 1024), cpuWeight: set.cpuWeight || undefined, ioWeight: set.ioWeight || undefined,
        app: set.app ? { ...$state.snapshot(set.app), env: parseEnv(env) ?? {}, command: words.length ? words : undefined } : undefined,
      })
      toasts.push({ kind: 'info', title: t('{name} saved', { name }), detail: r.appliesOnNextBoot ? t('Part of it counts from its next start.') : undefined })
      await load()
      onsaved()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) })
    } finally {
      busy = false
    }
  }
  const toggle = (id: string) => set && (set.gpus = set.gpus.includes(id) ? set.gpus.filter((x) => x !== id) : [...set.gpus, id])
</script>

{#if error}
  <div class="ui-error-box">{error}</div>
{:else if !set}
  <p class="muted">{t('Loading…')}</p>
{:else}
  <section class="ui-panel box">
    <h2>{t('Limits')}</h2>
    <div class="two">
      <label class="ui-field"><span class="label">{t('CPUs')}</span><input class="ui-input" type="number" min="1" max={set.hostCpus} bind:value={set.cpus} disabled={!admin} /></label>
      <label class="ui-field"><span class="label">{t('Memory (GiB)')}</span><input class="ui-input" type="number" min="0.0625" step="0.0625" bind:value={memGiB} disabled={!admin} /></label>
      <label class="ui-field"><span class="label">{t('CPU weight')}</span><input class="ui-input" type="number" min="2" max="10000" placeholder="1024" bind:value={set.cpuWeight} disabled={!admin} />
        <span class="hint">{t('Its share when the host is busy; empty is normal.')}</span></label>
      <label class="ui-field"><span class="label">{t('Disk weight')}</span><input class="ui-input" type="number" min="100" max="1000" placeholder="100" bind:value={set.ioWeight} disabled={!admin} />
        <span class="hint">{t('Counts with the BFQ disk scheduler.')}</span></label>
    </div>
  </section>

  {#if set.app}
    <section class="ui-panel box">
      <h2>{t('Program')}</h2>
      <p class="muted">{t('Image')} <span class="mono">{set.image}</span>{#if set.ports?.length} · {t('Ports')} <span class="mono">{set.ports.join(', ')}</span>{/if}</p>
      <div class="two">
        <label class="ui-field"><span class="label">{t('When it ends')}</span>
          <select class="ui-input" bind:value={set.app.restart} disabled={!admin}>
            <option value="always">{t('Start it again')}</option><option value="on-failure">{t('Start it again after an error')}</option><option value="no">{t('Stop the container')}</option>
          </select></label>
        {#if set.app.command?.length}
          <label class="ui-field"><span class="label">{t('Command')}</span><input class="ui-input mono" bind:value={command} disabled={!admin} /></label>
        {/if}
      </div>
      {#if session.can('operator')}
        <label class="ui-field"><span class="label">{t('Variables')}</span><textarea class="ui-input mono" rows="5" bind:value={env} placeholder="POSTGRES_PASSWORD=…" disabled={!admin} spellcheck="false"></textarea></label>
      {/if}
    </section>
  {/if}

  <section class="ui-panel box">
    <h2>{t('Rights')}</h2>
    <label class="ui-switch"><input type="checkbox" bind:checked={set.nesting} disabled={!admin} /> {t('Run containers inside it (Docker, Podman)')}</label>
    {#if set.nesting}<p class="warn">{t('Its programs may then do far more: the host\'s security profile is off for it. Its root is still an unprivileged user on the host. Only for systems you trust.')}</p>{/if}
    {#each set.hostGpus as g (g.id)}
      <label class="ui-switch"><input type="checkbox" checked={set.gpus.includes(g.id)} disabled={!admin} onchange={() => toggle(g.id)} /> {g.name} <span class="mono muted">{g.id}</span></label>
    {:else}
      <p class="muted">{t('This host has no graphics card that containers could share (a card given to machines does not count).')}</p>
    {/each}
  </section>

  <div class="bar">
    <button class="ui-btn primary" disabled={!admin || busy || !dirty || !!problem} title={session.why('admin')} onclick={() => void save()}><Save size={14} /> {t('Save')}</button>
    <span class="muted">{problem || (active ? t('Limits count at once, the rest from the next start.') : '')}</span>
  </div>

  {#if log !== null}
    <section class="ui-panel box">
      <h2>{t('Output')} <button class="ui-btn sm ghost" onclick={() => void loadLog()} title={t('Refresh')}><RefreshCw size={13} /></button></h2>
      <pre class="mono">{log || t('Nothing yet.')}</pre>
    </section>
  {/if}
{/if}

<style>
  .box { display: flex; flex-direction: column; gap: 12px; padding: 16px 18px; margin-bottom: 14px; }
  h2 { display: flex; align-items: center; gap: 8px; margin: 0; font-size: 14.5px; }
  .two { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 12px; }
  .muted { margin: 0; color: var(--text-3); font-size: 12.5px; }
  .warn { margin: 0; color: var(--warn); font-size: 13px; }
  .bar { display: flex; align-items: center; gap: 12px; margin-bottom: 14px; }
  pre { margin: 0; max-height: 420px; overflow: auto; font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; }
</style>
