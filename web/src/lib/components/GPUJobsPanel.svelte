<script lang="ts">
  import Plus from '@lucide/svelte/icons/plus'
  import { cluster } from '../cluster.svelte'
  import { gpuwork, whyNot, words, type GPUJob, type GPUJobs, type GPUJobState, type GPUJobWish } from '../gpuwork'
  import { t } from '../i18n.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let x = $state<GPUJobs | null>(null)
  let error = $state('')
  let form = $state<(Omit<GPUJobWish, 'command' | 'env'> & { command: string; env: string; anywhere: boolean; error: string; busy: boolean }) | null>(null)
  let log = $state<{ job: GPUJob; text: string } | null>(null)
  async function load() {
    try {
      x = await gpuwork.jobs()
      error = ''
      if (log && open(log.job)) await show(log.job)
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void load()
    const poll = setInterval(() => !document.hidden && void load(), 4000)
    return () => clearInterval(poll)
  })

  const STATE: Record<GPUJobState, [string, string]> = { waiting: [t('waiting'), 'off'], fetching: [t('downloading its image'), 'warn'], running: [t('running'), 'warn'], done: [t('done'), ''], failed: [t('failed'), 'drop'], cancelled: [t('stopped'), 'off'] }
  const open = (j: GPUJob) => j.state === 'waiting' || j.state === 'running' || j.state === 'fetching'
  const mine = (j: GPUJob) => session.can('admin') || j.by === session.info?.user
  const cardName = (a: string) => x?.cards.find((c) => c.address === a)?.name ?? a
  const suits = $derived(x?.cards.filter((c) => c.usable || c.machine) ?? [])
  let may = $derived(session.can('operator') && (suits.length > 0 || cluster.clustered))
  const when = (s?: string) => (s && !s.startsWith('0001') ? new Date(s).toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' }) : '')
  function why(j: GPUJob): string {
    const s = j.message ?? ''
    if (!s) return j.state === 'failed' && j.exitCode ? t('It ended with exit code {n}', { n: j.exitCode }) : ''
    const behind = /^it waits behind (.+)$/.exec(s)
    if (behind) return t('Waits behind {name}', { name: behind[1] })
    const used = /^the GPU is used by (.+)$/.exec(s)
    if (used) return t('The GPU is used by {who}', { who: used[1].replace('the model server', t('the model server')).replace(/the job /g, '').replace(/the machine /g, '') })
    return ({ 'not enough GPUs are free': t('Not enough GPUs are free'), 'it ran longer than it may': t('It ran longer than it may'), 'its container was deleted': t('Its container was deleted'), 'this host no longer has the GPUs it needs': t('This host no longer has the GPUs it needs') } as Record<string, string>)[s] ?? s
  }

  const fresh = () => (form = { name: '', image: '', command: '', env: '', gpus: 1, minCardMiB: 0, memoryMiB: 0, cpus: 0, folder: '', maxMinutes: 0, urgent: false, anywhere: cluster.clustered, error: '', busy: false })
  async function save(ev: SubmitEvent) {
    ev.preventDefault()
    const f = form!
    f.busy = true
    f.error = ''
    const { command, env, anywhere, error: _e, busy: _b, ...rest } = $state.snapshot(f)
    try {
      const j = await gpuwork.add({ ...rest, command: words(command), env: env.split('\n').map((l) => l.trim()).filter(Boolean) }, anywhere)
      const there = j.hostId ? cluster.members.find((n) => n.id === j.hostId)?.name : ''
      toasts.push({ kind: 'info', title: there ? t('{name} is in the queue of {host}', { name: j.name, host: there }) : t('{name} is in the queue', { name: j.name }) })
      form = null
      void load()
    } catch (e) {
      f.error = errorText(e)
      f.busy = false
    }
  }
  async function show(job: GPUJob) {
    try {
      const text = await gpuwork.logs(job.id)
      log = { job: x?.jobs.find((j) => j.id === job.id) ?? job, text }
    } catch (e) {
      log = { job, text: errorText(e) }
    }
  }
  const stop = async (j: GPUJob) => {
    await gpuwork.stop(j.id)
    await load()
  }
</script>

{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if x}
  <div class="bar"><div>{#each x.cards as c (c.address)}<p class="small"><span class="dot" class:up={c.usable && !c.job && !c.models} class:warn={c.usable && (c.job || c.models)}></span><strong>{c.name}</strong> <span class="muted">{!c.usable ? whyNot(c) : c.job ? t('works on {name}', { name: c.job }) : c.models ? t('has the language models') : t('free')}</span></p>{:else}<p class="muted">{t('This host has no GPU.')}</p>{/each}</div>
    <button class="ui-btn primary" disabled={!may} title={session.can('operator') ? t('No GPU of this host can be used') : session.why('operator')} onclick={fresh}><Plus size={14} /> {t('New job')}</button></div>
  {#if x.jobs.length}
    <div class="ui-panel"><table class="t"><thead><tr><th>{t('Job')}</th><th>{t('State')}</th><th>{t('Started')}</th><th>{t('By')}</th><th></th></tr></thead><tbody>
      {#each x.jobs as j (j.id)}<tr>
        <td><strong>{j.name}</strong>{#if j.urgent} <span class="pill warn">{t('first')}</span>{/if}<br /><span class="small muted mono">{j.image.replace(/^docker\.io\/(library\/)?/, '')}</span></td>
        <td><span class="pill {STATE[j.state][1]}">{STATE[j.state][0]}</span><br /><span class="small muted">{why(j) || (j.state === 'running' ? j.cards.map(cardName).join(', ') : '')}</span></td>
        <td class="small">{when(j.started)}{#if when(j.finished)}<br /><span class="muted">{t('until {time}', { time: when(j.finished) })}</span>{/if}</td><td class="small">{j.by}</td>
        <td class="right-cell">{#if j.started && when(j.started) && session.can('operator')}<button class="ui-btn sm" onclick={() => show(j)}>{t('Output')}</button>{/if}
          {#if mine(j)}{#if open(j)}<ConfirmButton label={t('Stop')} confirm={t('Stop the job?')} failure={t('Not done')} run={() => stop(j)} />{:else}<ConfirmButton label={t('Remove')} confirm={t('Remove with its output?')} failure={t('Not done')} run={() => stop(j)} />{/if}{/if}</td>
      </tr>{/each}
    </tbody></table></div>
  {:else}<div class="ui-panel card"><p>{t('No jobs yet. A job is a container that needs a GPU: training, rendering, converting videos. It starts as soon as a card is free.')}</p></div>{/if}
{/if}

<Dialog open={!!form} title={t('New GPU job')} onclose={() => (form = null)}>
  {#if form}<form class="deck-form" id="gpujob" onsubmit={save}>
    <label>{t('Image')}<input class="ui-input" bind:value={form.image} placeholder="pytorch/pytorch:latest" required /></label>
    <label>{t('Command')}<input class="ui-input mono" bind:value={form.command} placeholder="python /data/train.py" /><span class="hint">{t('Empty: what the image does by itself.')}</span></label>
    <label>{t('Folder that stays')}<input class="ui-input" bind:value={form.folder} placeholder="training" pattern="[a-z0-9][a-z0-9_.\-]*" maxlength="40" /><span class="hint">{t('The job finds it at /data. Jobs that name the same folder share it. Everything else is gone when the job is removed.')}</span></label>
    {#if cluster.clustered}<label class="check"><input type="checkbox" bind:checked={form.anywhere} /> {t('On whichever host can start it first')}</label>{/if}
    <details><summary>{t('More')}</summary><div class="deck-form">
      <label>{t('Name')}<input class="ui-input" bind:value={form.name} maxlength="80" /></label>
      <div class="row"><label>{t('GPUs')}<input class="ui-input" type="number" min="1" max="16" bind:value={form.gpus} required /></label>
        <label>{t('Card memory at least')}<select class="ui-input" bind:value={form.minCardMiB}><option value={0}>{t('any')}</option>{#each [8, 12, 16, 24, 48, 80] as g (g)}<option value={g * 1000}>{g} GB</option>{/each}</select></label></div>
      <div class="row"><label>{t('Memory (MiB, 0: no limit)')}<input class="ui-input" type="number" min="0" bind:value={form.memoryMiB} required /></label>
        <label>{t('CPUs (0: no limit)')}<input class="ui-input" type="number" min="0" step="0.5" bind:value={form.cpus} required /></label></div>
      <label>{t('Stop after minutes (0: never)')}<input class="ui-input" type="number" min="0" bind:value={form.maxMinutes} required /></label>
      <label>{t('Environment variables, one per line')}<textarea class="ui-input mono" rows="3" bind:value={form.env} placeholder="EPOCHS=10"></textarea></label>
      {#if session.can('admin')}<label class="check"><input type="checkbox" bind:checked={form.urgent} /> {t('Before all others')}</label>{/if}
    </div></details>
    {#if form.error}<p class="problem">{form.error}</p>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="gpujob" disabled={form?.busy}>{t('Put in the queue')}</button>{/snippet}
</Dialog>

<Dialog open={!!log} title={log?.job.name ?? ''} width={860} onclose={() => (log = null)}>
  {#if log}<pre class="out">{log.text || t('Nothing yet.')}</pre>{/if}
</Dialog>

<style>
  .check { display: flex; gap: 8px; align-items: center; }
  .out { font: 12px var(--font-mono); max-height: 60vh; overflow: auto; white-space: pre-wrap; margin: 0; }
  .bar p { margin: 0 0 4px; }
</style>
