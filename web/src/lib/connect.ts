// Private networks, published sites and tunnels between servers. Mirrors internal/connect and
// internal/api/connect.go.

import { api, type Job } from './api'
import { list } from './reply'

const enc = encodeURIComponent
const BASE = '/api/v1/connections'

export interface Member { server: string; address: string; endpoint?: string; publicKey: string; networks?: string[]; keyMade: string }
export interface NetDevice { id: string; name: string; address: string; publicKey: string; gateway: string; full: boolean; created: string; expires?: string }
export interface PrivateNetwork {
  id: string; name: string; device: string; cidr: string; port: number; hub?: string; members: Member[]; devices: NetDevice[]; created: string
  /** Members that wait for the newest configuration, and servers that still have a deleted network. */
  stale?: string[]; leaving?: string[]
}
export interface Link { from: string; to: string; seen?: string; up: boolean; receivedBytes: number; sentBytes: number }
export interface Health { links: Link[]; down: Record<string, string> }
export interface Route { network: string; device: string; direct: boolean }
export interface Facts { addresses: string[]; suggested: string; private: boolean; routes: Route[]; tools: string[]; udpPorts: number[]; tcpPorts: number[] }
export interface NewMember { server: string; endpoint: string; networks: string[] }

export interface Backend { address: string; machine?: string; port: number; tls?: boolean }
export interface Answer { at: string; status: number; millis: number; error?: string; leads?: boolean }
export interface Proxy {
  id: string; server: string; engine: 'nginx' | 'caddy'; domains: string[]; backends: Backend[]; balance: 'round' | 'least' | 'address'; health?: string
  https: 'auto' | 'files' | 'none'; email?: string; certificate?: string; key?: string; remember?: boolean
  headers?: { name: string; value: string }[]; users?: { name: string; password?: string }[]; forward?: { url: string; signIn?: string; headers?: string[] } | null
  allow?: string[]; maxBodyMiB?: number; perSecond?: number; timeout?: number; guard?: '' | 'watch' | 'block'; fine?: { rule: number; path?: string }[]; last?: Answer; changed?: string
}
export interface Catch { rule: number; what: string; times: number; stopped: number; last: string; paths: string[]; from: string[]; example: string }
export interface Caught { mode: 'watch' | 'block'; requests: number; stopped: number; since?: string; catches: Catch[] }
export interface ReverseTunnel { id: string; name: string; relay: string; address: string; sshPort: number; port: number; publicKey: string; created: string }
/** An IPsec tunnel to a firewall or router that is not one of ours. */
export interface Gateway { id: string; name: string; server: string; address: string; peer?: string; peerId?: string; ours: string[]; theirs: string[]; changed?: string }
export interface NewGateway extends Gateway { key?: string }
export interface GatewayState { up: number; of: number; receivedBytes: number; sentBytes: number; what?: string; why?: string }
export interface OtherSide { key: string; texts: Record<string, string> }
/** A server's place in a tailnet of Tailscale's, or of a Headscale of your own (control). */
export interface Tailnet { server: string; control?: string; routes: string[]; exit?: boolean; accept?: boolean; changed?: string }
export interface TailPeer { name: string; os?: string; addresses: string[]; online: boolean; seen?: string; direct?: boolean; networks: string[]; receivedBytes: number; sentBytes: number }
export interface TailnetState { state: string; signIn?: string; name?: string; host?: string; addresses: string[]; waiting: string[]; peers: TailPeer[]; health: string[] }
/** A TCP port of a server with several machines behind it; spare: the first, and the others when it is down. */
export interface Service { id: string; name: string; server: string; port: number; backends: Backend[]; balance: 'round' | 'least' | 'address' | 'spare'; allow?: string[]; tell?: boolean; protocol?: 'udp' | ''; once?: boolean; partner?: string; address?: string; changed?: string }
export interface BackendState { up: boolean; seconds: number; connections: number; total: number; why?: string }
export interface ServiceState { connections: number; total: number; refused: number; receivedBytes: number; sentBytes: number; backends: BackendState[] }
/** A server that others send connections through; inside: also into the networks it reaches. */
export interface Exit { server: string; port: number; allow: string[]; inside?: boolean; changed?: string }
export interface ExitState { running: boolean; connections: number; addresses: string[]; why?: string }
/** How the services of one server do; has: the shared addresses it has now. */
export interface ServerServices { services: Record<string, ServiceState>; has: string[] }
export interface Connections { networks: PrivateNetwork[]; proxies: Proxy[]; tunnels: ReverseTunnel[]; gateways: Gateway[]; tailnets: Tailnet[]; services: Service[]; exits: Exit[] }
export interface Profile { device: NetDevice; text: string; qr: string }

const q = (force: boolean) => (force ? '?force=true' : '')

/** The exceptions with one more rule, on some paths or ([]) everywhere; each stands there once. */
export const exceptions = (fine: NonNullable<Proxy['fine']>, rule: number, paths: string[]): NonNullable<Proxy['fine']> => [
  ...fine.filter((f) => f.rule !== rule || (paths.length > 0 && !paths.includes(f.path ?? ''))),
  ...(paths.length ? paths.map((path) => ({ rule, path })) : [{ rule }]),
]

export const connections = {
  list: async (): Promise<Connections> => {
    const r = await api.get<Partial<Connections>>(BASE)
    return {
      networks: list(r.networks).map((n) => ({ ...n, members: list(n.members), devices: list(n.devices) })),
      proxies: list(r.proxies).map((p) => ({ ...p, domains: list(p.domains), backends: list(p.backends) })),
      tunnels: list(r.tunnels),
      services: list(r.services).map((x) => ({ ...x, backends: list(x.backends) })),
      exits: list(r.exits).map((x) => ({ ...x, allow: list(x.allow) })),
      tailnets: list(r.tailnets).map((x) => ({ ...x, routes: list(x.routes) })),
      gateways: list(r.gateways).map((g) => ({ ...g, ours: list(g.ours), theirs: list(g.theirs) })),
    }
  },
  look: async (server: string): Promise<Facts> => {
    const f = await api.get<Facts>(`${BASE}/servers/${enc(server)}`)
    return { ...f, addresses: list(f.addresses), routes: list(f.routes), tools: list(f.tools), udpPorts: list(f.udpPorts), tcpPorts: list(f.tcpPorts) }
  },
  createNetwork: (b: { name: string; cidr: string; hub: string; members: NewMember[] }) => api.post<Job>(`${BASE}/networks`, b),
  deleteNetwork: (id: string, force = false) => api.delete<Job>(`${BASE}/networks/${enc(id)}${q(force)}`),
  health: async (id: string): Promise<Health> => {
    const h = await api.get<Health>(`${BASE}/networks/${enc(id)}/health`)
    return { links: list(h.links), down: h.down ?? {} }
  },
  putMember: (id: string, b: NewMember) => api.put<Job>(`${BASE}/networks/${enc(id)}/members`, b),
  removeMember: (id: string, server: string, force = false) => api.delete<Job>(`${BASE}/networks/${enc(id)}/members/${enc(server)}${q(force)}`),
  newKey: (id: string, server: string, force: boolean) => api.post<Job>(`${BASE}/networks/${enc(id)}/members/${enc(server)}/new-key${q(force)}`, {}),
  addDevice: (id: string, b: { name: string; gateway: string; full: boolean; dns: string; days: number }) => api.post<Profile>(`${BASE}/networks/${enc(id)}/devices`, b),
  removeDevice: (id: string, device: string) => api.delete<void>(`${BASE}/networks/${enc(id)}/devices/${enc(device)}`),
  saveProxy: (p: Proxy, force: boolean) => api.put<Job>(`${BASE}/proxies${q(force)}`, sent(p)),
  previewProxy: (p: Proxy) => api.post<{ text: string }>(`${BASE}/proxies/preview`, sent(p)),
  testProxy: (id: string) => api.post<Answer>(`${BASE}/proxies/${enc(id)}/test`, {}),
  caught: async (id: string): Promise<Caught> => {
    const c = await api.get<Caught>(`${BASE}/proxies/${enc(id)}/caught`)
    return { ...c, catches: list(c.catches).map((x) => ({ ...x, paths: list(x.paths), from: list(x.from) })) }
  },
  deleteProxy: (id: string, force = false) => api.delete<void>(`${BASE}/proxies/${enc(id)}${q(force)}`),
  createTunnel: (b: { name: string; relay: string; address: string }) => api.post<{ tunnel: ReverseTunnel; script: string }>(`${BASE}/tunnels`, b),
  tunnelUp: (id: string) => api.get<{ up: boolean }>(`${BASE}/tunnels/${enc(id)}`),
  deleteTunnel: (id: string) => api.delete<void>(`${BASE}/tunnels/${enc(id)}`),
  saveService: (b: Service) => api.put<Job>(`${BASE}/services`, b),
  servicesState: async (server: string): Promise<ServerServices> => {
    const r = await api.get<Partial<ServerServices>>(`${BASE}/services/${enc(server)}`)
    return { services: Object.fromEntries(Object.entries(r.services ?? {}).map(([k, v]) => [k, { ...v, backends: list(v.backends) }])), has: list(r.has) }
  },
  deleteService: (id: string, force = false) => api.delete<Job>(`${BASE}/services/${enc(id)}${q(force)}`),
  saveExit: (b: Exit) => api.put<Job>(`${BASE}/exits`, b),
  exitState: async (server: string): Promise<ExitState> => {
    const s = await api.get<ExitState>(`${BASE}/exits/${enc(server)}`)
    return { ...s, addresses: list(s.addresses) }
  },
  deleteExit: (server: string, force = false) => api.delete<Job>(`${BASE}/exits/${enc(server)}${q(force)}`),
  saveTailnet: (b: Tailnet & { key?: string }) => api.put<Job>(`${BASE}/tailnets`, b),
  tailnetState: async (server: string): Promise<TailnetState> => {
    const s = await api.get<TailnetState>(`${BASE}/tailnets/${enc(server)}`)
    return { ...s, addresses: list(s.addresses), waiting: list(s.waiting), health: list(s.health), peers: list(s.peers).map((p) => ({ ...p, addresses: list(p.addresses), networks: list(p.networks) })) }
  },
  leaveTailnet: (server: string, force = false) => api.delete<Job>(`${BASE}/tailnets/${enc(server)}${q(force)}`),
  saveGateway: (b: NewGateway) => api.put<Job>(`${BASE}/gateways`, b),
  gatewayState: (id: string) => api.get<GatewayState>(`${BASE}/gateways/${enc(id)}`),
  testGateway: (id: string) => api.post<GatewayState>(`${BASE}/gateways/${enc(id)}/test`, {}),
  otherSide: (id: string) => api.get<OtherSide>(`${BASE}/gateways/${enc(id)}/other-side`),
  deleteGateway: (id: string, force = false) => api.delete<Job>(`${BASE}/gateways/${enc(id)}${q(force)}`),
}

/** A proxy as the daemon takes it: without what it writes itself, and without empty rows. */
export function sent(p: Proxy): Omit<Proxy, 'last' | 'changed'> {
  const { last: _l, changed: _c, ...rest } = p
  const forward = p.forward?.url.trim() ? { url: p.forward.url.trim(), signIn: p.forward.signIn?.trim() ?? '', headers: list(p.forward.headers) } : null
  return {
    ...rest,
    domains: p.domains.map((d) => d.trim().toLowerCase()).filter(Boolean),
    backends: p.backends.map((b) => (b.machine ? { ...b, address: '' } : { ...b, address: b.address.trim() })),
    headers: list(p.headers).filter((h) => h.name.trim()),
    users: list(p.users).filter((u) => u.name.trim()),
    forward,
  }
}

export const newProxy = (server: string): Proxy => ({ id: '', server, engine: 'caddy', domains: [''], backends: [{ address: '', port: 80 }], balance: 'round', https: 'auto', email: '', remember: false, headers: [], users: [], forward: null, allow: [], maxBodyMiB: 0, perSecond: 0, timeout: 0 })

export type Missing = '' | 'server' | 'domain' | 'backend' | 'email' | 'certificate' | 'password'

/** What a proxy still lacks before it can be saved. had: users whose password is known already. */
export function missing(p: Proxy, had: string[]): Missing {
  const s = sent(p)
  if (!s.server) return 'server'
  if (!s.domains.length || s.domains.some((d) => !/^(\*\.)?([a-z0-9-]+\.)+[a-z0-9-]+$/.test(d))) return 'domain'
  if (!s.backends.length || s.backends.some((b) => (!b.machine && !b.address) || !(b.port >= 1 && b.port <= 65535))) return 'backend'
  if (s.https === 'auto' && !/^\S+@\S+\.\S+$/.test(s.email ?? '')) return 'email'
  if (s.https === 'files' && (!s.certificate?.startsWith('/') || !s.key?.startsWith('/'))) return 'certificate'
  if (list(s.users).some((u) => (u.password ? u.password.length < 8 : !had.includes(u.name)))) return 'password'
  return ''
}

export interface MemberState { up: number; of: number; error: string; seen: string }

/** How one member does: how many of its links are up, and when it was last heard of. */
export function memberState(n: PrivateNetwork, h: Health | undefined, server: string): MemberState {
  const ids = new Set(n.members.map((m) => m.server))
  const links = list(h?.links).filter((l) => l.from === server && ids.has(l.to))
  return { up: links.filter((l) => l.up).length, of: links.length, error: h?.down[server] ?? '', seen: links.map((l) => l.seen ?? '').sort().at(-1) ?? '' }
}

/** What a device's gateway says about it. */
export const deviceLink = (h: Health | undefined, d: NetDevice) => list(h?.links).find((l) => l.from === d.gateway && l.to === d.id)

/** The networks of a server that others could reach through it: its own, not ones of containers or this page. */
export const shareable = (f: Facts) => f.routes.filter((r) => r.direct && !/^(vwg|docker|br-|podman|cni|lo)/.test(r.device)).map((r) => r.network)

/** Networks out of what was typed: by commas, spaces or lines. */
export const netsOf = (s: string) => s.split(/[\s,;]+/).filter(Boolean)
const NET = /^(\d{1,3}\.){3}\d{1,3}(\/([89]|[12]\d|3[0-2]))?$/

/** What a tunnel to another device still lacks. */
export function gatewayLacks(g: NewGateway): '' | 'name' | 'server' | 'address' | 'peer' | 'ours' | 'theirs' | 'key' {
  if (!g.name.trim()) return 'name'
  if (!g.server) return 'server'
  if (!g.address.trim()) return 'address'
  if (!g.peer?.trim() && !g.peerId?.trim()) return 'peer'
  if (!g.ours.length) return 'ours'
  if (!g.theirs.length || g.theirs.some((n) => !NET.test(n))) return 'theirs'
  if (g.key && g.key.length < 8) return 'key'
  return ''
}

/** What is often shared: its name, its port, and whether only one of them may be used at a time. */
/** Name, port, how it is shared, and for UDP whether a question has one answer. */
export const KNOWN_SERVICES: [string, number, Service['balance'], { udp: true; once: boolean }?][] = [
  ['PostgreSQL', 5432, 'spare'], ['MariaDB / MySQL', 3306, 'spare'], ['Redis', 6379, 'spare'], ['SMTP', 25, 'round'], ['IMAP', 993, 'address'], ['LDAP', 636, 'round'], ['RDP', 3389, 'address'], ['Kubernetes API', 6443, 'round'], ['MQTT', 1883, 'address'],
  ['DNS (UDP)', 53, 'round', { udp: true, once: true }], ['RADIUS (UDP)', 1812, 'address', { udp: true, once: true }], ['Syslog (UDP)', 514, 'round', { udp: true, once: false }],
]

/** What a way out still lacks. */
export const exitLacks = (x: Exit): '' | 'server' | 'port' | 'allow' =>
  !x.server ? 'server' : !(Number.isInteger(x.port) && x.port >= 1 && x.port <= 65535) ? 'port' : !x.allow.length ? 'allow' : ''

/** What a service still lacks. */
export function serviceLacks(s: Service): '' | 'name' | 'server' | 'port' | 'backend' | 'shared' {
  const port = (p: number) => Number.isInteger(p) && p >= 1 && p <= 65535
  if (!s.name.trim()) return 'name'
  if (!s.server) return 'server'
  if (!port(s.port)) return 'port'
  if (!s.backends.length || s.backends.some((b) => (!b.machine && !b.address.trim()) || !port(b.port))) return 'backend'
  if (s.partner !== undefined && (!s.partner || s.partner === s.server || !/^\d+(\.\d+){3}$/.test(s.address?.trim() ?? ''))) return 'shared'
  return ''
}
