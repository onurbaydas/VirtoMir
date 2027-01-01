<script lang="ts">
  // Tunnels to firewalls and routers of others (IPsec): which networks reach each other, whether
  // it is connected and if not why, and what to enter on the other device.
  import { SvelteMap } from 'svelte/reactivity'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText } from '../api'
  import { connections, gatewayLacks, netsOf, shareable, type Facts, type Gateway, type GatewayState, type NewGateway, type OtherSide } from '../connect'
  import { formatBytes } from '../format'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import type { ServerRow } from '../servers.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'
  let { gateways, rows, name, reload }: { gateways: Gateway[]; rows: ServerRow[]; name: (id: string) => string; reload: () => Promise<void> } = $props()

  const live = new SvelteMap<string, GatewayState | string>()
  const ask = (id: string) => connections.gatewayState(id).then((s) => live.set(id, s), (e) => live.set(id, errorText(e)))
  let ids = $derived(gateways.map((g) => g.id).join(' '))
  $effect(() => {
    const now = ids.split(' ').filter(Boolean)
    const all = () => !document.hidden && now.forEach((id) => void ask(id))
    all()
    const timer = setInterval(all, 15000)
    return () => clearInterval(timer)
  })
  const WHY = $derived<Record<string, string>>({
    name: t('The other device calls itself something else than what is entered here.'),
    key: t('The shared key or the name is not the same on both sides.'),
    encryption: t('The two sides have no encryption in common, or the other device has no tunnel for this address yet.'),
    networks: t('The networks are not the same on both sides.'),
    silent: t('The other device does not answer: its address, or UDP ports 500 and 4500 on the way.'),
    address: t('The other device’s name is not known to the name servers.'),
    waiting: t('The other device has not called yet.'),
  })

  let form = $state<(NewGateway & { calls: boolean; more: string; far: string }) | null>(null)
  let facts = $state<Facts | string>('')
  async function look(server: string) {
    facts = ''
    try {
      const f = await connections.look(server)
      if (form?.server !== server) return
      facts = f
      form.address ||= f.suggested
      // One network behind it: that is the one meant.
      if (!form.id && shareable(f).length === 1) form.ours = shareable(f)
    } catch (e) {
      if (form?.server === server) facts = errorText(e)
    }
  }
  function open(g?: Gateway) {
    const nets = g?.ours ?? []
    form = { id: g?.id ?? '', name: g?.name ?? '', server: g?.server ?? rows[0]?.id ?? '', address: g?.address ?? '', peer: g?.peer ?? '', peerId: g?.peerId ?? '', ours: [...nets], theirs: [], key: '', calls: !!g && !g.peer, more: '', far: (g?.theirs ?? []).join(', ') }
    if (form.server) void look(form.server)
  }
  let choices = $derived([...new Set([...(typeof facts === 'string' ? [] : shareable(facts)), ...(form?.ours ?? [])])])
  // Networks of libvirt's that hide their machines let calls out, and none in.
  let hidden = $derived(typeof facts === 'string' || !form ? [] : facts.routes.filter((r) => /^virbr/.test(r.device) && form!.ours.includes(r.network)).map((r) => r.network))
  const full = (): NewGateway => {
    const { calls, more, far, ...g } = $state.snapshot(form)!
    return { ...g, name: g.name.trim(), address: g.address.trim(), peer: calls ? '' : g.peer?.trim(), peerId: g.peerId?.trim(), ours: [...new Set([...g.ours, ...netsOf(more)])], theirs: netsOf(far), key: g.key || undefined }
  }
  const LACKS = $derived({ '': '', name: t('Give it a name'), server: t('Choose a server'), address: t('Say where each server is reached'), peer: form?.calls ? t('Say what the other device calls itself') : t('Say where the other device is reached'), ours: t('Choose what is on this side'), theirs: t('Name the networks on the other side, like 192.168.70.0/24'), key: t('The shared key has at least 8 characters') })
  let lacks = $derived(!form ? '' : typeof facts === 'string' ? facts ? t('A chosen server does not answer') : t('Looking at the servers…') : LACKS[gatewayLacks(full())])
  async function save() {
    const g = full()
    try {
      track(await connections.saveGateway(g), { success: t('The tunnel is set up on this side'), onSuccess: () => void reload(), onFailure: () => void reload() })
      form = null
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
  }

  let trying = $state('')
  async function test(g: Gateway) {
    trying = g.id
    try {
      live.set(g.id, await connections.testGateway(g.id))
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not done'), detail: errorText(e) })
    }
    trying = ''
  }

  let side = $state<(OtherSide & { of: Gateway }) | null>(null)
  let device = $state('fortigate')
  const DEVICES = $derived({ fortigate: 'FortiGate', mikrotik: 'MikroTik', strongswan: 'strongSwan', other: t('Another device') })
  async function other(g: Gateway) {
    try {
      side = { ...(await connections.otherSide(g.id)), of: g }
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not read'), detail: errorText(e) })
    }
  }
  let table = $derived(!side ? [] : [
    [t('Kind'), t('IKEv2, tunnel mode, pre-shared key')],
    [t('Address of the other end'), side.of.address],
    [t('Name of the other end (remote ID)'), side.of.address],
    [t('Its own name (local ID)'), side.of.peerId || side.of.peer || ''],
    [t('Shared key'), side.key],
    [t('Phase 1 (IKE)'), 'AES-256, SHA-256, DH 14 (modp2048)'],
    [t('Phase 2 (ESP)'), 'AES-256, SHA-256, PFS 14'],
    [t('Its networks'), side.of.theirs.join(', ')],
    [t('Networks of the other end'), side.of.ours.join(', ')],
  ])
  async function copy() {
    try {
      await navigator.clipboard.writeText(device === 'other' ? table.map((r) => r.join(': ')).join('\n') : side!.texts[device])
      toasts.push({ kind: 'info', title: t('Copied') })
    } catch {
      toasts.push({ kind: 'error', title: t('The browser does not allow copying here; mark the text instead') })
    }
  }
</script>

<div class="bar"><p class="muted">{t('Reach a network behind a firewall or router of another maker, over IPsec. VirtoMir sets up this side and writes the settings for the other one.')}</p>
  <button class="ui-btn primary" disabled={!rows.length} onclick={() => open()}><Plus size={14} /> {t('Connect to another firewall')}</button></div>
{#if gateways.length}<div class="ui-panel" style="overflow-x: auto"><table class="t"><thead><tr><th>{t('Name')}</th><th>{t('This side')}</th><th>{t('Other side')}</th><th>{t('State')}</th><th></th></tr></thead><tbody>
  {#each gateways as g (g.id)}{@const s = live.get(g.id)}
    <tr><td><strong>{g.name}</strong></td>
      <td>{name(g.server)}<br /><span class="small muted mono">{g.ours.join(', ')}</span></td>
      <td><span class="mono">{g.peer || g.peerId}</span><br /><span class="small muted mono">{g.theirs.join(', ')}</span></td>
      <td>{#if typeof s === 'string'}<span class="pill drop" title={s}>{t('no answer')}</span>
        {:else if s?.up}<span class="pill" class:warn={s.up < s.of}>{s.up < s.of ? t('{up} of {of} connected', { up: s.up, of: s.of }) : t('connected')}</span><br /><span class="small muted">↓ {formatBytes(s.receivedBytes)} · ↑ {formatBytes(s.sentBytes)}</span>
        {:else if s}<span class="pill off">{t('not connected')}</span>{/if}
        {#if typeof s === 'object' && s.up < s.of && s.what}<br /><span class="small">{WHY[s.what] ?? s.why}</span>{/if}</td>
      <td class="right-cell">{#if g.peer}<button class="ui-btn sm" disabled={!!trying} onclick={() => test(g)}>{trying === g.id ? t('Working…') : t('Test')}</button>{/if}
        <button class="ui-btn sm" onclick={() => other(g)}>{t('Settings for the other side')}</button>
        <button class="ui-btn sm" onclick={() => open(g)}>{t('Edit')}</button>
        <ConfirmButton label={t('Delete')} confirm={t('The two networks no longer reach each other')} failure={t('Not done')} run={async () => void track(await connections.deleteGateway(g.id, typeof s === 'string'), { success: t('The tunnel is gone'), onSuccess: () => void reload(), onFailure: () => void reload() })} /></td></tr>{/each}
</tbody></table></div>
{:else}<div class="ui-panel card"><p>{t('No tunnel to another firewall yet.')}</p><p class="muted">{t('FortiGate, MikroTik, pfSense, OPNsense, Cisco, a cloud’s VPN gateway: anything that speaks IPsec with IKEv2.')}</p></div>{/if}

<Dialog open={!!form} width={620} title={form?.id ? t('Edit the tunnel') : t('Connect to another firewall')} onclose={() => (form = null)}>
  {#if form}<div class="deck-form">
    <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={form.name} maxlength="60" placeholder={t('Branch office')} /></label>
    <label class="ui-field"><span class="label">{t('The server on this side')}</span><select class="ui-input" disabled={!!form.id} value={form.server} onchange={(e) => { form!.server = e.currentTarget.value; form!.address = ''; form!.ours = []; void look(form!.server) }}>{#each rows as s (s.id)}<option value={s.id}>{s.name}</option>{/each}</select></label>
    <label class="ui-field"><span class="label">{t('At this address, as seen from outside')}</span><input class="ui-input mono" bind:value={form.address} /></label>
    <fieldset class="ui-field"><legend class="label">{t('What is on this side')}</legend>
      {#each choices as n (n)}<label class="check"><input type="checkbox" value={n} bind:group={form.ours} /> <span class="mono">{n}</span></label>{/each}
      <input class="ui-input mono" bind:value={form.more} placeholder={t('another network or address')} aria-label={t('another network or address')} />
      {#if hidden.length}<p class="hint">{t('Machines in {nets} can call the other side but cannot be called from there, because that network hides them.', { nets: hidden.join(', ') })}</p>{/if}</fieldset>
    <label class="ui-field"><span class="label">{t('Networks on the other side')}</span><input class="ui-input mono" bind:value={form.far} placeholder="192.168.70.0/24" /></label>
    {#if !form.calls}<label class="ui-field"><span class="label">{t('Address of the other device')}</span><input class="ui-input mono" bind:value={form.peer} placeholder="198.51.100.9" /></label>{/if}
    <label class="check"><input type="checkbox" bind:checked={form.calls} /> {t('It has no fixed address and calls this server')}</label>
    {#if form.calls}<label class="ui-field"><span class="label">{t('What it calls itself (local ID)')}</span><input class="ui-input mono" bind:value={form.peerId} placeholder="branch.example.com" /></label>{/if}
    <details open={!!form.peerId && !form.calls}><summary>{t('More')}</summary>
      {#if !form.calls}<label class="ui-field"><span class="label">{t('What it calls itself, if not its address')}</span><input class="ui-input mono" bind:value={form.peerId} /></label>{/if}
      <label class="ui-field"><span class="label">{t('Shared key')}</span><input class="ui-input mono" type="password" autocomplete="new-password" bind:value={form.key} placeholder={form.id ? t('stays as it is') : t('VirtoMir makes a strong one')} /></label></details>
    {#if lacks}<p class="hint">{lacks}</p>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (form = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!!lacks} onclick={save}>{form?.id ? t('Save') : t('Connect')}</button>{/snippet}
</Dialog>
<Dialog open={!!side} width={760} title={t('Settings for the other side')} subtitle={t('The shared key is in them: keep them to yourself')} onclose={() => (side = null)}>
  {#if side}<div class="deck">
    <div class="tabs" role="tablist" style="overflow-y: hidden">{#each Object.entries(DEVICES) as [k, label] (k)}<button role="tab" aria-selected={device === k} class:on={device === k} onclick={() => (device = k)}>{label}</button>{/each}</div>
    {#if device === 'other'}<table class="t"><tbody>{#each table as [k, v] (k)}<tr><td>{k}</td><td class="mono" style="overflow-wrap: anywhere">{v}</td></tr>{/each}</tbody></table>
    {:else}<p class="muted">{t('Read them before you paste them; names of interfaces may differ on your device.')}</p><pre class="code" style="max-height: 360px">{side.texts[device]}</pre>{/if}
  </div>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={copy}>{t('Copy')}</button><button class="ui-btn primary" onclick={() => (side = null)}>{t('Done')}</button>{/snippet}
</Dialog>
