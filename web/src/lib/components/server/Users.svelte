<script lang="ts">
  import Plus from '@lucide/svelte/icons/plus'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { Ask, words, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface User { name: string; uid: number; group: string; groups: string[]; about: string; home: string; shell: string; system: boolean; admin: boolean; password: string; expires?: string; last?: string; keys: number }
  interface Group { name: string; gid: number; members: string[]; system: boolean }
  let { s }: { s: Srv } = $props()
  const all = new Ask(() => s.get<{ users: User[]; groups: Group[]; shells: string[] }>('/users'))
  $effect(() => void all.load())
  let system = $state(false)
  let view = $state<'users' | 'groups'>('users')
  const PASSWORD: Record<string, string> = { set: t('has a password'), none: t('no password'), locked: t('locked') }

  let f = $state<{ fresh: boolean; was?: User; name: string; about: string; shell: string; groups: string; admin: boolean; password: string; locked: boolean; expires: string } | null>(null)
  const open = (u?: User) =>
    (f = { fresh: !u, was: u, name: u?.name ?? '', about: u?.about ?? '', shell: u?.shell ?? list(all.data?.shells).find((x) => x.endsWith('/bash')) ?? '/bin/sh', groups: list(u?.groups).join(' '), admin: u?.admin ?? false, password: '', locked: u?.password === 'locked', expires: u?.expires && !u.expires.startsWith('0001') ? u.expires.slice(0, 10) : '' })
  async function save() {
    const x = f!
    const b: Record<string, unknown> = { name: x.name.trim() }
    const w = x.was
    if (!w || x.about !== w.about) b.about = x.about
    if (!w || x.shell !== w.shell) b.shell = x.shell
    if (words(x.groups).join() !== list(w?.groups).join()) b.groups = words(x.groups)
    if (x.admin !== (w?.admin ?? false)) b.admin = x.admin
    if (x.password) b.password = x.password
    if (w && x.locked !== (w.password === 'locked')) b.locked = x.locked
    if (x.expires !== (w?.expires && !w.expires.startsWith('0001') ? w.expires.slice(0, 10) : '')) b.expires = x.expires
    if (await s.change(() => (x.fresh ? s.post('/users', b) : s.put(`/users/${encodeURIComponent(w!.name)}`, { ...b, name: w!.name })), t('Saved'))) {
      f = null
      void all.load()
    }
  }
  let keysOf = $state('')
  const keys = new Ask(async () => list((await s.get<{ keys: string[] }>(`/users/${encodeURIComponent(keysOf)}/keys`)).keys))
  let newKey = $state('')
  const showKeys = (u: string) => ((keysOf = u), (keys.data = null), void keys.load())
  const key = async (k: string, add: boolean) => (await s.change(() => s.post(`/users/${encodeURIComponent(keysOf)}/keys${add ? '' : '/delete'}`, { key: k.trim() }), t('Saved'))) && ((newKey = ''), void keys.load(), void all.load())
  let g = $state<{ name: string; members: string; create: boolean } | null>(null)
  const saveGroup = async () => (await s.change(() => s.put(`/groups/${encodeURIComponent(g!.name)}`, { members: words(g!.members), create: g!.create }), t('Saved'))) && ((g = null), void all.load())
</script>

<div class="bar">
  <div class="right">
    <select class="ui-input" bind:value={view} aria-label={t('Show')}><option value="users">{t('Users')}</option><option value="groups">{t('Groups')}</option></select>
    <label class="small"><input type="checkbox" bind:checked={system} /> {t('Those of software too')}</label>
  </div>
  {#if view === 'users'}<button class="ui-btn sm primary" onclick={() => open()}><Plus size={13} /> {t('New user')}</button>{:else}<button class="ui-btn sm primary" onclick={() => (g = { name: '', members: '', create: true })}><Plus size={13} /> {t('New group')}</button>{/if}
</div>
<Wait ask={all}>
  {#snippet children(d)}
    <div class="ui-panel"><table class="t">
      {#if view === 'users'}
        <thead><tr><th>{t('Name')}</th><th>{t('Groups')}</th><th>{t('Password')}</th><th>{t('Last sign-in')}</th><th></th></tr></thead>
        <tbody>
          {#each list(d.users).filter((u) => system || !u.system) as u (u.name)}
            <tr><td><strong>{u.name}</strong> {#if u.admin}<span class="tag danger">{t('may become root')}</span>{/if}<br /><span class="small muted">{u.about} <span class="mono">{u.uid} · {u.shell}</span></span></td>
              <td class="small">{[u.group, ...list(u.groups)].join(', ')}</td><td class="small">{PASSWORD[u.password] ?? u.password}</td><td class="small">{u.last || '–'}</td>
              <td class="right-cell"><button class="ui-btn sm" onclick={() => showKeys(u.name)}>{t('SSH keys')} ({u.keys})</button> <button class="ui-btn sm" onclick={() => open(u)}>{t('Edit')}</button>
                {#if u.uid !== 0 && !u.system}<ConfirmButton label={t('Delete')} confirm={t('Delete {name}, keep the files', { name: u.name })} run={async () => (await s.change(() => s.del(`/users/${encodeURIComponent(u.name)}`), t('Deleted'))) && void all.load()} />{/if}</td></tr>
          {/each}
        </tbody>
      {:else}
        <thead><tr><th>{t('Name')}</th><th>{t('Members')}</th><th></th></tr></thead>
        <tbody>
          {#each list(d.groups).filter((x) => system || !x.system || list(x.members).length) as x (x.name)}
            <tr><td><strong>{x.name}</strong> <span class="small muted mono">{x.gid}</span></td><td class="small">{list(x.members).join(', ')}</td>
              <td class="right-cell"><button class="ui-btn sm" onclick={() => (g = { name: x.name, members: list(x.members).join(' '), create: false })}>{t('Edit')}</button>
                {#if !x.system}<ConfirmButton label={t('Delete')} confirm={t('Delete {name}', { name: x.name })} run={async () => (await s.change(() => s.del(`/groups/${encodeURIComponent(x.name)}`), t('Deleted'))) && void all.load()} />{/if}</td></tr>
          {/each}
        </tbody>
      {/if}
    </table></div>
  {/snippet}
</Wait>

<Dialog open={!!f} title={f?.fresh ? t('New user') : (f?.name ?? '')} onclose={() => (f = null)}>
  {#if f}
    <div class="deck-form">
      {#if f.fresh}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={f.name} autocomplete="off" /></label>{/if}
      <label class="ui-field"><span class="label">{t('Full name')}</span><input class="ui-input" bind:value={f.about} /></label>
      <label class="ui-field"><span class="label">{f.fresh ? t('Password') : t('New password (empty: stays)')}</span><input class="ui-input" type="password" bind:value={f.password} autocomplete="new-password" /></label>
      <label class="ui-field"><span class="label">{t('Shell')}</span><select class="ui-input" bind:value={f.shell}>{#each [...new Set([f.shell, ...list(all.data?.shells)])] as x (x)}<option>{x}</option>{/each}</select></label>
      <label class="ui-field"><span class="label">{t('Further groups')}</span><input class="ui-input" bind:value={f.groups} /></label>
      <label class="ui-field"><span class="label">{t('Account ends on (empty: never)')}</span><input class="ui-input" type="date" bind:value={f.expires} /></label>
      <label><input type="checkbox" bind:checked={f.admin} /> {t('May become root (sudo)')}</label>
      {#if !f.fresh}<label><input type="checkbox" bind:checked={f.locked} /> {t('Lock the password')}</label>{/if}
    </div>
  {/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!f?.name.trim()} onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
<Dialog open={!!keysOf} title={t('SSH keys of {name}', { name: keysOf })} width={680} onclose={() => (keysOf = '')}>
  <div class="deck">
    <Wait ask={keys}>
      {#snippet children(l)}
        <table class="t"><tbody>{#each l as k (k)}<tr><td class="mono small key">{k.split(' ')[0]} …{k.split(' ')[1]?.slice(-16)} <strong>{k.split(' ').slice(2).join(' ')}</strong></td><td class="right-cell"><ConfirmButton label={t('Remove')} confirm={t('This key no longer signs in')} run={() => key(k, false)} /></td></tr>{:else}<tr><td class="muted">{t('No keys yet')}</td></tr>{/each}</tbody></table>
      {/snippet}
    </Wait>
    <label class="ui-field"><span class="label">{t('Another public key')}</span><textarea class="ui-input mono" rows="3" bind:value={newKey} placeholder="ssh-ed25519 AAAA… name"></textarea></label>
    <button class="ui-btn sm primary" disabled={!newKey.trim()} onclick={() => key(newKey, true)}>{t('Add')}</button>
  </div>
</Dialog>
<Dialog open={!!g} title={g?.create ? t('New group') : (g?.name ?? '')} onclose={() => (g = null)}>
  {#if g}<div class="deck-form">
    {#if g.create}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={g.name} /></label>{/if}
    <label class="ui-field"><span class="label">{t('Members')}</span><input class="ui-input" bind:value={g.members} /></label>
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (g = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!g?.name} onclick={saveGroup}>{t('Save')}</button>{/snippet}
</Dialog>
