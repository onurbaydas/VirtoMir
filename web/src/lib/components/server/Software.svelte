<script lang="ts">
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, words, type Srv, type Unit } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface Soft { id: string; name: string; kind: string; about: string; installed: boolean; units: Unit[]; configs: string[]; logs: string[]; offered: boolean }
  interface Site { name: string; domains: string[]; kind: string; target: string; port: number; certificate?: string; key?: string; path: string; enabled: boolean; ours: boolean }
  let { s, view }: { s: Srv; view: string } = $props()
  const soft = new Ask(async () => list((await s.get<{ software: Soft[] }>('/software')).software))
  const sites = new Ask(async () => list((await s.get<{ sites: Site[] }>('/sites')).sites))
  const certs = new Ask(async () => list((await s.get<{ certificates: { path: string; key?: string; names: string[] }[] }>('/certificates')).certificates).filter((c) => c.key))
  $effect(() => {
    if (view === 'sites') {
      void sites.load()
      void certs.load()
    } else void soft.load()
  })
  const KIND: Record<string, string> = { web: t('Web'), database: t('Databases'), sharing: t('Shared folders'), network: t('Network'), mail: t('Mail'), directory: t('Directories'), security: t('Security'), system: t('System') }
  const ABOUT: Record<string, string> = {
    nginx: t('Web server and reverse proxy'), apache: t('Web server'), caddy: t('Web server that gets its certificates by itself'), haproxy: t('Load balancer'), php: t('PHP for web servers (FPM)'), mariadb: t('Relational database'), postgresql: t('Relational database'), redis: t('Key-value store in memory'), mongodb: t('Document database, from its own repository'),
    samba: t('Shared folders for Windows, macOS and Linux'), 'samba-ad': t('Active Directory domain controller'), nfs: t('Shared folders for Linux and UNIX'), vsftpd: t('FTP server'), bind: t('DNS server'), dnsmasq: t('Small DNS and DHCP server'), dhcpd: t('DHCP server'), squid: t('Web proxy'), wireguard: t('VPN'), openvpn: t('VPN'), postfix: t('Mail server (SMTP)'), dovecot: t('Mailboxes over IMAP and POP3'), openldap: t('LDAP directory'),
    sshd: t('Sign-in over SSH'), fail2ban: t('Shuts out addresses that guess passwords'), firewall: t('Decides which ports others reach'), certbot: t('Certificates from Let’s Encrypt'), chrony: t('Keeps the clock right'), docker: t('Containers'), podman: t('Containers without a daemon'), 'guest-agent': t('Lets VirtoMir speak with this machine'),
  }
  // Where the settings of a program have a panel of their own.
  const PANEL: Record<string, string> = { nginx: 'software/sites', mariadb: 'databases/mysql', postgresql: 'databases/postgresql', redis: 'databases/redis', mongodb: 'databases/mongodb', samba: 'shares', nfs: 'shares', wireguard: 'vpn', bind: 'dns', postfix: 'mail', 'samba-ad': 'directory', openldap: 'directory/ldap', sshd: 'security/ssh', firewall: 'firewall', fail2ban: 'security/guessing', certbot: 'security/certificates', docker: 'containers', podman: 'containers' }
  const job = (x: Soft, a: 'install' | 'remove') => s.job(`/software/${x.id}/${a}`, {}, a === 'install' ? t('{name} installed', { name: x.name }) : t('{name} removed', { name: x.name }), () => void soft.load())
  const act = async (u: string, a: string) => (await s.change(() => s.post(`/units/${encodeURIComponent(u)}/actions/${a}`), t('Done')), void soft.load())
  let f = $state<{ fresh: boolean; name: string; domains: string; kind: string; target: string; port: number; cert: string } | null>(null)
  const open = (x?: Site) => (f = { fresh: !x, name: x?.name ?? '', domains: list(x?.domains).join(' '), kind: x?.kind ?? 'files', target: x?.target ?? '', port: x?.port || 80, cert: x?.certificate ?? '' })
  async function save() {
    const x = f!
    const c = certs.data?.find((y) => y.path === x.cert)
    const name = x.name.trim() || words(x.domains)[0] || 'site'
    if (await s.change(() => s.put('/sites', { name, domains: words(x.domains), kind: x.kind, target: x.target.trim() || (x.kind === 'proxy' ? '' : '/var/www/' + name), port: x.port, certificate: c?.path ?? '', key: c?.key ?? '', path: '', enabled: true, ours: true }), t('Saved'))) ((f = null), void sites.load())
  }
  const siteAct = async (x: Site, a: string) => (await s.change(() => s.post(`/sites/${encodeURIComponent(x.name)}/actions/${a}`), t('Done'))) && void sites.load()
</script>

<nav class="tabs" aria-label={t('Software')}><a class:on={view !== 'sites'} href={s.href('software')} onclick={router.link}>{t('Software')}</a><a class:on={view === 'sites'} href={s.href('software/sites')} onclick={router.link}>{t('Websites')}</a></nav>
{#if view === 'sites'}
  <div class="bar"><p class="small muted">{t('Websites of Nginx. Others are edited in their files.')}</p><button class="ui-btn sm primary" onclick={() => open()}>{t('New website')}</button></div>
  <Wait ask={sites}>
    {#snippet children(l)}
      <div class="ui-panel"><table class="t"><tbody>
        {#each l as x (x.path)}
          <tr><td><strong>{list(x.domains).join(', ') || x.name}</strong> {#if x.certificate}<span class="tag">HTTPS</span>{/if}<br /><span class="small muted mono">{x.target || x.path}</span></td><td><span class="pill {x.enabled ? '' : 'off'}">{x.enabled ? t('on') : t('off')}</span></td>
            <td class="right-cell">{#if x.ours}<button class="ui-btn sm" onclick={() => open(x)}>{t('Edit')}</button>{/if}<a class="ui-btn sm" href={s.href('files' + x.path)} onclick={router.link}>{t('Edit file')}</a><button class="ui-btn sm" onclick={() => siteAct(x, x.enabled ? 'disable' : 'enable')}>{x.enabled ? t('Turn off') : t('Turn on')}</button><ConfirmButton label={t('Delete')} confirm={t('Delete the settings, keep the files')} run={() => siteAct(x, 'delete')} /></td></tr>
        {:else}<tr><td class="muted">{t('No websites yet')}</td></tr>{/each}
      </tbody></table></div>
    {/snippet}
  </Wait>
{:else}
  <Wait ask={soft}>
    {#snippet children(l)}
      {#each Object.keys(KIND) as k (k)}
        <section class="ui-panel card"><h3>{KIND[k]}</h3><table class="t"><tbody>
          {#each l.filter((x) => x.kind === k) as x (x.id)}
            <tr><td><strong>{x.name}</strong>{#each list(x.units) as u (u.name)}{#if x.installed} <a class="pill {u.active === 'active' ? '' : u.active === 'failed' ? 'drop' : 'off'}" href={s.href('services/' + u.name)} onclick={router.link}>{u.name.replace('.service', '')}</a>{/if}{/each}<br /><span class="small muted">{ABOUT[x.id] ?? x.about}</span>
              {#if x.installed}<br /><span class="small">{#each list(x.configs) as c (c)}<a class="mono" href={s.href('files' + c)} onclick={router.link}>{c}</a> {/each}</span>{/if}</td>
              <td class="right-cell">
                {#if x.installed}
                  {#if PANEL[x.id]}<a class="ui-btn sm primary" href={s.href(PANEL[x.id])} onclick={router.link}>{t('Manage')}</a>{/if}
                  {#each list(x.units).slice(0, 1) as u (u.name)}{#if u.active === 'active'}<button class="ui-btn sm" onclick={() => act(u.name, 'restart')}>{t('Restart')}</button>{:else}<button class="ui-btn sm" onclick={() => act(u.name, 'start')}>{t('Start')}</button>{/if}{/each}
                  {#if !['sshd', 'guest-agent'].includes(x.id)}<ConfirmButton label={t('Remove')} confirm={t('Remove {name}', { name: x.name })} run={() => job(x, 'remove')} />{/if}
                {:else if x.offered}<button class="ui-btn sm" onclick={() => job(x, 'install')}>{t('Install')}</button>{:else}<span class="small muted">{t('Not offered by this distribution')}</span>{/if}
              </td></tr>
          {/each}
        </tbody></table></section>
      {/each}
    {/snippet}
  </Wait>
{/if}
<Dialog open={!!f} title={f?.fresh ? t('New website') : (f?.name ?? '')} onclose={() => (f = null)}>
  {#if f}<div class="deck-form">
    <label class="ui-field"><span class="label">{t('Domains')}</span><input class="ui-input mono" bind:value={f.domains} placeholder="example.com www.example.com" /></label>
    <label class="ui-field"><span class="label">{t('It shows')}</span><select class="ui-input" bind:value={f.kind}><option value="files">{t('files of a folder')}</option><option value="php">{t('a PHP program')}</option><option value="proxy">{t('a program that listens on a port')}</option></select></label>
    <label class="ui-field"><span class="label">{f.kind === 'proxy' ? t('Address of the program') : t('Folder (empty: a new one)')}</span><input class="ui-input mono" bind:value={f.target} placeholder={f.kind === 'proxy' ? 'http://127.0.0.1:3000' : '/var/www/example.com'} /></label>
    <label class="ui-field"><span class="label">{t('Port')}</span><input class="ui-input" type="number" min="1" max="65535" bind:value={f.port} /></label>
    <label class="ui-field"><span class="label">HTTPS</span><select class="ui-input" bind:value={f.cert}><option value="">{t('No certificate')}</option>{#each certs.data ?? [] as c (c.path)}<option value={c.path}>{list(c.names).join(', ')}</option>{/each}</select></label>
    <p class="hint"><a href={s.href('security/certificates')} onclick={router.link}>{t('Get a certificate')}</a></p>
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!f || (!f.domains.trim() && !f.name.trim()) || (f.kind === 'proxy' && !f.target.trim())} onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
