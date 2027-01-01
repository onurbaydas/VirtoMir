// Tiny history-API router. virtomird serves index.html for unknown paths, so deep links
// and reloads work. Routes: "/" overview, "/machines/<uuid>[#tab]" machine page,
// "/machines/new" wizard, "/storage[#pool]", "/networks", "/cluster".
// In a cluster, "/hosts/<id>" in front of any page shows it for that member (ADR-0020); without
// the prefix the page is about the host the browser is connected to.

import { isImportKind, type ImportKind } from './imports'

export type Route =
  | { name: 'overview' }
  | { name: 'machines' }
  | { name: 'machine'; uuid: string; tab: string }
  | { name: 'new' }
  | { name: 'import' }
  | { name: 'vmware-import' }
  | { name: 'platform-import'; kind: ImportKind }
  | { name: 'containers'; tab: string }
  | { name: 'container'; engine: string; id: string; tab: string }
  | { name: 'hypervisors'; tab: string }
  | { name: 'hypervisor-machine'; hypervisor: string; id: string; tab: string }
  | { name: 'servers' }
  | { name: 'connections' }
  | { name: 'server'; id: string; tab: string }
  | { name: 'storage'; pool: string }
  | { name: 'storage-rules'; tab: string }
  | { name: 'networks' }
  | { name: 'sdn'; tab: string }
  | { name: 'traffic'; tab: string }
  | { name: 'gpu-work'; tab: string }
  | { name: 'desktops' }
  | { name: 'cloud-standby'; tab: string }
  | { name: 'away'; id: string; tab: string }
  | { name: 'ceph'; tab: string }
  | { name: 'physnet'; tab: string }
  | { name: 'k8s' }
  | { name: 'baremetal' }
  | { name: 'activity' }
  | { name: 'alerts'; tab: string }
  | { name: 'approvals'; tab: string }
  | { name: 'backups' }
  | { name: 'account' }
  | { name: 'console'; uuid: string; head: number }
  | { name: 'cluster' }
  | { name: 'projects' }
  | { name: 'catalog'; tab: string }
  | { name: 'customers' }
  | { name: 'environments' }
  | { name: 'gitops' }
  | { name: 'workflows' }
  | { name: 'health' }
  | { name: 'invoices' }
  | { name: 'hardware' }
  | { name: 'reports' }
  | { name: 'insights' }
  | { name: 'compliance' }
  | { name: 'setup' }
  | { name: 'settings' }
  | { name: 'library' }
  | { name: 'profiles' }
  | { name: 'not-found' }

function parse(path: string, hash: string): Route {
  path = path.replace(/\/+$/, '') || '/'
  if (path === '/') return { name: 'overview' }
  if (path === '/library') return { name: 'library' }
  if (path === '/profiles') return { name: 'profiles' }
  if (path === '/machines') return { name: 'machines' }
  if (path === '/machines/new') return { name: 'new' }
  if (path === '/machines/import') return { name: 'import' }
  const from = /^\/machines\/import\/([a-z-]+)$/.exec(path)
  if (from && isImportKind(from[1])) return { name: 'platform-import', kind: from[1] }
  if (path === '/machines/import/vmware' || path === '/machines/vmware-import') return { name: 'vmware-import' }
  if (path === '/storage') return { name: 'storage', pool: decodeURIComponent(hash.replace(/^#/, '')) }
  if (path === '/containers') return { name: 'containers', tab: hash.replace(/^#/, '') }
  if (path === '/storage-rules') return { name: 'storage-rules', tab: hash.replace(/^#/, '') }
  if (path === '/hypervisors') return { name: 'hypervisors', tab: hash.replace(/^#/, '') }
  if (path === '/servers') return { name: 'servers' }
  if (path === '/connections') return { name: 'connections' }
  if (path === '/networks') return { name: 'networks' }
  if (path === '/traffic') return { name: 'traffic', tab: hash.replace(/^#/, '') }
  if (path === '/away') return { name: 'away', id: '', tab: hash.replace(/^#/, '') }
  if (path.startsWith('/away/')) return { name: 'away', id: decoded(path.slice(6)), tab: decoded(hash.replace(/^#/, '')) }
  if (path === '/cloud-standby') return { name: 'cloud-standby', tab: hash.replace(/^#/, '') }
  if (path === '/desktops') return { name: 'desktops' }
  if (path === '/gpu-work') return { name: 'gpu-work', tab: hash.replace(/^#/, '') }
  if (path === '/sdn') return { name: 'sdn', tab: hash.replace(/^#/, '') }
  if (path === '/ceph') return { name: 'ceph', tab: hash.replace(/^#/, '') }
  if (path === '/physnet') return { name: 'physnet', tab: hash.replace(/^#/, '') }
  if (path === '/kubernetes') return { name: 'k8s' }
  if (path === '/baremetal') return { name: 'baremetal' }
  if (path === '/activity') return { name: 'activity' }
  if (path === '/alerts') return { name: 'alerts', tab: hash.replace(/^#/, '') }
  if (path === '/approvals') return { name: 'approvals', tab: hash.replace(/^#/, '') }
  if (path === '/backups') return { name: 'backups' }
  if (path === '/account') return { name: 'account' }
  if (path === '/cluster') return { name: 'cluster' }
  if (path === '/projects') return { name: 'projects' }
  if (path === '/health') return { name: 'health' }
  if (path === '/customers') return { name: 'customers' }
  if (path === '/environments') return { name: 'environments' }
  if (path === '/gitops') return { name: 'gitops' }
  if (path === '/workflows') return { name: 'workflows' }
  if (path === '/invoices') return { name: 'invoices' }
  if (path === '/catalog') return { name: 'catalog', tab: hash.replace(/^#/, '') }
  if (path === '/hardware') return { name: 'hardware' }
  if (path === '/reports') return { name: 'reports' }
  if (path === '/insights') return { name: 'insights' }
  if (path === '/compliance') return { name: 'compliance' }
  if (path === '/setup') return { name: 'setup' }
  if (path === '/settings') return { name: 'settings' }
  const c = /^\/console\/([0-9a-fA-F-]{36})$/.exec(path)
  if (c) return { name: 'console', uuid: c[1].toLowerCase(), head: Math.max(0, (Number(hash.replace(/^#/, '')) || 1) - 1) }
  const m = /^\/machines\/([0-9a-fA-F-]{36})$/.exec(path)
  if (m) return { name: 'machine', uuid: m[1].toLowerCase(), tab: hash.replace(/^#/, '') }
  const ct = /^\/containers\/(docker|podman|containerd)\/([^/]+)$/.exec(path)
  if (ct) return { name: 'container', engine: ct[1], id: decodeURIComponent(ct[2]), tab: hash.replace(/^#/, '') }
  const hv = /^\/hypervisors\/([^/]+)\/([^/]+)$/.exec(path)
  if (hv) return { name: 'hypervisor-machine', hypervisor: decodeURIComponent(hv[1]), id: decodeURIComponent(hv[2]), tab: hash.replace(/^#/, '') }
  const sv = /^\/servers\/([\w-]+)$/.exec(path)
  if (sv) return { name: 'server', id: sv[1], tab: decoded(hash.replace(/^#/, '')) }
  return { name: 'not-found' }
}

function decoded(s: string): string {
  try {
    return decodeURIComponent(s)
  } catch {
    return s
  }
}

// Where the UI is served: "" at the root (virtomird), e.g. "/VirtoMir/demo" for the online demo.
// Routes are parsed without it and every history entry gets it back.
const BASE = import.meta.env.BASE_URL.replace(/\/$/, '')
const unbased = (p: string) => (BASE && (p === BASE || p.startsWith(BASE + '/')) ? p.slice(BASE.length) || '/' : p)
const based = (p: string) => BASE + p
const here = () => unbased(location.pathname)

const HOST_RE = /^\/hosts\/([0-9a-f]{16})(?=\/|$)/

/** Splits "/hosts/<id>/rest" into the member ID and "/rest". */
function splitHost(path: string): { host: string | null; path: string } {
  const m = HOST_RE.exec(path)
  return m ? { host: m[1], path: path.slice(m[0].length) || '/' } : { host: null, path }
}

const withHost = (id: string | null, path: string) => (id ? `/hosts/${id}${path === '/' ? '' : path}` : path)

class Router {
  /** Cluster member the pages are about; null = the host serving this page. */
  host = $state<string | null>(splitHost(here()).host)
  route = $state<Route>(parse(splitHost(here()).path, location.hash))

  constructor() {
    window.addEventListener('popstate', () => this.#sync())
  }

  #sync() {
    const { host, path } = splitHost(here())
    this.host = host
    this.route = parse(path, location.hash)
  }

  /** Path with the current member's prefix (links inside the app stay on that member). */
  scoped(path: string): string {
    return HOST_RE.test(path) || path === '/cluster' ? path : withHost(this.host, path)
  }

  /** Shows the same kind of page for another member (machine pages fall back to its overview). */
  switchHost(id: string | null) {
    const keep = ['overview', 'machines', 'containers', 'hypervisors', 'servers', 'connections', 'storage', 'storage-rules', 'networks', 'sdn', 'traffic', 'gpu-work', 'desktops', 'cloud-standby', 'away', 'ceph', 'physnet', 'k8s', 'baremetal', 'backups', 'alerts', 'health', 'approvals', 'activity', 'reports', 'compliance', 'projects', 'catalog', 'customers', 'environments', 'gitops', 'workflows', 'invoices', 'library'].includes(this.route.name)
    const path = keep ? splitHost(here()).path : '/'
    history.pushState(null, '', based(withHost(id, path)))
    this.#sync()
  }

  /** Href of a page on a given member (null: the host serving the UI), whichever is shown. */
  hostHref(id: string | null, path: string): string {
    return withHost(id, path)
  }

  /** Opens a page on a given member (null: the host serving the UI). */
  go(id: string | null, path: string) {
    history.pushState(null, '', based(withHost(id, path)))
    this.#sync()
    window.scrollTo({ top: 0 })
  }

  navigate(href: string, opts: { replace?: boolean } = {}) {
    const url = new URL(href, location.href)
    const path = this.scoped(unbased(url.pathname))
    if (path + url.hash === here() + location.hash) return
    const samePage = path === here()
    history[opts.replace ? 'replaceState' : 'pushState'](null, '', based(path) + url.hash)
    this.#sync()
    if (!samePage) window.scrollTo({ top: 0 })
  }

  /** onclick for in-app <a href> links: plain left clicks navigate without a reload. */
  link = (e: MouseEvent) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    const a = e.currentTarget as HTMLAnchorElement
    if (a.target || a.origin !== location.origin) return
    e.preventDefault()
    this.navigate(a.href)
  }
}

export const router = new Router()

export const machineHref = (uuid: string, tab?: string) => router.scoped(`/machines/${uuid}${tab ? '#' + tab : ''}`)
