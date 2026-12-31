<script lang="ts">
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, words, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface SSH { port: number; rootLogin: string; passwords: boolean; keys: boolean; maxTries: number; allowUsers: string[]; allowGroups: string[]; forwarding: boolean; x11: boolean; idleSeconds: number; graceSeconds: number; keyUsers: string[] }
  interface Cert { path: string; key?: string; subject: string; names: string[]; issuer: string; expires: string; days: number; certbot?: string; selfSigned: boolean; usedBy: string[] }
  interface Item { name: string; value: string }
  interface Mac { kind: string; mode: string; atBoot: string; booleans: Item[]; profiles: Item[]; denials: string[] }
  let { s, view }: { s: Srv; view: string } = $props()
  const VIEWS = $derived([['', t('Check-up')], ['ssh', t('SSH sign-in')], ['certificates', t('Certificates')], ['guessing', t('Password guessing')], ['mac', 'SELinux / AppArmor']])
  const scan = new Ask(async () => list((await s.get<{ findings: { id: string; level: string; detail?: string }[] }>('/scan')).findings))
  const ssh = new Ask(async () => {
    const d = await s.get<SSH>('/ssh')
    f = { ...d, users: list(d.allowUsers).join(' '), groups: list(d.allowGroups).join(' ') }
    return d
  })
  const certs = new Ask(async () => list((await s.get<{ certificates: Cert[] }>('/certificates')).certificates))
  const jails = new Ask(async () => list((await s.get<{ jails: { name: string; failed: number; total: number; banned: string[] }[] }>('/jails')).jails))
  const mac = new Ask(() => s.get<Mac>('/mac'))
  $effect(() => void ({ '': scan, ssh, certificates: certs, guessing: jails, mac }[view] ?? scan).load())
  let f = $state<(SSH & { users: string; groups: string }) | null>(null)
  const saveSSH = async () => {
    const { users, groups, ...x } = $state.snapshot(f)!
    if (await s.risky(() => s.put('/ssh', { ...x, allowUsers: words(users), allowGroups: words(groups) }))) void ssh.load()
  }
  let c = $state<{ domains: string; email: string; how: string; webroot: string; staging: boolean } | null>(null)
  const getCert = async () => (await s.job('/certificates', { ...c, domains: words(c!.domains) }, t('The certificate is there'), () => void certs.load())) && (c = null)
  let ban = $state({ jail: '', address: '' })
  const setBan = async (jail: string, address: string, on: boolean) => (await s.change(() => s.post('/jails', { jail, address, ban: on }), t('Done'))) && ((ban.address = ''), void jails.load())
  const setMac = async (name: string, value: string) => (await s.change(() => s.put('/mac', { name, value }), t('Saved'))) && void mac.load()
  let bq = $state('')
  const TEXT: Record<string, [string, string]> = {
    'ssh-root': [t('Sign-in of root over SSH with a password'), 'security/ssh'], 'ssh-password': [t('Sign-in over SSH with passwords, not only keys'), 'security/ssh'], 'ssh-empty': [t('Sign-in over SSH with an empty password'), 'security/ssh'],
    'empty-password': [t('Accounts without a password'), 'users'], 'second-root': [t('Accounts with root’s rights (UID 0)'), 'users'], 'sudo-nopasswd': [t('Accounts that become root without a password'), 'users'],
    firewall: [t('Firewall'), 'firewall'], 'open-service': [t('Services that everybody reaches and nobody should'), 'network'], 'writable-etc': [t('Files in /etc that everybody may change'), 'files/etc'], suid: [t('Unusual programs that run as root (SUID)'), 'files'], shadow: [t('Who reads the password file'), 'files/etc'],
    mac: ['SELinux / AppArmor', 'security/mac'], clock: [t('The clock is kept right'), 'system'], guessing: [t('Failed sign-ins in the last day'), 'security/guessing'], fail2ban: [t('Addresses that guess are shut out (Fail2ban)'), 'security/guessing'],
    sysctl: [t('Kernel settings for the network'), 'system'], 'plain-service': [t('Services without encryption (telnet, FTP …)'), 'services'], 'security-updates': [t('Waiting security updates'), 'packages'], 'automatic-updates': [t('Security updates come by themselves'), 'packages'], certificate: [t('Certificates about to expire'), 'security/certificates'],
  }
  const ORDER = ['bad', 'warn', 'note', 'ok']
  const LEVEL: Record<string, [string, string]> = { bad: ['drop', t('fix it')], warn: ['warn', t('better change')], note: ['off', t('good to know')], ok: ['', t('no problem')] }
</script>

<nav class="tabs" aria-label={t('Security')}>{#each VIEWS as [id, label] (id)}<a class:on={view === id} href={s.href('security' + (id ? '/' + id : ''))} onclick={router.link}>{label}</a>{/each}</nav>

{#if view === 'ssh'}
  <Wait ask={ssh}>
    {#snippet children(d)}
      {#if f}
        <div class="ui-panel card deck-form">
          <label class="ui-field"><span class="label">{t('Port')}</span><input class="ui-input" type="number" min="1" max="65535" bind:value={f.port} /></label>
          <label class="ui-field"><span class="label">{t('May root sign in?')}</span><select class="ui-input" bind:value={f.rootLogin}><option value="no">{t('No')}</option><option value="prohibit-password">{t('With a key only')}</option><option value="yes">{t('Yes, also with a password')}</option></select></label>
          <label><input type="checkbox" bind:checked={f.keys} /> {t('Sign in with keys')}</label>
          <label><input type="checkbox" bind:checked={f.passwords} disabled={f.passwords && !list(d.keyUsers).length} /> {t('Sign in with passwords')}</label>
          <p class="hint">{list(d.keyUsers).length ? t('Have a key: {names}', { names: d.keyUsers.join(', ') }) : t('Nobody has a key yet, so passwords stay on.')}</p>
          <label class="ui-field"><span class="label">{t('Only these users (empty: all)')}</span><input class="ui-input" bind:value={f.users} /></label>
          <label class="ui-field"><span class="label">{t('Only these groups (empty: all)')}</span><input class="ui-input" bind:value={f.groups} /></label>
          <label class="ui-field"><span class="label">{t('Wrong tries per connection')}</span><input class="ui-input" type="number" min="1" max="20" bind:value={f.maxTries} /></label>
          <label class="ui-field"><span class="label">{t('Seconds to sign in')}</span><input class="ui-input" type="number" min="0" max="3600" bind:value={f.graceSeconds} /></label>
          <label class="ui-field"><span class="label">{t('Ask silent clients every (seconds, 0: never)')}</span><input class="ui-input" type="number" min="0" max="86400" bind:value={f.idleSeconds} /></label>
          <label><input type="checkbox" bind:checked={f.forwarding} /> {t('Allow tunnels (port forwarding)')}</label>
          <label><input type="checkbox" bind:checked={f.x11} /> {t('Allow windows over SSH (X11)')}</label>
          <p class="hint">{t('The change is undone by itself after 90 seconds unless you confirm that the server still answers.')}</p>
          <div class="right"><button class="ui-btn primary" onclick={saveSSH}>{t('Try it')}</button><a class="ui-btn" href={s.href('files/etc/ssh/sshd_config')} onclick={router.link}>{t('Edit file')}</a></div>
        </div>
      {/if}
    {/snippet}
  </Wait>
{:else if view === 'certificates'}
  <div class="bar"><span></span><button class="ui-btn sm primary" onclick={() => (c = { domains: '', email: '', how: 'nginx', webroot: '', staging: false })}>{t('New certificate')}</button></div>
  <Wait ask={certs}>
    {#snippet children(l)}
      <div class="ui-panel"><table class="t"><tbody>
        {#each l as x (x.path)}
          <tr><td><strong>{list(x.names).join(', ') || x.subject}</strong><br /><span class="small muted">{x.selfSigned ? t('signed by itself') : x.issuer} · <span class="mono">{x.path}</span>{list(x.usedBy).length ? ` · ${t('used by {names}', { names: x.usedBy.join(', ') })}` : ''}</span></td>
            <td><span class="pill {x.days < 7 ? 'drop' : x.days < 21 ? 'warn' : ''}">{x.days < 0 ? t('expired') : t('{n} days left', { n: x.days })}</span></td>
            <td class="right-cell">{#if x.certbot}<button class="ui-btn sm" onclick={() => s.job(`/certificates/${encodeURIComponent(x.certbot!)}/renew`, {}, t('Renewed'), () => void certs.load())}>{t('Renew')}</button><ConfirmButton label={t('Delete')} confirm={t('Delete this certificate')} run={() => s.job(`/certificates/${encodeURIComponent(x.certbot!)}/delete`, {}, t('Deleted'), () => void certs.load())} />{/if}</td></tr>
        {:else}<tr><td class="muted">{t('No certificates found')}</td></tr>{/each}
      </tbody></table></div>
    {/snippet}
  </Wait>
{:else if view === 'guessing'}
  <Wait ask={jails}>
    {#snippet children(l)}
      {#each l as j (j.name)}
        <section class="ui-panel card"><div class="card-head"><h3>{j.name}</h3><span class="small muted">{t('{n} wrong tries, {m} shut out now', { n: j.total, m: list(j.banned).length })}</span></div>
          <div class="right">{#each list(j.banned) as a (a)}<ConfirmButton label={a} confirm={t('Let it in again')} run={() => setBan(j.name, a, false)} />{/each}</div></section>
      {/each}
      {#if l.length}<form class="right" onsubmit={(e) => (e.preventDefault(), void setBan(ban.jail || l[0].name, ban.address.trim(), true))}><select class="ui-input" bind:value={ban.jail} aria-label={t('Rule')}><option value="">{l[0].name}</option>{#each l.slice(1) as j (j.name)}<option>{j.name}</option>{/each}</select><input class="ui-input mono" bind:value={ban.address} placeholder="203.0.113.7" aria-label={t('Address')} /><button class="ui-btn sm" disabled={!ban.address.trim()}>{t('Shut out')}</button></form>
      {:else}<p>{t('Fail2ban shuts out addresses that guess passwords. It is not running here.')}</p><button class="ui-btn sm" onclick={() => s.job('/software/fail2ban/install', {}, t('Installed'), () => void jails.load())}>{t('Install Fail2ban')}</button>{/if}
    {/snippet}
  </Wait>
{:else if view === 'mac'}
  <Wait ask={mac}>
    {#snippet children(d)}
      {#if d.kind === 'selinux'}
        <section class="ui-panel card"><div class="card-head"><h3>SELinux <span class="pill {d.mode === 'enforcing' ? '' : 'warn'}">{d.mode}</span></h3>{#if d.mode !== 'disabled'}<ConfirmButton label={d.mode === 'enforcing' ? t('Only watch') : t('Enforce')} confirm={d.mode === 'enforcing' ? t('Report, but refuse nothing') : t('Refuse what the rules forbid')} run={() => setMac('', d.mode === 'enforcing' ? 'permissive' : 'enforcing')} />{/if}</div>
          <p class="small muted">{t('After a restart: {mode}', { mode: d.atBoot })}</p>
          <input class="ui-input" type="search" bind:value={bq} placeholder={t('Search the switches…')} aria-label={t('Search the switches…')} />
          <table class="t"><tbody>{#each list(d.booleans).filter((b) => (bq ? b.name.includes(bq) : b.value === 'on')).slice(0, 80) as b (b.name)}<tr><td class="mono small">{b.name}</td><td class="right-cell"><button class="ui-btn sm" onclick={() => setMac(b.name, b.value === 'on' ? 'off' : 'on')}>{b.value === 'on' ? t('on') : t('off')}</button></td></tr>{/each}</tbody></table></section>
      {:else if d.kind === 'apparmor'}
        <section class="ui-panel card"><h3>AppArmor</h3><table class="t"><tbody>{#each list(d.profiles) as p (p.name)}<tr><td class="mono small">{p.name}</td><td class="right-cell"><select class="ui-input" value={p.value} onchange={(e) => setMac(p.name, e.currentTarget.value)} aria-label={p.name}><option value="enforce">{t('Enforce')}</option><option value="complain">{t('Only watch')}</option>{#if !['enforce', 'complain'].includes(p.value)}<option>{p.value}</option>{/if}</select></td></tr>{/each}</tbody></table></section>
      {:else}<p class="muted">{t('This server has neither SELinux nor AppArmor.')}</p>{/if}
      {#if list(d.denials).length}<section class="ui-panel card"><h3>{t('What was refused lately')}</h3><pre class="code">{d.denials.join('\n')}</pre></section>{/if}
    {/snippet}
  </Wait>
{:else}
  <div class="bar"><p class="muted small">{t('Looks at the settings that matter most. It changes nothing.')}</p><button class="ui-btn sm" disabled={scan.busy} onclick={scan.load}>{scan.busy ? t('Looking…') : t('Look again')}</button></div>
  <Wait ask={scan}>
    {#snippet children(l)}
      <div class="ui-panel"><table class="t"><tbody>
        {#each [...l].sort((a, b) => ORDER.indexOf(a.level) - ORDER.indexOf(b.level)) as x, i (i)}
          <tr><td><span class="pill {LEVEL[x.level]?.[0] ?? ''}">{LEVEL[x.level]?.[1] ?? x.level}</span></td><td><strong>{TEXT[x.id]?.[0] ?? x.id}</strong>{#if x.detail}<br /><span class="small muted wrap">{x.detail}</span>{/if}</td><td class="right-cell">{#if x.level !== 'ok' && TEXT[x.id]}<a class="ui-btn sm" href={s.href(TEXT[x.id][1])} onclick={router.link}>{t('Go there')}</a>{/if}</td></tr>
        {/each}
      </tbody></table></div>
    {/snippet}
  </Wait>
{/if}
<Dialog open={!!c} title={t('New certificate')} onclose={() => (c = null)}>
  {#if c}<div class="deck-form">
    <label class="ui-field"><span class="label">{t('Domains')}</span><input class="ui-input mono" bind:value={c.domains} placeholder="example.com www.example.com" /></label>
    <label class="ui-field"><span class="label">{t('From')}</span><select class="ui-input" bind:value={c.how}><option value="nginx">{t('Let’s Encrypt, through Nginx')}</option><option value="apache">{t('Let’s Encrypt, through Apache')}</option><option value="webroot">{t('Let’s Encrypt, through a folder of a website')}</option><option value="standalone">{t('Let’s Encrypt, port 80 is free here')}</option><option value="self">{t('Signed by itself (browsers warn)')}</option></select></label>
    {#if c.how !== 'self'}<label class="ui-field"><span class="label">{t('E-mail for warnings (optional)')}</span><input class="ui-input" type="email" bind:value={c.email} /></label><label><input type="checkbox" bind:checked={c.staging} /> {t('Only try it (test certificate)')}</label><p class="hint">{t('The domains must lead to this server, and port 80 must be reachable from the internet.')}</p>{/if}
    {#if c.how === 'webroot'}<label class="ui-field"><span class="label">{t('Folder')}</span><input class="ui-input mono" bind:value={c.webroot} placeholder="/var/www/html" /></label>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (c = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!c?.domains.trim()} onclick={getCert}>{t('Get it')}</button>{/snippet}
</Dialog>

<style>
  .wrap { white-space: pre-wrap; word-break: break-word; }
</style>
