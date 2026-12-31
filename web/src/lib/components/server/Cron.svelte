<script lang="ts">
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, type Srv } from '../../servers.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  let { s }: { s: Srv } = $props()
  const all = new Ask(() => s.get<{ tables: { owner?: string; path?: string; text: string; jobs: number }[]; installed: boolean }>('/cron'))
  $effect(() => void all.load())
  let e = $state<{ owner: string; text: string } | null>(null)
  const HELP = '# m h  dom mon dow  command\n# 30 3 * * *  /usr/local/bin/backup.sh\n'
  const save = async () => (await s.change(() => s.put(`/cron/${encodeURIComponent(e!.owner)}`, { text: e!.text }), t('Saved'))) && ((e = null), void all.load())
</script>

<div class="bar"><p class="muted small">{t('Commands that cron runs. Timers of systemd are under Services.')} <a href={s.href('services')} onclick={router.link}>{t('Services')}</a></p>
  <button class="ui-btn sm primary" onclick={() => (e = { owner: 'root', text: list(all.data?.tables).find((x) => x.owner === 'root')?.text ?? HELP })}>{t('Edit root’s table')}</button></div>
<Wait ask={all}>
  {#snippet children(d)}
    {#if !d.installed}<div class="ui-panel card">{t('cron is not installed on this server; timers work without it.')}</div>{/if}
    {#each list(d.tables) as x (x.owner ?? x.path)}
      <section class="ui-panel card">
        <div class="card-head"><h3>{x.owner ? t('Table of {name}', { name: x.owner }) : x.path} <span class="tag">{t('{n} jobs', { n: x.jobs })}</span></h3>
          {#if x.owner}<button class="ui-btn sm" onclick={() => (e = { owner: x.owner!, text: x.text })}>{t('Edit')}</button>{:else}<a class="ui-btn sm" href={s.href('files' + x.path)} onclick={router.link}>{t('Edit file')}</a>{/if}</div>
        <pre class="code">{x.text.trim()}</pre>
      </section>
    {:else}<p class="muted">{t('Nothing is scheduled')}</p>{/each}
  {/snippet}
</Wait>
<Dialog open={!!e} title={t('Table of {name}', { name: e?.owner })} width={720} onclose={() => (e = null)}>
  {#if e}<div class="deck-form"><label class="ui-field"><span class="label">{t('User')}</span><input class="ui-input" bind:value={e.owner} /></label><textarea class="ui-input mono" rows="14" spellcheck="false" bind:value={e.text} aria-label={t('Table')}></textarea><p class="hint">{t('Minute, hour, day, month, weekday, then the command.')}</p></div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (e = null)}>{t('Cancel')}</button><button class="ui-btn primary" onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
