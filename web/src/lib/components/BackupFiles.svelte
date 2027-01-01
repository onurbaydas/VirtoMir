<script lang="ts">
  // The files inside a backup, folder by folder (docs/instant.md).
  import Download from '@lucide/svelte/icons/download'
  import FileText from '@lucide/svelte/icons/file-text'
  import Folder from '@lucide/svelte/icons/folder'
  import { errorText } from '../api'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { instant, type BackupLook, type InsideFile } from '../instant'

  let { look, host }: { look: BackupLook; host?: string } = $props()

  let dir = $state('/')
  let files = $state<InsideFile[] | null>(null)
  let error = $state('')
  let search = $state('')
  let shown = $derived((files ?? []).filter((f) => f.name.toLowerCase().includes(search.trim().toLowerCase())))
  let crumbs = $derived(dir.split('/').filter(Boolean).map((n, i, a) => ({ n, p: '/' + a.slice(0, i + 1).join('/') })))

  async function go(p: string) {
    error = ''
    files = null
    dir = p
    search = ''
    try {
      const got = await instant.folder(look.id, p, host)
      if (dir === p) files = got
    } catch (e) {
      if (dir === p) error = errorText(e)
    }
  }
  $effect(() => {
    void go('/')
  })
</script>

<p class="crumbs"><button onclick={() => go('/')}>/</button>{#each crumbs as c (c.p)}<button onclick={() => go(c.p)}>{c.n}</button>/{/each}</p>
{#if error}<div class="ui-error-box">{error}</div>{/if}
{#if files && files.length > 12}<input class="ui-input" type="search" placeholder={t('Search')} aria-label={t('Search')} bind:value={search} />{/if}
<div class="list">
  {#if files}
    {#each shown as f (f.path)}
      {@const isDir = f.type === 'folder' || f.folder}
      <div class="row">
        {#if isDir}<button class="name open" onclick={() => go(f.path)}><Folder size={14} /> {f.name}</button>
        {:else}<span class="name"><FileText size={14} /> {f.name}</span><span class="muted">{formatBytes(f.sizeBytes)}</span>{/if}
        {#if isDir ? f.type === 'folder' && !look.windows : f.type !== 'other'}
          <a class="ui-btn sm ghost" href={instant.fileURL(look.id, f.path, isDir, host)} download title={isDir ? t('The folder and everything in it, as .tar.gz') : undefined} aria-label={t('Download {name}', { name: f.name })}><Download size={14} /></a>
        {/if}
      </div>
    {:else}<p class="muted">{search ? t('Nothing here.') : t('This folder is empty.')}</p>{/each}
  {:else if !error}<p class="muted">{t('Loading…')}</p>{/if}
</div>

<style>
  .crumbs {
    margin: 0 0 8px;
    font-family: var(--font-mono);
    overflow-wrap: anywhere;
  }
  button {
    padding: 2px 4px;
    border: 0;
    background: none;
    color: inherit;
    font: inherit;
    cursor: pointer;
  }
  button:hover {
    text-decoration: underline;
  }
  .list {
    max-height: 46vh;
    overflow: auto;
  }
  .row {
    display: flex;
    align-items: center;
    gap: 10px;
    min-height: 36px;
    border-top: 1px solid var(--border);
  }
  .name {
    flex: 1;
    min-width: 0;
    padding: 2px 0;
    text-align: left;
    overflow-wrap: anywhere;
  }
  .open {
    font-weight: 600;
  }
  .muted {
    color: var(--text-2);
  }
</style>
