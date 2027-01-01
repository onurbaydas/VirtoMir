// A second person's approval, and rights that end. Mirrors internal/api/approvals.go.
import { api, ApiError } from './api'
import type { PermObject, Relation } from './permissions'
import { list } from './reply'

export type ApprovalState = 'waiting' | 'running' | 'done' | 'failed' | 'refused' | 'withdrawn' | 'expired' | 'unknown'
export interface Approval {
  id: string
  kinds: string[]
  user: string
  token?: string
  remote?: string
  method: string
  path: string
  object?: string
  /** Only in the answer for one request; secrets are blanked out. */
  body?: string
  fingerprint: string
  created: string
  expires: string
  note?: string
  state: ApprovalState
  by?: string
  decided?: string
  answer?: string
  status?: number
  error?: string
  job?: string
  /** It ran without a second person. */
  glass?: boolean
  /** Who took note of that. */
  seen?: string
  mine: boolean
  /** Why you may not decide it. */
  why?: string
}
export interface ApprovalKind {
  id: string
  title: string
  hint: string
  always?: boolean
}
export interface ApprovalPolicy {
  enabled: boolean
  kinds: string[]
  hours: number
  approvers?: string[] | null
  all: ApprovalKind[]
  admins: string[]
  why?: string
}
export interface TimedAccess {
  id: string
  subject: { kind: 'user' | 'group'; name: string }
  object: PermObject
  relations: Relation[]
  by?: string
  until: string
}
export interface AccessAsk {
  id: string
  user: string
  object: PermObject
  relations: Relation[]
  minutes: number
  reason: string
  created: string
}

/** Untranslated. */
export const STATE_LABEL: Record<ApprovalState, string> = {
  waiting: 'Waiting', running: 'Running', done: 'Done', failed: 'Failed', refused: 'Refused', withdrawn: 'Withdrawn', expired: 'Expired', unknown: 'Unknown',
}
export const statePill = (s: ApprovalState) => (s === 'done' ? '' : s === 'waiting' || s === 'running' ? 'warn' : s === 'failed' || s === 'unknown' ? 'drop' : 'off')

/** What needs somebody: waiting first, then what ran without approval and nobody has noted. */
export const needsAttention = (a: Approval) => a.state === 'waiting' || (!!a.glass && !a.seen)
export function sorted(l: Approval[]): Approval[] {
  return [...l].sort((a, b) => Number(needsAttention(b)) - Number(needsAttention(a)) || b.created.localeCompare(a.created))
}

/** Whole minutes left, 0 when over. */
export const minutesLeft = (until: string, now = Date.now()) => Math.max(0, Math.ceil((Date.parse(until) - now) / 60e3))

/** The value of a datetime-local field, in local time. */
export function localInput(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`
}

/** Why a limited right cannot be given until then: "" when it can (untranslated). */
export function endProblem(value: string, now = Date.now()): string {
  const at = Date.parse(value)
  if (!Number.isFinite(at)) return 'Choose when it ends.'
  if (at < now + 60e3) return 'The end has to be in the future.'
  if (at > now + 30 * 86400e3) return 'At most 30 days.'
  return ''
}

/** The held request's ID, when an error says that something waits for approval. */
export const heldID = (e: unknown): string => (e instanceof ApiError && e.status === 428 && typeof e.body.approval === 'string' ? e.body.approval : '')

// Reasons the daemon gives that the UI translates: 'sign-in is off, so nobody can be told apart',
// 'there is only one administrator: nobody could approve. Add a second one first',
// 'nobody approves their own request', 'only administrators may do this'.

const enc = encodeURIComponent
const base = '/api/v1/approvals'
type Decision = 'approve' | 'refuse' | 'note' | 'break-glass' | 'acknowledge'
export const approvals = {
  list: async () => {
    const r = await api.get<{ approvals?: Approval[] | null; enabled?: boolean }>(base)
    return { approvals: sorted(list(r.approvals)), enabled: !!r.enabled }
  },
  get: (id: string) => api.get<Approval>(`${base}/${enc(id)}`),
  policy: () => api.get<ApprovalPolicy>(`${base}/policy`),
  savePolicy: (p: Pick<ApprovalPolicy, 'enabled' | 'kinds' | 'hours' | 'approvers'>) => api.put<ApprovalPolicy>(`${base}/policy`, p),
  decide: (a: Approval, what: Decision, reason = '') => api.post<Approval>(`${base}/${enc(a.id)}/${what}`, { fingerprint: a.fingerprint, reason }),
  timed: async () => {
    const r = await api.get<{ timed?: TimedAccess[] | null; asks?: AccessAsk[] | null }>('/api/v1/access/timed')
    return { timed: list(r.timed), asks: list(r.asks) }
  },
  give: (g: Pick<TimedAccess, 'subject' | 'object' | 'relations' | 'until'>) => api.post<TimedAccess>('/api/v1/access/timed', g),
  end: (id: string) => api.delete<void>(`/api/v1/access/timed/${enc(id)}`),
  ask: (a: Pick<AccessAsk, 'object' | 'relations' | 'minutes' | 'reason'>) => api.post<AccessAsk>('/api/v1/access/asks', a),
  answer: (id: string, what: 'give' | 'refuse' | 'withdraw') => api.post<unknown>(`/api/v1/access/asks/${enc(id)}/${what}`, {}),
}
