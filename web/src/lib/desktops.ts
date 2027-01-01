// Pools of desktops. Mirrors internal/desktops and internal/api/desktops.go.
import { api, type Job } from './api'
import type { PermObject } from './permissions'
import { list } from './reply'

export type PoolKind = 'personal' | 'fresh'
export interface PoolWish {
  id: string
  name: string
  kind: PoolKind
  template: string
  max: number
  ready: number
  vcpus: number
  memoryMiB: number
  idleMinutes: number
}
export interface PoolDesktop {
  uuid: string
  name: string
  user?: string
  since?: string
  seen?: string
  gone?: boolean
}
export interface DesktopPool extends PoolWish {
  templateName: string
  desktops: PoolDesktop[]
  problem?: string
  object: PermObject
}
export interface MyDesktop {
  pool: string
  name: string
  kind: PoolKind
  hostId?: string
  host?: string
  uuid?: string
  running: boolean
  addresses: string[]
  idleMinutes: number
  full?: boolean
}

const P = '/api/v1/desktops'
const enc = encodeURIComponent
/** The same path on the member that has the pool. */
const on = (d: MyDesktop, path: string) => (d.hostId ? path.replace('/api/v1/', `/api/v1/hosts/${d.hostId}/`) : path)
const own = (d: MyDesktop) => on(d, `${P}/mine/${enc(d.pool)}`)

export const desktops = {
  pools: async () => list((await api.get<{ pools: DesktopPool[] }>(`${P}/pools`)).pools).map((p) => ({ ...p, desktops: list(p.desktops) })),
  add: (p: PoolWish) => api.post<PoolWish>(`${P}/pools`, p),
  change: (p: PoolWish) => api.put<PoolWish>(`${P}/pools/${enc(p.id)}`, p),
  remove: (id: string) => api.delete<Job>(`${P}/pools/${enc(id)}`),
  take: (uuid: string) => api.delete<void>(`${P}/machines/${enc(uuid)}`),
  mine: async () => list((await api.get<{ desktops: MyDesktop[] }>(`${P}/mine`)).desktops).map((d) => ({ ...d, addresses: list(d.addresses) })),
  claim: (d: MyDesktop) => api.post<{ uuid: string; name: string }>(own(d)),
  restart: (d: MyDesktop) => api.post<void>(`${own(d)}/restart`),
  giveBack: (d: MyDesktop) => api.delete<void>(own(d)),
}

/** A short name for a pool's machines, from what the admin calls the pool. */
export function shortName(name: string): string {
  return name
    .toLowerCase()
    .replace(/ı/g, 'i')
    .normalize('NFD')
    .replace(/[\u0300-\u036f]/g, '')
    .replace(/[^a-z0-9]+/g, '-')
    .slice(0, 30)
    .replace(/^-+|-+$/g, '')
}

/** What a remote desktop program opens. */
export function rdpFile(address: string): string {
  const host = address.includes(':') ? `[${address}]` : address
  return ['full address:s:' + host, 'prompt for credentials:i:1', 'screen mode id:i:2', 'dynamic resolution:i:1', 'redirectclipboard:i:1', ''].join('\r\n')
}
