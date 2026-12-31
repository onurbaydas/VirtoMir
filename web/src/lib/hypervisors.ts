// Machines of other hypervisors: Incus, Cloud Hypervisor, Firecracker, crosvm, KubeVirt, Xen and
// bhyve (ADR-0084), and those of the platforms on other hosts (ADR-0086). Types and calls for
// /api/v1/hypervisors; mirrors internal/hypervisors.

import { api, type HistoryRange, type HistoryResult, type Job } from './api'
import { CLOUD_NAMES, type CloudKind } from './imports'
import { lang } from './i18n.svelte'
import { list } from './reply'

const enc = encodeURIComponent

export type PlatformKind = 'proxmox' | 'vmware' | 'hyperv' | 'xcpng' | 'kvm' | 'ovirt' | 'nutanix' | 'openstack'
export type HypervisorKind = PlatformKind | CloudKind | 'incus' | 'ch' | 'firecracker' | 'crosvm' | 'kubevirt' | 'xen' | 'bhyve'
export const KIND_NAMES: Record<HypervisorKind, string> = {
  proxmox: 'Proxmox VE', vmware: 'VMware vSphere', hyperv: 'Hyper-V', xcpng: 'XCP-ng / XenServer', kvm: 'KVM (libvirt)', ovirt: 'oVirt', nutanix: 'Nutanix AHV', openstack: 'OpenStack',
  incus: 'Incus', ch: 'Cloud Hypervisor', firecracker: 'Firecracker', crosvm: 'crosvm', kubevirt: 'KubeVirt', xen: 'Xen', bhyve: 'bhyve', ...CLOUD_NAMES,
}
export const PLATFORM_KINDS: PlatformKind[] = ['proxmox', 'vmware', 'hyperv', 'xcpng', 'kvm', 'ovirt', 'nutanix', 'openstack']
/** Accounts of public clouds (ADR-0089). */
export const CLOUD_KINDS = Object.keys(CLOUD_NAMES) as CloudKind[]
export const isCloud = (k: HypervisorKind): k is CloudKind => k in CLOUD_NAMES
/** Can be added as another host. */
export const REMOTE_KINDS: HypervisorKind[] = [...PLATFORM_KINDS, 'incus', 'xen', 'bhyve', 'ch']
/** Reached with this host's SSH key; a password only puts the key there. */
export const SSH_KINDS: HypervisorKind[] = ['hyperv', 'kvm', 'xen', 'bhyve', 'ch']
/** Who signs in there, usually. */
export const USUAL_USER: Partial<Record<HypervisorKind, string>> = { proxmox: 'root@pam', vmware: 'administrator@vsphere.local', hyperv: 'Administrator', xcpng: 'root', kvm: 'root', ovirt: 'admin@internal', nutanix: 'admin', openstack: 'admin', xen: 'root', bhyve: 'root', ch: 'root' }
/** Tried by the project on the real thing. Of Incus only the containers were. */
const TRIED: HypervisorKind[] = ['proxmox', 'xcpng', 'kvm', 'incus']
export const experimental = (kind: HypervisorKind, type = '') => !TRIED.includes(kind) || (kind === 'incus' && type === 'vm')

export interface Hypervisor {
  /** The kind, or kind@name for one on another host. */
  id: string
  kind: HypervisorKind
  name: string
  address?: string
  state: 'running' | 'stopped' | 'missing'
  version?: string
  message?: string
  /** What it calls itself, like VMware ESXi. */
  product?: string
  /** An account of a public cloud. */
  cloud?: boolean
}

export interface HvUsage {
  cpuPercent: number
  memoryUsedMiB: number
  diskRead: number
  diskWrite: number
  netIn: number
  netOut: number
}

export interface HvNode {
  name: string
  state: 'online' | 'maintenance' | 'offline'
  version?: string
  cpus: number
  memoryMiB: number
  machines: number
  usage?: HvUsage
}
export interface HvStore {
  name: string
  node?: string
  type?: string
  totalBytes: number
  usedBytes: number
}
/** An added host as VirtoMir last saw it (every half minute). */
export interface HvHost extends Hypervisor {
  seen?: string
  /** Why it does not answer now. */
  error?: string
  machines: number
  running: number
  nodes: HvNode[]
  stores: HvStore[]
}

/** A host that answers like a platform. */
export interface Found {
  kind: HypervisorKind | 'virtomir'
  address: string
  name?: string
  sure: boolean
  added?: boolean
}
export interface NewRemote {
  kind: HypervisorKind
  name: string
  address: string
  username?: string
  password?: string
  region?: string
  token?: string
  fingerprint?: string
  sshFingerprint?: string
}
/** What a person compares before anything is sent to a new host. */
export interface Confirm {
  fingerprint?: string
  sshFingerprint?: string
}
export type HvCan = 'change' | 'clone' | 'migrate' | 'screen' | 'link' | 'backup' | 'import' | 'delete' | 'firewall' | 'address'
export interface HvChange {
  /** Of a cloud, instead of CPUs and memory. */
  size?: string
  vcpus?: number
  memoryMiB?: number
  growDisk?: string
  growToGiB?: number
  addDiskGiB?: number
  storage?: string
  nic?: string
  network?: string
}
export type HvHistory = Record<'cpu' | 'mem' | 'rd' | 'wr' | 'in' | 'out', HistoryResult>

export interface HvMachine {
  hypervisor: string
  id: string
  name: string
  type: 'vm' | 'container' | 'microvm'
  state: 'running' | 'paused' | 'stopped' | 'starting' | 'failed' | 'unknown'
  /** 0: no limit. */
  vcpus: number
  memoryMiB: number
  image?: string
  addresses: string[]
  autostart: boolean
  group?: string
  created?: string
  /** The node of the platform it is on. */
  node?: string
  template?: boolean
  project?: string
  owner?: string
  usage?: HvUsage
  /** What the cloud calls its CPUs and memory, and costs a month at list prices; none: nobody knows. */
  size?: string
  monthly?: number
  currency?: string
}

export type HvAction = 'start' | 'shutdown' | 'reboot' | 'poweroff' | 'pause' | 'resume'

export interface HvDetail extends HvMachine {
  disks: { name: string; source: string; sizeBytes?: number; readOnly?: boolean }[]
  nics: { name: string; network: string; mac?: string }[]
  actions: HvAction[]
  console: boolean
  canSnapshot: boolean
  snapshots: { name: string; created?: string }[]
  /** The hypervisor's own XML, YAML or JSON; empty for everyone but admins. */
  definition: string
  can: HvCan[]
  /** Nodes it could move to. */
  nodes?: string[]
  firewall?: { on: boolean; rules: CloudRule[] }
  /** Its public address stays its own. */
  fixedAddress?: boolean
}

/** Something a cloud lets in to a machine; without ports: all of them. */
export interface CloudRule {
  id: string
  protocol: string
  ports: string
  source: string
  note?: string
  /** Other machines use it too. */
  shared?: boolean
}

/** CPUs and memory a cloud sells together. */
export interface HvSize {
  name: string
  vcpus: number
  memoryMiB: number
  diskGiB?: number
  arch?: string
  monthly?: number
}

export interface Choice {
  value: string
  label: string
  types?: string[]
  arch?: string
}

export interface HvOptions {
  types: Choice[]
  images: Choice[]
  kernels: Choice[]
  networks: Choice[]
  storages: Choice[]
  groups: Choice[]
  sshKey: boolean
  autostart: boolean
  missing?: string
  download?: string
  sshKeyNeeded?: boolean
  /** The groups are regions; everything else is what this region has. */
  regional?: boolean
  region?: string
  /** Chosen instead of CPUs and memory. */
  sizes?: HvSize[]
  currency?: string
  chooseDisk?: boolean
  minDiskGiB?: number
}

export interface HvSpec {
  size?: string
  name: string
  type: string
  image: string
  kernel: string
  vcpus: number
  memoryMiB: number
  diskGiB: number
  network: string
  storage: string
  group: string
  sshKey: string
  autostart: boolean
  start: boolean
}

export interface HvPlace {
  name: string
  network: string
  storage: string
  group: string
}
/** Take machines from QEMU/KVM, and give theirs. */
export const MOVE_KINDS: HypervisorKind[] = ['proxmox', 'xcpng', 'incus', 'kubevirt']

type Ref = { hypervisor: string; id: string }
const hv = (id: string) => `/api/v1/hypervisors/${enc(id)}`
const at = (m: Ref) => `${hv(m.hypervisor)}/machines/${enc(m.id)}`

/** A change in a cloud may outlast its request; then the answer is a job, and this waits for it. */
async function through(answer: Promise<Job | undefined>): Promise<void> {
  let j = await answer
  while (j?.id && j.state === 'running') {
    await new Promise((ok) => setTimeout(ok, 2000))
    j = await api.job(j.id)
  }
  if (j?.state === 'failed') throw new Error(j.message)
}

export const hypervisors = {
  list: async () => list((await api.get<{ hypervisors: Hypervisor[] }>('/api/v1/hypervisors')).hypervisors),
  machines: async () => {
    const r = await api.get<{ machines: HvMachine[]; errors: Record<string, string> }>('/api/v1/hypervisors/machines')
    return { items: list(r.machines), errors: r.errors ?? {} }
  },
  options: async (id: string, region = ''): Promise<HvOptions> => {
    const o = await api.get<HvOptions>(`${hv(id)}/options${region ? `?region=${enc(region)}` : ''}`)
    return { ...o, types: list(o.types), images: list(o.images), kernels: list(o.kernels), networks: list(o.networks), storages: list(o.storages), groups: list(o.groups), ...(o.sizes ? { sizes: list(o.sizes) } : {}) }
  },
  prepare: (id: string) => api.post<Job>(`${hv(id)}/prepare`),
  create: (id: string, s: HvSpec) => api.post<Job>(`${hv(id)}/machines`, s),
  get: async (m: Ref): Promise<HvDetail> => {
    const d = await api.get<HvDetail>(at(m))
    return { ...d, addresses: list(d.addresses), disks: list(d.disks), nics: list(d.nics), actions: list(d.actions), snapshots: list(d.snapshots), can: list(d.can), nodes: list(d.nodes), ...(d.firewall ? { firewall: { on: d.firewall.on, rules: list(d.firewall.rules) } } : {}) }
  },
  hosts: async () => list((await api.get<{ hosts: HvHost[] }>('/api/v1/hypervisors/hosts')).hosts).map((h) => ({ ...h, nodes: list(h.nodes), stores: list(h.stores) })),
  detect: async (address: string) => list((await api.post<{ found: Found[] }>('/api/v1/hypervisors/detect', { address })).found),
  scan: async () => list((await api.post<{ found: Found[] }>('/api/v1/hypervisors/scan', {})).found),
  /** Puts VirtoMir itself on a KVM host, which joins the cluster. */
  install: (r: Omit<NewRemote, 'kind'>) => api.post<Job & { confirm?: Confirm }>('/api/v1/hypervisors/install', r),
  update: (id: string, r: { username?: string; password?: string; fingerprint?: string }) => api.put<Hypervisor & { confirm?: Confirm }>(`/api/v1/hypervisors/remotes/${enc(id)}`, r),
  change: (m: Ref, c: HvChange) => through(api.put(`${at(m)}/hardware`, c)),
  allow: (m: Ref, r: Omit<CloudRule, 'id'>) => through(api.post(`${at(m)}/firewall`, r)),
  revoke: (m: Ref, rule: string) => through(api.delete(`${at(m)}/firewall/${enc(rule)}`)),
  fixAddress: (m: Ref, fixed: boolean) => through(api.put(`${at(m)}/address`, { fixed })),
  clone: (m: Ref, name: string) => api.post<Job>(`${at(m)}/clone`, { name }),
  migrate: (m: Ref, node: string) => api.post<Job>(`${at(m)}/migrate`, { node }),
  backup: (m: Ref) => api.post<Job>(`${at(m)}/backup`, {}),
  importHere: (m: Ref, r: { name: string; pool: string; network: string; os?: string }) => api.post<Job>(`${at(m)}/import`, r),
  setProject: (m: Ref, project: string) => api.put(`${at(m)}/project`, { project }),
  link: async (m: Ref) => (await api.get<{ url: string }>(`${at(m)}/link`)).url,
  screenPath: (m: Ref) => `${at(m)}/screen`,
  history: (m: Ref, range: HistoryRange) => api.get<HvHistory>(`${at(m)}/history?range=${HOURS[range]}`),
  nodeHistory: (id: string, node: string, range: HistoryRange) => api.get<HvHistory>(`${hv(id)}/history?range=${HOURS[range]}&node=${enc(node)}`),
  remove: (m: Ref) => through(api.delete(at(m))),
  action: (m: Ref, a: HvAction) => through(api.post(`${at(m)}/actions/${a}`)),
  snapshot: (m: Ref, name: string) => through(api.post(`${at(m)}/snapshots`, { name })),
  revert: (m: Ref, name: string) => through(api.post(`${at(m)}/snapshots/${enc(name)}/revert`)),
  removeSnapshot: (m: Ref, name: string) => through(api.delete(`${at(m)}/snapshots/${enc(name)}`)),
  consolePath: (m: Ref) => `${at(m)}/console`,
  /** Copies a QEMU/KVM machine there, switched off. */
  copyTo: (uuid: string, hypervisor: string, to: HvPlace) => api.post<Job>(`/api/v1/domains/${enc(uuid)}/copy-to-hypervisor`, { hypervisor, ...to }),
  addRemote: (r: NewRemote) => api.post<Hypervisor & { confirm?: Confirm }>('/api/v1/hypervisors/remotes', r),
  removeRemote: (id: string) => api.delete(`/api/v1/hypervisors/remotes/${enc(id)}`),
  setKubeconfig: (kubeconfig: string) => api.put<Hypervisor>('/api/v1/hypervisors/kubeconfig', { kubeconfig }),
}

const HOURS: Record<HistoryRange, string> = { '1h': '1h', '6h': '6h', '24h': '24h', '7d': '168h', '30d': '720h' }

/** One chart's lines out of a history; scale turns a stored value into the chart's unit. */
export function hvLines(h: HvHistory, keys: (keyof HvHistory)[], scale: (v: number, key: keyof HvHistory) => number = (v) => v): HistoryResult {
  const series: HistoryResult['series'] = {}
  for (const k of keys) series[k] = (Object.values(h[k]?.series ?? {})[0] ?? []).map((v) => (v === null ? null : scale(v, k)))
  return { start: h[keys[0]]?.start ?? 0, step: h[keys[0]]?.step ?? 60, series }
}

/** What to suggest as the name of a host: pve-01.example.com is pve-01, an address keeps its numbers. */
export function hostNameFor(address: string, kind: string, taken: string[]): string {
  let host = address.trim().replace(/^\w+:\/\//, '').replace(/^[^@/]*@/, '').replace(/\/.*$/, '').replace(/:\d+$/, '').toLowerCase()
  host = /^[\d.]+$/.test(host) ? `${kind}-${host.replaceAll('.', '-')}` : host.split('.')[0].replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '')
  const base = host.slice(0, 40) || kind
  let name = base
  for (let n = 2; taken.includes(name); n++) name = `${base}-${n}`
  return name
}

/** How permissions, schedules and backups name a machine of another hypervisor. */
export const hvRef = (m: Ref) => `${m.hypervisor}:${m.id}`
export const hvKey = (m: Ref) => `${m.hypervisor}/${m.id}`
export const hvHref = (m: Ref, tab = '') => `/hypervisors/${enc(m.hypervisor)}/${enc(m.id)}${tab ? '#' + tab : ''}`
export const hvName = (h: Hypervisor) => (h.cloud ? `${h.name} · ${KIND_NAMES[h.kind]}` : h.address && h.kind !== 'kubevirt' ? `${KIND_NAMES[h.kind]} · ${h.name}` : h.name)

/** What the row of a list offers first. */
export function firstAction(state: HvMachine['state']): HvAction | null {
  return state === 'running' ? 'shutdown' : state === 'paused' ? 'resume' : state === 'stopped' || state === 'failed' ? 'start' : null
}

/** The images that fit the chosen type, and the processors of the chosen size. */
export const imagesFor = (o: HvOptions, type: string, size = '') => {
  const arch = o.sizes?.find((s) => s.name === size)?.arch
  return o.images.filter((i) => (!i.types?.length || i.types.includes(type)) && (!i.arch || !arch || i.arch === arch))
}

/** 3.49 EUR as people write it; '' when nobody knows the price. */
export const price = (n: number | undefined, currency = 'USD') => (n ? new Intl.NumberFormat(lang, { style: 'currency', currency }).format(n) : '')

/** What machines cost a month together, one sum per currency, and how many prices are unknown. */
export function costOf(ms: HvMachine[]): { sums: string[]; unknown: number } {
  const by = new Map<string, number>()
  const paid = ms.filter((m) => m.currency)
  for (const m of paid) by.set(m.currency!, (by.get(m.currency!) ?? 0) + (m.monthly ?? 0))
  return { sums: [...by].filter(([, n]) => n).map(([c, n]) => price(n, c)), unknown: paid.filter((m) => !m.monthly).length }
}

/** A free name from the image: debian-13, debian-13-2, … */
export function hvNameFor(label: string, taken: string[]): string {
  const base = label.toLowerCase().replace(/\(.*\)/, '').replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 24).replace(/-$/, '') || 'machine'
  let name = base
  for (let n = 2; taken.includes(name); n++) name = `${base}-${n}`
  return name
}

/** What is wrong with a new machine, as a key the form puts into words; the daemon checks again. */
export function hvProblem(s: HvSpec, o: HvOptions, taken: string[], host: { memoryMiB: number; cpus: number }): string {
  if (!/^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$/.test(s.name)) return 'name'
  if (taken.includes(s.name)) return 'taken'
  if (!s.image) return 'image'
  if (o.sizes) {
    if (!o.sizes.some((x) => x.name === s.size)) return 'size'
    if (o.chooseDisk && s.diskGiB < (o.minDiskGiB ?? 1)) return 'mindisk'
    if (o.sshKeyNeeded && !s.sshKey.trim()) return 'nokey'
  } else if (!(s.vcpus >= 1) || (host.cpus && s.vcpus > host.cpus)) return 'cpus'
  if (!o.sizes && (!(s.memoryMiB >= 64) || (host.memoryMiB && s.memoryMiB > host.memoryMiB))) return 'memory'
  if (s.diskGiB < 0) return 'disk'
  if (s.sshKey.trim() && !/^(ssh-|ecdsa-|sk-)\S+ [A-Za-z0-9+/=]+( .*)?$/.test(s.sshKey.trim())) return 'key'
  if (o.networks.length && !s.network) return 'network'
  return ''
}
