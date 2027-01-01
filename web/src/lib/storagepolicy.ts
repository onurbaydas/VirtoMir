// Storage rules, moves between tiers, limits for disks that slow others down, and the keys of
// encrypted disks. Mirrors internal/storagepolicy, internal/diskkeys and internal/api/storagepolicy.go.
import { api, type DiskIoTune, type Job } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'
import type { Tier } from './storageeff'

export interface Rule {
  id: string
  name: string
  copies?: number
  maxIops?: number
  maxMBps?: number
  minIops?: number
  encrypted?: boolean
  pools?: string[] | null
  tier?: Tier | ''
}
export interface Assignment {
  machine: string
  target?: string
  rule: string
}
export type Mode = 'off' | 'propose' | 'auto'
export interface Tiering {
  mode: Mode
  days: number
  hotIops: number
  coldIops: number
  from: number
  to: number
  perNight: number
  restDays: number
}
export interface Noisy {
  mode: Mode
  slowMs: number
  factor: number
  seconds: number
  minutes: number
}
export interface Settings {
  tiering: Tiering
  noisy: Noisy
  copies: Record<string, number>
}
export interface PoolFacts {
  name: string
  type: string
  tier?: Tier
  copies: number
  availableBytes: number
  files: boolean
  active: boolean
}
export interface DiskPlace {
  machine: string
  name: string
  running: boolean
  target: string
  path: string
  pool: string
  format: string
  keyId?: string
  capacityBytes: number
  iotune?: DiskIoTune
}
export type ViolationKind = 'copies' | 'limit' | 'minimum' | 'encryption' | 'pool' | 'tier' | 'unknown'
export interface Violation {
  kind: ViolationKind
  text: string
  fix?: { action: 'move' | 'limit' | 'encrypt'; pool?: string; off?: boolean }
  hint?: string
}
export interface Verdict extends DiskPlace {
  rule: string
  ruleName: string
  violations: Violation[] | null
}
export interface Move {
  machine: string
  name: string
  target: string
  from: string
  to: string
  tier: Tier
  reason: string
  heat: { average: number; peak: number; covered: number }
}
export interface Limit {
  machine: string
  name: string
  target: string
  pool: string
  since: string
  limit: DiskIoTune
  before: DiskIoTune
  reason: string
}
export interface StorageEvent {
  time: string
  kind: 'limit' | 'release' | 'proposal' | 'move' | 'error'
  name: string
  target: string
  text: string
}
export interface RulesView {
  rules: Rule[]
  assignments: Assignment[]
  settings: Settings
  pools: PoolFacts[]
  disks: DiskPlace[]
  verdicts: Verdict[]
  moves: Move[]
  limits: Limit[]
  events: StorageEvent[]
}

export type ServiceKind = 'builtin' | 'transit' | 'kv' | 'kmip'
export interface KeyService {
  id: string
  name: string
  kind: ServiceKind
  address?: string
  namespace?: string
  mount?: string
  keyName?: string
  token?: string
  roleId?: string
  secretId?: string
  caCert?: string
  clientCert?: string
  clientKey?: string
}
export interface DiskKey {
  id: string
  use: string
  machine: string
  machineName: string
  target: string
  state: 'active' | 'locked' | 'destroyed'
  service: string
  serviceName: string
  created: string
  changed: string
  exported?: string
  unfinished: boolean
  oldVersions: number
}
export interface DiskCrypt extends DiskPlace {
  key?: DiskKey
  old?: { path: string; new: string; made: string; started: boolean; keyId?: string }
}
export interface BackupKeys {
  id: string
  domain: string
  created: string
  missing: boolean
  unsaved: boolean
}

const enc = encodeURIComponent
const RULES = '/api/v1/storage/rules'
const KEYS = '/api/v1/disk-keys'

export const storageRules = {
  async view(): Promise<RulesView> {
    const v = await api.get<RulesView>(RULES)
    return { ...v, rules: list(v.rules), assignments: list(v.assignments), pools: list(v.pools), disks: list(v.disks), verdicts: list(v.verdicts), moves: list(v.moves), limits: list(v.limits), events: list(v.events) }
  },
  save: (r: Omit<Rule, 'id'> & { id?: string }) => (r.id ? api.put<Rule>(`${RULES}/${enc(r.id)}`, r) : api.post<Rule>(RULES, r)),
  remove: (id: string) => api.delete(`${RULES}/${enc(id)}`),
  assign: (a: Assignment) => api.put(`${RULES}-assigned`, a),
  settings: (s: Settings) => api.put<Settings>(`${RULES}-settings`, s),
  /** A job for a move, nothing for a limit that was set at once. */
  fix: (machine: string, target: string, kind: string) => api.post<Job | undefined>(`${RULES}-fix`, { machine, target, kind }),
  move: (machine: string, target: string) => api.post<Job>(`${RULES}-move`, { machine, target }),
  release: (machine: string, target: string) => api.delete(`${RULES}-limits/${enc(machine)}/${enc(target)}`),
}

export const diskKeys = {
  async all(): Promise<{ keys: DiskKey[]; services: KeyService[] }> {
    const r = await api.get<{ keys?: DiskKey[]; services?: KeyService[] }>(KEYS)
    return { keys: list(r.keys), services: list(r.services) }
  },
  backups: async () => list((await api.get<{ backups?: BackupKeys[] }>(`${KEYS}/backups`)).backups),
  exportFile: (password: string) => api.post<Record<string, unknown>>(`${KEYS}/export`, { password }),
  importFile: async (file: unknown, password: string, service: string) => (await api.post<{ imported: number }>(`${KEYS}/import`, { file, password, service })).imported,
  saveService: (s: Partial<KeyService>) => (s.id ? api.put<KeyService>(`${KEYS}/services/${enc(s.id)}`, s) : api.post<KeyService>(`${KEYS}/services`, s)),
  removeService: (id: string) => api.delete(`${KEYS}/services/${enc(id)}`),
  testService: (id: string) => api.post<{ answer: string }>(`${KEYS}/services/${enc(id)}/test`),
  rewrap: async (id: string) => (await api.post<{ keys: number }>(`${KEYS}/services/${enc(id)}/rewrap`)).keys,
  lock: (id: string, locked: boolean) => api.put(`${KEYS}/keys/${enc(id)}`, { locked }),
  keepIn: (id: string, service: string) => api.put(`${KEYS}/keys/${enc(id)}`, { service }),
  renew: (id: string) => api.post<Job>(`${KEYS}/keys/${enc(id)}/renew`),
  dropOld: (id: string) => api.post(`${KEYS}/keys/${enc(id)}/drop-old`),
  destroy: (id: string, name: string) => api.post(`${KEYS}/keys/${enc(id)}/destroy`, { name }),
  async machine(uuid: string): Promise<{ disks: DiskCrypt[]; services: { id: string; name: string; kind: string }[] }> {
    const r = await api.get<{ disks?: DiskCrypt[]; services?: { id: string; name: string; kind: string }[] }>(`/api/v1/domains/${enc(uuid)}/encryption`)
    return { disks: list(r.disks), services: list(r.services) }
  },
  crypt: (uuid: string, target: string, encrypt: boolean, service: string) => api.post<Job>(`/api/v1/domains/${enc(uuid)}/encryption`, { target, encrypt, service }),
  undo: (uuid: string, target: string) => api.post(`/api/v1/domains/${enc(uuid)}/encryption/${enc(target)}/undo`),
  dropImage: (uuid: string, target: string) => api.delete(`/api/v1/domains/${enc(uuid)}/encryption/${enc(target)}/old`),
}

/** What a rule asks for, in a few words each. */
export function demands(r: Rule): string[] {
  const out: string[] = []
  if (r.copies && r.copies > 1) out.push(t('{n} copies', { n: r.copies }))
  if (r.encrypted) out.push(t('encrypted'))
  if (r.tier) out.push(t('tier {tier}', { tier: r.tier }))
  if (r.pools?.length) out.push(t('in {pools}', { pools: r.pools.join(', ') }))
  if (r.maxIops) out.push(t('at most {n} IOPS', { n: r.maxIops }))
  if (r.maxMBps) out.push(t('at most {n} MB/s', { n: r.maxMBps }))
  if (r.minIops) out.push(t('at least {n} IOPS possible', { n: r.minIops }))
  return out
}

/** What is wrong with a disk. */
export function problemText(v: Verdict, x: Violation, rule?: Rule): string {
  switch (x.kind) {
    case 'copies':
      return t('Pool {pool} keeps too few copies.', { pool: v.pool })
    case 'unknown':
      return t('How many copies pool {pool} keeps is not known. Say it below.', { pool: v.pool || '–' })
    case 'pool':
      return t('It is in pool {pool}, which the rule does not allow.', { pool: v.pool || '–' })
    case 'tier':
      return t('It is not on a pool of tier {tier}.', { tier: rule?.tier || '–' })
    case 'encryption':
      return t('It is not encrypted.')
    case 'limit':
      return t('Its speed limit is missing or too high.')
    case 'minimum':
      return t('Its speed limit is below what the rule promises.')
  }
}

/** Why a rule cannot be saved yet ('' when it can). */
export function ruleProblem(r: Omit<Rule, 'id'>): string {
  if (!r.name.trim()) return t('Give the rule a name.')
  if (r.maxIops && r.maxIops < 50) return t('A limit below 50 IOPS makes a machine unusable.')
  if (r.maxIops && r.minIops && r.minIops > r.maxIops) return t('The least IOPS are above the limit.')
  if (!demands({ id: '', ...r }).length) return t('Choose at least one demand.')
  return ''
}

/** Why a key service cannot be saved yet ('' when it can). */
export function serviceProblem(s: Partial<KeyService>): string {
  if (!s.name?.trim()) return t('Give the key service a name.')
  if (!s.address?.trim()) return t('Enter its address.')
  if (s.kind === 'kmip') return s.caCert && s.clientCert && (s.clientKey || s.id) ? '' : t('KMIP needs the CA certificate of the server, a client certificate and its key.')
  if (!/^https:\/\//i.test(s.address)) return t('The address starts with https://.')
  return s.token || (s.roleId && s.secretId) || s.id ? '' : t('Enter a token, or a role ID with its secret ID.')
}
