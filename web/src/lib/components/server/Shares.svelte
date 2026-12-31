<script lang="ts">
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { Ask, words, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface Share { kind: string; name?: string; path: string; clients: string[]; users: string[]; guests: boolean; readOnly: boolean; comment?: string; root: boolean }
  let { s }: { s: Srv } = $props()
  const all = new Ask(() => s.get<{ shares: Share[]; sambaUsers: string[]; samba: boolean; nfs: boolean; clients: string[] }>('/shares'))
  $effect(() => void all.load())
  let f = $state<{ fresh: boolean; kind: string; name: string; path: string; clients: string; users: string; guests: boolean; readOnly: boolean; comment: string; root: boolean } | null>(null)
  const open = (x?: Share) => (f = { fresh: !x, kind: x?.kind ?? (all.data?.samba || !all.data?.nfs ? 'samba' : 'nfs'), name: x?.name ?? '', path: x?.path ?? '', clients: list(x?.clients).join(' '), users: list(x?.users).join(' '), guests: x?.guests ?? false, readOnly: x?.readOnly ?? false, comment: x?.comment ?? '', root: x?.root ?? false })
  const save = async () => {
    const { fresh, clients, users, ...x } = f!
    void fresh
    if (await s.change(() => s.put('/shares', { ...x, clients: words(clients), users: words(users) }), t('Saved'))) ((f = null), void all.load())
  }
  let p = $state<{ user: string; password: string } | null>(null)
  const install = (x: string) => s.job(`/software/${x}/install`, {}, t('Installed'), () => void all.load())
</script>

<Wait ask={all}>
  {#snippet children(d)}
    <div class="bar"><div class="right">{#if !d.samba}<button class="ui-btn sm" onclick={() => install('samba')}>{t('Install {name}', { name: 'Samba' })}</button>{/if}{#if !d.nfs}<button class="ui-btn sm" onclick={() => install('nfs')}>{t('Install {name}', { name: 'NFS' })}</button>{/if}</div>
      <div class="right">{#if d.samba}<button class="ui-btn sm" onclick={() => (p = { user: '', password: '' })}>{t('Samba password')}</button>{/if}<button class="ui-btn sm primary" disabled={!d.samba && !d.nfs} onclick={() => open()}>{t('New shared folder')}</button></div></div>
    <div class="ui-panel"><table class="t"><tbody>
      {#each list(d.shares) as x (x.kind + x.name + x.path)}
        <tr><td><strong>{x.name || x.path}</strong> <span class="tag">{x.kind === 'nfs' ? 'NFS' : 'Samba'}</span>{#if x.readOnly} <span class="tag">{t('read only')}</span>{/if}{#if x.guests} <span class="pill warn">{t('without signing in')}</span>{/if}<br /><span class="small muted"><span class="mono">{x.path}</span> {x.comment ?? ''}</span></td>
          <td class="small">{x.kind === 'nfs' ? list(x.clients).join(', ') || t('everybody') : list(x.users).join(', ') || t('every Samba user')}</td>
          <td class="right-cell"><button class="ui-btn sm" onclick={() => open(x)}>{t('Edit')}</button><ConfirmButton label={t('Stop sharing')} confirm={t('Stop sharing, keep the files')} run={async () => (await s.change(() => s.del(`/shares/${x.kind}?key=${encodeURIComponent(x.kind === 'nfs' ? x.path : x.name!)}`), t('Done'))) && void all.load()} /></td></tr>
      {:else}<tr><td class="muted">{t('Nothing is shared yet')}</td></tr>{/each}
    </tbody></table></div>
    {#if d.samba}<p class="small">{t('Have a Samba password: {names}', { names: list(d.sambaUsers).join(', ') || '–' })}</p>{/if}
    {#if list(d.clients).length}<section class="ui-panel card"><h3>{t('Connected now')}</h3><pre class="code">{d.clients.join('\n')}</pre></section>{/if}
  {/snippet}
</Wait>
<Dialog open={!!f} title={f?.fresh ? t('New shared folder') : f?.name || (f?.path ?? '')} onclose={() => (f = null)}>
  {#if f}<div class="deck-form">
    {#if f.fresh}<label class="ui-field"><span class="label">{t('For')}</span><select class="ui-input" bind:value={f.kind}><option value="samba" disabled={!all.data?.samba}>{t('Windows, macOS and Linux (Samba)')}</option><option value="nfs" disabled={!all.data?.nfs}>{t('Linux and UNIX (NFS)')}</option></select></label>
      {#if f.kind === 'samba'}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={f.name} /></label>{/if}{/if}
    <label class="ui-field"><span class="label">{t('Folder')}</span><input class="ui-input mono" bind:value={f.path} placeholder="/srv/share" disabled={!f.fresh && f.kind === 'nfs'} /></label>
    {#if f.kind === 'nfs'}<label class="ui-field"><span class="label">{t('Networks or addresses that may (empty: everybody)')}</span><input class="ui-input mono" bind:value={f.clients} placeholder="192.168.1.0/24" /></label><label><input type="checkbox" bind:checked={f.root} /> {t('Root of a client is root here too')}</label>
    {:else}<label class="ui-field"><span class="label">{t('Users who may (empty: every Samba user)')}</span><input class="ui-input" bind:value={f.users} /></label><label><input type="checkbox" bind:checked={f.guests} /> {t('Without signing in too')}</label><label class="ui-field"><span class="label">{t('Remark')}</span><input class="ui-input" bind:value={f.comment} /></label>{/if}
    <label><input type="checkbox" bind:checked={f.readOnly} /> {t('Read only')}</label>
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!f?.path.startsWith('/') || (f.kind === 'samba' && !f.name.trim())} onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
<Dialog open={!!p} title={t('Samba password')} onclose={() => (p = null)}>
  {#if p}<div class="deck-form"><label class="ui-field"><span class="label">{t('User of the server')}</span><input class="ui-input" bind:value={p.user} autocomplete="off" /></label><label class="ui-field"><span class="label">{t('Password')}</span><input class="ui-input" type="password" bind:value={p.password} autocomplete="new-password" /></label></div>{/if}
  {#snippet footer()}<button class="ui-btn primary" disabled={!p?.user || !p.password} onclick={async () => (await s.change(() => s.put('/shares/password', p), t('Saved'))) && ((p = null), void all.load())}>{t('Save')}</button>{/snippet}
</Dialog>
