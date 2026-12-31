<script lang="ts">
  import Folder from '@lucide/svelte/icons/folder'
  import FileText from '@lucide/svelte/icons/file-text'
  import Upload from '@lucide/svelte/icons/upload'
  import { scoped, sendFile } from '../../api'
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import TextEditor from './TextEditor.svelte'
  import Wait from './Wait.svelte'
  interface File1 { name: string; path: string; type: string; sizeBytes: number; mode: string; owner: string; group: string; changed: string; target?: string; folder: boolean }
  let { s, path }: { s: Srv; path: string } = $props()
  // A link to a file opens its folder with the editor on it.
  let dir = $state('/')
  let editing = $state('')
  const files = new Ask(async () => list((await s.get<{ files: File1[] }>(`/folder?path=${encodeURIComponent(dir)}`)).files))
  let last = ''
  $effect(() => {
    if (path === last) return
    last = path
    const p = path || '/'
    dir = p
    void files.load().then(() => {
      if (files.error && p !== '/') {
        editing = p
        dir = p.replace(/\/[^/]*$/, '') || '/'
        void files.load()
      }
    })
  })
  const go = (p: string) => router.navigate(s.href('files' + (p === '/' ? '' : p)))
  let marked = $state<string[]>([])
  $effect(() => {
    void dir
    marked = []
  })
  let hidden = $state(false)
  let rows = $derived((files.data ?? []).filter((f) => hidden || !f.name.startsWith('.')).sort((a, b) => Number(b.type === 'folder' || b.folder) - Number(a.type === 'folder' || a.folder) || a.name.localeCompare(b.name)))
  let ask = $state<{ what: 'folder' | 'file' | 'move' | 'copy' | 'mode' | 'pack'; to: string; mode: string; owner: string; deep: boolean } | null>(null)
  const start = (what: NonNullable<typeof ask>['what']) => {
    const f = rows.find((r) => r.path === marked[0])
    ask = { what, to: what === 'pack' ? join('archive.tar.gz') : what === 'folder' || what === 'file' ? '' : what === 'mode' ? '' : (marked.length === 1 ? marked[0] : dir), mode: f?.mode.replace(/^0(?=\d{3})/, '') ?? '644', owner: f ? `${f.owner}:${f.group}` : '', deep: false }
  }
  const join = (n: string) => (dir === '/' ? '/' : dir + '/') + n
  const TITLES = { folder: t('New folder'), file: t('New file'), move: t('Move or rename'), copy: t('Copy'), mode: t('Permissions'), pack: t('Pack') }
  async function doIt() {
    const a = ask!
    if (a.what === 'file') {
      editing = join(a.to)
      ask = null
      return
    }
    const b = a.what === 'folder' ? { action: 'folder', paths: [join(a.to)] } : a.what === 'mode' ? { action: 'mode', paths: marked, mode: a.mode, owner: a.owner, deep: a.deep } : { action: a.what, paths: marked, to: a.to }
    if (await s.change(() => s.post('/files', b), t('Done'))) ((ask = null), (marked = []), void files.load())
  }
  const act = async (action: string, extra: object = {}) => (await s.change(() => s.post('/files', { action, paths: marked, ...extra }), t('Done'))) && ((marked = []), void files.load())
  let sending = $state('')
  async function upload(fl: FileList | null | undefined) {
    for (const f of fl ?? []) {
      await s.change(() => sendFile(scoped(s.path(`/files/upload?path=${encodeURIComponent(join(f.name))}`)), f, (x) => (sending = `${f.name} ${Math.round(x * 100)}%`)), t('{name} uploaded', { name: f.name }))
    }
    sending = ''
    void files.load()
  }
  let crumbs = $derived(dir.split('/').filter(Boolean).map((n, i, a) => ({ n, p: '/' + a.slice(0, i + 1).join('/') })))
  let input = $state<HTMLInputElement>()
</script>

<div class="bar">
  <p class="mono crumbs"><button onclick={() => go('/')}>/</button>{#each crumbs as c (c.p)}<button onclick={() => go(c.p)}>{c.n}</button>/{/each}</p>
  <div class="right">
    <label class="small"><input type="checkbox" bind:checked={hidden} /> {t('Hidden ones too')}</label>
    <button class="ui-btn sm" onclick={() => start('folder')}>{t('New folder')}</button><button class="ui-btn sm" onclick={() => start('file')}>{t('New file')}</button>
    <button class="ui-btn sm" onclick={() => input?.click()}><Upload size={13} /> {sending || t('Upload')}</button><input type="file" multiple hidden bind:this={input} onchange={(e) => (void upload(e.currentTarget.files), (e.currentTarget.value = ''))} />
  </div>
</div>
{#if marked.length}
  <div class="right sel"><span class="small">{t('{n} chosen', { n: marked.length })}</span>
    <button class="ui-btn sm" onclick={() => start('move')}>{t('Move or rename')}</button><button class="ui-btn sm" onclick={() => start('copy')}>{t('Copy')}</button><button class="ui-btn sm" onclick={() => start('mode')}>{t('Permissions')}</button><button class="ui-btn sm" onclick={() => start('pack')}>{t('Pack')}</button>
    {#if marked.every((m) => /\.(zip|tar|tgz|txz|tzst|tbz2|tar\.\w+)$/.test(m))}<button class="ui-btn sm" onclick={() => act('unpack', { to: dir })}>{t('Unpack here')}</button>{/if}
    <ConfirmButton label={t('Delete')} confirm={t('Delete {n} for good', { n: marked.length })} run={() => act('delete')} /></div>
{/if}
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="ui-panel" ondragover={(e) => e.preventDefault()} ondrop={(e) => (e.preventDefault(), void upload(e.dataTransfer?.files))}>
  <Wait ask={files}>
    {#snippet children()}
      <table class="t">
        <thead><tr><th></th><th>{t('Name')}</th><th>{t('Size')}</th><th>{t('Permissions')}</th><th>{t('Changed')}</th><th></th></tr></thead>
        <tbody>
          {#if dir !== '/'}<tr><td></td><td colspan="5"><button class="name" onclick={() => go(dir.replace(/\/[^/]*$/, '') || '/')}><Folder size={14} /> ..</button></td></tr>{/if}
          {#each rows as f (f.path)}
            {@const isDir = f.type === 'folder' || f.folder}
            <tr><td><input type="checkbox" bind:group={marked} value={f.path} aria-label={f.name} /></td>
              <td><button class="name" onclick={() => (isDir ? go(f.path) : (editing = f.path))}>{#if isDir}<Folder size={14} />{:else}<FileText size={14} />{/if} {f.name}</button>{#if f.target}<span class="small muted mono"> → {f.target}</span>{/if}</td>
              <td class="small mono">{isDir ? '' : formatBytes(f.sizeBytes)}</td><td class="small mono">{f.mode} {f.owner}:{f.group}</td><td class="small">{new Date(f.changed).toLocaleString()}</td>
              <td class="right-cell">{#if !isDir && f.type !== 'other'}<a class="ui-btn sm" href={scoped(s.path(`/files/download?path=${encodeURIComponent(f.path)}`))} download={f.name}>{t('Download')}</a>{/if}</td></tr>
          {:else}<tr><td></td><td colspan="5" class="muted">{t('This folder is empty')}</td></tr>{/each}
        </tbody>
      </table>
    {/snippet}
  </Wait>
</div>
{#if editing}{#key editing}<TextEditor {s} path={editing} onclose={() => ((editing = ''), void files.load())} />{/key}{/if}
<Dialog open={!!ask} title={ask ? TITLES[ask.what] : ''} onclose={() => (ask = null)}>
  {#if ask}<div class="deck-form">
    {#if ask.what === 'mode'}
      <label class="ui-field"><span class="label">{t('Permissions (like 644 or 755)')}</span><input class="ui-input mono" bind:value={ask.mode} /></label>
      <label class="ui-field"><span class="label">{t('Owner (user:group)')}</span><input class="ui-input mono" bind:value={ask.owner} /></label>
      <label><input type="checkbox" bind:checked={ask.deep} /> {t('Everything inside too')}</label>
    {:else}<label class="ui-field"><span class="label">{ask.what === 'folder' || ask.what === 'file' ? t('Name') : t('To')}</span><input class="ui-input mono" bind:value={ask.to} /></label>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (ask = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!ask || (ask.what !== 'mode' && !ask.to.trim())} onclick={doIt}>{ask ? TITLES[ask.what] : ''}</button>{/snippet}
</Dialog>

<style>
  .crumbs button, .name { border: 0; background: none; color: var(--text); cursor: pointer; font: inherit; padding: 2px 4px; display: inline-flex; gap: 6px; align-items: center; }
  .crumbs button:hover, .name:hover { text-decoration: underline; }
  .crumbs { margin: 0; }
  .sel { margin-bottom: 10px; }
</style>
