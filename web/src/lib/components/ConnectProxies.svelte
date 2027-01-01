<script lang="ts">
  // Sites under a domain: a reverse proxy on a server, with a certificate that renews itself.
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { connections, missing, newProxy, type Answer, type Proxy } from '../connect'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { list } from '../reply'
  import { words, type ServerRow } from '../servers.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  import ProxyCaught from './ProxyCaught.svelte'
  let { proxies, rows, name, reload }: { proxies: Proxy[]; rows: ServerRow[]; name: (id: string) => string; reload: () => Promise<void> } = $props()

  let p = $state<Proxy | null>(null)
  let had = $state<string[]>([])
  let allow = $state('')
  let force = $state(false)
  let preview = $state('')
  let machines = $derived(rows.filter((s) => s.kind === 'machine').map((s) => ({ uuid: s.id.slice(3), name: s.name })))
  function edit(x?: Proxy) {
    const first = newProxy(rows[0]?.id ?? '')
    // The program that publishes there already stays.
    first.engine = proxies.find((o) => o.server === first.server)?.engine ?? 'caddy'
    first.email = proxies.find((o) => o.email)?.email ?? ''
    p = x ? { ...first, ...$state.snapshot(x), forward: x.forward ?? null } : first
    had = list(x?.users).map((u) => u.name)
    allow = list(x?.allow).join(', ')
    force = false
    preview = ''
  }
  const LACKS = $derived({ '': '', server: t('Choose a server'), domain: t('Enter a domain like shop.example.com'), backend: t('Say what is behind it, with its port'), email: t('Let’s Encrypt wants an e-mail address'), certificate: t('Name the files of the certificate and its key'), password: t('Each user needs a password of at least 8 characters') })
  let lacks = $derived(p ? LACKS[missing(p, had)] : '')
  const full = (): Proxy => ({ ...$state.snapshot(p)!, guard: p!.engine === 'nginx' ? p!.guard : '', allow: words(allow) })
  async function save() {
    try {
      const d = p!.domains[0]
      track(await connections.saveProxy(full(), force), { success: t('{name} is published', { name: d }), onSuccess: () => void reload(), onFailure: () => void reload() })
      p = null
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  async function show() {
    try {
      preview = (await connections.previewProxy(full())).text
    } catch (e) {
      preview = ''
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  let attacks = $state('')
  let attacked = $derived(proxies.find((x) => x.id === attacks))
  let trying = $state('')
  async function test(x: Proxy) {
    trying = x.id
    try {
      await connections.testProxy(x.id)
      await reload()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    trying = ''
  }
  const bad = (a: Answer) => !!a.error || a.status >= 500
  const machine = (uuid: string) => machines.find((m) => m.uuid === uuid)?.name ?? uuid.slice(0, 8)
</script>

<div class="bar"><p class="muted">{t('Nginx or Caddy checks each change itself before it counts; what it does not take is put back.')}</p>
  <button class="ui-btn primary" disabled={!rows.length} onclick={() => edit()}><Plus size={14} /> {t('Publish a site')}</button></div>
{#if proxies.length}<div class="ui-panel"><table class="t"><thead><tr><th>{t('Domain')}</th><th>{t('Behind it')}</th><th>{t('Server')}</th><th>{t('Last test')}</th><th></th></tr></thead><tbody>
  {#each proxies as x (x.id)}<tr>
    <td>{#each x.domains as d (d)}{#if d.startsWith('*')}<strong>{d}</strong>{:else}<a href="{x.https === 'none' ? 'http' : 'https'}://{d}" target="_blank" rel="noreferrer noopener"><strong>{d}</strong></a>{/if}<br />{/each}
      {#if x.https === 'none'}<span class="pill warn">{t('no HTTPS')}</span>{/if}{#if list(x.users).length || x.forward}<span class="pill">{t('sign-in')}</span>{/if}{#if list(x.allow).length}<span class="pill">{t('access list')}</span>{/if}{#if x.guard}<span class="pill">{x.guard === 'watch' ? t('firewall watches') : t('firewall')}</span>{/if}</td>
    <td class="small">{#each x.backends as b, i (i)}{b.machine ? machine(b.machine) + ' ' : ''}<span class="mono">{b.address}:{b.port}</span><br />{/each}</td>
    <td>{name(x.server)}<br /><span class="small muted">{x.engine === 'caddy' ? 'Caddy' : 'Nginx'}</span></td>
    <td>{#if x.last}<span class="pill {bad(x.last) ? 'drop' : ''}" title={x.last.error}>{x.last.error ? t('no answer') : t('{status} in {n} ms', { status: x.last.status, n: x.last.millis })}</span>{#if x.last.leads === false}<br /><span class="small">{t('The domain’s DNS leads somewhere else')}</span>{/if}{/if}</td>
    <td class="right-cell">{#if x.guard}<button class="ui-btn sm" onclick={() => (attacks = x.id)}>{t('Attacks…')}</button> {/if}<button class="ui-btn sm" disabled={trying === x.id} onclick={() => test(x)}>{t('Test')}</button> <button class="ui-btn sm" onclick={() => edit(x)}>{t('Change')}</button>
      <ConfirmButton label={t('Delete')} confirm={t('{name} is gone then', { name: x.domains[0] })} failure={t('Not done')} run={async () => (await connections.deleteProxy(x.id), void reload())} /></td></tr>{/each}
</tbody></table></div>
{:else}<div class="ui-panel card"><p>{t('Nothing is published yet.')}</p><p class="muted">{t('Point a domain at a server, and choose the machine behind it. The certificate comes by itself.')}</p></div>{/if}

<Dialog open={!!p} width={720} title={p?.id ? t('Change the site {name}', { name: p.domains[0] }) : t('Publish a site')} onclose={() => (p = null)}>
  {#if p}<div class="deck-form">
    <label class="ui-field"><span class="label">{t('Domain')}</span><input class="ui-input mono" value={p.domains.join(' ')} oninput={(e) => (p!.domains = words(e.currentTarget.value))} placeholder="shop.example.com" autocapitalize="off" spellcheck="false" /></label>
    <div class="row"><label class="ui-field"><span class="label">{t('Server')}</span><select class="ui-input" bind:value={p.server} disabled={!!p.id}>{#each rows as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
      <label class="ui-field"><span class="label">{t('Program')}</span><select class="ui-input" bind:value={p.engine} disabled={!!p.id}><option value="caddy">Caddy</option><option value="nginx">Nginx</option></select></label></div>
    <span class="label">{t('Behind it')}</span>
    {#each p.backends as b, i (i)}<div class="row">
      <select class="ui-input" value={b.machine ?? ''} onchange={(e) => (b.machine = e.currentTarget.value)} aria-label={t('Machine')}><option value="">{t('An address')}</option>{#each machines as m (m.uuid)}<option value={m.uuid}>{m.name}</option>{/each}</select>
      {#if !b.machine}<input class="ui-input mono" bind:value={b.address} placeholder="192.168.1.20" aria-label={t('Address')} />{/if}
      <input class="ui-input mono" type="number" min="1" max="65535" bind:value={b.port} aria-label={t('Port')} />
      {#if p.backends.length > 1}<button class="ui-btn sm" onclick={() => p!.backends.splice(i, 1)}>{t('Remove')}</button>{/if}</div>{/each}
    <div><button class="ui-btn sm" onclick={() => p!.backends.push({ address: '', port: p!.backends[0].port, tls: p!.backends[0].tls })}>{t('One more, to share the load')}</button></div>
    <div class="row"><label class="ui-field"><span class="label">HTTPS</span><select class="ui-input" bind:value={p.https}><option value="auto">{t('Certificate from Let’s Encrypt')}</option><option value="files">{t('My own certificate')}</option><option value="none">{t('None: everybody on the way can read along')}</option></select></label>
      {#if p.https === 'auto'}<label class="ui-field"><span class="label">{t('E-mail for Let’s Encrypt')}</span><input class="ui-input" type="email" bind:value={p.email} /></label>{/if}</div>
    {#if p.https === 'files'}<div class="row"><label class="ui-field"><span class="label">{t('Certificate (file on the server)')}</span><input class="ui-input mono" bind:value={p.certificate} placeholder="/etc/ssl/site.crt" /></label><label class="ui-field"><span class="label">{t('Key')}</span><input class="ui-input mono" bind:value={p.key} placeholder="/etc/ssl/site.key" /></label></div>{/if}
    <label class="ui-field"><span class="label">{t('Web application firewall')}</span><select class="ui-input" value={p.engine === 'nginx' ? (p.guard ?? '') : ''} disabled={p.engine !== 'nginx'} onchange={(e) => (p!.guard = e.currentTarget.value as Proxy['guard'])}>
      <option value="">{t('Off')}</option><option value="watch">{t('Only watch: write down what looks like an attack')}</option><option value="block">{t('Stop what looks like an attack')}</option></select>
      <span class="hint">{p.engine !== 'nginx' ? t('Only Nginx has one.') : t('Attacks on the site itself, like SQL injection, by the OWASP rules. Watch for some days first: it can take normal requests for attacks.')}</span></label>
    <details><summary>{t('Who may come in')}</summary><div class="deck-form">
      {#each p.users ?? [] as u, i (i)}<div class="row"><input class="ui-input" bind:value={u.name} placeholder={t('User')} aria-label={t('User')} autocomplete="off" /><input class="ui-input" type="password" bind:value={u.password} placeholder={had.includes(u.name) ? t('unchanged') : t('Password')} aria-label={t('Password')} autocomplete="new-password" /><button class="ui-btn sm" onclick={() => p!.users!.splice(i, 1)}>{t('Remove')}</button></div>{/each}
      <div><button class="ui-btn sm" disabled={p.https === 'none' || !!p.forward} title={p.https === 'none' ? t('Passwords need HTTPS') : ''} onclick={() => (p!.users = [...(p!.users ?? []), { name: '', password: '' }])}>{t('Add a user with a password')}</button>
        <button class="ui-btn sm" disabled={!!p.users?.length} onclick={() => (p!.forward = p!.forward ? null : { url: '', signIn: '', headers: ['Remote-User'] })}>{p.forward ? t('Without a sign-in service') : t('Ask a sign-in service')}</button></div>
      {#if p.forward}<label class="ui-field"><span class="label">{t('Its address for checks (Authelia, Authentik, oauth2-proxy)')}</span><input class="ui-input mono" bind:value={p.forward.url} placeholder="http://127.0.0.1:9091/api/authz/auth-request" /></label>
        {#if p.engine === 'nginx'}<label class="ui-field"><span class="label">{t('Its sign-in page')}</span><input class="ui-input mono" bind:value={p.forward.signIn} placeholder="https://auth.example.com/" /></label>{/if}{/if}
      <label class="ui-field"><span class="label">{t('Only from these networks (empty: from everywhere)')}</span><input class="ui-input mono" bind:value={allow} placeholder="192.168.1.0/24, 10.86.0.0/24" /></label></div></details>
    <details><summary>{t('More')}</summary><div class="deck-form">
      <label><input type="checkbox" checked={!!p.backends[0].tls} onchange={(e) => p!.backends.forEach((b) => (b.tls = e.currentTarget.checked))} /> {t('What is behind speaks HTTPS itself (its certificate is not checked)')}</label>
      <label><input type="checkbox" bind:checked={p.remember} disabled={p.https === 'none'} /> {t('Browsers never use plain HTTP again for a year (HSTS)')}</label>
      <div class="row"><label class="ui-field"><span class="label">{t('Share the load')}</span><select class="ui-input" bind:value={p.balance}><option value="round">{t('In turn')}</option><option value="least">{t('To the least busy')}</option><option value="address">{t('Each visitor to the same one')}</option></select></label>
        {#if p.engine === 'caddy'}<label class="ui-field"><span class="label">{t('Health check path (optional)')}</span><input class="ui-input mono" bind:value={p.health} placeholder="/healthz" /></label>{:else}<label class="ui-field"><span class="label">{t('Requests per second and visitor (0: any)')}</span><input class="ui-input" type="number" min="0" bind:value={p.perSecond} /></label>{/if}</div>
      <div class="row"><label class="ui-field"><span class="label">{t('Largest upload in MiB (0: any)')}</span><input class="ui-input" type="number" min="0" bind:value={p.maxBodyMiB} /></label><label class="ui-field"><span class="label">{t('Seconds to wait for an answer (0: long)')}</span><input class="ui-input" type="number" min="0" bind:value={p.timeout} /></label></div>
      {#each p.headers ?? [] as h, i (i)}<div class="row"><input class="ui-input mono" bind:value={h.name} placeholder="X-Frame-Options" aria-label={t('Header')} /><input class="ui-input mono" bind:value={h.value} placeholder="DENY" aria-label={t('Value')} /><button class="ui-btn sm" onclick={() => p!.headers!.splice(i, 1)}>{t('Remove')}</button></div>{/each}
      <div><button class="ui-btn sm" onclick={() => (p!.headers = [...(p!.headers ?? []), { name: '', value: '' }])}>{t('Add a header')}</button></div>
      {#if p.id}<label><input type="checkbox" bind:checked={force} /> {t('Replace what somebody changed by hand in its file')}</label>{/if}</div></details>
    {#if preview}<pre class="code">{preview}</pre>{/if}
    {#if lacks}<p class="hint">{lacks}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (p = null)}>{t('Cancel')}</button><button class="ui-btn" disabled={!!lacks} onclick={show}>{t('Show the configuration')}</button><button class="ui-btn primary" disabled={!!lacks} title={lacks} onclick={save}>{p?.id ? t('Save') : t('Publish')}</button>{/snippet}
</Dialog>

{#if attacked}<ProxyCaught proxy={attacked} {reload} onclose={() => (attacks = '')} />{/if}
