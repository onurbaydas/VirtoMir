// Machines of other hypervisors: Incus, Cloud Hypervisor, Firecracker, crosvm, KubeVirt, Xen and
// bhyve (ADR-0084). Types and calls for /api/v1/hypervisors; mirrors internal/hypervisors.

import { api, type Job } from './api'
import { list } from './reply'

const enc = encodeURIComponent

export type HypervisorKind = 'incus' | 'ch' | 'firecracker' | 'crosvm' | 'kubevirt' | 'xen' | 'bhyve'
export const KIND_NAMES: Record<HypervisorKind, string> = { incus: 'Incus', ch: 'Cloud Hypervisor', firecracker: 'Firecracker', crosvm: 'crosvm', kubevirt: 'KubeVirt', xen: 'Xen', bhyve: 'bhyve' }
/** Can also be reached on another host: libvirt drivers over SSH, Incus over HTTPS. */
export const REMOTE_KINDS: HypervisorKind[] = ['incus', 'xen', 'bhyve', 'ch']
/** Not tried on real hardware by the project yet. Incus containers have been. */
export const experimental = (kind: HypervisorKind, type = '') => kind !== 'incus' || type === 'vm'

export interface Hypervisor {
  /** The kind, or kind@name for one on another host. */
  id: string
  kind: HypervisorKind
  name: string
  address?: string
  state: 'running' | 'stopped' | 'missing'
  version?: string
  message?: string
}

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
}

export interface Choice {
  value: string
  label: string
  types?: string[]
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
}

export interface HvSpec {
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
export const MOVE_KINDS: HypervisorKind[] = ['incus', 'kubevirt']

type Ref = { hypervisor: string; id: string }
const hv = (id: string) => `/api/v1/hypervisors/${enc(id)}`
const at = (m: Ref) => `${hv(m.hypervisor)}/machines/${enc(m.id)}`

export const hypervisors = {
  list: async () => list((await api.get<{ hypervisors: Hypervisor[] }>('/api/v1/hypervisors')).hypervisors),
  machines: async () => {
    const r = await api.get<{ machines: HvMachine[]; errors: Record<string, string> }>('/api/v1/hypervisors/machines')
    return { items: list(r.machines), errors: r.errors ?? {} }
  },
  options: async (id: string): Promise<HvOptions> => {
    const o = await api.get<HvOptions>(`${hv(id)}/options`)
    return { ...o, types: list(o.types), images: list(o.images), kernels: list(o.kernels), networks: list(o.networks), storages: list(o.storages), groups: list(o.groups) }
  },
  prepare: (id: string) => api.post<Job>(`${hv(id)}/prepare`),
  create: (id: string, s: HvSpec) => api.post<Job>(`${hv(id)}/machines`, s),
  get: async (m: Ref): Promise<HvDetail> => {
    const d = await api.get<HvDetail>(at(m))
    return { ...d, addresses: list(d.addresses), disks: list(d.disks), nics: list(d.nics), actions: list(d.actions), snapshots: list(d.snapshots) }
  },
  remove: (m: Ref) => api.delete(at(m)),
  action: (m: Ref, a: HvAction) => api.post(`${at(m)}/actions/${a}`),
  snapshot: (m: Ref, name: string) => api.post(`${at(m)}/snapshots`, { name }),
  revert: (m: Ref, name: string) => api.post(`${at(m)}/snapshots/${enc(name)}/revert`),
  removeSnapshot: (m: Ref, name: string) => api.delete(`${at(m)}/snapshots/${enc(name)}`),
  consolePath: (m: Ref) => `${at(m)}/console`,
  /** Copies a QEMU/KVM machine there, switched off. */
  copyTo: (uuid: string, hypervisor: string, to: HvPlace) => api.post<Job>(`/api/v1/domains/${enc(uuid)}/copy-to-hypervisor`, { hypervisor, ...to }),
  addRemote: (r: { kind: string; name: string; address: string; token?: string }) => api.post<Hypervisor>('/api/v1/hypervisors/remotes', r),
  removeRemote: (id: string) => api.delete(`/api/v1/hypervisors/remotes/${enc(id)}`),
  setKubeconfig: (kubeconfig: string) => api.put<Hypervisor>('/api/v1/hypervisors/kubeconfig', { kubeconfig }),
}

export const hvKey = (m: Ref) => `${m.hypervisor}/${m.id}`
export const hvHref = (m: Ref, tab = '') => `/hypervisors/${enc(m.hypervisor)}/${enc(m.id)}${tab ? '#' + tab : ''}`
export const hvName = (h: Hypervisor) => (h.address && h.kind !== 'kubevirt' ? `${KIND_NAMES[h.kind]} · ${h.name}` : h.name)

/** What the row of a list offers first. */
export function firstAction(state: HvMachine['state']): HvAction | null {
  return state === 'running' ? 'shutdown' : state === 'paused' ? 'resume' : state === 'stopped' || state === 'failed' ? 'start' : null
}

/** The images that fit the chosen type. */
export const imagesFor = (o: HvOptions, type: string) => o.images.filter((i) => !i.types?.length || i.types.includes(type))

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
  if (!(s.vcpus >= 1) || (host.cpus && s.vcpus > host.cpus)) return 'cpus'
  if (!(s.memoryMiB >= 64) || (host.memoryMiB && s.memoryMiB > host.memoryMiB)) return 'memory'
  if (s.diskGiB < 0) return 'disk'
  if (s.sshKey.trim() && !/^(ssh-|ecdsa-|sk-)\S+ [A-Za-z0-9+/=]+( .*)?$/.test(s.sshKey.trim())) return 'key'
  if (o.networks.length && !s.network) return 'network'
  return ''
}
