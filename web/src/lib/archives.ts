// Machines as one file, and copies to other VirtoMir installations (docs/machine-archive.md).
import { api, ApiError, scoped, sendFile, type Job } from './api'
import { list } from './reply'

export interface ArchiveDisk {
  target: string
  sizeBytes: number
  dataBytes: number
}

export interface ArchiveCheck {
  name: string
  vcpus: number
  memoryMiB: number
  firmware: string
  created: string
  live: boolean
  disks: ArchiveDisk[]
  networks: string[]
  notes: string[]
  nameTaken: boolean
  missing: string[]
}

export interface ArchiveOptions {
  name: string
  pool: string
  networks: Record<string, string>
  keepIdentity: boolean
}

/** What a host has for a machine that comes in. */
export interface ArchiveTargets {
  host: string
  pools: { name: string; availableBytes: number; files?: boolean }[]
  networks: string[]
  machines: string[]
  archives: { pool: string; volume: string; sizeBytes: number }[]
}

export interface Remote {
  name: string
  url: string
  token: string
  fingerprint?: string
}

export type ArchiveSource = { pool: string; volume: string } | { url: string }

export const ARCHIVE_EXT = '.vm.tar.zst'
export const SECRET = '••••••••'

const targets = (t: Partial<ArchiveTargets>): ArchiveTargets => ({
  host: t.host ?? '',
  pools: list(t.pools),
  networks: list(t.networks),
  machines: list(t.machines),
  archives: list(t.archives),
})
const checked = (c: ArchiveCheck): ArchiveCheck => ({ ...c, disks: list(c.disks), networks: list(c.networks), notes: list(c.notes), missing: list(c.missing) })
const enc = encodeURIComponent

export const archives = {
  targets: async () => targets(await api.get<Partial<ArchiveTargets>>('/api/v1/archives')),
  /** Reads what an archive holds from its first MiB. */
  checkFile: async (file: File) => checked(await sendFile<ArchiveCheck>(scoped('/api/v1/archives/check'), file.slice(0, 1 << 20), () => {})),
  check: async (source: ArchiveSource) => checked(await api.post<ArchiveCheck>('/api/v1/archives/check', source)),
  upload: (file: File, o: ArchiveOptions, onProgress: (fraction: number) => void, signal?: AbortSignal) =>
    sendFile<{ uuid: string; name: string; notes?: string[] | null }>(scoped(`/api/v1/domains/import-archive?options=${enc(JSON.stringify(o))}`), file, onProgress, signal),
  import: (source: ArchiveSource, options: ArchiveOptions) => api.post<Job>('/api/v1/domains/import-archive', { ...source, options }),
  exportTo: (uuid: string, pool: string) => api.post<Job>(`/api/v1/domains/${enc(uuid)}/export`, { pool }),
  /** The address the browser downloads a machine from. */
  downloadURL: (uuid: string) => scoped(`/api/v1/domains/${enc(uuid)}/export`),
  copyTo: (uuid: string, remote: string, options: ArchiveOptions) => api.post<Job>(`/api/v1/domains/${enc(uuid)}/copy-to`, { remote, options }),
  remotes: async () => list((await api.get<{ remotes?: Remote[] | null }>('/api/v1/remotes')).remotes),
  /** Saves an installation after asking it; an unknown certificate comes back as its fingerprint. */
  saveRemote: async (r: Remote): Promise<{ fingerprint: string } | { remotes: Remote[] }> => {
    try {
      return { remotes: list((await api.put<{ remotes?: Remote[] | null }>('/api/v1/remotes', r)).remotes) }
    } catch (e) {
      const fp = e instanceof ApiError ? e.body.fingerprint : undefined
      if (typeof fp === 'string') return { fingerprint: fp }
      throw e
    }
  },
  removeRemote: (name: string) => api.delete<void>(`/api/v1/remotes/${enc(name)}`),
  remoteTargets: async (name: string, machine: string) => {
    const r = await api.get<{ targets: Partial<ArchiveTargets>; networks?: string[] | null; missing?: string[] | null; nameTaken?: boolean }>(`/api/v1/remotes/${enc(name)}/targets?machine=${enc(machine)}`)
    return { targets: targets(r.targets), networks: list(r.networks), missing: list(r.missing), nameTaken: !!r.nameTaken }
  },
}

/** The network a machine's old one most likely is here: the same name, else the first. */
export const matchNetwork = (n: string, here: string[]) =>
  here.includes(n) ? n : (here.find((h) => h.slice(h.indexOf(':')) === n.slice(n.indexOf(':'))) ?? (here.includes('network:default') ? 'network:default' : here[0]) ?? 'none')

/** A name that is free: "web", else "web-2", "web-3" … */
export function freeName(name: string, taken: string[]) {
  if (!taken.includes(name)) return name
  for (let i = 2; ; i++) if (!taken.includes(`${name}-${i}`)) return `${name}-${i}`
}

/** What keeps the import from starting, or ''. */
export function archiveProblem(o: ArchiveOptions, where: ArchiveTargets, need: number, t: (s: string, v?: Record<string, string | number>) => string) {
  if (!where.pools.length) return t('There is no storage pool to import into. Create one under Storage first.')
  if (!/^[A-Za-z0-9][A-Za-z0-9._+-]*$/.test(o.name)) return t('Give the machine a name (letters, digits, . _ + -).')
  if (where.machines.includes(o.name)) return t('A machine named {name} exists already.', { name: o.name })
  const pool = where.pools.find((p) => p.name === o.pool)
  if (!pool) return t('Pick a storage pool.')
  if (pool.availableBytes < need) return t('Pool {name} does not have enough free space.', { name: o.pool })
  return ''
}

/** A finished import's result: the new machine, then what did not come along. */
export function importResult(result = '') {
  const [uuid, ...notes] = result.split('\n')
  return { uuid, notes: notes.join(' ') }
}
