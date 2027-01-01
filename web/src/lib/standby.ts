// A cloud as the second site. Mirrors internal/standby and internal/api/standby.go.
import { api, type Job } from './api'
import { list } from './reply'

export interface CloudCopy {
  image: string
  text: string
  taken: string
}
export interface Spare {
  id: string
  name: string
  address?: string
  made: string
  monthly?: number
  currency?: string
  in?: boolean
  going?: boolean
}
export interface PlanWish {
  account: string
  hours: number
  keep: number
  ports: string
  size: string
}
export interface StandbyPlan extends PlanWish {
  machine: string
  name: string
  copies: CloudCopy[]
  tried?: string
  problem?: string
  started?: Spare
  busy?: '' | 'copy' | 'start' | 'delete'
  next?: string
}
export interface RuleWish {
  id: string
  name: string
  on: boolean
  account: string
  region: string
  size: string
  image: string
  network: string
  sshKey: string
  metric: 'cpu' | 'memory'
  machines: string[]
  above: number
  below: number
  minutes: number
  max: number
  service: string
  port: number
}
export interface StandbyRule extends RuleWish {
  out: Spare[]
  problem?: string
  now: number
  known: boolean
}
export interface StandbyAccount {
  name: string
  kind: string
  copies: boolean
  platform: string
}
export interface StandbyState {
  plans: StandbyPlan[]
  rules: StandbyRule[]
  accounts: StandbyAccount[]
  services: { id: string; name: string }[]
}

const P = '/api/v1/standby'
const enc = encodeURIComponent
const plan = (uuid: string) => `${P}/plans/${enc(uuid)}`

export const standby = {
  state: async (): Promise<StandbyState> => {
    const s = await api.get<StandbyState>(P)
    return {
      plans: list(s.plans).map((p) => ({ ...p, copies: list(p.copies) })),
      rules: list(s.rules).map((r) => ({ ...r, out: list(r.out), machines: list(r.machines) })),
      accounts: list(s.accounts),
      services: list(s.services),
    }
  },
  savePlan: (uuid: string, p: PlanWish) => api.put<StandbyState>(plan(uuid), p),
  removePlan: (uuid: string) => api.delete<Job>(plan(uuid)),
  copy: (uuid: string) => api.post<Job>(`${plan(uuid)}/copy`),
  start: (uuid: string, image = '') => api.post<Job>(`${plan(uuid)}/start`, { image }),
  end: (uuid: string) => api.post<Job>(`${plan(uuid)}/end`),
  saveRule: (r: RuleWish) => api.put<StandbyRule>(`${P}/rules`, r),
  removeRule: (id: string) => api.delete<Job>(`${P}/rules/${enc(id)}`),
}
