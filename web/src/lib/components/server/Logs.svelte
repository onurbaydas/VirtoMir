<script lang="ts">
  import { session } from '../../session.svelte'
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, LOG_LEVELS, type LogEntry, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  let { s, unit }: { s: Srv; unit: string } = $props()
  let from = $state<'journal' | 'files'>('journal')
  let level = $state(-1)
  let text = $state('')
  let since = $state('')
  let follow = $state(true)
  let rows = $state.raw<LogEntry[]>([])
  let cursor = ''
  let error = $state('')
  let box = $state<HTMLDivElement>()
  let round = 0

  async function read(fresh: boolean) {
    const mine = ++round
    const q = new URLSearchParams({ lines: '400' })
    if (unit) q.set('unit', unit)
    if (level >= 0) q.set('priority', String(level))
    if (text) q.set('text', text)
    if (since) q.set('since', since)
    if (!fresh && cursor) q.set('after', cursor)
    try {
      const r = await s.get<{ entries: LogEntry[]; cursor: string }>(`/journal?${q}`)
      if (mine !== round) return
      const end = !box || box.scrollHeight - box.scrollTop - box.clientHeight < 60
      rows = fresh ? list(r.entries) : [...rows, ...list(r.entries)].slice(-4000)
      cursor = r.cursor || cursor
      error = ''
      if (end || fresh) requestAnimationFrame(() => box && (box.scrollTop = box.scrollHeight))
    } catch (e) {
      if (mine === round) error = e instanceof Error ? e.message : String(e)
    }
  }
  $effect(() => {
    if (from !== 'journal') return
    void [unit, level, since]
    cursor = ''
    void read(true)
    const id = setInterval(() => follow && !document.hidden && void read(false), 3000)
    return () => (clearInterval(id), void round++)
  })

  const files = new Ask(async () => list((await s.get<{ files: { path: string; sizeBytes: number; changed: string }[] }>('/logfiles')).files))
  let file = $state('')
  const tail = new Ask(async () => (await s.get<{ text: string }>(`/logfiles/tail?${new URLSearchParams({ path: file, text, lines: '1000' })}`)).text)
  $effect(() => {
    if (from === 'files') void files.load()
  })
  $effect(() => {
    if (from !== 'files' || !file) return
    void tail.load()
    const id = setInterval(() => follow && !document.hidden && void tail.load(), 3000)
    return () => clearInterval(id)
  })
  const size = new Ask(async () => (await s.get<{ text: string }>('/journal/size')).text)
  $effect(() => {
    if (!s.windows && session.can('admin')) void size.load()
  })
</script>

<div class="bar">
  <div class="right">
    {#if !s.windows && session.can('admin')}<select class="ui-input" bind:value={from} aria-label={t('Source')}><option value="journal">{t('Journal')}</option><option value="files">{t('Files in /var/log')}</option></select>{/if}
    {#if from === 'journal'}
      <select class="ui-input" bind:value={level} aria-label={t('Level')}><option value={-1}>{t('Every level')}</option><option value={3}>{t('Errors')}</option><option value={4}>{t('Warnings and errors')}</option><option value={5}>{t('Notices and worse')}</option></select>
      {#if !s.windows}<select class="ui-input" bind:value={since} aria-label={t('Since')}><option value="">{t('Any time')}</option><option value="-1h">{t('Last hour')}</option><option value="today">{t('Today')}</option><option value="-7d">{t('Last 7 days')}</option></select>{/if}
    {/if}
    <form onsubmit={(e) => (e.preventDefault(), from === 'journal' ? ((cursor = ''), void read(true)) : void tail.load())}><input class="ui-input" type="search" bind:value={text} placeholder={t('Search in the log…')} aria-label={t('Search in the log…')} /></form>
  </div>
  <label class="small"><input type="checkbox" bind:checked={follow} /> {t('Follow')}</label>
</div>
{#if unit && from === 'journal'}<p class="small">{t('Only {unit}', { unit })} · <a href={s.href('logs')} onclick={router.link}>{t('Show everything')}</a></p>{/if}
{#if error && from === 'journal'}<div class="ui-error-box">{error}</div>{/if}

{#if from === 'journal'}
  <div class="log ui-panel" bind:this={box}>
    {#each rows as r, i (i)}
      <div class="l {r.priority <= 3 ? 'err' : r.priority === 4 ? 'warn' : ''}" title={LOG_LEVELS[r.priority]}><span class="muted">{new Date(r.time).toLocaleString()}</span> <b>{r.source}</b> {r.message}</div>
    {:else}<p class="muted">{t('Nothing found')}</p>{/each}
  </div>
  {#if size.data}<p class="small muted">{size.data} <ConfirmButton label={t('Shrink to 200 MiB')} confirm={t('Delete the oldest entries')} run={async () => (await s.change(() => s.post('/journal/shrink', { mib: 200 }), t('Done'))) && void size.load()} /></p>{/if}
{:else}
  {#if files.error}<div class="ui-error-box">{files.error}</div>{/if}
  <select class="ui-input" bind:value={file} aria-label={t('File')}><option value="">{t('Choose a file')}</option>{#each files.data ?? [] as f (f.path)}<option value={f.path}>{f.path} ({formatBytes(f.sizeBytes)})</option>{/each}</select>
  {#if tail.error}<div class="ui-error-box">{tail.error}</div>{/if}
  {#if file}<pre class="log ui-panel">{tail.data ?? ''}</pre>{/if}
{/if}

<style>
  .log { height: 62vh; overflow: auto; padding: 8px 10px; margin: 8px 0; font: 12px/1.5 var(--font-mono); }
  .l { white-space: pre-wrap; word-break: break-word; }
  .err { color: var(--danger); }
  .warn { color: var(--warn); }
</style>
