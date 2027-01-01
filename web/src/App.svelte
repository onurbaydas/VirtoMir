<script lang="ts">
  import { onMount } from 'svelte'
  import { live } from './lib/live.svelte'
  import { router } from './lib/router.svelte'
  import { session } from './lib/session.svelte'
  import { alerts } from './lib/alerts.svelte'
  import { cluster } from './lib/cluster.svelte'
  import ProfilesPage from './lib/pages/ProfilesPage.svelte'
  import ClusterPage from './lib/pages/ClusterPage.svelte'
  import ImportPage from './lib/pages/ImportPage.svelte'
  import VMwareImportPage from './lib/pages/VMwareImportPage.svelte'
  import HardwarePage from './lib/pages/HardwarePage.svelte'
  import AlertsPage from './lib/pages/AlertsPage.svelte'
  import ApprovalsPage from './lib/pages/ApprovalsPage.svelte'
  import BackupsPage from './lib/pages/BackupsPage.svelte'
  import Sidebar from './lib/components/Sidebar.svelte'
  import ConnectionBanner from './lib/components/ConnectionBanner.svelte'
  import Toasts from './lib/components/Toasts.svelte'
  import DeployDialog from './lib/components/DeployDialog.svelte'
  import Overview from './lib/pages/Overview.svelte'
  import MachinesPage from './lib/pages/MachinesPage.svelte'
  import MyMachines from './lib/pages/MyMachines.svelte'
  import MachinePage from './lib/pages/MachinePage.svelte'
  import NewMachine from './lib/pages/NewMachine.svelte'
  import StoragePage from './lib/pages/StoragePage.svelte'
  import StorageRulesPage from './lib/pages/StorageRulesPage.svelte'
  import ContentLibraryPage from './lib/pages/ContentLibraryPage.svelte'
  import NetworksPage from './lib/pages/NetworksPage.svelte'
  import SDNPage from './lib/pages/SDNPage.svelte'
  import TrafficPage from './lib/pages/TrafficPage.svelte'
  import AwayPage from './lib/pages/AwayPage.svelte'
  import AwayPlacePage from './lib/pages/AwayPlacePage.svelte'
  import StandbyPage from './lib/pages/StandbyPage.svelte'
  import DesktopsPage from './lib/pages/DesktopsPage.svelte'
  import GPUWorkPage from './lib/pages/GPUWorkPage.svelte'
  import CephPage from './lib/pages/CephPage.svelte'
  import PhysnetPage from './lib/pages/PhysnetPage.svelte'
  import ContainersPage from './lib/pages/ContainersPage.svelte'
  import ContainerPage from './lib/pages/ContainerPage.svelte'
  import PlatformImportPage from './lib/pages/PlatformImportPage.svelte'
  import ServersPage from './lib/pages/ServersPage.svelte'
  import ConnectionsPage from './lib/pages/ConnectionsPage.svelte'
  import ServerPage from './lib/pages/ServerPage.svelte'
  import HypervisorsPage from './lib/pages/HypervisorsPage.svelte'
  import HypervisorMachinePage from './lib/pages/HypervisorMachinePage.svelte'
  import K8sPage from './lib/pages/K8sPage.svelte'
  import BaremetalPage from './lib/pages/BaremetalPage.svelte'
  import ProjectsPage from './lib/pages/ProjectsPage.svelte'
  import CatalogPage from './lib/pages/CatalogPage.svelte'
  import CustomersPage from './lib/pages/CustomersPage.svelte'
  import EnvironmentsPage from './lib/pages/EnvironmentsPage.svelte'
  import GitOpsPage from './lib/pages/GitOpsPage.svelte'
  import WorkflowsPage from './lib/pages/WorkflowsPage.svelte'
  import HealthPage from './lib/pages/HealthPage.svelte'
  import InvoicesPage from './lib/pages/InvoicesPage.svelte'
  import NotFound from './lib/pages/NotFound.svelte'
  import ActivityPage from './lib/pages/ActivityPage.svelte'
  import AccountPage from './lib/pages/AccountPage.svelte'
  import ReportsPage from './lib/pages/ReportsPage.svelte'
  import InsightsPage from './lib/pages/InsightsPage.svelte'
  import CompliancePage from './lib/pages/CompliancePage.svelte'
  import SetupPage from './lib/pages/SetupPage.svelte'
  import HostSettingsPage from './lib/pages/HostSettingsPage.svelte'
  import UploadsPanel from './lib/components/UploadsPanel.svelte'
  import { api } from './lib/api'
  import ConsolePage from './lib/pages/ConsolePage.svelte'
  import Login from './lib/pages/Login.svelte'
  import CommandPalette from './lib/components/CommandPalette.svelte'
  import BottomDrawer from './lib/components/BottomDrawer.svelte'
  import GlobalTopBar from './lib/components/GlobalTopBar.svelte'
  import { theme } from './lib/theme.svelte'

  let version = $state('')
  onMount(() => {
    void session.check()
    fetch('/api/v1/version')
      .then((r) => r.json())
      .then((v) => (version = v.version))
      .catch(() => {})

    function onKey(e: KeyboardEvent) {
      if (e.key.toLowerCase() === 't' && !['INPUT', 'TEXTAREA'].includes(document.activeElement?.tagName ?? '')) {
        theme.set(theme.resolved === 'dark' ? 'light' : 'dark')
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  })

  // The live stream needs a session; stop it when signed out so it does not retry on 401s.
  $effect(() => {
    if (session.ready) {
      live.start()
      alerts.start()
      cluster.start()
      void session.loadQuota()
      void session.loadAccess()
    } else {
      live.stop()
      alerts.stop()
      cluster.stop()
    }
  })

  // Once it is known that this host is in a cluster, alerts come from every member: start
  // over so the ones already open there are not announced as new.
  let wasClustered = false
  $effect(() => {
    const c = cluster.clustered
    if (c === wasClustered) return
    wasClustered = c
    if (session.ready) alerts.reset()
  })

  // Another cluster member: start the live view and alerts over for it.
  let shownHost = router.host
  $effect(() => {
    const h = router.host
    if (h === shownHost) return
    shownHost = h
    if (!session.ready) return
    live.restart()
    alerts.reset()
  })

  let route = $derived(router.route)

  // First run (ADR-0045): an admin opening a fresh host lands on the setup page once.
  // A host without libvirt has no overview of its own: its servers are the start page.
  $effect(() => {
    if (session.ready && live.snapshot?.managerOnly && !cluster.clustered && route.name === 'overview') router.navigate('/hypervisors', { replace: true })
  })
  let setupAsked = false
  $effect(() => {
    if (!session.ready || setupAsked || !session.can('admin') || router.host) return
    setupAsked = true
    void api
      .get<{ done: boolean }>('/api/v1/setup')
      .then((s) => {
        if (!s.done && router.route.name === 'overview') router.navigate('/setup', { replace: true })
      })
      .catch(() => {})
  })
</script>

{#if session.info === null}
  <div class="splash" aria-busy="true"><img src={import.meta.env.BASE_URL + 'favicon.svg'} alt="VirtoMir" width="44" height="44" /></div>
{:else if !session.ready}
  <Login />
{:else if route.name === 'console'}
  <ConsolePage uuid={route.uuid} head={route.head} />
{:else}
  <div class="app" data-page={route.name}>
    <Sidebar />

    <div class="deck-workspace">
      <GlobalTopBar />

      <main>
        <ConnectionBanner />

        {#if session.role === 'member' && (route.name === 'overview' || route.name === 'machines')}
          <MyMachines />
        {:else if route.name === 'overview'}
          <Overview />
        {:else if route.name === 'machines'}
          <MachinesPage />
        {:else if route.name === 'machine'}
          {#key route.uuid}
            <MachinePage uuid={route.uuid} />
          {/key}
        {:else if route.name === 'new'}
          <NewMachine />
        {:else if route.name === 'import'}
          <ImportPage />
        {:else if route.name === 'platform-import'}
          {#key route.kind}<PlatformImportPage kind={route.kind} />{/key}
        {:else if route.name === 'vmware-import'}
          <VMwareImportPage />
        {:else if route.name === 'storage'}
          <StoragePage pool={route.pool} />
        {:else if route.name === 'storage-rules'}
          <StorageRulesPage tab={route.tab} />
        {:else if route.name === 'containers'}
          <ContainersPage tab={route.tab} />
        {:else if route.name === 'connections'}
          <ConnectionsPage />
        {:else if route.name === 'servers'}
          <ServersPage />
        {:else if route.name === 'server'}
          {#key route.id}<ServerPage id={route.id} tab={route.tab} />{/key}
        {:else if route.name === 'container'}
          {#key route.engine + route.id}<ContainerPage engine={route.engine} id={route.id} tab={route.tab} />{/key}
        {:else if route.name === 'hypervisors'}
          <HypervisorsPage tab={route.tab} />
        {:else if route.name === 'hypervisor-machine'}
          {#key route.hypervisor + '/' + route.id}<HypervisorMachinePage hypervisor={route.hypervisor} id={route.id} tab={route.tab} />{/key}
        {:else if route.name === 'profiles'}
          <ProfilesPage />
        {:else if route.name === 'library'}
          <ContentLibraryPage />
        {:else if route.name === 'networks'}
          <NetworksPage />
        {:else if route.name === 'traffic'}
          <TrafficPage tab={route.tab} />
        {:else if route.name === 'away'}
          {#if route.id}{#key route.id}<AwayPlacePage id={route.id} tab={route.tab} />{/key}{:else}<AwayPage tab={route.tab} />{/if}
        {:else if route.name === 'cloud-standby'}
          <StandbyPage tab={route.tab} />
        {:else if route.name === 'desktops'}
          <DesktopsPage />
        {:else if route.name === 'gpu-work'}
          <GPUWorkPage tab={route.tab} />
        {:else if route.name === 'sdn'}
          <SDNPage tab={route.tab} />
        {:else if route.name === 'ceph'}
          <CephPage tab={route.tab} />
        {:else if route.name === 'physnet'}
          <PhysnetPage tab={route.tab} />
        {:else if route.name === 'k8s'}
          <K8sPage />
        {:else if route.name === 'baremetal'}
          <BaremetalPage />
        {:else if route.name === 'backups'}
          <BackupsPage />
        {:else if route.name === 'alerts'}
          <AlertsPage tab={route.tab} />
        {:else if route.name === 'approvals'}
          <ApprovalsPage tab={route.tab} />
        {:else if route.name === 'activity'}
          <ActivityPage />
        {:else if route.name === 'account'}
          <AccountPage />
        {:else if route.name === 'hardware'}
          <HardwarePage />
        {:else if route.name === 'setup'}
          <SetupPage />
        {:else if route.name === 'settings'}
          <HostSettingsPage />
        {:else if route.name === 'reports'}
          <ReportsPage />
        {:else if route.name === 'insights'}
          <InsightsPage />
        {:else if route.name === 'compliance'}
          <CompliancePage />
        {:else if route.name === 'cluster'}
          <ClusterPage />
        {:else if route.name === 'projects'}
          <ProjectsPage />
        {:else if route.name === 'health'}
          <HealthPage />
        {:else if route.name === 'customers'}
          <CustomersPage />
        {:else if route.name === 'environments'}
          <EnvironmentsPage />
        {:else if route.name === 'gitops'}
          <GitOpsPage />
        {:else if route.name === 'workflows'}
          <WorkflowsPage />
        {:else if route.name === 'invoices'}
          <InvoicesPage />
        {:else if route.name === 'catalog'}
          <CatalogPage tab={route.tab} />
        {:else}
          <NotFound />
        {/if}
      </main>
    </div>
  </div>
{/if}

<DeployDialog />
<Toasts />
<UploadsPanel />
<CommandPalette />
<BottomDrawer />

<style>
  .app {
    display: flex;
    min-height: 100vh;
  }
  .deck-workspace {
    flex: 1;
    display: flex;
    flex-direction: column;
    min-width: 0;
    min-height: 100vh;
  }
  main {
    flex: 1;
    min-width: 0;
    padding: 34px 36px 72px;
  }
  .splash {
    display: grid;
    place-items: center;
    min-height: 100vh;
  }
  .splash img {
    animation: breathe 1.6s ease-in-out infinite;
  }
  @keyframes breathe {
    50% {
      opacity: 0.4;
    }
  }
  @media (max-width: 900px) {
    .app {
      flex-direction: column;
    }
  }
  @media (max-width: 700px) {
    main {
      padding: 20px 16px 40px;
    }
  }
</style>
