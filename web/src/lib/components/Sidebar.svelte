<script lang="ts">
  import { t, lang, LANGS, setLang, type Lang } from '../i18n.svelte'
  import Server from '@lucide/svelte/icons/server'
  import LayoutDashboard from '@lucide/svelte/icons/layout-dashboard'
  import Sun from '@lucide/svelte/icons/sun'
  import Moon from '@lucide/svelte/icons/moon'
  import MonitorCog from '@lucide/svelte/icons/monitor-cog'
  import CloudUpload from '@lucide/svelte/icons/cloud-upload'
  import MonitorPlay from '@lucide/svelte/icons/monitor-play'
  import ListChecks from '@lucide/svelte/icons/list-checks'
  import GitBranch from '@lucide/svelte/icons/git-branch'
  import HardDrive from '@lucide/svelte/icons/hard-drive'
  import Database from '@lucide/svelte/icons/database'
  import Network from '@lucide/svelte/icons/network'
  import Waypoints from '@lucide/svelte/icons/waypoints'
  import TrafficIcon from '@lucide/svelte/icons/chart-network'
  import RouterIcon from '@lucide/svelte/icons/router'
  import Cpu from '@lucide/svelte/icons/cpu'
  import Ship from '@lucide/svelte/icons/ship-wheel'
  import ServerCog from '@lucide/svelte/icons/server-cog'
  import Plus from '@lucide/svelte/icons/plus'
  import LogOut from '@lucide/svelte/icons/log-out'
  import UserRound from '@lucide/svelte/icons/user-round'
  import ClockArrowUp from '@lucide/svelte/icons/clock-arrow-up'
  import Bell from '@lucide/svelte/icons/bell'
  import Archive from '@lucide/svelte/icons/archive'
  import ContainerIcon from '@lucide/svelte/icons/container'
  import Boxes from '@lucide/svelte/icons/boxes'
  import CircuitBoard from '@lucide/svelte/icons/circuit-board'
  import FileText from '@lucide/svelte/icons/file-text'
  import TrendingUp from '@lucide/svelte/icons/trending-up'
  import ShieldCheck from '@lucide/svelte/icons/shield-check'
  import FolderKanban from '@lucide/svelte/icons/folder-kanban'
  import ShoppingBag from '@lucide/svelte/icons/shopping-bag'
  import BookOpen from '@lucide/svelte/icons/book-open'
  import SlidersHorizontal from '@lucide/svelte/icons/sliders-horizontal'
  import Layers from '@lucide/svelte/icons/layers'
  import ChevronRight from '@lucide/svelte/icons/chevron-right'
  import HeartPulse from '@lucide/svelte/icons/heart-pulse'
  import Stamp from '@lucide/svelte/icons/stamp'
  import SquareTerminal from '@lucide/svelte/icons/square-terminal'
  import Cable from '@lucide/svelte/icons/cable'
  import Settings from '@lucide/svelte/icons/settings'
  import CopyPlus from '@lucide/svelte/icons/copy-plus'
  import Building2 from '@lucide/svelte/icons/building-2'
  import MessageSquarePlus from '@lucide/svelte/icons/message-square-plus'
  import { cluster } from '../cluster.svelte'
  import { alerts } from '../alerts.svelte'
  import { session } from '../session.svelte'
  import { isActive, live } from '../live.svelte'
  import { machineHref, router } from '../router.svelte'
  import { theme, type ThemePref } from '../theme.svelte'
  import { api } from '../api'
  import { ent } from '../enterprise'
  import { feedbackURL, type FeedbackSetup } from '../feedback'


  type Status = 'up' | 'degraded' | 'down' | 'pending'
  // The feedback link opens the quick form with this host's versions filled in (never its name).
  let fbSetup = $state<FeedbackSetup>({})
  let fbLoaded = false
  $effect(() => {
    if (!session.ready || fbLoaded) return
    fbLoaded = true
    api.version().then((v) => (fbSetup.version = v.version)).catch(() => {})
    ent.chassis().then((c) => (fbSetup.os = c.os)).catch(() => {})
  })
  let fbHref = $derived(feedbackURL({ ...fbSetup, libvirt: live.host?.libvirtVersion, qemu: live.host?.hypervisorVersion }, 'app'))

  let status = $derived<Status>(
    !live.streamOpen ? 'down' : live.snapshot?.connected === false && !live.snapshot.managerOnly ? 'degraded' : live.snapshot ? 'up' : 'pending',
  )
  const STATUS_TEXT: Record<Status, string> = {
    up: t('Connected'),
    degraded: t('libvirt unreachable'),
    down: t('VirtoMir unreachable'),
    pending: t('Connecting…'),
  }

  type NavItem = { name: string; href: string; label: string; icon: typeof Server; role: 'viewer' | 'operator' | 'admin'; beta?: boolean }
  // Daily single-host work stays at the top; everything else lives in groups that open on
  // demand (P1: nothing is hidden for good, it is one click deeper).
  const PRIMARY: NavItem[] = [
    { name: 'overview', href: '/', label: t('Overview'), icon: LayoutDashboard, role: 'viewer' },
    { name: 'machines', href: '/machines', label: t('Machines'), icon: Boxes, role: 'viewer' },
    { name: 'containers', href: '/containers', label: t('Containers'), icon: ContainerIcon, role: 'viewer' },
    { name: 'storage', href: '/storage', label: t('Storage'), icon: HardDrive, role: 'viewer' },
    { name: 'networks', href: '/networks', label: t('Networks'), icon: Network, role: 'viewer' },
    { name: 'backups', href: '/backups', label: t('Backups'), icon: Archive, role: 'viewer' },
    { name: 'alerts', href: '/alerts', label: t('Alerts'), icon: Bell, role: 'viewer' },
    { name: 'hardware', href: '/hardware', label: t('Hardware'), icon: CircuitBoard, role: 'viewer' },
  ]
  const PLATFORMS: NavItem = { name: 'hypervisors', href: '/hypervisors', label: t('Servers and platforms'), icon: Layers, role: 'viewer', beta: true }
  // Without libvirt there are no machines, pools and networks of this host to show.
  let managerOnly = $derived(!!live.snapshot?.managerOnly)
  let primary = $derived(managerOnly ? [PLATFORMS, ...PRIMARY.filter((n) => ['containers', 'backups', 'alerts', 'hardware'].includes(n.name))] : PRIMARY)
  type Group = { id: string; label: string; items: NavItem[] }
  let GROUPS = $derived<Group[]>(
    [
      {
        id: 'ops',
        label: t('Operations'),
        items: [
          { name: 'servers', href: '/servers', label: t('Operating systems'), icon: SquareTerminal, role: 'admin', beta: true },
          { name: 'connections', href: '/connections', label: t('Connections'), icon: Cable, role: 'admin', beta: true },
          { name: 'health', href: '/health', label: t('Hardware health'), icon: HeartPulse, role: 'viewer', beta: true },
          { name: 'insights', href: '/insights', label: t('Insights'), icon: TrendingUp, role: 'viewer' },
          { name: 'reports', href: '/reports', label: t('Reports'), icon: FileText, role: 'viewer' },
          { name: 'compliance', href: '/compliance', label: t('Compliance'), icon: ShieldCheck, role: 'viewer' },
          { name: 'profiles', href: '/profiles', label: t('Profiles'), icon: SlidersHorizontal, role: 'viewer' },
          { name: 'storage-rules', href: '/storage-rules', label: t('Storage rules'), icon: HardDrive, role: 'viewer', beta: true },
          { name: 'workflows', href: '/workflows', label: t('Workflows'), icon: ListChecks, role: 'admin', beta: true },
          { name: 'gitops', href: '/gitops', label: t('Machines from Git'), icon: GitBranch, role: 'admin', beta: true },
          { name: 'library', href: '/library', label: t('Content Library'), icon: BookOpen, role: 'viewer' },
          { name: 'approvals', href: '/approvals', label: t('Approvals'), icon: Stamp, role: 'viewer', beta: true },
          { name: 'activity', href: '/activity', label: t('Activity'), icon: ClockArrowUp, role: 'admin' },
        ] satisfies NavItem[],
      },
      {
        id: 'dc',
        label: t('Datacenter'),
        items: [
          // Cluster: admins always (that is where hosts are added), others once there is one.
          ...(session.can('admin') || cluster.clustered ? [{ name: 'cluster', href: '/cluster', label: t('Cluster'), icon: Server, role: 'viewer' } as NavItem] : []),
          ...(managerOnly ? [] : [PLATFORMS]),
          { name: 'ceph', href: '/ceph', label: t('Ceph'), icon: Database, role: 'viewer', beta: true },
          { name: 'sdn', href: '/sdn', label: t('SDN'), icon: Waypoints, role: 'viewer', beta: true },
          { name: 'traffic', href: '/traffic', label: t('Traffic'), icon: TrafficIcon, role: 'operator', beta: true },
          { name: 'physnet', href: '/physnet', label: t('Physical network'), icon: RouterIcon, role: 'viewer' },
          { name: 'k8s', href: '/kubernetes', label: t('Kubernetes'), icon: Ship, role: 'viewer', beta: true },
          { name: 'away', href: '/away', label: t('Containers elsewhere'), icon: ContainerIcon, role: 'admin', beta: true },
          { name: 'gpu-work', href: '/gpu-work', label: t('Models and GPU jobs'), icon: Cpu, role: 'viewer', beta: true },
          { name: 'cloud-standby', href: '/cloud-standby', label: t('Cloud standby'), icon: CloudUpload, role: 'admin', beta: true },
          { name: 'baremetal', href: '/baremetal', label: t('Bare metal'), icon: ServerCog, role: 'viewer', beta: true },
        ] satisfies NavItem[],
      },
      {
        id: 'tenancy',
        label: t('Self-service'),
        items: [
          { name: 'projects', href: '/projects', label: t('Projects'), icon: FolderKanban, role: 'admin' },
          { name: 'catalog', href: '/catalog', label: t('Catalog'), icon: ShoppingBag, role: 'viewer' },
          { name: 'desktops', href: '/desktops', label: t('Desktops'), icon: MonitorPlay, role: 'viewer', beta: true },
          { name: 'environments', href: '/environments', label: t('Environments'), icon: CopyPlus, role: 'viewer', beta: true },
          { name: 'customers', href: '/customers', label: t('Customers'), icon: Building2, role: 'admin' },
        ] satisfies NavItem[],
      },
    ]
      .map((g) => ({ ...g, items: g.items.filter((n) => (n.name === 'servers' && session.serversOnly) || (session.role === 'member' ? n.name === 'catalog' : session.can(n.role))) }))
      .filter((g) => g.items.length > 0),
  )
  let NAV = $derived(session.role === 'member' ? [{ name: 'machines', href: '/machines', label: t('My machines'), icon: Boxes, role: 'viewer' } as NavItem] : primary.filter((n) => session.can(n.role)))

  // Which groups are open: remembered per browser; a cluster opens Datacenter by default,
  // and the group of the page being shown is always open.
  const OPEN_KEY = 'virtomir.nav.open'
  let opened = $state<Record<string, boolean>>(readOpen())
  function readOpen(): Record<string, boolean> {
    try {
      return JSON.parse(localStorage.getItem(OPEN_KEY) ?? '{}') ?? {}
    } catch {
      return {}
    }
  }
  function toggle(id: string) {
    opened = { ...opened, [id]: !isOpen(id) }
    try {
      localStorage.setItem(OPEN_KEY, JSON.stringify(opened))
    } catch {
      /* private mode: the choice lasts until the page reloads */
    }
  }
  const isAt = (n: NavItem) => n.name === router.route.name || (n.name === 'hypervisors' && router.route.name === 'hypervisor-machine') || (n.name === 'servers' && router.route.name === 'server') || (n.name === 'customers' && router.route.name === 'invoices')
  const holdsRoute = (g: Group) => g.items.some(isAt)
  function isOpen(id: string): boolean {
    return opened[id] ?? (id === 'dc' && cluster.clustered)
  }
  let mobileNav = $derived([...NAV, ...GROUPS.flatMap((g) => (isOpen(g.id) || holdsRoute(g) ? g.items : []))])
  let domains = $derived(live.snapshot?.domains ?? [])
  let vmFilter = $state('')
  let filteredDomains = $derived(
    vmFilter.trim() ? domains.filter((d) => d.name.toLowerCase().includes(vmFilter.toLowerCase())) : domains,
  )
  let current = $derived(router.route.name === 'machine' ? router.route.uuid : null)


  const THEMES: { key: ThemePref; icon: typeof Sun; label: string }[] = [
    { key: 'light', icon: Sun, label: t('Light') },
    { key: 'system', icon: MonitorCog, label: t('Match system') },
    { key: 'dark', icon: Moon, label: t('Dark') },
  ]
</script>

<header class="mobile">
  <a class="m-brand" href="/" onclick={router.link}><img src={import.meta.env.BASE_URL + 'favicon.svg'} alt="VirtoMir" width="22" height="22" /></a>
  <nav class="m-nav" aria-label={t('Main')}>
    {#each mobileNav as n (n.name)}
      <a class:active={router.route.name === n.name} href={router.scoped(n.href)} onclick={router.link}>{n.label}</a>
    {/each}
    <a class:active={router.route.name === 'new'} href={managerOnly ? '/hypervisors#new' : '/machines/new'} onclick={router.link} aria-label={t('New machine')}><Plus size={16} /></a>
  </nav>
</header>

<aside>
  <a class="brand" href="/" onclick={router.link}>
    <img src={import.meta.env.BASE_URL + 'favicon.svg'} alt="" width="26" height="26" />
    <span class="wordmark">VirtoMir</span>
  </a>

  <div class="host">
    <span class="host-dot {status}" title={STATUS_TEXT[status]}></span>
    <div class="host-text">
      <span class="host-name">{(cluster.clustered ? cluster.current?.name : null) ?? (live.host?.hostname ?? live.snapshot?.hostname)?.split('.')[0] ?? '…'}</span>
      <span class="host-status">{status === 'up' ? (cluster.clustered ? t('{length} hosts in cluster', { length: cluster.members.length }) : t('Connected')) : STATUS_TEXT[status]}</span>
    </div>
  </div>
  {#if cluster.clustered}
    <div class="hosts" role="radiogroup" aria-label={t('Shown host')}>
      {#each cluster.members.filter((m) => m.id !== cluster.current?.id) as m (m.id)}
        <button
          class="item other-host"
          role="radio"
          aria-checked="false"
          disabled={!m.reachable}
          title={m.reachable ? t('Show {name}', { name: m.name }) : (m.error ?? t('Not reachable'))}
          onclick={() => cluster.open(m.id)}
        >
          <span class="mdot" class:on={m.reachable} class:crashed={!m.reachable}></span>
          <span class="mname">{m.name}</span>
        </button>
      {/each}
    </div>
  {/if}

  <nav aria-label={t('Main')}>
    {#each NAV as n (n.name)}
      {@const Icon = n.icon}
      <a
        class="item"
        class:active={router.route.name === n.name || (n.name === 'containers' && router.route.name === 'container')}
        href={router.scoped(n.href)}
        aria-current={router.route.name === n.name ? 'page' : undefined}
        onclick={router.link}
      >
        <Icon size={16} />
        <span class="label">{n.label}</span>
        {#if n.name === 'machines' && domains.length > 0}
          <span class="count">{domains.length}</span>
        {:else if n.name === 'alerts' && alerts.open > 0}
          <span class="count alert" class:crit={alerts.critical} title={t('{open} unacknowledged', { open: alerts.open })}>{alerts.open}</span>
        {/if}
      </a>
      {#if n.name === 'machines'}
        <!-- The machines themselves, right under "Machines". -->
        {#if domains.length > 6}
          <input class="filter" type="search" bind:value={vmFilter} placeholder={t('Filter')} spellcheck="false" aria-label={t('Filter machines')} />
        {/if}
        <div class="machines" aria-label={t('Machines')}>
          {#each filteredDomains as d (d.uuid)}
            <a
              class="item machine"
              class:active={current === d.uuid}
              href={machineHref(d.uuid)}
              aria-current={current === d.uuid ? 'page' : undefined}
              onclick={router.link}
              title="{d.name}: {d.state}"
            >
              <span class="mdot" class:on={isActive(d.state)} class:paused={d.state === 'paused'} class:crashed={d.state === 'crashed'}></span>
              <span class="mname">{d.name}</span>
              {#if d.template}<span class="tag">{t('template')}</span>{/if}
            </a>
          {/each}
          {#if session.canCreate}
            <a class="item machine add" class:active={router.route.name === 'new'} href="/machines/new" onclick={router.link}>
              <Plus size={13} />
              <span class="mname">{t('New machine')}</span>
            </a>
          {/if}
        </div>
      {/if}
    {/each}
    {#each GROUPS as g (g.id)}
      {@const open = isOpen(g.id) || holdsRoute(g)}
      <button class="group" aria-expanded={open} onclick={() => toggle(g.id)} disabled={holdsRoute(g)}>
        <ChevronRight size={13} class="chev" />
        <span class="label">{g.label}</span>
        {#if !open}<span class="gcount">{g.items.length}</span>{/if}
      </button>
      {#if open}
        {#each g.items as n (n.name)}
          {@const Icon = n.icon}
          <a
            class="item sub"
            class:active={isAt(n)}
            href={router.scoped(n.href)}
            aria-current={router.route.name === n.name ? 'page' : undefined}
            onclick={router.link}
          >
            <Icon size={15} />
            <span class="label">{n.label}</span>
            {#if n.beta}<span class="tag" title={t('Experimental: tested on nested KVM, not yet on real hardware')}>{t('beta')}</span>{/if}
          </a>
        {/each}
      {/if}
    {/each}
  </nav>


  <footer>
    {#if session.info}
      <a class="who" class:active={router.route.name === 'account'} href="/account" onclick={router.link} title={t('Your account, API tokens and updates')}>
        <span class="avatar"><UserRound size={14} /></span>
        <span class="uname">{session.info.user ?? t('dev mode')}<small>{session.role}</small></span>
      </a>
      {#if session.can('admin')}
        <a class="icon" class:active={router.route.name === 'settings'} href="/settings" onclick={router.link} title={t('Host settings')} aria-label={t('Host settings')}><Settings size={15} /></a>
      {/if}
      {#if session.info.user}
        <button class="icon" title={t('Sign out')} aria-label={t('Sign out')} onclick={() => session.logout()}><LogOut size={15} /></button>
      {/if}
    {/if}
    <a class="icon" href={fbHref} target="_blank" rel="noopener" title={t('Idea / Report a bug')} aria-label={t('Idea / Report a bug')}><MessageSquarePlus size={15} /></a>
    <div class="themes" role="radiogroup" aria-label={t('Theme')}>
      {#each THEMES as t (t.key)}
        {@const Icon = t.icon}
        <button role="radio" aria-checked={theme.pref === t.key} class:active={theme.pref === t.key} title={t.label} aria-label={t.label} onclick={() => theme.set(t.key)}>
          <Icon size={14} />
        </button>
      {/each}
    </div>
    <select class="langs" aria-label="Language / Dil" title="Language / Dil" value={lang} onchange={(e) => setLang(e.currentTarget.value as Lang)}>
      {#each LANGS as l (l.id)}<option value={l.id}>{l.label}</option>{/each}
    </select>
  </footer>
</aside>

<style>
  aside {
    position: sticky;
    top: 0;
    display: flex;
    flex-direction: column;
    flex: none;
    width: var(--sidebar-w);
    height: 100vh;
    border-right: var(--frame) solid var(--ink);
    background: var(--surface);
    overflow: hidden;
  }
  .brand {
    position: relative;
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 14px 14px 16px;
    border-bottom: var(--frame) solid var(--ink);
    background: #000;
    color: #f4f1e8;
    text-decoration: none;
    isolation: isolate;
    overflow: hidden;
  }
  /* A painted stroke behind the wordmark (Kline). */
  .brand::after {
    content: '';
    position: absolute;
    z-index: -1;
    right: -30px;
    bottom: 4px;
    width: 150px;
    height: 16px;
    background: var(--cadmium);
    -webkit-mask: var(--brush-stroke) no-repeat center / 100% 100%;
    mask: var(--brush-stroke) no-repeat center / 100% 100%;
  }
  .brand img {
    border: 2px solid #f4f1e8;
  }
  .wordmark {
    font-family: var(--font-display);
    font-size: 24px;
    font-stretch: 62%;
    font-weight: 900;
    line-height: 1;
    letter-spacing: 0.01em;
  }
  .host {
    display: flex;
    align-items: center;
    gap: 10px;
    margin: 12px 10px 8px;
    padding: 7px 9px;
    border: var(--frame) solid var(--ink);
    background: var(--bg-elev);
    box-shadow: var(--bevel-in);
  }
  .host-dot {
    flex: none;
    width: 10px;
    height: 10px;
    border: 1px solid var(--ink);
    background: var(--idle);
  }
  .host-dot.up {
    background: var(--ok);
  }
  .host-dot.degraded {
    background: var(--ochre);
  }
  .host-dot.down {
    background: var(--cadmium);
  }
  .host-text {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }
  .host-name {
    overflow: hidden;
    font-family: var(--font-mono);
    font-size: 13px;
    font-weight: 600;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .host-status {
    color: var(--text-3);
    font-size: 11.5px;
  }
  .hosts {
    display: flex;
    flex-direction: column;
    margin: 0 10px 8px;
  }
  aside nav {
    display: flex;
    flex: 1;
    flex-direction: column;
    min-height: 0;
    padding: 2px 10px;
    overflow-y: auto;
  }
  .item {
    display: flex;
    align-items: center;
    gap: 10px;
    min-height: 30px;
    padding: 0 8px;
    border: 0;
    background: none;
    color: var(--text);
    font-family: var(--font-display);
    font-size: 15px;
    font-stretch: 80%;
    font-weight: 600;
    text-align: left;
    text-decoration: none;
    cursor: pointer;
  }
  .item:hover:not(:disabled) {
    text-decoration: underline;
    text-decoration-thickness: 2px;
    text-underline-offset: 3px;
  }
  .item.active {
    background: var(--invert-bg);
    color: var(--invert-fg);
  }
  .item.active:hover {
    text-decoration: none;
  }
  .item:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }
  .label {
    flex: 1;
  }
  .count {
    min-width: 22px;
    padding: 0 5px;
    border: 1px solid currentColor;
    font-family: var(--font-mono);
    font-size: 11px;
    font-weight: 600;
    text-align: center;
  }
  .count.alert {
    border-color: var(--ink);
    background: var(--ochre);
    color: #000;
  }
  .count.alert.crit {
    background: var(--cadmium);
    color: #fff;
  }
  .group {
    display: flex;
    align-items: center;
    gap: 6px;
    margin-top: 10px;
    padding: 2px 8px 3px;
    border: 0;
    border-bottom: 1px solid var(--border-strong);
    background: none;
    color: var(--text-2);
    font-family: var(--font-display);
    font-size: 12.5px;
    font-stretch: 75%;
    font-weight: 800;
    text-align: left;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    cursor: pointer;
  }
  .group:hover:not(:disabled) {
    color: var(--text);
  }
  .group:disabled {
    cursor: default;
  }
  .group :global(.chev) {
    flex: none;
    transition: transform var(--dur-fast);
  }
  .group[aria-expanded='true'] :global(.chev) {
    transform: rotate(90deg);
  }
  .gcount {
    font-family: var(--font-mono);
    font-size: 10.5px;
    font-weight: 600;
    color: var(--text-3);
  }
  .item.sub {
    min-height: 27px;
    font-size: 14px;
  }
  .icon.active {
    background: var(--invert-bg);
    color: var(--invert-fg);
  }
  .filter {
    margin: 2px 0 4px 22px;
    height: 28px;
    padding: 0 8px;
    border: var(--frame) solid var(--ink);
    background: var(--bg-elev);
    box-shadow: var(--bevel-in);
    color: var(--text);
    font-size: 13px;
    outline: none;
  }
  .machines {
    display: flex;
    flex: none;
    flex-direction: column;
    max-height: 40vh;
    padding-left: 22px;
    overflow-y: auto;
  }
  .machine.add {
    color: var(--text-2);
  }
  .machine {
    min-height: 26px;
    font-family: var(--font-mono);
    font-size: 12.5px;
    font-stretch: 100%;
    font-weight: 500;
  }
  .mdot {
    flex: none;
    width: 8px;
    height: 8px;
    border: 1px solid var(--ink);
    background: var(--bg-elev);
  }
  .mdot.on {
    background: var(--ok);
  }
  .mdot.paused {
    background: var(--ochre);
  }
  .mdot.crashed {
    background: var(--cadmium);
  }
  .mname {
    flex: 1;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .tag {
    padding: 0 4px;
    border: 1px solid currentColor;
    font-size: 10px;
  }
  footer {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    padding: 8px 10px;
    border-top: var(--frame) solid var(--ink);
    background: var(--surface-2);
  }
  .who {
    display: flex;
    flex: 1;
    align-items: center;
    gap: 8px;
    min-width: 120px; /* the theme and language switches wrap below instead of squeezing the name */
    padding: 3px 4px;
    color: var(--text);
    text-decoration: none;
  }
  .who:hover,
  .who.active {
    background: var(--invert-bg);
    color: var(--invert-fg);
  }
  .avatar {
    display: grid;
    flex: none;
    place-items: center;
    width: 26px;
    height: 26px;
    border: var(--frame) solid var(--ink);
    background: var(--ochre);
    color: #000;
  }
  .uname {
    display: flex;
    flex-direction: column;
    min-width: 0;
    overflow: hidden;
    font-weight: 700;
    font-size: 13px;
    line-height: 1.15;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .uname small {
    font-weight: 400;
    font-size: 11.5px;
    opacity: 0.75;
  }
  .icon {
    display: grid;
    place-items: center;
    width: 28px;
    height: 28px;
    border: var(--frame) solid var(--ink);
    background: var(--surface);
    box-shadow: var(--bevel);
    color: var(--text);
    cursor: pointer;
  }
  .icon:active {
    box-shadow: var(--bevel-in);
  }
  .themes {
    display: flex;
    border: var(--frame) solid var(--ink);
    background: var(--bg-elev);
  }
  .themes button {
    display: grid;
    place-items: center;
    width: 24px;
    height: 24px;
    border: 0;
    background: none;
    color: var(--text-2);
    cursor: pointer;
  }
  .langs {
    margin-left: auto;
    max-width: 92px;
    height: 26px;
    padding: 0 4px;
    border: var(--frame) solid var(--ink);
    border-radius: 0;
    background: var(--bg-elev);
    color: var(--text-2);
    font-size: 11.5px;
    cursor: pointer;
  }
  .themes button.active {
    background: var(--invert-bg);
    color: var(--invert-fg);
  }
  .mobile {
    display: none;
  }
  @media (max-width: 900px) {
    aside {
      display: none;
    }
    .mobile {
      position: sticky;
      top: 0;
      z-index: 20;
      display: flex;
      align-items: center;
      gap: 10px;
      padding: 8px 12px;
      border-bottom: var(--frame) solid var(--ink);
      background: var(--surface);
    }
    .m-nav {
      display: flex;
      gap: 4px;
      overflow-x: auto;
    }
    .m-nav a {
      display: inline-flex;
      align-items: center;
      padding: 5px 9px;
      color: var(--text);
      font-family: var(--font-display);
      font-size: 15px;
      font-stretch: 80%;
      font-weight: 600;
      text-decoration: none;
      white-space: nowrap;
    }
    .m-nav a.active {
      background: var(--invert-bg);
      color: var(--invert-fg);
    }
  }
</style>
