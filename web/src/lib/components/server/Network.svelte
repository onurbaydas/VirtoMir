<script lang="ts">
  import { t } from '../../i18n.svelte'
  import { list } from '../../reply'
  import { router } from '../../router.svelte'
  import { Ask, words, type Srv } from '../../servers.svelte'
  import ConfirmButton from '../ConfirmButton.svelte'
  import Dialog from '../Dialog.svelte'
  import Wait from './Wait.svelte'
  interface Nic { name: string; kind?: string; state: string; mac?: string; mtu: number; master?: string; addresses: string[]; dynamic: boolean; gateway?: string }
  interface Route { to: string; via?: string; nic: string; proto?: string }
  interface Port { proto: string; address: string; port: number; process: string; pid?: number; open: boolean }
  interface Network { manager: string; nics: Nic[]; routes: Route[]; dns: string[]; search: string[]; listening: Port[]; installed: boolean }
  let { s }: { s: Srv } = $props()
  const net = new Ask(() => s.get<Network>('/network'))
  $effect(() => void net.load())
  let onlyOpen = $state(true)
  // This host's own cards are changed where VirtoMir knows which machines use them.
  let host = $derived(s.id === 'host')
  type Form = { name: string; fresh: boolean; dhcp: boolean; addresses: string; gateway: string; gateway6: string; dns: string; search: string; routes: string; mtu: number; kind: string; members: string[]; bondMode: string; parent: string; vlan: number }
  let f = $state<Form | null>(null)
  const edit = (n?: Nic) => {
    const d = net.data!
    const own = list(d.routes).filter((r) => n && r.nic === n.name && r.proto === 'static' && r.to !== 'default' && r.via)
    const gw = n?.gateway ?? ''
    f = {
      name: n?.name ?? '', fresh: !n, dhcp: n ? n.dynamic : true, addresses: n && !n.dynamic ? list(n.addresses).filter((a) => !a.toLowerCase().startsWith('fe80')).join('\n') : '', gateway: gw.includes(':') ? '' : gw, gateway6: gw.includes(':') ? gw : '',
      dns: n?.dynamic ? '' : list(d.dns).filter((x) => !x.startsWith('127.')).join(' '), search: n?.dynamic ? '' : list(d.search).join(' '), routes: own.map((r) => `${r.to} ${r.via}`).join('\n'), mtu: 0, kind: n ? '' : 'vlan', members: [], bondMode: 'active-backup', parent: '', vlan: 10,
    }
  }
  const FLAGS = { members: [], bondMode: '', parent: '', vlan: 0 }
  async function save() {
    const x = f!
    const k = x.fresh ? x.kind : ''
    const b = {
      name: x.name.trim() || (k === 'vlan' ? `${x.parent}.${x.vlan}` : ''), dhcp: x.dhcp, addresses: x.dhcp ? [] : words(x.addresses), gateway: x.dhcp ? '' : x.gateway.trim(), gateway6: x.dhcp ? '' : x.gateway6.trim(), dns: words(x.dns), search: words(x.search),
      routes: x.routes.split('\n').map((l) => l.trim().split(/\s+/)).filter((p) => p.length === 2).map(([to, via]) => ({ to, via, nic: x.name })), mtu: x.mtu || 0, kind: k, remove: false, ...FLAGS,
      ...(k === 'vlan' ? { parent: x.parent, vlan: x.vlan } : k ? { members: x.members, bondMode: k === 'bond' ? x.bondMode : '' } : {}),
    }
    if (await s.risky(() => s.put('/network', b))) ((f = null), void net.load())
  }
  const remove = async (n: Nic) => (await s.risky(() => s.put('/network', { name: n.name, dhcp: false, addresses: [], gateway: '', gateway6: '', dns: [], search: [], routes: [], mtu: 0, kind: n.kind, remove: true, ...FLAGS }))) && void net.load()
  let cards = $derived(list(net.data?.nics).filter((n) => n.name !== 'lo' && !n.master && (!n.kind || n.kind === 'bond')))
  let missing = $derived(!f ? '' : !f.dhcp && !words(f.addresses).length ? t('Give an address like 192.168.1.10/24') : f.fresh && f.kind === 'vlan' && !f.parent ? t('Choose the card') : f.fresh && f.kind !== 'vlan' && !f.name.trim() ? t('Give a name') : f.fresh && f.kind !== 'vlan' && !f.members.length ? t('Choose the cards') : '')
</script>

<Wait ask={net}>
  {#snippet children(d)}
    <section class="ui-panel card">
      <div class="card-head"><h3>{t('Network cards')} {#if d.manager}<span class="tag">{d.manager}</span>{/if}</h3>
        {#if host}<a class="ui-btn sm" href="/networks" onclick={router.link}>{t('Change them under Networks')}</a>{:else if d.manager}<button class="ui-btn sm" onclick={() => edit()}>{t('New VLAN, bond or bridge')}</button>{/if}</div>
      <table class="t"><tbody>
        {#each list(d.nics) as n (n.name)}
          <tr><td><strong class="mono">{n.name}</strong> {#if n.kind}<span class="tag">{n.kind}</span>{/if} <span class="pill {n.state === 'up' ? '' : 'off'}">{n.state}</span><br /><span class="small muted mono">{n.mac ? n.mac + ' · ' : ''}MTU {n.mtu}{n.master ? ` · ${t('part of {name}', { name: n.master })}` : ''}</span></td>
            <td class="mono small">{#each list(n.addresses) as a (a)}{a}<br />{/each}</td><td class="small">{n.dynamic ? 'DHCP' : ''} {n.gateway ? t('Gateway {ip}', { ip: n.gateway }) : ''}</td>
            <td class="right-cell">{#if !host && d.manager && n.name !== 'lo' && !n.master && !/^(veth|docker|br-|virbr|vnet|cni|podman)/.test(n.name)}<button class="ui-btn sm" onclick={() => edit(n)}>{t('Edit')}</button>{#if ['vlan', 'bond', 'bridge'].includes(n.kind ?? '')}<ConfirmButton label={t('Delete')} confirm={t('Delete {name}', { name: n.name })} run={() => remove(n)} />{/if}{/if}</td></tr>
        {/each}
      </tbody></table>
      <p class="small">{t('Name servers')}: <span class="mono">{list(d.dns).join(', ') || '–'}</span> {#if list(d.search).some((x) => x !== '.')}· {list(d.search).filter((x) => x !== '.').join(', ')}{/if} · <a href={s.href('files/etc/hosts')} onclick={router.link}>{t('Edit the hosts file')}</a></p>
    </section>
    <section class="ui-panel card">
      <div class="card-head"><h3>{t('Open ports')}</h3><label class="small"><input type="checkbox" bind:checked={onlyOpen} /> {t('Only those that others reach')}</label></div>
      <table class="t"><thead><tr><th>{t('Port')}</th><th>{t('Address')}</th><th>{t('Program')}</th></tr></thead><tbody>{#each list(d.listening).filter((p) => p.open || !onlyOpen) as p, i (i)}<tr><td class="mono"><strong>{p.port}</strong>/{p.proto}</td><td class="mono small">{p.address}</td><td>{p.process} <span class="small muted">{p.pid ?? ''}</span></td></tr>{/each}</tbody></table>
    </section>
    <section class="ui-panel card"><h3>{t('Routes')}</h3><table class="t"><tbody>{#each list(d.routes) as r, i (i)}<tr><td class="mono">{r.to}</td><td class="mono small">{r.via ? `→ ${r.via}` : ''}</td><td class="mono small">{r.nic}</td><td class="small muted">{r.proto ?? ''}</td></tr>{/each}</tbody></table></section>
  {/snippet}
</Wait>
<Dialog open={!!f} title={f?.fresh ? t('New VLAN, bond or bridge') : (f?.name ?? '')} width={560} onclose={() => (f = null)}>
  {#if f}
    <div class="deck-form">
      {#if f.fresh}
        <label class="ui-field"><span class="label">{t('Kind')}</span><select class="ui-input" bind:value={f.kind}><option value="vlan">VLAN</option><option value="bond">{t('Bond: several cards as one')}</option><option value="bridge">{t('Bridge')}</option></select></label>
        {#if f.kind === 'vlan'}
          <label class="ui-field"><span class="label">{t('Card')}</span><select class="ui-input" bind:value={f.parent}><option value="">{t('Choose')}</option>{#each cards as c (c.name)}<option>{c.name}</option>{/each}</select></label>
          <label class="ui-field"><span class="label">VLAN</span><input class="ui-input" type="number" min="1" max="4094" bind:value={f.vlan} /></label>
        {:else}
          <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input mono" bind:value={f.name} placeholder={f.kind === 'bond' ? 'bond0' : 'br0'} /></label>
          <fieldset><legend class="label">{t('Cards')}</legend>{#each cards.filter((c) => !c.kind || f?.kind === 'bridge') as c (c.name)}<label><input type="checkbox" bind:group={f.members} value={c.name} /> {c.name} <span class="small muted">{list(c.addresses).join(', ')}</span></label><br />{/each}</fieldset>
          {#if f.kind === 'bond'}<label class="ui-field"><span class="label">{t('Mode')}</span><select class="ui-input" bind:value={f.bondMode}><option value="active-backup">{t('One works, the others wait')}</option><option value="802.3ad">{t('LACP (the switch must know)')}</option><option value="balance-alb">{t('Share the load')}</option></select></label>{/if}
        {/if}
      {/if}
      <label><input type="checkbox" bind:checked={f.dhcp} /> {t('Address from DHCP')}</label>
      {#if !f.dhcp}
        <label class="ui-field"><span class="label">{t('Addresses, one per line')}</span><textarea class="ui-input mono" rows="2" bind:value={f.addresses} placeholder="192.168.1.10/24"></textarea></label>
        <label class="ui-field"><span class="label">{t('Gateway')}</span><input class="ui-input mono" bind:value={f.gateway} /></label>
        <label class="ui-field"><span class="label">{t('IPv6 gateway')}</span><input class="ui-input mono" bind:value={f.gateway6} /></label>
      {/if}
      <label class="ui-field"><span class="label">{f.dhcp ? t('Name servers (empty: from DHCP)') : t('Name servers')}</span><input class="ui-input mono" bind:value={f.dns} /></label>
      <label class="ui-field"><span class="label">{t('Search domains')}</span><input class="ui-input mono" bind:value={f.search} /></label>
      <label class="ui-field"><span class="label">{t('Further routes: network and gateway, one per line')}</span><textarea class="ui-input mono" rows="2" bind:value={f.routes} placeholder="10.20.0.0/16 192.168.1.2"></textarea></label>
      <label class="ui-field"><span class="label">{t('MTU (0: as it is)')}</span><input class="ui-input" type="number" min="0" max="9216" bind:value={f.mtu} /></label>
      <p class="hint">{t('The change is undone by itself after 90 seconds unless you confirm that the server still answers.')}</p>
    </div>
  {/if}
  {#snippet footer()}<span class="small muted">{missing}</span><button class="ui-btn" onclick={() => (f = null)}>{t('Cancel')}</button><button class="ui-btn primary" disabled={!!missing} onclick={save}>{t('Try it')}</button>{/snippet}
</Dialog>

<style>
  fieldset { border: 0; padding: 0; margin: 0; }
</style>
