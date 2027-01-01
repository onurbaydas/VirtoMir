// Containers that do not run on servers VirtoMir signs in to. Mirrors internal/away and
// internal/api/away.go. A host's engine itself is used through containersOf(<its id>).
import { api } from './api'
import { list } from './reply'

const enc = encodeURIComponent

export interface AwayPlace {
  id: string
  name: string
  kind: 'docker' | 'podman' | 'kubernetes'
  address: string
  account?: string
  cloud?: string
  region?: string
  version?: string
  state?: string
  until?: string
}
export interface PlaceWish {
  id: string
  name: string
  kind: 'docker' | 'kubernetes'
  address: string
  ca: string
  cert: string
  key: string
  kubeconfig: string
}
export interface AwayRegistry {
  host: string
  user: string
}
export interface ContainerOf {
  name: string
  image: string
}
export interface ClusterNode {
  name: string
  ready: boolean
  version: string
  cpus: string
  memory: string
  system: string
  closed?: boolean
}
export interface ClusterOverview {
  name: string
  address: string
  version: string
  nodes: ClusterNode[]
  namespaces: string[]
  hidden: string[]
}
export type WorkloadKind = 'deployments' | 'statefulsets' | 'daemonsets'
export interface Workload {
  kind: WorkloadKind
  namespace: string
  name: string
  want: number
  ready: number
  containers: ContainerOf[]
  created: string
  system?: boolean
}
export interface Pod {
  namespace: string
  name: string
  state: string
  ok: boolean
  ready: number
  restarts: number
  node: string
  address: string
  containers: ContainerOf[]
  created: string
  system?: boolean
  why?: string
}
export interface Entry {
  kind: 'services' | 'ingresses'
  namespace: string
  name: string
  type: string
  addresses: string[]
  ports: string[]
  system?: boolean
}
export interface ClusterEvent {
  namespace: string
  about: string
  reason: string
  message: string
  count: number
  at: string
}
export interface ClusterThings {
  workloads: Workload[]
  pods: Pod[]
  entries: Entry[]
  warnings: ClusterEvent[]
  hidden: string[]
}
export interface DeployWish {
  namespace: string
  name: string
  image: string
  replicas: number
  port: number
  env: string[]
  reach: '' | 'node' | 'public'
}
export interface CloudApp {
  id: string
  account: string
  kind: 'run' | 'ecs'
  name: string
  region: string
  cluster?: string
  containers: ContainerOf[]
  url?: string
  state: 'ready' | 'changing' | 'failed'
  why?: string
  min: number
  max: number
  want: number
  running: number
  daemon?: boolean
}
export interface NewApp {
  account: string
  region: string
  name: string
  image: string
  port: number
  env: string[]
  max: number
  public: boolean
}
type Errors = Record<string, string>
type Ref = { namespace: string; kind: string; name: string }

const at = (id: string, o?: Ref) => `/api/v1/away/clusters/${enc(id)}${o ? `/${enc(o.namespace)}/${enc(o.kind)}/${enc(o.name)}` : ''}`

export const away = {
  state: async () => {
    const r = await api.get<{ places: AwayPlace[]; registries: AwayRegistry[] }>('/api/v1/away')
    return { places: list(r.places), registries: list(r.registries) }
  },
  save: (p: PlaceWish) => api.put<AwayPlace>('/api/v1/away/places', p),
  remove: (id: string) => api.delete<void>(`/api/v1/away/places/${enc(id)}`),
  saveRegistry: (r: AwayRegistry & { secret: string }) => api.put<void>('/api/v1/away/registries', r),
  removeRegistry: (host: string) => api.delete<void>(`/api/v1/away/registries/${enc(host)}`),
  clusters: async (fresh = false) => {
    const r = await api.get<{ clusters: AwayPlace[]; errors: Errors }>(`/api/v1/away/clusters${fresh ? '?fresh=true' : ''}`)
    return { clusters: list(r.clusters), errors: r.errors ?? {} }
  },
  overview: async (id: string) => {
    const o = await api.get<ClusterOverview>(at(id))
    return { ...o, nodes: list(o.nodes), namespaces: list(o.namespaces), hidden: list(o.hidden) }
  },
  things: async (id: string, namespace: string) => {
    const r = await api.get<ClusterThings>(`${at(id)}/things${namespace ? `?namespace=${enc(namespace)}` : ''}`)
    return { workloads: list(r.workloads), pods: list(r.pods), entries: list(r.entries), warnings: list(r.warnings), hidden: list(r.hidden) }
  },
  deploy: (id: string, d: DeployWish) => api.post<void>(`${at(id)}/deploy`, d),
  apply: async (id: string, yaml: string, namespace: string, only: boolean) => list((await api.post<{ objects: { object: string; error?: string }[] }>(`${at(id)}/apply`, { yaml, namespace, try: only })).objects),
  change: (id: string, o: Ref, c: { replicas?: number; restart?: boolean; image?: string; container?: string }) => api.put<void>(at(id, o), c),
  removeObject: (id: string, o: Ref) => api.delete<void>(at(id, o)),
  logs: (id: string, p: Pod, container: string) => api.getText(`${at(id, { namespace: p.namespace, kind: 'pods', name: p.name })}/logs?tail=500&container=${enc(container)}`),
  shellPath: (id: string, p: Pod, container: string) => `${at(id, { namespace: p.namespace, kind: 'pods', name: p.name })}/shell?container=${enc(container)}`,
  apps: async (fresh = false) => {
    const r = await api.get<{ services: CloudApp[]; errors: Errors; accounts: string[] }>(`/api/v1/away/services${fresh ? '?fresh=true' : ''}`)
    return { services: list(r.services), errors: r.errors ?? {}, accounts: list(r.accounts) }
  },
  createApp: (n: NewApp) => api.post<void>('/api/v1/away/services', n),
  changeApp: (id: string, c: { min?: number; max?: number; want?: number; image?: string; container?: string; again?: boolean }) => api.put<void>(`/api/v1/away/services/${enc(id)}`, c),
  removeApp: (id: string) => api.delete<void>(`/api/v1/away/services/${enc(id)}`),
}

export const isAway = (server: string) => server.startsWith('away-')
export const awayHref = (id: string, tab = '') => `/away/${enc(id)}${tab ? '#' + tab : ''}`
/** "app:1.2" → "app": what a deployment is called until somebody says otherwise. */
export const nameFrom = (image: string) =>
  (image.trim().split('@')[0].split('/').pop() ?? '').split(':')[0].toLowerCase().replace(/[^a-z0-9-]+/g, '-').replace(/^[^a-z]+|-+$/g, '').slice(0, 40)
/** Lines NAME=value of a text box. */
export const envLines = (s: string) => s.split('\n').map((l) => l.trim()).filter(Boolean)
