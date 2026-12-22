// Machines from Proxmox VE, XCP-ng and XenServer, Hyper-V and VMware Workstation folders
// (ADR-0085). Mirrors internal/imports.

import { api, type Job } from './api'
import { list } from './reply'

export type ImportKind = 'proxmox' | 'xen' | 'hyperv' | 'vmx'
export const IMPORT_NAMES: Record<ImportKind, string> = { proxmox: 'Proxmox VE', xen: 'XCP-ng / XenServer', hyperv: 'Hyper-V', vmx: 'VMware Workstation / Fusion' }

export interface ImportConnection {
  kind: ImportKind
  address: string
  username?: string
  password?: string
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
