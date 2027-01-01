<script lang="ts">
  // Servers joined into private networks, phones and laptops let into them, sites published
  // under a domain, and servers behind NAT that call out themselves.
  import '../deck.css'
  import ConnectExits from '../components/ConnectExits.svelte'
  import ConnectGateways from '../components/ConnectGateways.svelte'
  import ConnectNetworks from '../components/ConnectNetworks.svelte'
  import ConnectProxies from '../components/ConnectProxies.svelte'
  import ConnectServices from '../components/ConnectServices.svelte'
  import ConnectTailnets from '../components/ConnectTailnets.svelte'
  import ConnectTunnels from '../components/ConnectTunnels.svelte'
  import { connections } from '../connect'
  import { t } from '../i18n.svelte'
  import { router } from '../router.svelte'
  import { Ask, servers } from '../servers.svelte'

  const all = new Ask(connections.list)
  const hosts = new Ask(servers.list)
  $effect(() => {
    void router.host
    void all.load()
    void hosts.load()
    const id = setInterval(() => !document.hidden && void all.load(), 20000)
    return () => clearInterval(id)
  })
  // Those that answer: a stopped machine has no network to join.
  let rows = $derived((hosts.data?.servers ?? []).filter((s) => s.way && (s.kind !== 'machine' || s.state === 'running')))
  const name = (id: string) => hosts.data?.servers.find((s) => s.id === id)?.name ?? id
  const TABS = ['networks', 'tailnets', 'gateways', 'proxies', 'services', 'tunnels', 'exits'] as const
  let tab = $state<(typeof TABS)[number]>('networks')
  const LABEL = $derived({ networks: t('Private networks'), tailnets: 'Tailscale', gateways: t('Other firewalls'), proxies: t('Published sites'), services: t('Shared services'), tunnels: t('Servers behind NAT'), exits: t('Ways out') })
</script>

<svelte:head><title>{t('Connections')} · VirtoMir</title></svelte:head>
<div class="deck">
  <header class="page-head"><div><h1>{t('Connections')}</h1>
    <p class="lead"><span class="pill warn">{t('experimental')}</span> {t('Join servers into a private network, let your phone in, publish a site under a domain. A change that would cut a server off is undone by the server itself.')}</p></div></header>
  {#if all.error || hosts.error}<div class="ui-error-box">{all.error || hosts.error}</div>{/if}
  {#if hosts.data?.off}<div class="ui-panel card"><p>{t('Managing operating systems is turned off on this host.')} <code>-server-admin=false</code></p></div>
  {:else if all.data && hosts.data}
    <div class="tabs" role="tablist" style="overflow-y: hidden">{#each TABS as x (x)}<button role="tab" aria-selected={tab === x} class:on={tab === x} onclick={() => (tab = x)}>{LABEL[x]} {all.data[x].length || ''}</button>{/each}</div>
    {#if tab === 'networks'}<ConnectNetworks networks={all.data.networks} {rows} {name} reload={all.load} />
    {:else if tab === 'tailnets'}<ConnectTailnets tailnets={all.data.tailnets} {rows} {name} reload={all.load} />
    {:else if tab === 'gateways'}<ConnectGateways gateways={all.data.gateways} {rows} {name} reload={all.load} />
    {:else if tab === 'proxies'}<ConnectProxies proxies={all.data.proxies} {rows} {name} reload={all.load} />
    {:else if tab === 'services'}<ConnectServices services={all.data.services} {rows} {name} reload={all.load} />
    {:else if tab === 'exits'}<ConnectExits exits={all.data.exits} networks={all.data.networks} {rows} {name} reload={all.load} />
    {:else}<ConnectTunnels tunnels={all.data.tunnels} {rows} {name} reload={all.load} />{/if}
  {:else if !all.error && !hosts.error}<p class="muted">{t('Loading…')}</p>{/if}
</div>
