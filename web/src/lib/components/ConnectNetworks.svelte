<script lang="ts">
  // Private networks over WireGuard: who is in, how they do, and the devices let in.
  import { SvelteMap } from 'svelte/reactivity'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText, type Job } from '../api'
  import { connections, deviceLink, memberState, shareable, type Facts, type Health, type PrivateNetwork, type Profile } from '../connect'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import type { ServerRow } from '../servers.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  let { networks, rows, name, reload }: { networks: PrivateNetwork[]; rows: ServerRow[]; name: (id: string) => string; reload: () => Promise<void> } = $props()

  const health = new SvelteMap<string, Health>()
  async function look(id: string) {
    try {
      health.set(id, await connections.health(id))
    } catch {
      // The list says already when nothing answers.
    }
  }
  let ids = $derived(networks.filter((n) => !n.leaving?.length).map((n) => n.id).join(' '))
  $effect(() => {
    const now = ids.split(' ').filter(Boolean)
    const ask = () => !document.hidden && now.forEach((id) => void look(id))
    ask()
    const timer = setInterval(ask, 20000)
    return () => clearInterval(timer)
  })
  const after = (id = '') => () => (void reload(), id && void look(id))
  const ago = (s?: string) => (s ? new Date(s).toLocaleString() : t('never'))

  async function start(what: Promise<Job>, done: string, id = ''): Promise<boolean> {
    try {
      track(await what, { success: done, onSuccess: after(id), onFailure: after(id) })
      return true
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
      return false
    }
  }

  // A new network, or a server for one that is there.
  interface Draft { id: string; name: string; cidr: string; hub: string; members: Record<string, { on: boolean; nat: boolean; endpoint: string; networks: string[] }> }
  let draft = $state<Draft | null>(null)
  const facts = new SvelteMap<string, Facts | string>()
  function open(n?: PrivateNetwork) {
    facts.clear()
    draft = { id: n?.id ?? '', name: n?.name ?? t('Private network'), cidr: '', hub: '', members: Object.fromEntries(free(n).map((s) => [s.id, { on: false, nat: false, endpoint: '', networks: [] }])) }
  }
  const free = (n?: PrivateNetwork) => rows.filter((s) => !n?.members.some((m) => m.server === s.id))
  async function choose(s: string, on: boolean) {
    const m = draft!.members[s]
    m.on = on
    if (draft!.id && on) for (const [k, o] of Object.entries(draft!.members)) if (k !== s) o.on = false
    if (!on || facts.has(s)) return
    facts.set(s, '')
    try {
      const f = await connections.look(s)
      facts.set(s, f)
      m.endpoint ||= f.suggested
    } catch (e) {
      facts.set(s, errorText(e))
    }
  }
  let chosen = $derived(Object.entries(draft?.members ?? {}).filter(([, m]) => m.on))
  let lacks = $derived(
    !draft ? ''
    : !chosen.length || (!draft.id && chosen.length < 2) ? (draft.id ? t('Choose a server') : t('Choose at least two servers'))
    : chosen.some(([s]) => typeof facts.get(s) === 'string') ? (chosen.some(([s]) => facts.get(s)) ? t('A chosen server does not answer') : t('Looking at the servers…'))
    : chosen.some(([, m]) => !m.nat && !m.endpoint.trim()) ? t('Say where each server is reached')
    : !draft.id && chosen.every(([, m]) => m.nat) ? t('At least one server must be reachable for the others')
    : draft.hub && draft.members[draft.hub]?.nat ? t('The server in the middle must be reachable for the others')
    : !draft.name.trim() ? t('Give it a name') : '')
  async function join() {
    const d = $state.snapshot(draft)!
    const members = Object.entries(d.members).filter(([, m]) => m.on).map(([server, m]) => ({ server, endpoint: m.nat ? '' : m.endpoint.trim(), networks: m.networks }))
    const ok = await start(d.id ? connections.putMember(d.id, members[0]) : connections.createNetwork({ name: d.name.trim(), cidr: d.cidr.trim(), hub: d.hub, members }), d.id ? t('The server is in the network') : t('The servers are joined'), d.id)
    if (ok) draft = null
  }

  // A device.
  let device = $state<{ net: PrivateNetwork; name: string; gateway: string; full: boolean; dns: string; days: number } | null>(null)
  let profile = $state<Profile | null>(null)
  let busy = $state(false)
  const gateways = (n: PrivateNetwork) => n.members.filter((m) => m.endpoint && (!n.hub || n.hub === m.server))
  async function letIn() {
    const { net, ...b } = $state.snapshot(device)!
    busy = true
    try {
      profile = await connections.addDevice(net.id, { ...b, name: b.name.trim(), dns: b.dns.trim(), days: Number(b.days) })
      device = null
      void reload()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    } finally {
      busy = false
    }
  }
  function save(p: Profile) {
    const a = document.createElement('a')
    a.href = URL.createObjectURL(new Blob([p.text], { type: 'text/plain' }))
    // WireGuard takes the file's name for the tunnel's: 15 plain characters at most.
    a.download = (p.device.name.normalize('NFKD').replace(/[^A-Za-z0-9_-]+/g, '') || 'virtomir').slice(0, 15) + '.conf'
    a.click()
    URL.revokeObjectURL(a.href)
  }
</script>

<div class="bar"><p class="muted">{t('Every server makes its own key and keeps it. Members and devices reach each other on all ports.')}</p>
  <button class="ui-btn primary" disabled={rows.length < 2} title={rows.length < 2 ? t('Add another server under Operating systems first') : ''} onclick={() => open()}><Plus size={14} /> {t('Join servers')}</button></div>
{#if rows.length < 2}<p class="hint">{t('Add another server under Operating systems first')}</p>{/if}
{#each networks as n (n.id)}
  {@const h = health.get(n.id)}
  <section class="ui-panel card">
    <div class="card-head"><div><h3>{n.name} <span class="tag">{n.cidr}</span></h3><p class="muted small">{n.hub ? t('Everything goes through {name}', { name: name(n.hub) }) : t('Each server talks to each directly where it can')} · UDP {n.port}</p></div>
      <div class="right">{#if n.leaving?.length}<span class="pill drop">{t('being deleted')}</span><ConfirmButton label={t('Forget')} confirm={t('Leave it on {n} servers that do not answer', { n: n.leaving.length })} run={() => start(connections.deleteNetwork(n.id, true), t('Network deleted'))} />
        {:else}<button class="ui-btn sm" disabled={!free(n).length} title={free(n).length ? '' : t('All servers are in it')} onclick={() => open(n)}>{t('Add a server')}</button>
        <button class="ui-btn sm" onclick={() => (device = { net: n, name: '', gateway: gateways(n)[0]?.server ?? '', full: false, dns: '', days: 365 })}>{t('Add a phone or laptop')}</button>
        <ConfirmButton label={t('Delete')} confirm={t('Take it away from {n} servers', { n: n.members.length })} run={() => start(connections.deleteNetwork(n.id), t('Network deleted'))} />{/if}</div></div>
    <table class="t"><thead><tr><th>{t('Server')}</th><th>{t('Address')}</th><th>{t('Reached at')}</th><th>{t('State')}</th><th></th></tr></thead><tbody>
      {#each n.members as m (m.server)}
        {@const s = memberState(n, h, m.server)}
        {@const through = n.devices.filter((d) => d.gateway === m.server).length}
        <tr><td><strong>{name(m.server)}</strong>{#if m.networks?.length}<br /><span class="small muted">{t('shares {networks}', { networks: m.networks.join(', ') })}</span>{/if}</td>
          <td class="mono">{m.address}</td><td>{m.endpoint || t('behind NAT, calls the others')}</td>
          <td>{#if s.error}<span class="pill drop" title={s.error}>{t('no answer')}</span>{:else if !h}<span class="muted">{t('Loading…')}</span>{:else if s.of}<span class="pill {s.up === s.of ? '' : s.up ? 'warn' : 'drop'}" title={t('Last handshake: {time}', { time: ago(s.seen) })}>{t('{n} of {total} links up', { n: s.up, total: s.of })}</span>{:else}<span class="pill off">{t('alone')}</span>{/if}
            {#if n.stale?.includes(m.server)}<span class="pill warn" title={t('It gets the newest settings when it can be reached')}>{t('waits for an update')}</span>{/if}</td>
          <td class="right-cell">{#if !n.leaving?.length}<ConfirmButton label={t('New key')} confirm={through ? t('{n} devices need a new profile then', { n: through }) : t('Change its key everywhere')} run={() => start(connections.newKey(n.id, m.server, through > 0), t('The key is changed'), n.id)} />
            <ConfirmButton label={t('Remove')} confirm={t('Take {name} out', { name: name(m.server) })} disabled={n.members.length < 2 || through > 0} title={through ? t('Devices come in through it: remove them first') : ''} run={() => start(connections.removeMember(n.id, m.server), t('The server is out of the network'), n.id)} />{/if}</td></tr>
      {/each}
    </tbody></table>
    {#if n.devices.length}<h3 style="margin-top: 14px">{t('Phones and laptops')}</h3>
      <table class="t"><thead><tr><th>{t('Device')}</th><th>{t('Address')}</th><th>{t('Traffic')}</th><th>{t('Last seen')}</th><th>{t('Ends')}</th><th></th></tr></thead><tbody>
        {#each n.devices as d (d.id)}<tr><td><strong>{d.name}</strong><br /><span class="small muted">{t('through {name}', { name: name(d.gateway) })}</span></td><td class="mono">{d.address}</td>
          <td>{d.full ? t('all of it') : t('only this network')}</td><td>{ago(deviceLink(h, d)?.seen)}</td><td>{d.expires ? new Date(d.expires).toLocaleDateString() : t('never')}</td>
          <td class="right-cell"><ConfirmButton label={t('Shut out')} confirm={t('{name} loses its access now', { name: d.name })} failure={t('Not done')} run={async () => (await connections.removeDevice(n.id, d.id), void reload())} /></td></tr>{/each}
      </tbody></table>{/if}
  </section>
{:else}<div class="ui-panel card"><p>{t('No private network yet.')}</p><p class="muted">{t('Choose the servers; keys, addresses and firewall are done for you.')}</p></div>{/each}

<Dialog open={!!draft} width={680} title={draft?.id ? t('Add a server') : t('Join servers')} subtitle={t('WireGuard is installed where it is missing')} onclose={() => (draft = null)}>
  {#if draft}<div class="deck-form">
    {#if !draft.id}<label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={draft.name} maxlength="60" /></label>{/if}
    {#each rows.filter((s) => s.id in draft!.members) as s (s.id)}
      {@const m = draft.members[s.id]}
      {@const f = facts.get(s.id)}
      <div><label><input type="checkbox" checked={m.on} onchange={(e) => choose(s.id, e.currentTarget.checked)} /> <strong>{s.name}</strong></label>
        {#if m.on}{#if typeof f === 'string'}<p class={f ? 'problem' : 'hint'}>{f || t('Looking…')}</p>{:else if f}
          <div class="row"><label class="ui-field"><span class="label">{t('The others reach it at')}</span><input class="ui-input mono" bind:value={m.endpoint} disabled={m.nat} list="at-{s.id}" /><datalist id="at-{s.id}">{#each f.addresses as a (a)}<option value={a}></option>{/each}</datalist></label>
            <label class="ui-field"><span class="label">{t('Behind NAT')}</span><span><input type="checkbox" bind:checked={m.nat} /> {t('nobody can call it')}</span></label></div>
          {#if f.private && !m.nat}<p class="hint">{t('This is a private address: the others must be in the same place, or enter its public one.')}</p>{/if}
          {#each shareable(f) as p (p)}<label class="small"><input type="checkbox" bind:group={m.networks} value={p} /> {t('The others also reach {network} through it', { network: p })}</label><br />{/each}
        {/if}{/if}</div>
    {/each}
    {#if !draft.id}<details><summary>{t('More')}</summary><div class="deck-form">
      <label class="ui-field"><span class="label">{t('Way')}</span><select class="ui-input" bind:value={draft.hub}><option value="">{t('Each to each (mesh)')}</option>{#each chosen as [id] (id)}<option value={id}>{t('All through {name}', { name: name(id) })}</option>{/each}</select></label>
      <label class="ui-field"><span class="label">{t('Addresses (empty: a range that is free everywhere)')}</span><input class="ui-input mono" bind:value={draft.cidr} placeholder="10.86.0.0/24" /></label></div></details>{/if}
    {#if lacks}<p class="hint">{lacks}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (draft = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!!lacks} title={lacks} onclick={join}>{draft?.id ? t('Add') : t('Join')}</button>{/snippet}
</Dialog>

<Dialog open={!!device} title={t('Add a phone or laptop')} subtitle={device?.net.name} onclose={() => (device = null)}>
  {#if device}<div class="deck-form">
    <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={device.name} placeholder={t('My phone')} maxlength="60" /></label>
    <label class="ui-field"><span class="label">{t('Comes in through')}</span><select class="ui-input" bind:value={device.gateway}>{#each gateways(device.net) as m (m.server)}<option value={m.server}>{name(m.server)} ({m.endpoint})</option>{/each}</select></label>
    <label class="ui-field"><span class="label">{t('What goes through the network')}</span><select class="ui-input" bind:value={device.full}><option value={false}>{t('Only what is for the servers')}</option><option value={true}>{t('All of its traffic')}</option></select></label>
    <label class="ui-field"><span class="label">{t('Ends')}</span><select class="ui-input" bind:value={device.days}><option value={1}>{t('tomorrow')}</option><option value={30}>{t('in 30 days')}</option><option value={365}>{t('in a year')}</option><option value={0}>{t('never')}</option></select></label>
    <label class="ui-field"><span class="label">{t('DNS server (optional)')}</span><input class="ui-input mono" bind:value={device.dns} /></label>
    {#if !device.name.trim()}<p class="hint">{t('Give it a name')}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (device = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={busy || !device?.name.trim() || !device?.gateway} onclick={letIn}>{busy ? t('Working…') : t('Show its profile')}</button>{/snippet}
</Dialog>

<Dialog open={!!profile} title={profile?.device.name ?? ''} subtitle={t('Shown only now: its key is kept nowhere')} onclose={() => (profile = null)}>
  {#if profile}<div class="deck-form"><p>{t('Open the WireGuard app, choose the plus sign and scan this code.')}</p>
    <img src={profile.qr} width="300" height="300" style="align-self: center; image-rendering: pixelated" alt={t('QR code of the profile')} />
    <p class="hint">{t('On a laptop, import the file instead. Anybody who has the code or the file can come in.')}</p></div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => profile && save(profile)}>{t('Save as a file')}</button><button class="ui-btn primary" onclick={() => (profile = null)}>{t('Done')}</button>{/snippet}
</Dialog>
