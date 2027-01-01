// Machines from YAML files in Git. Types and calls for /api/v1/gitops; mirrors internal/gitops.

import { api, type Job } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'

export type Action = 'create' | 'change' | 'same' | 'blocked' | 'adopt' | 'gone' | 'left'
export interface Step {
  kind: 'Machine' | 'Network'
  name: string
  host: string
  uuid?: string
  action: Action
  changes: { field: string; from: string; to: string }[]
  notes: string[]
  file?: string
  line?: number
}
export interface Plan { id: string; commit?: string; steps: Step[]; problems: string[] }
export type Mode = 'show' | 'auto'
export interface Source { id: string; name: string; url: string; branch: string; folder: string; user: string; mode: Mode; paused: boolean; provider: 'github' | 'gitlab' }
export interface Run { at: string; by: string; commit: string; ok: boolean; lines: { text: string; bad: boolean }[] }
export interface SourceView extends Source {
  hasToken: boolean
  hasSecret: boolean
  owned: number
  checked?: string
  commit: string
  subject: string
  error: string
  busy: boolean
  plan?: Plan
  runs: Run[]
}

const path = (id: string, rest = '') => `/api/v1/gitops/sources/${encodeURIComponent(id)}${rest}`
const whole = (v: SourceView): SourceView => ({
  ...v,
  runs: list(v.runs).map((r) => ({ ...r, lines: list(r.lines) })),
  plan: v.plan && { ...v.plan, problems: list(v.plan.problems), steps: list(v.plan.steps).map((s) => ({ ...s, changes: list(s.changes), notes: list(s.notes) })) },
})

export const gitops = {
  async sources(): Promise<{ sources: SourceView[]; git: boolean }> {
    const r = await api.get<{ sources?: SourceView[]; git?: boolean }>('/api/v1/gitops/sources')
    return { sources: list(r.sources).map(whole), git: r.git !== false }
  },
  save: ({ id, name, url, branch, folder, user, mode, paused, provider }: Source, token?: string) => {
    const body = { name, url, branch, folder, user, mode, paused, provider, ...(token === undefined ? {} : { token }) }
    return id ? api.put<SourceView>(path(id), body) : api.post<SourceView>('/api/v1/gitops/sources', body)
  },
  remove: (id: string) => api.delete(path(id)),
  check: async (id: string) => whole(await api.post<SourceView>(path(id, '/check'))),
  apply: (id: string, plan: string, confirm: string[] = []) => api.post<Job>(path(id, '/apply'), { plan, confirm }),
  secret: (id: string) => api.post<{ secret: string; path: string }>(path(id, '/secret')),
  export: () => api.getText('/api/v1/gitops/export', 'application/yaml'),
}

/** What can be applied without agreeing to a machine by name. */
export const todo = (p?: Plan) => (p?.steps ?? []).filter((s) => s.action === 'create' || s.action === 'change')
export const needsYou = (p?: Plan) => (p?.steps ?? []).filter((s) => ['adopt', 'gone', 'left', 'blocked'].includes(s.action))
export const keyOf = (s: Step) => `${s.kind} ${s.name}`

/** What is still missing in the form, '' when it can be saved. */
export function sourceProblem(s: Pick<Source, 'url' | 'folder'>, token: string): string {
  const url = s.url.trim()
  if (!url) return t('Enter the address of the repository')
  if (!/^https?:\/\/[^\s/?#@\\]+(\/[^\s?#\\]*)?$/i.test(url)) return t('The address must look like https://github.com/you/machines.git')
  if (token.trim() && !/^https:/i.test(url)) return t('A token is only sent over https')
  if (s.folder.trim().split('/').includes('..')) return t('The folder must be inside the repository')
  return ''
}
