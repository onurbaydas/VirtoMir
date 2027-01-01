<script lang="ts">
  // The databases inside a backup: a whole one or a single table as a file (docs/instant.md).
  import Download from '@lucide/svelte/icons/download'
  import { errorText } from '../api'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { ENGINES, instant, type BackupLook } from '../instant'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let { look, host, onclose }: { look: BackupLook; host?: string; onclose: () => void } = $props()

  let open = $state('') // the database whose tables are shown
  let tables = $state<string[] | null>(null)
  let search = $state('')
  let error = $state('')
  let shown = $derived((tables ?? []).filter((x) => x.toLowerCase().includes(search.trim().toLowerCase())))

  async function show(engine: string, db: string) {
    const key = `${engine}/${db}`
    open = open === key ? '' : key
    tables = null
    search = error = ''
    if (!open) return
    try {
      const got = await instant.tables(look.id, engine, db, host)
      if (open === key) tables = got
    } catch (e) {
      error = errorText(e)
    }
  }
</script>

<Dialog open title={t('Databases in the backup')} subtitle={`${look.machine.domain}, ${new Date(look.machine.created).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}`} {onclose}>
  <p class="text">{t('The backup runs as a machine without a network. Take what you need; it is thrown away an hour after the last download, and the backup stays as it is.')}</p>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#each look.found as f (f.engine)}
    <h3>{ENGINES[f.engine] ?? f.engine} <span class="muted">{f.version}</span></h3>
    {#each f.databases as d (d.name)}
      <div class="row">
        <span class="name">{d.name}</span>
        <span class="muted">{formatBytes(d.sizeBytes)}</span>
        <button class="ui-btn sm ghost" aria-expanded={open === `${f.engine}/${d.name}`} onclick={() => show(f.engine, d.name)}>{f.engine === 'mongodb' ? t('Collections…') : t('Tables…')}</button>
        <a class="ui-btn sm" href={instant.dumpURL(look.id, f.engine, d.name, '', host)} download><Download size={14} /> {t('Download')}</a>
      </div>
      {#if open === `${f.engine}/${d.name}`}
        <div class="tables">
          {#if tables}
            {#if tables.length > 12}<input class="ui-input" type="search" placeholder={t('Search')} aria-label={t('Search')} bind:value={search} />{/if}
            {#each shown as x (x)}
              <div class="row"><span class="name">{x}</span><a class="ui-btn sm ghost" href={instant.dumpURL(look.id, f.engine, d.name, x, host)} download aria-label={t('Download {name}', { name: x })}><Download size={14} /></a></div>
            {:else}<p class="muted">{t('Nothing here.')}</p>{/each}
          {:else if !error}<p class="muted">{t('Loading…')}</p>{/if}
        </div>
      {/if}
    {:else}<p class="muted">{f.error ? t('It is installed but does not answer: {why}', { why: f.error }) : t('It has no databases of its own.')}</p>{/each}
  {/each}
  {#snippet footer()}
    <ConfirmButton label={t('Done, throw the machine away')} confirm={t('Running downloads stop. Throw it away?')} failure={t('Not deleted')}
      run={async () => { await instant.discard(look.id, host); onclose() }} />
    <button class="ui-btn primary" onclick={onclose}>{t('Close')}</button>
  {/snippet}
</Dialog>

<style>
  .text {
    margin: 0 0 12px;
    color: var(--text-2);
    font-size: 13px;
  }
  h3 {
    margin: 14px 0 4px;
    font-size: 14px;
  }
  .row {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 6px 0;
    border-top: 1px solid var(--border);
  }
  .name {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .tables {
    max-height: 260px;
    overflow: auto;
    margin: 0 0 8px 16px;
  }
</style>
