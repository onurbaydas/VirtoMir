// Machines from other platforms and public clouds, and copies to those clouds (ADR-0085).
// Mirrors internal/imports.

import { api, scoped, sendFile, type Job } from './api'
import { list } from './reply'

/** Clouds machines can be copied from and to. */
export type CopyCloudKind = 'aws' | 'azure' | 'gcp' | 'oci'
export type CloudKind = CopyCloudKind | 'hetzner' | 'digitalocean' | 'vultr' | 'linode' | 'scaleway'
export type ImportKind = 'proxmox' | 'xen' | 'hyperv' | 'libvirt' | 'ovirt' | 'nutanix' | 'openstack' | 'incus' | 'kubevirt' | 'vmx' | 'virtualbox' | 'parallels' | 'utm' | 'vma' | 'xva' | 'hyperv-export' | CopyCloudKind
const COPY_CLOUD_NAMES: Record<CopyCloudKind, string> = { aws: 'Amazon Web Services', azure: 'Microsoft Azure', gcp: 'Google Cloud', oci: 'Oracle Cloud' }
export const COPY_CLOUDS = Object.keys(COPY_CLOUD_NAMES) as CopyCloudKind[]
export const CLOUD_NAMES: Record<CloudKind, string> = { ...COPY_CLOUD_NAMES, hetzner: 'Hetzner Cloud', digitalocean: 'DigitalOcean', vultr: 'Vultr', linode: 'Akamai (Linode)', scaleway: 'Scaleway' }
export const IMPORT_NAMES: Record<ImportKind, string> = {
  proxmox: 'Proxmox VE', xen: 'XCP-ng / XenServer', hyperv: 'Hyper-V', libvirt: 'KVM / libvirt', ovirt: 'oVirt / RHV / OLVM', nutanix: 'Nutanix AHV', openstack: 'OpenStack', incus: 'Incus', kubevirt: 'KubeVirt / OpenShift / Harvester',
  vmx: 'VMware Workstation / Fusion', virtualbox: 'VirtualBox', parallels: 'Parallels Desktop', utm: 'UTM', vma: 'Proxmox backup (.vma)', xva: 'XenServer export (.xva)', 'hyperv-export': 'Hyper-V export', ...COPY_CLOUD_NAMES,
}

/** How a source is reached. */
export type ImportWay = 'ssh' | 'signin' | 'folder' | 'files' | 'hypervisor' | 'cloud'
export const importWay = (k: ImportKind): ImportWay =>
  k in CLOUD_NAMES ? 'cloud' : k === 'proxmox' || k === 'hyperv' || k === 'libvirt' ? 'ssh' : k === 'vmx' || k === 'virtualbox' || k === 'parallels' || k === 'utm' ? 'folder' : k === 'vma' || k === 'xva' || k === 'hyperv-export' ? 'files' : k === 'incus' || k === 'kubevirt' ? 'hypervisor' : 'signin'
export const isImportKind = (k: string): k is ImportKind => Object.hasOwn(IMPORT_NAMES, k)

/** A public cloud account saved on the host; its secret comes back masked. */
export interface Cloud {
  name: string
  kind: CloudKind
  region: string
  id?: string
  tenant?: string
  project?: string
  group?: string
  bucket?: string
  fingerprint?: string
  secret: string
}

/** Fingerprints a source showed one after the other: its own, and that of its image service. */
export const addFingerprint = (known: string, more: string) => [...new Set([...known.split(','), more].map((x) => x.trim()).filter(Boolean))].join(',')

export interface ImportConnection {
  kind: ImportKind
  address: string
  username?: string
  password?: string
  /** OpenStack, when the cloud has several. */
  region?: string
  /** A saved cloud account or a hypervisor's ID, instead of an address. */
  account?: string
  fingerprint?: string
}

export interface ImportableMachine {
  id: string
  name: string
  host?: string
  state: 'running' | 'off' | 'other'
  /** Empty when the source does not say. */
  os: 'linux' | 'windows' | ''
  vcpus: number
  memoryMiB: number
  uefi: boolean
  secureBoot: boolean
  tpm: boolean
  disks: { name: string; capacityBytes?: number }[]
  nics: { network: string; mac?: string }[]
  notes: string[]
  blocked?: string
}

export interface ImportRequest extends ImportConnection {
  machine: string
  name: string
  pool: string
  os: 'linux' | 'windows' | 'other'
  /** Network at the source → network:<name>, bridge:<name> or none. */
  networks: Record<string, string>
}

export const imports = {
  inventory: async (c: ImportConnection) => {
    const r = await api.post<{ machines: ImportableMachine[]; fingerprint?: string }>('/api/v1/imports/inventory', c)
    return { fingerprint: r.fingerprint, machines: list(r.machines).map((m) => ({ ...m, disks: list(m.disks), nics: list(m.nics), notes: list(m.notes) })) }
  },
  start: (r: ImportRequest) => api.post<Job>('/api/v1/imports/machines', r),
  /** Sends a zip or tar with a machine's folder; the answer is where it lies on the host. */
  upload: async (file: File, pool: string, onProgress: (fraction: number) => void, signal?: AbortSignal) =>
    (await sendFile<{ path: string }>(scoped(`/api/v1/imports/bundles?pool=${encodeURIComponent(pool)}`), file, onProgress, signal)).path,
  clouds: async () => list((await api.get<{ clouds?: Cloud[] | null }>('/api/v1/clouds')).clouds),
  /** Saves an account after signing in with it. */
  saveCloud: async (c: Cloud) => list((await api.put<{ clouds?: Cloud[] | null }>('/api/v1/clouds', c)).clouds),
  removeCloud: (name: string) => api.delete<void>(`/api/v1/clouds/${encodeURIComponent(name)}`),
  copyToCloud: (uuid: string, account: string) => api.post<Job>(`/api/v1/domains/${encodeURIComponent(uuid)}/copy-to-cloud`, { account }),
}

/** A name VirtoMir takes, made of the one at the source, and free here. */
export function importName(name: string, taken: string[]): string {
  const base = name.replace(/ı/g, 'i').normalize('NFKD').replace(/\p{M}/gu, '').replace(/[^A-Za-z0-9._+-]+/g, '-').replace(/^[^A-Za-z0-9]+|-+$/g, '').slice(0, 50) || 'machine'
  let free = base
  for (let n = 2; taken.includes(free); n++) free = `${base}-${n}`
  return free
}

/** The source's networks the chosen machines use. */
export const networksOf = (ms: ImportableMachine[]) => [...new Set(ms.flatMap((m) => m.nics.map((n) => n.network)))].sort()

export const diskBytes = (m: ImportableMachine) => m.disks.reduce((n, d) => n + (d.capacityBytes ?? 0), 0)

/** Where a network most likely goes: the bridge or network of the same name, or the first one. */
export function guessNetwork(from: string, choices: string[]): string {
  const name = from.replace(/ \(VLAN \d+\)$/, '').toLowerCase()
  return choices.find((c) => c.slice(c.indexOf(':') + 1).toLowerCase() === name) ?? choices.find((c) => c === 'network:default') ?? choices[0] ?? 'none'
}
