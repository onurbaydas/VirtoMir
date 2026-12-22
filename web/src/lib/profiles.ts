// Profiles: sets of settings many machines share. Mirrors internal/profile and
// internal/api/profiles.go.
import { api } from './api'
import type { Firewall } from './enterprise'
import { t } from './i18n.svelte'
import { list } from './reply'

const enc = encodeURIComponent

export interface ProfileNet {
  name: string
  network?: string
  bridge?: string
  model?: string
  vlan?: number
  inMbps?: number
  outMbps?: number
}

export interface ProfileDisk {
  name: string
  pool: string
  sizeGiB: number
}

export interface Profile {
  id: string
  name: string
  description?: string
  vcpus?: number
  memoryMiB?: number
  cpuWeight?: number
  cpuLimit?: number
  autostart?: boolean
  networks?: ProfileNet[]
  disks?: ProfileDisk[]
  firewall?: Firewall
  ha?: { enabled: boolean; priority?: string }
  cloudInit?: { user?: string; packages?: string[]; sshKeys?: string[] }
  created?: string
  updated?: string
}

export interface ProfileChange {
  kind: 'vcpus' | 'memory' | 'cpuWeight' | 'cpuLimit' | 'autostart' | 'network' | 'networkRemoved' | 'bandwidth' | 'disk' | 'firewall' | 'ha'
  name?: string
  from?: string
  to?: string
}

export interface ProfileResult {
  uuid: string
  name: string
  host?: string
  running: boolean
  changes: ProfileChange[]
  appliesOnNextBoot?: boolean
  errors?: string[]
}

const machines = async (p: Promise<{ machines?: ProfileResult[] | null }>) => list((await p).machines)

export const profiles = {
  list: async () => list((await api.get<{ profiles?: Profile[] | null }>('/api/v1/profiles')).profiles),
  create: (p: Profile) => api.post<Profile>('/api/v1/profiles', p),
  save: (p: Profile) => api.put<Profile>(`/api/v1/profiles/${enc(p.id)}`, p),
  remove: (id: string) => api.delete(`/api/v1/profiles/${enc(id)}`),
  machines: (id: string) => machines(api.get(`/api/v1/profiles/${enc(id)}/machines`)),
  apply: (id: string) => machines(api.post(`/api/v1/profiles/${enc(id)}/apply`)),
  preview: (uuid: string, ids: string[]) => api.post<ProfileResult>(`/api/v1/domains/${uuid}/profiles/preview`, { profiles: ids }),
  set: (uuid: string, ids: string[]) => api.put<ProfileResult>(`/api/v1/domains/${uuid}/profiles`, { profiles: ids }),
}

/** A profile's ID made from its name: "Web servers" → "web-servers". */
export function profileID(name: string, taken: string[] = []): string {
  const base = name.toLowerCase().normalize('NFKD').replace(/[̀-ͯ]/g, '').replace(/ı/g, 'i').replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 36) || 'profile'
  const id = base.length < 2 ? base + '-1' : base
  let out = id
  for (let n = 2; taken.includes(out); n++) out = `${id}-${n}`
  return out
}

/** What a change is, in one line: "Virtual CPUs: 2 → 4". */
export function changeText(c: ProfileChange): string {
  const onOff = (v?: string) => (v === 'true' || v === 'on' ? t('on') : v === 'false' || v === 'off' || !v ? t('off') : v)
  const arrow = (label: string, a?: string, b?: string) => `${label}: ${a || '—'} → ${b || '—'}`
  switch (c.kind) {
    case 'vcpus': return arrow(t('Virtual CPUs'), c.from, c.to)
    case 'memory': return arrow(t('Memory'), c.from, c.to)
    case 'cpuWeight': return arrow(t('CPU weight'), c.from, c.to)
    case 'cpuLimit': return arrow(t('CPU limit'), c.from, c.to)
    case 'autostart': return arrow(t('Autostart'), onOff(c.from), onOff(c.to))
    case 'network': return t('New adapter {name} on {network}', { name: c.name ?? '', network: c.to ?? '' })
    case 'networkRemoved': return t('Adapter {name} goes away', { name: c.name ?? '' })
    case 'bandwidth': return arrow(t('Traffic limit of {name}', { name: c.name ?? '' }), c.from, c.to)
    case 'disk': return t('New disk {name} ({size})', { name: c.name ?? '', size: c.to ?? '' })
    case 'firewall': return arrow(t('Firewall'), onOff(c.from), onOff(c.to))
    case 'ha': return arrow(t('High availability'), onOff(c.from), onOff(c.to))
  }
}

/** What a profile sets, for its card. */
export function profileSummary(p: Profile): string[] {
  const out: string[] = []
  if (p.vcpus) out.push(`${p.vcpus} vCPU`)
  if (p.memoryMiB) out.push(`${p.memoryMiB / 1024} GiB`)
  if (p.cpuLimit) out.push(t('CPU limit {n} %', { n: p.cpuLimit }))
  if (p.cpuWeight) out.push(t('CPU weight {n}', { n: p.cpuWeight }))
  for (const n of p.networks ?? []) out.push(`${n.name}: ${n.network || n.bridge}`)
  for (const d of p.disks ?? []) out.push(`${d.name}: ${d.sizeGiB} GiB`)
  if (p.autostart !== undefined) out.push(p.autostart ? t('starts with the host') : t('does not start with the host'))
  if (p.firewall) out.push(p.firewall.enabled ? t('firewall') : t('no firewall'))
  if (p.ha) out.push(p.ha.enabled ? t('high availability') : t('no high availability'))
  if (p.cloudInit) out.push('cloud-init')
  return out
}

/** The incoming ports a profile's firewall opens, as typed: "22, 80, 8000-8100". */
export function openPorts(fw?: Firewall): string {
  return (fw?.rules ?? []).filter((r) => r.direction === 'in' && r.action === 'accept' && r.protocol === 'tcp' && r.ports && !r.remote).map((r) => r.ports).join(', ')
}

/** A firewall that lets in only these TCP ports and ping; other rules of old stay. */
export function firewallFor(ports: string, old?: Firewall): Firewall {
  const keep = (old?.rules ?? []).filter((r) => !(r.direction === 'in' && r.action === 'accept' && !r.remote && ((r.protocol === 'tcp' && r.ports) || r.protocol === 'icmp')))
  const open = ports.split(/[\s,]+/).filter(Boolean)
  return {
    enabled: true, defaultIn: 'drop', defaultOut: old?.defaultOut ?? 'accept', antiSpoof: old?.antiSpoof ?? false,
    rules: [...open.map((p) => ({ direction: 'in' as const, action: 'accept' as const, protocol: 'tcp' as const, ports: p })), { direction: 'in', action: 'accept', protocol: 'icmp' }, ...keep],
  }
}
