<script lang="ts">
  // Services on one port with several machines behind it: who answers, and who steps in.
  import { SvelteMap } from 'svelte/reactivity'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { connections, KNOWN_SERVICES, serviceLacks, type Service, type ServiceState } from '../connect'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { list } from '../reply'
  import { words, type ServerRow } from '../servers.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  let { services, rows, name, reload }: { services: Service[]; rows: ServerRow[]; name: (id: string) => string; reload: () => Promise<void> } = $props()

  const live = new SvelteMap<string, Record<string, ServiceState> | string>()
  const ask = (server: string) => connections.servicesState(server).then((s) => live.set(server, s), (e) => live.set(server, errorText(e)))
  let ids = $derived([...new Set(services.map((x) => x.server))].join(' '))
  $effect(() => {
    const now = ids.split(' ').filter(Boolean)
    const all = () => !document.hidden && now.forEach((id) => void ask(id))
    all()
    const timer = setInterval(all, 10000)
    return () => clearInterval(timer)
  })
  const stateOf = (x: Service) => {
    const s = live.get(x.server)
    return typeof s === 'string' ? s : s?.[x.id]
  }

  let form = $state<Service | null>(null)
  let kind = $state('')
  let allow = $state('')
  let machines = $derived(rows.filter((s) => s.kind === 'machine').map((s) => ({ uuid: s.id.slice(3), name: s.name })))
  function open(x?: Service) {
    form = x ? { ...$state.snapshot(x), allow: undefined } : { id: '', name: '', server: rows[0]?.id ?? '', port: 0, backends: [], balance: 'round', tell: false }
    allow = list(x?.allow).join(', ')
    kind = x ? 'other' : ''
  }
  function choose(k: string) {
    kind = k
    const [n, port, balance] = KNOWN_SERVICES.find(([x]) => x === k) ?? ['', 0, 'round' as const]
    Object.assign(form!, { name: n, port, balance, backends: [{ address: '', machine: machines[0]?.uuid, port }, ...(k === 'other' ? [] : [{ address: '', machine: machines[1]?.uuid, port }])] })
  }
  const LACKS = $derived({ '': '', name: t('Give it a name'), server: t('Choose a server'), port: t('Enter a port between 1 and 65535'), backend: t('Say what is behind it, with its port') })
  let lacks = $derived(form ? LACKS[serviceLacks(form)] : '')
  async function save() {
    const x = $state.snapshot(form)!
    x.name = x.name.trim()
    x.allow = words(allow)
    x.backends = x.backends.map((b) => ({ ...b, address: b.machine ? '' : b.address.trim() }))
    try {
      const after = () => (void reload(), void ask(x.server))
      track(await connections.saveService(x), { success: t('{name} is served on port {port}', { name: x.name, port: x.port }), onSuccess: after, onFailure: after })
      form = null
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }
  const machineName = (uuid: string) => machines.find((m) => m.uuid === uuid)?.name
</script>

<div class="bar"><p class="muted">{t('One port for a database, mail, a game or remote desktops, with several machines behind it. When one stops answering, the others take over.')}</p>
  <button class="ui-btn primary" disabled={!rows.length} onclick={() => open()}><Plus size={14} /> {t('Share a service')}</button></div>
{#if services.length}<div class="ui-panel" style="overflow-x: auto"><table class="t"><thead><tr><th>{t('Name')}</th><th>{t('Behind it')}</th><th>{t('State')}</th><th>{t('Traffic')}</th><th></th></tr></thead><tbody>
  {#each services as x (x.id)}{@const s = stateOf(x)}{@const st = typeof s === 'object' ? s : undefined}{@const up = st?.backends.filter((b) => b.up).length ?? 0}
    <tr><td><strong>{x.name}</strong><br /><span class="small muted">{name(x.server)} <span class="mono">:{x.port}</span></span></td>
      <td>{#each x.backends as b, i (i)}{@const bs = st?.backends[i]}<div title={bs?.why}>{#if bs}<span class="pill" class:drop={!bs.up}>{bs.up ? t('up') : t('down')}</span>{/if}
        {#if b.machine && machineName(b.machine)}{machineName(b.machine)}{/if} <span class="mono small">{b.address}:{b.port}</span>{#if x.balance === 'spare' && i}{' '}<span class="small muted">{t('steps in')}</span>{/if}</div>{/each}</td>
      <td>{#if typeof s === 'string'}<span class="pill drop" title={s}>{t('no answer')}</span>
        {:else if st}<span class="pill" class:drop={!up} class:warn={up > 0 && up < st.backends.length}>{!up ? t('none of them answers') : up < st.backends.length ? t('{up} of {of} answer', { up, of: st.backends.length }) : t('all of them answer')}</span>{/if}</td>
      <td class="small muted">{#if st}{t('{n} connected now', { n: st.connections })}<br />↓ {formatBytes(st.receivedBytes)} · ↑ {formatBytes(st.sentBytes)}{#if st.refused}<br />{t('{n} turned away', { n: st.refused })}{/if}{/if}</td>
      <td class="right-cell"><button class="ui-btn sm" onclick={() => open(x)}>{t('Edit')}</button>
        <ConfirmButton label={t('Delete')} confirm={t('{name} is no longer reached on port {port}', { name: x.name, port: x.port })} failure={t('Not done')} run={async () => void track(await connections.deleteService(x.id, typeof s === 'string'), { success: t('The service is gone'), onSuccess: () => void reload(), onFailure: () => void reload() })} /></td></tr>{/each}
</tbody></table></div>
{:else}<div class="ui-panel card"><p>{t('No service is shared yet.')}</p><p class="muted">{t('Websites belong under Published sites: they get a certificate there.')}</p></div>{/if}

<Dialog open={!!form} width={640} title={form?.id ? t('Edit the service') : t('Share a service')} onclose={() => (form = null)}>
  {#if form}<div class="deck-form">
    {#if !form.id}<label class="ui-field"><span class="label">{t('What is it')}</span><select class="ui-input" value={kind} onchange={(e) => choose(e.currentTarget.value)}><option value="" disabled>{t('Choose…')}</option>{#each KNOWN_SERVICES as [n] (n)}<option value={n}>{n}</option>{/each}<option value="other">{t('Something else')}</option></select></label>{/if}
    {#if kind}
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={form.name} maxlength="60" /></label>
      <div class="row"><label class="ui-field"><span class="label">{t('On this server')}</span><select class="ui-input" disabled={!!form.id} bind:value={form.server}>{#each rows as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
        <label class="ui-field"><span class="label">{t('On this port')}</span><input class="ui-input mono" type="number" min="1" max="65535" bind:value={form.port} /></label></div>
      <span class="label">{t('Behind it')}</span>
      {#each form.backends as b, i (i)}<div class="row">
        <select class="ui-input" value={b.machine ?? ''} aria-label={t('Machine')} onchange={(e) => { b.machine = e.currentTarget.value || undefined; b.address = '' }}><option value="">{t('An address')}</option>{#each machines as m (m.uuid)}<option value={m.uuid}>{m.name}</option>{/each}</select>
        {#if !b.machine}<input class="ui-input mono" bind:value={b.address} placeholder="192.168.1.20" aria-label={t('Address')} />{/if}
        <input class="ui-input mono" type="number" min="1" max="65535" bind:value={b.port} aria-label={t('Port')} />
        {#if form.backends.length > 1}<button class="ui-btn sm" onclick={() => form!.backends.splice(i, 1)}>{t('Remove')}</button>{/if}</div>{/each}
      <div><button class="ui-btn sm" onclick={() => form!.backends.push({ address: '', port: form!.backends[0]?.port ?? form!.port })}>{t('One more')}</button></div>
      <label class="ui-field"><span class="label">{t('How it is shared')}</span><select class="ui-input" bind:value={form.balance}><option value="round">{t('In turn')}</option><option value="least">{t('To the least busy')}</option><option value="address">{t('Each visitor to the same one')}</option><option value="spare">{t('The first does the work, the others step in')}</option></select></label>
      {#if form.balance === 'spare'}<p class="hint">{t('The data is not copied between them: that is for the database itself to do (replication).')}</p>{/if}
      <label class="ui-field"><span class="label">{t('Only from these networks (empty: from everywhere)')}</span><input class="ui-input mono" bind:value={allow} placeholder="192.168.1.0/24, 10.86.0.0/24" /></label>
      {#if !allow.trim()}<p class="hint">{t('Everybody who reaches this server can connect to this port.')}</p>{/if}
      <details><summary>{t('More')}</summary><label class="check"><input type="checkbox" bind:checked={form.tell} /> {t('Tell it the client’s address (PROXY protocol); it has to expect that')}</label></details>
      {#if lacks}<p class="hint">{lacks}</p>{/if}{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!kind || !!lacks} onclick={save}>{t('Save')}</button>{/snippet}
</Dialog>
