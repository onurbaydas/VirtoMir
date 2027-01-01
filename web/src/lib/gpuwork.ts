// The model server and the queue of GPU jobs. Mirrors internal/gpuwork and internal/api/gpuwork.go.
import { api, type Job } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'

export interface WorkCard {
  address: string
  name: string
  vendor: string
  memTotalMiB: number
  memUsedMiB: number
  usable: boolean
  why?: string
  machine?: string
  job?: string
  models?: boolean
}
export type Fits = 'card' | 'partly' | 'processor' | 'no'
export interface ServerModel {
  name: string
  bytes: number
  params?: string
  can: string[]
  fits: Fits
  loaded?: boolean
  onCard?: number
}
export interface Suggestion {
  name: string
  for: 'chat' | 'code' | 'pictures' | 'search'
  bytes: number
  fits: Fits
}
export interface ModelWish {
  on: boolean
  cards: string[]
  keepMinutes: number
  yield: boolean
}
export interface ModelState extends ModelWish {
  state: 'off' | 'starting' | 'running' | 'stepped-aside' | 'failed'
  problem?: string
  version?: string
  models: ServerModel[]
  suggestions: Suggestion[]
  hostCards: WorkCard[]
}
export type GPUJobState = 'waiting' | 'fetching' | 'running' | 'done' | 'failed' | 'cancelled'
export interface GPUJobWish {
  name: string
  image: string
  command: string[]
  env: string[]
  gpus: number
  minCardMiB: number
  memoryMiB: number
  cpus: number
  folder: string
  maxMinutes: number
  urgent: boolean
}
export interface GPUJob extends GPUJobWish {
  id: string
  by: string
  created: string
  state: GPUJobState
  cards: string[]
  started?: string
  finished?: string
  exitCode?: number
  message?: string
  cancel?: boolean
}
export interface GPUJobs {
  jobs: GPUJob[]
  cards: WorkCard[]
}

const enc = encodeURIComponent
const P = '/api/v1/models'
const J = '/api/v1/gpu/jobs'

export const gpuwork = {
  models: async (): Promise<ModelState> => {
    const m = await api.get<ModelState>(P)
    return { ...m, cards: list(m.cards), models: list(m.models).map((x) => ({ ...x, can: list(x.can) })), suggestions: list(m.suggestions), hostCards: list(m.hostCards) }
  },
  set: (w: ModelWish) => api.put<Job>(`${P}/settings`, { on: w.on, cards: w.cards, keepMinutes: w.keepMinutes, yield: w.yield }),
  update: () => api.post<Job>(`${P}/update`, {}),
  fetch: (name: string) => api.post<Job>(`${P}/fetch`, { name }),
  remove: (name: string) => api.delete<void>(`${P}/items/${name.split('/').map(enc).join('/')}`),
  ask: async (model: string, question: string) => {
    const r = await api.post<{ choices?: { message?: { content?: string; reasoning?: string } }[] }>(`${P}/v1/chat/completions`, { model, messages: [{ role: 'user', content: question }] })
    const m = list(r.choices)[0]?.message
    return m?.content || m?.reasoning || ''
  },
  /** A token that can ask the models and do nothing else. */
  key: async (name: string) => (await api.post<{ secret: string }>('/api/v1/tokens', { name, role: 'viewer', ttlDays: 0, scope: [{ object: { kind: 'models' }, relations: ['can_view', 'can_operate'] }] })).secret,
  jobs: async (): Promise<GPUJobs> => {
    const r = await api.get<GPUJobs>(J)
    return { jobs: list(r.jobs).map((j) => ({ ...j, command: list(j.command), env: list(j.env), cards: list(j.cards) })), cards: list(r.cards) }
  },
  add: (j: GPUJobWish, anywhere: boolean) => api.post<GPUJob & { hostId?: string }>(J + (anywhere ? '?anywhere=true' : ''), j),
  stop: (id: string) => api.delete<void>(`${J}/${enc(id)}`),
  logs: (id: string) => api.getText(`${J}/${enc(id)}/logs?tail=2000`),
}

/** A command as it is typed: words, with quotes around those that have spaces. */
export function words(line: string): string[] {
  const out: string[] = []
  for (const m of line.matchAll(/"((?:[^"\\]|\\.)*)"|'([^']*)'|(\S+)/g)) out.push(m[1] !== undefined ? m[1].replace(/\\(["\\])/g, '$1') : (m[2] ?? m[3]))
  return out
}

/** The daemon's reasons why a card cannot be used, in the UI's language. */
export function whyNot(c: WorkCard): string {
  const known: Record<string, string> = {
    'a machine has it': t('The machine {name} has it', { name: c.machine ?? '' }),
    'it is set aside for machines': t('It is set aside for machines (passthrough)'),
    'graphics of Intel processors are not used for this': t('Intel graphics are not used for this'),
    'it needs the driver of NVIDIA on this host': t('It needs NVIDIA’s own driver on this host'),
    'the driver does not answer (nvidia-smi)': t('Its driver does not answer'),
    'it needs the amdgpu driver on this host': t('It needs the amdgpu driver on this host'),
    'it is split into parts (MIG)': t('It is split into parts (MIG)'),
  }
  return known[c.why ?? ''] ?? c.why ?? ''
}

export const gb = (bytes: number) => `${(bytes / 1e9).toFixed(bytes < 1e10 ? 1 : 0)} GB`
