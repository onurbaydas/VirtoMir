<script lang="ts">
  import { scoped } from '../../api'
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface DB { engine: string; version: string; databases: { name: string; sizeBytes: number; tables: number; system?: boolean }[]; users: { name: string; host?: string; rights: string[]; system?: boolean }[]; sessions: number }
  interface Rows { columns: string[]; rows: string[][]; more: boolean; text: string }
  let { s, engine }: { s: Srv; engine: string } = $props()
  const ENGINES: Record<string, string> = { mysql: 'MariaDB / MySQL', postgresql: 'PostgreSQL', redis: 'Redis / Valkey', mongodb: 'MongoDB' }
  const SOFT: Record<string, string> = { mysql: 'mariadb', postgresql: 'postgresql', redis: 'redis', mongodb: 'mongodb' }
  let e = $derived(ENGINES[engine] ? engine : 'mysql')
  let sql = $derived(e === 'mysql' || e === 'postgresql')
  const all = new Ask(() => s.get<DB>(`/databases/${e}`))
  $effect(() => {
    void e
    all.data = null
    rows = null
    db = ''
    void all.load()
  })
  let f = $state<{ action: string; database: string; user: string; host: string; password: string } | null>(null)
  const TITLE: Record<string, string> = { create: t('New database'), user: t('New user'), password: t('New password') }
  const change = async (b: Record<string, string>) => (await s.change(() => s.post(`/databases/${e}`, { database: '', user: '', host: '', password: '', ...b }), t('Done'))) && ((f = null), void all.load())
  let db = $state('')
  let text = $state('')
  let rows = $state.raw<Rows | null>(null)
  let running = $state(false)
  async function run() {
    running = true
    await s.change(async () => (rows = await s.post<Rows>(`/databases/${e}/query`, { database: db, text })))
    running = false
  }
  let back = $state<{ database: string; path: string } | null>(null)
</script>

<nav class="tabs" aria-label={t('Databases')}>{#each Object.entries(ENGINES) as [id, name] (id)}<a class:on={e === id} href={s.href('databases/' + id)} onclick={router.link}>{name}</a>{/each}</nav>
<Wait ask={all}>
  {#snippet missing()}<button class="ui-btn sm" onclick={() => s.job(`/software/${SOFT[e]}/install`, {}, t('Installed'), () => void all.load())}>{t('Install {name}', { name: ENGINES[e] })}</button>{/snippet}
  {#snippet children(d)}
    <p class="small muted">{d.version} · {t('{n} connections', { n: d.sessions })}</p>
    <section class="ui-panel card">
      <div class="card-head"><h3>{t('Databases')}</h3>{#if sql}<button class="ui-btn sm" onclick={() => (f = { action: 'create', database: '', user: '', host: '', password: '' })}>{t('New database')}</button>{/if}</div>
      <table class="t"><tbody>
        {#each list(d.databases) as x (x.name)}
          <tr><td><strong>{x.name}</strong> {#if x.system}<span class="tag">{t('of the system')}</span>{/if}</td><td class="mono small">{x.sizeBytes ? formatBytes(x.sizeBytes) : ''}</td><td class="small">{e === 'redis' ? t('{n} keys', { n: x.tables }) : e === 'mongodb' ? '' : t('{n} tables', { n: x.tables })}</td>
            <td class="right-cell"><a class="ui-btn sm" href={scoped(s.path(`/databases/${e}/${encodeURIComponent(x.name)}/dump`))} download>{t('Backup')}</a>{#if e !== 'redis'}<button class="ui-btn sm" onclick={() => (back = { database: x.name, path: '' })}>{t('Restore')}</button>{/if}
              {#if !x.system && e !== 'redis'}<ConfirmButton label={t('Delete')} confirm={t('Delete {name} and all its data', { name: x.name })} run={() => change({ action: 'drop', database: x.name })} />{/if}</td></tr>
        {/each}
      </tbody></table>
    </section>
    {#if e !== 'redis'}
      <section class="ui-panel card">
        <div class="card-head"><h3>{t('Users')}</h3><button class="ui-btn sm" onclick={() => (f = { action: 'user', database: '', user: '', host: 'localhost', password: '' })}>{t('New user')}</button></div>
        <table class="t"><tbody>
          {#each list(d.users) as u (u.name + '@' + u.host)}
            <tr><td><strong>{u.name}</strong>{#if u.host}<span class="muted mono small">@{u.host}</span>{/if}</td><td class="small">{list(u.rights).join(', ')}</td>
              <td class="right-cell">{#if !u.system}<button class="ui-btn sm" onclick={() => (f = { action: 'password', database: '', user: u.name, host: u.host ?? '', password: '' })}>{t('New password')}</button><ConfirmButton label={t('Delete')} confirm={t('Delete {name}', { name: u.name })} run={() => change({ action: 'dropuser', user: u.name, host: u.host ?? '' })} />{/if}</td></tr>
          {/each}
        </tbody></table>
      </section>
    {/if}
    <section class="ui-panel card">
      <h3>{t('Ask the database')}</h3>
      <div class="deck-form">
        <select class="ui-input" bind:value={db} aria-label={t('Database')}><option value="">{t('No database chosen')}</option>{#each list(d.databases) as x (x.name)}<option>{x.name}</option>{/each}</select>
        <textarea class="ui-input mono" rows="4" spellcheck="false" bind:value={text} placeholder={sql ? 'SELECT * FROM …' : e === 'redis' ? 'KEYS *' : 'db.stats()'} aria-label={t('Statement')} onkeydown={(ev) => ev.ctrlKey && ev.key === 'Enter' && void run()}></textarea>
        <div class="right"><button class="ui-btn sm primary" disabled={!text.trim() || running} onclick={run}>{running ? t('Running…') : t('Run')}</button></div>
      </div>
      {#if rows}
        {#if list(rows.columns).length}<div class="scroll"><table class="t"><thead><tr>{#each rows.columns as c, i (i)}<th>{c}</th>{/each}</tr></thead><tbody>{#each list(rows.rows) as r, i (i)}<tr>{#each r as v, j (j)}<td class="mono small">{v}</td>{/each}</tr>{/each}</tbody></table></div>{#if rows.more}<p class="hint">{t('Only the first rows are shown.')}</p>{/if}
        {:else}<pre class="code">{rows.text || t('Done')}</pre>{/if}
      {/if}
    </section>
  {/snippet}
</Wait>
<Dialog open={!!f} title={f ? TITLE[f.action] : ''} onclose={() => (f = null)}>
  {#if f}<div class="deck-form">
    {#if f.action === 'create'}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={f.database} /></label>
      {#if e === 'postgresql'}<label class="ui-field"><span class="label">{t('Owner')}</span><select class="ui-input" bind:value={f.user}><option value="">postgres</option>{#each list(all.data?.users).filter((u) => !u.system) as u (u.name)}<option>{u.name}</option>{/each}</select></label>{/if}{/if}
    {#if f.action === 'user'}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={f.user} autocomplete="off" /></label>
      <label class="ui-field"><span class="label">{t('May use all of')}</span><select class="ui-input" bind:value={f.database}><option value="">{t('Nothing yet')}</option>{#each list(all.data?.databases).filter((x) => !x.system) as x (x.name)}<option>{x.name}</option>{/each}</select></label>
      {#if e === 'mysql'}<label class="ui-field"><span class="label">{t('Connects from')}</span><select class="ui-input" bind:value={f.host}><option value="localhost">{t('this server')}</option><option value="%">{t('everywhere')}</option></select></label>{/if}{/if}
    {#if f.action !== 'create'}<label class="ui-field"><span class="label">{t('Password (8 characters or more)')}</span><input class="ui-input" type="password" bind:value={f.password} autocomplete="new-password" /></label>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!f || (f.action === 'create' ? !f.database.trim() : !f.user.trim() || f.password.length < 8)} onclick={() => change({ ...f! })}>{t('Save')}</button>{/snippet}
</Dialog>
<Dialog open={!!back} title={t('Restore {name}', { name: back?.database })} onclose={() => (back = null)}>
  {#if back}<div class="deck-form"><p>{t('Upload the backup under Files first, then give its path. What the backup holds replaces what is there.')}</p><label class="ui-field"><span class="label">{t('File on the server')}</span><input class="ui-input mono" bind:value={back.path} placeholder="/root/backup.sql.gz" /></label></div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (back = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!back?.path.startsWith('/')} onclick={async () => (await s.job(`/databases/${e}/restore`, back, t('Restored'), () => void all.load())) && (back = null)}>{t('Restore')}</button>{/snippet}
</Dialog>

<style>
  .scroll { overflow: auto; max-height: 50vh; }
</style>
