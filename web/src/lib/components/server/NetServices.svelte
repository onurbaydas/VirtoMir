<script lang="ts">
  // WireGuard, BIND, Postfix, Samba AD and OpenLDAP: one panel each, small enough to share a file.
  import { formatBytes } from '../../format'
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import TextEditor from './TextEditor.svelte'
  import Wait from './Wait.svelte'
  interface Peer { name: string; publicKey: string; allowed: string[]; endpoint?: string; seen?: string; receivedBytes: number; sentBytes: number }
  interface Tunnel { name: string; address: string; port: number; publicKey: string; active: boolean; peers: Peer[] }
  interface Letter { id: string; from: string; to: string[]; sizeBytes: number; reason?: string; queue: string; at: number }
  let { s, what, view }: { s: Srv; what: string; view: string } = $props()
  const tunnels = new Ask(async () => list((await s.get<{ tunnels: Tunnel[] }>('/tunnels')).tunnels))
  const zones = new Ask(async () => list((await s.get<{ zones: { name: string; type: string; file: string }[] }>('/dns')).zones))
  const mail = new Ask(async () => {
    const m = await s.get<{ settings: Record<string, string>; queue: Letter[]; aliases: string }>('/mail')
    set = { ...m.settings }
    return m
  })
  const domain = new Ask(() => s.get<{ realm: string; info: string; list: { name: string; group: boolean }[] }>('/domain'))
  let set = $state<Record<string, string>>({})
  $effect(() => {
    if (what === 'vpn') void tunnels.load()
    if (what === 'dns') void zones.load()
    if (what === 'mail') void mail.load()
    if (what === 'directory' && view !== 'ldap') void domain.load()
  })
  const install = (x: string, a: { load: () => Promise<void> }) => s.job(`/software/${x}/install`, {}, t('Installed'), () => void a.load())

  let nt = $state<{ name: string; address: string; port: number; internet: boolean } | null>(null)
  let np = $state<{ tunnel: string; name: string; endpoint: string; routes: string; dns: string } | null>(null)
  let given = $state('')
  const addPeer = () => {
    const { tunnel, routes, ...b } = np!
    return s.change(async () => {
      given = (await s.post<{ text: string }>(`/tunnels/${encodeURIComponent(tunnel)}/peers`, { ...b, routes: routes.split(/[\s,]+/).filter(Boolean) })).text
      np = null
      void tunnels.load()
    })
  }
  let nz = $state<{ name: string; server: string; address: string; email: string } | null>(null)
  let zone = $state<{ name: string; file: string } | null>(null)
  const MAIL: Record<string, string> = {
    myhostname: t('Name of this mail server'), mydomain: t('Domain'), myorigin: t('Domain of letters written here'), mydestination: t('Domains whose mail ends here'), mynetworks: t('Networks that may send through it'), relayhost: t('Send everything through (relay)'), inet_interfaces: t('Listens on'),
    home_mailbox: t('Mailbox in the home folder'), message_size_limit: t('Largest letter (bytes)'), smtpd_tls_cert_file: t('Certificate'), smtpd_tls_key_file: t('Key of the certificate'), smtp_tls_security_level: t('Encryption when sending'), virtual_alias_domains: t('Domains with aliases'),
  }
  const saveMail = async () => {
    const changed = Object.fromEntries(Object.entries(set).filter(([k, v]) => v !== mail.data!.settings[k]))
    if (await s.change(() => s.put('/mail', { settings: changed }), t('Saved'))) void mail.load()
  }
  let d = $state<{ action: string; name: string; group: string; realm: string; password: string } | null>(null)
  const dom = async (b: Partial<NonNullable<typeof d>>) => (await s.job('/domain', { name: '', group: '', realm: '', password: '', ...b }, t('Done'), () => void domain.load())) && (d = null)
  const DOM: Record<string, string> = { provision: t('New domain'), user: t('New user'), password: t('New password'), group: t('New group'), member: t('Add to a group') }
  let l = $state({ base: '', filter: '(objectClass=*)', out: '', ldif: '' })
  let dq = $state('')
</script>

{#if what === 'vpn'}
  <div class="bar"><p class="small muted">{t('WireGuard tunnels: every device gets its own settings file.')}</p><button class="ui-btn sm primary" onclick={() => (nt = { name: 'wg0', address: '10.8.0.1/24', port: 51820, internet: true })}>{t('New tunnel')}</button></div>
  <Wait ask={tunnels}>
    {#snippet missing()}<button class="ui-btn sm" onclick={() => install('wireguard', tunnels)}>{t('Install {name}', { name: 'WireGuard' })}</button>{/snippet}
    {#snippet children(ts)}
      {#each ts as x (x.name)}
        <section class="ui-panel card">
          <div class="card-head"><h3>{x.name} <span class="pill {x.active ? '' : 'off'}">{x.active ? t('on') : t('off')}</span></h3><div class="right"><button class="ui-btn sm" onclick={async () => (await s.change(() => s.post(`/units/wg-quick@${encodeURIComponent(x.name)}.service/actions/${x.active ? 'stop' : 'start'}`), t('Done')), void tunnels.load())}>{x.active ? t('Turn off') : t('Turn on')}</button><button class="ui-btn sm" onclick={() => (np = { tunnel: x.name, name: '', endpoint: (list(s.system?.addresses)[0] ?? '').split('/')[0], routes: '', dns: '' })}>{t('Add a device')}</button></div></div>
          <p class="mono small">{x.address} · {t('port {n}', { n: x.port })}</p>
          <table class="t"><tbody>{#each list(x.peers) as p (p.publicKey)}<tr><td><strong>{p.name || p.publicKey.slice(0, 12)}</strong><br /><span class="mono small muted">{list(p.allowed).join(', ')}</span></td><td class="small">{p.seen && !p.seen.startsWith('0001') ? t('Seen {when}', { when: new Date(p.seen).toLocaleString() }) : t('Not seen yet')}</td><td class="small mono">↓ {formatBytes(p.receivedBytes)} ↑ {formatBytes(p.sentBytes)}</td><td class="right-cell"><ConfirmButton label={t('Remove')} confirm={t('This device no longer connects')} run={async () => (await s.change(() => s.post(`/tunnels/${encodeURIComponent(x.name)}/peers/delete`, { key: p.publicKey }), t('Removed'))) && void tunnels.load()} /></td></tr>{:else}<tr><td class="muted">{t('No devices yet')}</td></tr>{/each}</tbody></table>
        </section>
      {:else}<p class="muted">{t('No tunnels yet')}</p>{/each}
    {/snippet}
  </Wait>
{:else if what === 'dns'}
  <div class="bar"><p class="small muted">{t('Zones that this server answers for (BIND)')}</p><button class="ui-btn sm primary" onclick={() => (nz = { name: '', server: '', address: (list(s.system?.addresses)[0] ?? '').split('/')[0], email: '' })}>{t('New zone')}</button></div>
  <Wait ask={zones}>
    {#snippet missing()}<button class="ui-btn sm" onclick={() => install('bind', zones)}>{t('Install {name}', { name: 'BIND' })}</button>{/snippet}
    {#snippet children(z)}<div class="ui-panel"><table class="t"><tbody>{#each z as x (x.name)}<tr><td><strong>{x.name}</strong> <span class="tag">{x.type}</span></td><td class="mono small">{x.file}</td><td class="right-cell">{#if x.file && ['master', 'primary'].includes(x.type)}<button class="ui-btn sm" onclick={() => (zone = x)}>{t('Edit records')}</button>{/if} <ConfirmButton label={t('Delete')} confirm={t('Stop answering for {name}; its records are kept in a file aside', { name: x.name })} run={async () => (await s.change(() => s.del(`/dns/${encodeURIComponent(x.name)}`), t('Deleted'))) && void zones.load()} /></td></tr>{:else}<tr><td class="muted">{t('No zones yet')}</td></tr>{/each}</tbody></table></div>{/snippet}
  </Wait>
{:else if what === 'mail'}
  <Wait ask={mail}>
    {#snippet missing()}<button class="ui-btn sm" onclick={() => install('postfix', mail)}>{t('Install {name}', { name: 'Postfix' })}</button>{/snippet}
    {#snippet children(m)}
      <section class="ui-panel card">
        <div class="card-head"><h3>{t('Letters waiting')} <span class="tag">{list(m.queue).length}</span></h3>{#if list(m.queue).length}<div class="right"><button class="ui-btn sm" onclick={() => s.change(() => s.post('/mail/queue', { action: 'flush', id: '' }), t('Trying again'))}>{t('Try all again')}</button><ConfirmButton label={t('Delete all')} confirm={t('Delete every waiting letter')} run={async () => (await s.change(() => s.post('/mail/queue', { action: 'delete', id: 'ALL' }), t('Deleted'))) && void mail.load()} /></div>{/if}</div>
        <table class="t"><tbody>{#each list(m.queue) as x (x.id)}<tr><td class="small">{x.from} → {list(x.to).join(', ')}<br /><span class="muted">{x.reason ?? ''}</span></td><td class="small">{new Date(x.at * 1000).toLocaleString()}</td><td class="right-cell"><ConfirmButton label={t('Delete')} confirm={t('Delete this letter')} run={async () => (await s.change(() => s.post('/mail/queue', { action: 'delete', id: x.id }), t('Deleted'))) && void mail.load()} /></td></tr>{/each}</tbody></table>
      </section>
      <section class="ui-panel card deck-form"><h3>{t('Settings')}</h3>{#each Object.keys(set) as k (k)}<label class="ui-field"><span class="label">{MAIL[k] ?? k} <span class="mono muted">{k}</span></span><input class="ui-input mono" bind:value={set[k]} /></label>{/each}
        <div class="right"><button class="ui-btn primary" onclick={saveMail}>{t('Save')}</button><a class="ui-btn" href={s.href('files/etc/aliases')} onclick={router.link}>{t('Edit the aliases')}</a><a class="ui-btn" href={s.href('files/etc/postfix/main.cf')} onclick={router.link}>{t('Edit file')}</a></div></section>
    {/snippet}
  </Wait>
{:else}
  <nav class="tabs" aria-label={t('Directories')}><a class:on={view !== 'ldap'} href={s.href('directory')} onclick={router.link}>Samba AD</a><a class:on={view === 'ldap'} href={s.href('directory/ldap')} onclick={router.link}>OpenLDAP</a></nav>
  {#if view === 'ldap'}
    <section class="ui-panel card deck-form">
      <label class="ui-field"><span class="label">{t('Start at (empty: the whole directory)')}</span><input class="ui-input mono" bind:value={l.base} placeholder="dc=example,dc=com" /></label>
      <label class="ui-field"><span class="label">{t('Filter')}</span><input class="ui-input mono" bind:value={l.filter} /></label>
      <div class="right"><button class="ui-btn sm" onclick={() => s.change(async () => (l.out = (await s.get<{ text: string }>(`/ldap?${new URLSearchParams({ base: l.base, filter: l.filter })}`)).text))}>{t('Search')}</button><button class="ui-btn sm" onclick={() => install('openldap', { load: async () => {} })}>{t('Install {name}', { name: 'OpenLDAP' })}</button></div>
      {#if l.out}<pre class="code">{l.out}</pre>{/if}
      <label class="ui-field"><span class="label">{t('Changes (LDIF)')}</span><textarea class="ui-input mono" rows="8" spellcheck="false" bind:value={l.ldif} placeholder={'dn: uid=ada,ou=people,dc=example,dc=com\nchangetype: modify\nreplace: mail\nmail: ada@example.com'}></textarea></label>
      <div class="right"><button class="ui-btn sm primary" disabled={!l.ldif.trim()} onclick={async () => (await s.change(() => s.post('/ldap', { text: l.ldif }), t('Changed'))) && (l.ldif = '')}>{t('Change')}</button></div>
    </section>
  {:else}
    <Wait ask={domain}>
      {#snippet missing()}<div class="right"><button class="ui-btn sm" onclick={() => install('samba-ad', domain)}>{t('Install {name}', { name: 'Samba AD' })}</button><button class="ui-btn sm" onclick={() => (d = { action: 'provision', name: '', group: '', realm: '', password: '' })}>{t('New domain')}</button></div>{/snippet}
      {#snippet children(x)}
        <div class="bar"><p><strong>{x.realm || t('This server has no domain yet')}</strong> <span class="small muted">{x.info}</span></p><div class="right">{#if x.realm}<input class="ui-input" type="search" bind:value={dq} placeholder={t('Search…')} aria-label={t('Search')} />{/if}{#if !x.realm}<button class="ui-btn sm primary" onclick={() => (d = { action: 'provision', name: '', group: '', realm: '', password: '' })}>{t('New domain')}</button>{:else}<button class="ui-btn sm" onclick={() => (d = { action: 'group', name: '', group: '', realm: '', password: '' })}>{t('New group')}</button><button class="ui-btn sm primary" onclick={() => (d = { action: 'user', name: '', group: '', realm: '', password: '' })}>{t('New user')}</button>{/if}</div></div>
        {#if x.realm}<div class="ui-panel"><table class="t"><tbody>
          {#each list(x.list).filter((u) => u.name.toLowerCase().includes(dq.toLowerCase())).sort((a, b) => Number(a.group) - Number(b.group)).slice(0, 300) as u (u.name + u.group)}
            <tr><td><strong>{u.name}</strong> <span class="tag">{u.group ? t('group') : t('user')}</span></td><td class="right-cell">
              {#if u.group}<ConfirmButton label={t('Delete')} confirm={t('Delete {name}', { name: u.name })} run={() => dom({ action: 'deletegroup', name: u.name })} />
              {:else}<button class="ui-btn sm" onclick={() => (d = { action: 'password', name: u.name, group: '', realm: '', password: '' })}>{t('New password')}</button><button class="ui-btn sm" onclick={() => (d = { action: 'member', name: u.name, group: '', realm: '', password: '' })}>{t('Add to a group')}</button><button class="ui-btn sm" onclick={() => dom({ action: 'enable', name: u.name })}>{t('Turn on')}</button><ConfirmButton label={t('Turn off')} confirm={t('{name} no longer signs in', { name: u.name })} run={() => dom({ action: 'disable', name: u.name })} /><ConfirmButton label={t('Delete')} confirm={t('Delete {name}', { name: u.name })} run={() => dom({ action: 'deleteuser', name: u.name })} />{/if}</td></tr>
          {/each}
        </tbody></table></div>{/if}
      {/snippet}
    </Wait>
  {/if}
{/if}

{#if zone}{@const z = zone}<TextEditor {s} path={z.file} save={(text, hash) => s.put(`/dns/${encodeURIComponent(z.name)}`, { text, hash })} onclose={() => (zone = null)} />{/if}
<Dialog open={!!nt} title={t('New tunnel')} onclose={() => (nt = null)}>
  {#if nt}<div class="deck-form"><label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" bind:value={nt.name} /></label><label class="ui-field"><span class="label">{t('Address of the server in the tunnel')}</span><input class="ui-input mono" bind:value={nt.address} /></label><label class="ui-field"><span class="label">{t('Port (UDP)')}</span><input class="ui-input" type="number" min="1" max="65535" bind:value={nt.port} /></label><label><input type="checkbox" bind:checked={nt.internet} /> {t('Devices reach the networks behind this server')}</label></div>{/if}
  {#snippet footer()}<button class="ui-btn primary" onclick={async () => (await s.change(() => s.post('/tunnels', nt), t('Made'))) && ((nt = null), void tunnels.load())}>{t('Create')}</button>{/snippet}
</Dialog>
<Dialog open={!!np} title={t('Add a device')} onclose={() => (np = null)}>
  {#if np}<div class="deck-form"><label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={np.name} placeholder="phone" /></label><label class="ui-field"><span class="label">{t('Address by which it reaches this server')}</span><input class="ui-input mono" bind:value={np.endpoint} /></label><label class="ui-field"><span class="label">{t('Networks that go through the tunnel (empty: only the tunnel’s own; 0.0.0.0/0: everything)')}</span><input class="ui-input mono" bind:value={np.routes} /></label><label class="ui-field"><span class="label">{t('Name server (optional)')}</span><input class="ui-input mono" bind:value={np.dns} /></label></div>{/if}
  {#snippet footer()}<button class="ui-btn primary" disabled={!np?.name.trim() || !np.endpoint.trim()} onclick={addPeer}>{t('Add')}</button>{/snippet}
</Dialog>
<Dialog open={!!given} title={t('Settings of the device')} onclose={() => (given = '')}>
  <div class="deck"><p>{t('Import this file in the WireGuard app. It holds the device’s key and is shown only once.')}</p><pre class="code">{given}</pre></div>
  {#snippet footer()}<a class="ui-btn primary" href={'data:text/plain;charset=utf-8,' + encodeURIComponent(given)} download="wireguard.conf">{t('Download')}</a>{/snippet}
</Dialog>
<Dialog open={!!nz} title={t('New zone')} onclose={() => (nz = null)}>
  {#if nz}<div class="deck-form"><label class="ui-field"><span class="label">{t('Domain')}</span><input class="ui-input mono" bind:value={nz.name} placeholder="example.com" /></label><label class="ui-field"><span class="label">{t('Address of the domain')}</span><input class="ui-input mono" bind:value={nz.address} /></label><label class="ui-field"><span class="label">{t('Name server')}</span><input class="ui-input mono" bind:value={nz.server} placeholder={'ns1.' + (nz.name || 'example.com')} /></label><label class="ui-field"><span class="label">{t('E-mail of who keeps it')}</span><input class="ui-input" bind:value={nz.email} placeholder={'admin@' + (nz.name || 'example.com')} /></label></div>{/if}
  {#snippet footer()}<button class="ui-btn primary" disabled={!nz?.name.trim() || !nz.address.trim()} onclick={async () => (await s.change(() => s.post('/dns', { ...nz, server: nz!.server || 'ns1.' + nz!.name, email: nz!.email || 'admin@' + nz!.name }), t('Made'))) && ((nz = null), void zones.load())}>{t('Create')}</button>{/snippet}
</Dialog>
<Dialog open={!!d} title={d ? `${DOM[d.action]}${d.action === 'password' || d.action === 'member' ? ': ' + d.name : ''}` : ''} onclose={() => (d = null)}>
  {#if d}<div class="deck-form">
    {#if d.action === 'provision'}<label class="ui-field"><span class="label">{t('Name of the domain')}</span><input class="ui-input mono" bind:value={d.realm} placeholder="ad.example.com" /></label>{:else if d.action === 'user' || d.action === 'group'}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={d.name} /></label>{:else if d.action === 'member'}<label class="ui-field"><span class="label">{t('Group')}</span><select class="ui-input" bind:value={d.group}><option value="">{t('Choose')}</option>{#each list(domain.data?.list).filter((x) => x.group) as g (g.name)}<option>{g.name}</option>{/each}</select></label>{/if}
    {#if ['provision', 'user', 'password'].includes(d.action)}<label class="ui-field"><span class="label">{d.action === 'provision' ? t('Password of the administrator') : t('Password')}</span><input class="ui-input" type="password" bind:value={d.password} autocomplete="new-password" /></label>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn primary" disabled={!d || (d.action === 'provision' ? !d.realm.includes('.') || d.password.length < 8 : d.action === 'member' ? !d.group : !d.name.trim() || (d.action !== 'group' && d.password.length < 7))} onclick={() => dom({ ...d! })}>{t('Do it')}</button>{/snippet}
</Dialog>
