<script lang="ts">
  import { session } from '../../session.svelte'
  import RefreshCw from '@lucide/svelte/icons/refresh-cw'
  import { ago, formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { Ask, type Package, type Srv, type Updates } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Wait from './Wait.svelte'
  let { s, reload }: { s: Srv; reload: () => void } = $props()
  let view = $state<'updates' | 'installed' | 'search' | 'sources'>('updates')
  let operates = $derived(session.operatesServer(s.id))
  let fresh = false
  const updates = new Ask(() => s.get<Updates>(`/packages/updates${fresh ? '?refresh=true' : ''}`))
  const installed = new Ask(async () => list((await s.get<{ packages: Package[] }>('/packages')).packages))
  const repos = new Ask(async () => list((await s.get<{ repositories: { id: string; name: string; file: string; enabled: boolean }[] }>('/repositories')).repositories))
  let q = $state('')
  const found = new Ask(async () => list((await s.get<{ packages: Package[] }>(`/packages/search?q=${encodeURIComponent(q)}`)).packages))
  $effect(() => {
    if (view === 'updates') void updates.load()
    if (view === 'installed') void installed.load()
    if (view === 'sources') void repos.load()
  })
  const refresh = async () => {
    fresh = true
    await updates.load()
    fresh = false
  }
  const again = () => (reload(), view === 'updates' ? updates.load() : view === 'installed' ? installed.load() : found.load())
  const job = (action: string, names: string[], done: string) => s.job(`/packages/${action}`, { names }, done, () => void again())
  let filtered = $derived((installed.data ?? []).filter((p) => !q || (p.name + ' ' + (p.summary ?? '')).toLowerCase().includes(q.toLowerCase())))
</script>

<nav class="tabs" aria-label={t('Packages')}>
  {#each [['updates', t('Updates')], ...(s.windows || !session.can('admin') ? [] : [['installed', t('Installed')], ['search', t('Find and install')], ['sources', t('Sources')]])] as [id, label] (id)}
    <button class:on={view === id} onclick={() => (view = id as typeof view)}>{label}</button>
  {/each}
</nav>

{#if view === 'updates'}
  <Wait ask={updates}>
    {#snippet children(u)}
      <div class="bar">
        <div>
          <p>{list(u.packages).length ? t('{n} updates wait, {m} of them for security', { n: u.packages.length, m: u.packages.filter((p) => p.security).length }) : t('Everything is up to date')}</p>
          {#if u.checked && !u.checked.startsWith('0001')}<p class="small muted">{t('Lists from {ago}', { ago: ago(Date.now() - Date.parse(u.checked)) })}</p>{/if}
        </div>
        <div class="right">
          <button class="ui-btn sm" disabled={updates.busy} onclick={refresh}><RefreshCw size={13} /> {updates.busy ? t('Looking…') : t('Look again')}</button>
          {#if operates && u.packages.some((p) => p.security)}<ConfirmButton label={t('Only security')} confirm={t('Install the security updates')} run={() => job('security', [], t('Security updates installed'))} />{/if}
          {#if operates && u.packages.length}<ConfirmButton label={t('Update all')} confirm={t('Install {n} updates', { n: u.packages.length })} run={() => job('upgrade', [], t('Updated'))} />{/if}
        </div>
      </div>
      {#if u.automatic && session.can('admin')}
        <label class="ui-field auto"><span class="label">{t('By itself, the server installs')}</span>
          <select class="ui-input" value={u.automatic} onchange={async (e) => (await s.change(() => s.put('/packages/automatic', { mode: e.currentTarget.value }), t('Saved')), void updates.load())}>
            <option value="off">{t('nothing')}</option><option value="security">{t('security updates')}</option><option value="all">{t('all updates')}</option>
          </select></label>
      {/if}
      {#if u.packages.length}
        <div class="ui-panel"><table class="t"><thead><tr><th>{t('Name')}</th><th>{t('Version')}</th><th></th></tr></thead><tbody>
          {#each u.packages as p (p.name)}
            <tr><td><strong>{p.name}</strong> {#if p.security}<span class="tag danger">{t('security')}</span>{/if}{#if p.summary}<br /><span class="small muted">{p.summary}</span>{/if}</td>
              <td class="mono small">{p.version ?? ''} {p.newVersion ? `→ ${p.newVersion}` : ''}</td>
              <td class="right-cell">{#if operates}<button class="ui-btn sm" onclick={() => job('upgrade', [p.name], t('{name} updated', { name: p.name }))}>{t('Update')}</button>{/if}</td></tr>
          {/each}
        </tbody></table></div>
      {/if}
      {#if !s.windows && session.can('admin')}<div class="right"><ConfirmButton label={t('Remove what nothing needs')} confirm={t('Remove packages that nothing needs any more')} run={() => job('autoremove', [], t('Cleaned up'))} /><ConfirmButton label={t('Empty the download cache')} confirm={t('Delete downloaded packages')} run={() => job('clean', [], t('Cleaned up'))} /></div>{/if}
    {/snippet}
  </Wait>
{:else if view === 'installed'}
  <input class="ui-input" type="search" bind:value={q} placeholder={t('Search…')} aria-label={t('Search')} />
  <Wait ask={installed}>
    {#snippet children(all)}
      <p class="small muted">{t('{n} packages', { n: all.length })}</p>
      <div class="ui-panel"><table class="t"><tbody>
        {#each filtered.slice(0, 200) as p (p.name)}
          <tr><td><strong>{p.name}</strong><br /><span class="small muted">{p.summary}</span></td><td class="mono small">{p.version}</td><td class="small">{p.sizeBytes ? formatBytes(p.sizeBytes) : ''}</td>
            <td class="right-cell"><ConfirmButton label={t('Remove')} confirm={t('Remove {name} and what needs it', { name: p.name })} run={() => job('remove', [p.name], t('{name} removed', { name: p.name }))} /></td></tr>
        {/each}
      </tbody></table></div>
    {/snippet}
  </Wait>
{:else if view === 'search'}
  <form class="right" onsubmit={(e) => (e.preventDefault(), void found.load())}><input class="ui-input" type="search" bind:value={q} placeholder="htop" aria-label={t('Search')} /><button class="ui-btn sm primary" disabled={!q.trim() || found.busy}>{found.busy ? t('Looking…') : t('Search')}</button></form>
  {#if found.error}<div class="ui-error-box">{found.error}</div>{/if}
  {#if found.data}
    <div class="ui-panel"><table class="t"><tbody>
      {#each found.data as p (p.name)}
        <tr><td><strong>{p.name}</strong><br /><span class="small muted">{p.summary}</span></td><td class="mono small">{p.version}</td>
          <td class="right-cell">{#if p.installed}<span class="pill">{t('installed')}</span>{:else}<button class="ui-btn sm" onclick={() => job('install', [p.name], t('{name} installed', { name: p.name }))}>{t('Install')}</button>{/if}</td></tr>
      {:else}<tr><td class="muted">{t('Nothing found')}</td></tr>{/each}
    </tbody></table></div>
  {/if}
{:else}
  <Wait ask={repos}>
    {#snippet children(l)}
      <div class="ui-panel"><table class="t"><tbody>
        {#each l as r, i (i)}<tr><td><strong>{r.name || r.id}</strong><br /><span class="small mono muted">{r.id}</span></td><td><a class="mono small" href={s.href('files' + r.file)}>{r.file}</a></td><td>{#if r.enabled}<span class="pill">{t('on')}</span>{:else}<span class="pill off">{t('off')}</span>{/if}</td></tr>{/each}
      </tbody></table></div>
      <p class="hint">{t('Sources are changed in their files.')}</p>
    {/snippet}
  </Wait>
{/if}

<style>
  .auto { max-width: 320px; margin-bottom: 12px; }
</style>
