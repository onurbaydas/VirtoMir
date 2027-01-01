// Environments: several machines copied as one, copies for branches, and changes tried on a
// copy first. Types and calls for /api/v1/envs; mirrors internal/envs.

import { api, type Job } from './api'
import { list } from './reply'

const enc = encodeURIComponent

export type CheckKind = 'agent' | 'port' | 'http' | 'service' | 'script'
export interface Check { kind: CheckKind; port?: number; path?: string; status?: number; service?: string; script?: string; timeoutSec?: number }
export interface Member { machine: string; name: string; group: number; delaySec?: number; checks?: Check[] }
export interface ForwardRequest { machine: string; port: number; hostPort?: number; local?: boolean }
export interface Hook { enabled: boolean; provider: 'github' | 'gitlab'; repo: string; branches: string; hours: number; linked: boolean; internet: boolean; machine?: string; script?: string; forwards?: ForwardRequest[] }
export interface Environment {
  id: string
  name: string
  description?: string
  created?: string
  createdBy?: string
  members: Member[]
  project?: string
  profile?: string
  limits: { maxCopies: number; perUser: number; maxHours: number }
  operators: boolean
  hook?: Hook
}
export type CopyState = 'creating' | 'ready' | 'unwell' | 'failed' | 'deleting' | 'stuck'
export interface CheckResult { machine: string; check: string; ok: boolean; detail?: string; ms: number }
export interface Forward extends ForwardRequest { address: string; error?: string }
export interface CopyMachine { source: string; sourceName: string; uuid?: string; name: string; group: number; how?: string; frozen?: boolean; notes?: string[]; nics: { mac: string; segment: number; address?: string }[] }
export interface EnvCopy {
  id: string
  environment?: string
  environmentName: string
  name: string
  purpose: 'copy' | 'branch' | 'trial'
  owner: string
  state: CopyState
  message?: string
  created: string
  point?: string
  expires?: string
  linked: boolean
  internet: boolean
  machines: CopyMachine[]
  networks: { source: string; name: string; bridge: string; gateway: string }[]
  forwards: Forward[]
  checks: CheckResult[]
  log: { at: string; text: string; bad?: boolean }[]
  branch?: string
  commit?: string
  repo?: string
}
export type ChangeKind = 'size' | 'script' | 'packages' | 'os-upgrade'
export interface Change { kind: ChangeKind; vcpus?: number; memoryMiB?: number; script?: string; release?: string; restart: boolean }
export interface Difference { kind: 'system' | 'kernel' | 'package' | 'service' | 'failed' | 'port'; name: string; before?: string; after?: string; bad?: boolean }
export interface Outcome { finished: string; by?: string; snapshot?: string; output?: string; before: CheckResult[] | null; after: CheckResult[] | null; diff: Difference[] | null; more?: number; compared: boolean; problems: string[] | null }
export type TrialState = 'running' | 'passed' | 'failed' | 'applying' | 'applied' | 'reverted'
export interface Trial {
  id: string
  machine: string
  machineName: string
  environment?: string
  change: Change
  checks: Check[]
  hours: number
  linked: boolean
  owner: string
  created: string
  state: TrialState
  message?: string
  copy?: string
  tried?: Outcome
  real?: Outcome
}
export interface EnvsReply { environments: Environment[]; copies: EnvCopy[]; trials: Trial[]; secrets: Record<string, boolean> }
export interface CopyRequest { name: string; hours: number; linked: boolean; internet: boolean; forwards: ForwardRequest[] }
export type TrialRequest = Pick<Trial, 'machine' | 'change' | 'checks' | 'hours' | 'linked'> & { environment: string }

const copyPath = (id: string, rest = '') => `/api/v1/env-copies/${enc(id)}${rest}`
const trialPath = (id: string, rest = '') => `/api/v1/env-trials/${enc(id)}${rest}`

export const envs = {
  async all(): Promise<EnvsReply> {
    const r = await api.get<Partial<EnvsReply>>('/api/v1/envs')
    return {
      environments: list(r.environments).map((e) => ({ ...e, members: list(e.members) })),
      copies: list(r.copies).map((c) => ({ ...c, machines: list(c.machines).map((m) => ({ ...m, nics: list(m.nics) })), networks: list(c.networks), forwards: list(c.forwards), checks: list(c.checks), log: list(c.log) })),
      trials: list(r.trials),
      secrets: r.secrets ?? {},
    }
  },
  save: (e: Environment) => (e.id ? api.put<Environment>(`/api/v1/envs/${enc(e.id)}`, e) : api.post<Environment>('/api/v1/envs', e)),
  remove: (id: string) => api.delete(`/api/v1/envs/${enc(id)}`),
  secret: (id: string) => api.post<{ secret: string; path: string }>(`/api/v1/envs/${enc(id)}/secret`),
  copy: (id: string, q: CopyRequest) => api.post<{ copy: EnvCopy; job: Job }>(`/api/v1/envs/${enc(id)}/copies`, q),
  removeCopy: (id: string) => api.delete<Job>(copyPath(id)),
  extend: (id: string, hours: number) => api.post<EnvCopy>(copyPath(id, '/extend'), { hours }),
  cancel: (id: string) => api.post(copyPath(id, '/cancel')),
  open: (id: string, f: ForwardRequest) => api.post<EnvCopy>(copyPath(id, '/forwards'), f),
  close: (id: string, port: number) => api.delete<EnvCopy>(copyPath(id, `/forwards/${port}`)),
  try: (q: TrialRequest) => api.post<{ trial: Trial; job: Job }>('/api/v1/env-trials', q),
  apply: (id: string, autoRevert: boolean) => api.post<{ trial: Trial; job: Job }>(trialPath(id, '/apply'), { autoRevert }),
  revert: (id: string) => api.post<Trial>(trialPath(id, '/revert')),
  removeTrial: (id: string) => api.delete(trialPath(id)),
}

/** Limits that are left at 0 in the definition, as the daemon reads them. */
export const maxHours = (e: Environment) => e.limits.maxHours || 168
export const maxCopies = (e: Environment) => e.limits.maxCopies || 3

/** What keeps an environment from being saved: a key the form has words for; '' when nothing does. */
export function envProblem(e: Environment): '' | 'name' | 'machines' | 'repo' | 'hours' | 'machine' {
  if (!e.name.trim()) return 'name'
  if (!e.members.length && !e.project && !e.profile) return 'machines'
  const h = e.hook
  if (h?.enabled) {
    if (!/^[\w.-]+(\/[\w.-]+)+$/.test(h.repo)) return 'repo'
    if (!(h.hours >= 1 && h.hours <= maxHours(e))) return 'hours'
    if (h.script?.trim() && !h.machine) return 'machine'
  }
  return ''
}

/** Checks as one line to type: "80, http 443, service nginx". Scripts are kept apart. */
export function parseChecks(text: string): Check[] | null {
  const out: Check[] = []
  for (const part of text.split(',').map((s) => s.trim()).filter(Boolean)) {
    const [a, b = ''] = part.split(/\s+/)
    const port = Number(b || a)
    if (a === 'agent' && !b) out.push({ kind: 'agent' })
    else if (a === 'service' && /^[A-Za-z0-9][\w@.:-]*$/.test(b)) out.push({ kind: 'service', service: b })
    else if (Number.isInteger(port) && port > 0 && port < 65536 && (a === 'http' || (!b && /^\d+$/.test(a)))) out.push({ kind: a === 'http' ? 'http' : 'port', port })
    else return null
  }
  return out
}
export const checksText = (cs: Check[] | undefined) =>
  list(cs).flatMap((c) => (c.kind === 'agent' ? ['agent'] : c.kind === 'service' ? [`service ${c.service}`] : c.kind === 'http' ? [`http ${c.port}`] : c.kind === 'port' ? [String(c.port)] : [])).join(', ')

/** The address of a way in, as somebody types it. */
export const wayIn = (f: Forward, host: string) => `${f.local ? '127.0.0.1' : host}:${f.hostPort}`
