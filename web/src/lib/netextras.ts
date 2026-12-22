// Extras of ordinary networks: port forwards, the DNS server and shared rule sets. Mirrors
// internal/api/netextras.go.
import { api } from './api'
import type { FirewallRule } from './enterprise'
import { list } from './reply'

const enc = encodeURIComponent

export interface PortForward {
  id: string
  network: string
  protocol: 'tcp' | 'udp'
  hostPort: string
  hostAddress?: string
  machine?: string
  address?: string
  port?: number
  from?: string[]
  comment?: string
  created?: string
  /** Where it goes now. */
  to?: string
  problem?: string
}

export interface NetAcl {
  id: string
  name: string
  description?: string
  rules: FirewallRule[]
  updated?: string
  /** Machines of this host that follow it. */
  machines: string[]
}

export interface DnsZoneConfig {
  enabled: boolean
  zone: string
  listen: string[]
  transfer: string[]
  networks: string[]
  ttl: number
}

export interface DnsZone {
  config: DnsZoneConfig
  status: { running: string[]; errors: string[]; names: number; serial?: number; questions: number }
  addresses: string[]
}

export const cleanRules = (rules: FirewallRule[]): FirewallRule[] =>
  rules.map((r) => ({ ...r, ports: r.protocol === 'tcp' || r.protocol === 'udp' ? r.ports || undefined : undefined, remote: r.remote || undefined, comment: r.comment || undefined }))

/** An ID made of a name: "Web servers" becomes web-servers. */
export function slugOf(name: string, taken: string[] = []): string {
  const base = name.normalize('NFKD').replace(/[\u0300-\u036f]/g, '').replace(/ı/g, 'i').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 34).padEnd(2, 'x')
  let id = base
  for (let n = 2; taken.includes(id); n++) id = `${base}-${n}`
  return id
}

const PORTS = /^\d{1,5}(-\d{1,5})?$/
/** Whether "8080" or "30000-30100" is a port or a range. */
export function portsOK(s: string): boolean {
  if (!PORTS.test(s.trim())) return false
  const [a, b = a] = s.trim().split('-').map(Number)
  return a >= 1 && b <= 65535 && a <= b
}

export const netx = {
  forwards: async () => {
    const r = await api.get<{ forwards: PortForward[]; hostAddresses: string[] }>('/api/v1/port-forwards')
    return { forwards: list(r.forwards), hostAddresses: list(r.hostAddresses) }
  },
  saveForward: (f: Partial<PortForward>) => (f.id ? api.put<PortForward>(`/api/v1/port-forwards/${enc(f.id)}`, f) : api.post<PortForward>('/api/v1/port-forwards', f)),
  deleteForward: (id: string) => api.delete(`/api/v1/port-forwards/${enc(id)}`),
  zone: async () => {
    const z = await api.get<DnsZone>('/api/v1/dns-zone')
    return { ...z, addresses: list(z.addresses) }
  },
  saveZone: (c: DnsZoneConfig) => api.put<DnsZone>('/api/v1/dns-zone', c),
  names: async () => list((await api.get<{ names: { name: string; addresses: string[] }[] }>('/api/v1/dns-zone/names')).names),
  acls: async () => list((await api.get<{ acls: NetAcl[] }>('/api/v1/network-acls')).acls).map((a) => ({ ...a, rules: list(a.rules), machines: list(a.machines) })),
  createAcl: (a: Partial<NetAcl>) => api.post<NetAcl>('/api/v1/network-acls', a),
  saveAcl: (a: Partial<NetAcl>) => api.put<NetAcl>(`/api/v1/network-acls/${enc(a.id!)}`, a),
  deleteAcl: (id: string) => api.delete(`/api/v1/network-acls/${enc(id)}`),
  follow: (id: string, uuid: string, on: boolean) => {
    const p = `/api/v1/network-acls/${enc(id)}/machines/${enc(uuid)}`
    return on ? api.put<{ liveError?: string }>(p, {}) : api.delete(p)
  },
}
