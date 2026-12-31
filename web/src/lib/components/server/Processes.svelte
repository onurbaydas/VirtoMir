<script lang="ts">
  import { session } from '../../session.svelte'
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { Ask, span, type Process, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  let { s }: { s: Srv } = $props()
  const ps = new Ask(async () => list((await s.get<{ processes: Process[] }>('/processes')).processes))
  let live = $state(true)
  let q = $state('')
  let by = $state<'cpuPercent' | 'memoryBytes' | 'pid'>('cpuPercent')
  $effect(() => {
    void ps.load()
    const id = setInterval(() => live && !document.hidden && !ps.busy && void ps.load(), 4000)
    return () => clearInterval(id)
  })
  let shown = $derived((ps.data ?? []).filter((p) => !q || `${p.command} ${p.user} ${p.pid}`.toLowerCase().includes(q.toLowerCase())).sort((a, b) => (by === 'pid' ? a.pid - b.pid : b[by] - a[by])))
  let one = $state<Process | null>(null)
  let nice = $state(0)
  const signal = async (sig: string) => (await s.change(() => s.post(`/processes/${one!.pid}/signal`, { signal: sig }), t('Done'))) && ((one = null), void ps.load())
</script>

<div class="bar">
  <div class="right">
    <input class="ui-input" type="search" bind:value={q} placeholder={t('Search…')} aria-label={t('Search')} />
    <select class="ui-input" bind:value={by} aria-label={t('Sort by')}><option value="cpuPercent">{t('CPU')}</option><option value="memoryBytes">{t('Memory')}</option><option value="pid">PID</option></select>
  </div>
  <label class="small"><input type="checkbox" bind:checked={live} /> {t('Keep up to date')}</label>
</div>
<Wait ask={ps}>
  {#snippet children()}
    <div class="ui-panel"><table class="t">
      <thead><tr><th>PID</th><th>{t('User')}</th><th>{t('CPU')}</th><th>{t('Memory')}</th><th>{t('Running for')}</th><th>{t('Command')}</th></tr></thead>
      <tbody>
        {#each shown.slice(0, 300) as p (p.pid)}
          <tr>
            <td>{#if session.can('admin')}<button class="ui-btn sm ghost mono" onclick={() => ((one = p), (nice = p.nice))}>{p.pid}</button>{:else}<span class="mono">{p.pid}</span>{/if}</td>
            <td class="small">{p.user}</td><td class="mono small">{p.cpuPercent.toFixed(1)}%</td><td class="mono small">{formatBytes(p.memoryBytes)}</td>
            <td class="small">{span(p.seconds)}</td><td class="mono small cmd" title={p.command}>{p.command}</td>
          </tr>
        {/each}
      </tbody>
    </table></div>
  {/snippet}
</Wait>
<Dialog open={!!one} title={t('Process {pid}', { pid: one?.pid })} width={640} onclose={() => (one = null)}>
  {#if one}
    <div class="deck">
      <p class="mono small wrap">{one.command}</p>
      <dl><dt>{t('User')}</dt><dd>{one.user}</dd><dt>{t('Parent')}</dt><dd class="mono">{one.parent}</dd><dt>{t('Threads')}</dt><dd>{one.threads}</dd></dl>
      <div class="right">
        <ConfirmButton label={t('End')} confirm={t('Ask it to end')} run={() => signal('TERM')} />
        <ConfirmButton label={t('Kill')} confirm={t('End it at once; unsaved work is lost')} run={() => signal('KILL')} />
        {#if !s.windows}
          <button class="ui-btn sm" onclick={() => signal('HUP')}>{t('Reload (HUP)')}</button>
          <button class="ui-btn sm" onclick={() => signal('STOP')}>{t('Pause')}</button><button class="ui-btn sm" onclick={() => signal('CONT')}>{t('Resume')}</button>
        {/if}
      </div>
      {#if !s.windows}
        <label class="ui-field"><span class="label">{t('Priority: {n} (−20 first, 19 last)', { n: nice })}</span><input type="range" min="-20" max="19" bind:value={nice} /></label>
        <button class="ui-btn sm" disabled={nice === one.nice} onclick={() => s.change(() => s.put(`/processes/${one!.pid}/priority`, { nice }), t('Saved'))}>{t('Save')}</button>
      {/if}
    </div>
  {/if}
</Dialog>

<style>
  .cmd { max-width: 520px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .wrap { word-break: break-all; }
</style>
