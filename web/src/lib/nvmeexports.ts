// Volumes of a host offered to other computers as NVMe disks. Mirrors internal/api/nvmeexport.go.
import { api } from './api'
import { list } from './reply'

export interface ExportGuest { nqn: string; name?: string; member?: string }
export interface Export {
  id: string
  name: string
  nqn: string
  pool: string
  volume: string
  sizeBytes: number
  address: string
  port: number
  live: boolean
  guests: ExportGuest[]
}
export interface ExportWish { name: string; pool: string; sizeGiB: number; address: string; members: string[]; others: ExportGuest[] }
export interface HostAddress { address: string; interface: string }
export interface ExportAccess extends ExportGuest { secret: string; command: string }

const path = '/api/v1/storage/nvme/exports'
const one = (id: string) => `${path}/${encodeURIComponent(id)}`
const tidy = (e: Export): Export => ({ ...e, guests: list(e.guests) })
export const exportsApi = {
  all: async () => {
    const r = await api.get<{ exports?: Export[] | null; addresses?: HostAddress[] | null }>(path)
    return { exports: list(r.exports).map(tidy), addresses: list(r.addresses) }
  },
  create: async (w: ExportWish) => {
    const r = await api.post<{ export: Export; results?: { host: string; ok: boolean; error?: string }[] | null }>(path, w)
    return { made: tidy(r.export), failed: list(r.results).filter((x) => !x.ok) }
  },
  remove: (id: string, volume: boolean) => api.delete<void>(`${one(id)}${volume ? '?volume=true' : ''}`),
  access: async (id: string) => list((await api.get<{ access?: ExportAccess[] | null }>(`${one(id)}/access`)).access),
}

/** A name nobody has used yet. */
export function freeName(taken: string[]): string {
  for (let n = 1; ; n++) if (!taken.includes(`disk-${n}`)) return `disk-${n}`
}

/** The NVMe names in what somebody pasted: one a line, with or without a name before it. */
export function parseOthers(text: string): { others: ExportGuest[]; wrong: string[] } {
  const others: ExportGuest[] = []
  const wrong: string[] = []
  for (const line of text.split(/[\n,]/).map((l) => l.trim()).filter(Boolean)) {
    const nqn = line.split(/\s+/).find((w) => w.startsWith('nqn.'))
    if (nqn && /^nqn\.\d{4}-\d{2}\.[\w.-]+(:[\w.:-]+)?$/.test(nqn)) others.push({ nqn, name: line.replace(nqn, '').trim() || undefined })
    else wrong.push(line)
  }
  return { others, wrong }
}
