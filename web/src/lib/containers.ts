// Application containers on Docker, Podman and containerd (ADR-0083). Types and calls for
// /api/v1/containers and /api/v1/engines; mirrors internal/engines and internal/api/containers.go.

import { api, type Job } from './api'
import { awayHref, isAway } from './away'
import { list } from './reply'

const enc = encodeURIComponent

export type EngineID = 'docker' | 'podman' | 'containerd'
export const ENGINE_NAMES: Record<EngineID, string> = { docker: 'Docker', podman: 'Podman', containerd: 'containerd' }

export interface Engine {
  id: EngineID
  name: string
  state: 'running' | 'stopped' | 'missing'
  version?: string
  readOnly?: boolean
  message?: string
}

export interface Port {
  hostIp?: string
  hostPort?: number
  containerPort: number
  protocol: string
}

export interface Mount {
  type: string
  source: string
  target: string
  readOnly?: boolean
}

export interface Container {
  engine: EngineID
  id: string
  name: string
  image: string
  state: 'created' | 'running' | 'paused' | 'restarting' | 'exited' | 'dead' | 'unknown'
  health?: string
  exitCode?: number
  created?: string
  ports: Port[]
  stack?: string
  service?: string
  managedBy?: 'kubernetes' | 'ceph' | 'systemd'
}

export interface ContainerSettings {
  restart: string
  memoryMiB: number
  cpus: number
}

export interface ContainerDetail extends Container, ContainerSettings {
  started?: string
  finished?: string
  command: string[]
  /** What the entry point is given; empty for containerd, which does not tell. */
  arguments: string[]
  env: string[]
  labels: Record<string, string>
  mounts: Mount[]
  networks: { name: string; address?: string }[]
  hostname?: string
  user?: string
  privileged?: boolean
  hostNetwork?: boolean
}

export interface ContainerSpec extends ContainerSettings {
  name: string
  image: string
  command: string[]
  env: string[]
  ports: Port[]
  mounts: Mount[]
  network: string
}

export interface ContainerStats {
  engine: EngineID
  id: string
  cpuPercent: number | null
  memoryBytes: number
  memoryLimit?: number
  rxBytes: number
  txBytes: number
  pids: number
}

export interface ContainerImage {
  engine: EngineID
  id: string
  tags: string[]
  sizeBytes: number
  created?: string
  usedBy: string[]
}

export interface ContainerVolume {
  engine: EngineID
  name: string
  driver: string
  path: string
  usedBy: string[]
}

export interface ContainerNetwork {
  engine: EngineID
  id: string
  name: string
  driver: string
  subnet?: string
  gateway?: string
  internal?: boolean
  builtIn?: boolean
}

export type ContainerAction = 'start' | 'stop' | 'restart' | 'pause' | 'unpause' | 'kill'

type Errors = { errors: Record<string, string> }
const at = (c: { engine: string; id: string }) => `/api/v1/containers/${enc(c.engine)}/${enc(c.id)}`
const eng = (e: string) => `/api/v1/engines/${enc(e)}`

async function collected<T>(path: string, key: string): Promise<{ items: T[] } & Errors> {
  const r = await api.get<Record<string, unknown>>(path)
  return { items: list(r[key] as T[]), errors: (r.errors as Record<string, string>) ?? {} }
}

/** The containers of this host, or with server those of another one (ADR-0087). */
export const containersOf = (server = '') => {
  const on = (p: string) => (server ? `${p}${p.includes('?') ? '&' : '?'}server=${enc(server)}` : p)
  return {
    engines: async () => list((await api.get<{ engines: Engine[] }>(on('/api/v1/engines'))).engines),
    startEngine: async (e: string) => list((await api.post<{ engines: Engine[] }>(on(`${eng(e)}/start`))).engines),
    prune: (e: string, what: string) => api.post<{ freedBytes: number }>(on(`${eng(e)}/prune/${enc(what)}`)),
    list: () => collected<Container>(on('/api/v1/containers'), 'containers'),
    stats: () => collected<ContainerStats>(on('/api/v1/containers/stats'), 'stats'),
    images: () => collected<ContainerImage>(on('/api/v1/engines/images'), 'images'),
    volumes: () => collected<ContainerVolume>(on('/api/v1/engines/volumes'), 'volumes'),
    networks: () => collected<ContainerNetwork>(on('/api/v1/engines/networks'), 'networks'),
    get: (c: { engine: string; id: string }) => api.get<ContainerDetail>(on(at(c))),
    create: (e: string, spec: ContainerSpec) => api.post<Job>(on(`/api/v1/containers/${enc(e)}`), spec),
    action: (c: { engine: string; id: string }, a: ContainerAction) => api.post<void>(on(`${at(c)}/actions/${a}`)),
    settings: (c: { engine: string; id: string }, s: ContainerSettings) => api.put<void>(on(`${at(c)}/settings`), s),
    remove: (c: { engine: string; id: string }, force: boolean) => api.delete<void>(on(`${at(c)}?force=${force}`)),
    logs: (c: { engine: string; id: string }, tail: number, timestamps: boolean) => api.getText(on(`${at(c)}/logs?tail=${tail}&timestamps=${timestamps}`)),
    shellPath: (c: { engine: string; id: string }) => on(`${at(c)}/shell`),
    pull: (e: string, image: string) => api.post<Job>(on(`${eng(e)}/images`), { image }),
    removeImage: (i: ContainerImage) => api.delete<void>(on(`${eng(i.engine)}/images/${enc(i.id)}`)),
    createVolume: (e: string, name: string) => api.post<void>(on(`${eng(e)}/volumes`), { name }),
    removeVolume: (v: ContainerVolume) => api.delete<void>(on(`${eng(v.engine)}/volumes/${enc(v.name)}`)),
    createNetwork: (e: string, n: { name: string; subnet: string; internal: boolean }) => api.post<void>(on(`${eng(e)}/networks`), n),
    removeNetwork: (n: ContainerNetwork) => api.delete<void>(on(`${eng(n.engine)}/networks/${enc(n.name)}`)),
  }
}
export const containers = containersOf()

export const containersHref = (server = '', tab = '') =>
  isAway(server) ? awayHref(server, tab) : server ? `/servers/${enc(server)}#containers${tab ? '/' + tab : ''}` : `/containers${tab ? '#' + tab : ''}`
export const containerHref = (c: { engine: string; id: string }, tab = '', server = '') =>
  isAway(server) ? awayHref(server, `${enc(c.engine)}/${enc(c.id)}${tab ? '/' + tab : ''}`) : server ? `/servers/${enc(server)}#containers/${enc(c.engine)}/${enc(c.id)}${tab ? '/' + tab : ''}` : `/containers/${enc(c.engine)}/${enc(c.id)}${tab ? '#' + tab : ''}`
export const keyOf = (c: { engine: string; id: string }) => `${c.engine}/${c.id}`

/** Containers another system owns are not changed from here (the daemon refuses it too). */
export const changeable = (c: Container) => c.managedBy !== 'kubernetes' && c.managedBy !== 'ceph'

/** What can be done to a container in its state, the likeliest first. */
export function actionsFor(state: Container['state']): ContainerAction[] {
  switch (state) {
    case 'running':
      return ['stop', 'restart', 'pause', 'kill']
    case 'restarting':
      return ['stop', 'kill']
    case 'paused':
      return ['unpause', 'stop']
    default:
      return ['start']
  }
}

/** Compose projects first (by name), then the containers that stand alone. */
export function stacks(cs: Container[]): { stack: string; engine: EngineID; items: Container[] }[] {
  const groups = new Map<string, { stack: string; engine: EngineID; items: Container[] }>()
  for (const c of [...cs].sort((a, b) => a.name.localeCompare(b.name))) {
    const k = c.stack ? `${c.engine}/${c.stack}` : ''
    const g = groups.get(k) ?? { stack: c.stack ?? '', engine: c.engine, items: [] }
    g.items.push(c)
    groups.set(k, g)
  }
  return [...groups.values()].sort((a, b) => Number(!a.stack) - Number(!b.stack) || a.stack.localeCompare(b.stack))
}

export const portText = (p: Port) =>
  (p.hostPort ? `${p.hostIp ? `${p.hostIp}:` : ''}${p.hostPort} → ` : '') + p.containerPort + (p.protocol === 'tcp' ? '' : `/${p.protocol}`)

/** Splits a command line like a shell does, quotes included; null while a quote is open. */
export function splitCommand(s: string): string[] | null {
  const out: string[] = []
  let word = ''
  let quote = ''
  let begun = false
  for (let i = 0; i < s.length; i++) {
    const c = s[i]
    if (quote) {
      if (c === quote) quote = ''
      else if (c === '\\' && quote === '"' && /["\\]/.test(s[i + 1] ?? '')) word += s[++i]
      else word += c
    } else if (c === '"' || c === "'") {
      quote = c
      begun = true
    } else if (c === '\\' && i + 1 < s.length) {
      word += s[++i]
      begun = true
    } else if (/\s/.test(c)) {
      if (begun || word) out.push(word)
      word = ''
      begun = false
    } else word += c
  }
  if (quote) return null
  if (begun || word) out.push(word)
  return out
}

/** The other way round: words that need quotes get them. */
export const joinCommand = (words: string[]) => words.map((w) => (/^[\w@%+=:,./-]+$/.test(w) ? w : `'${w.replace(/'/g, `'\\''`)}'`)).join(' ')

/** A free name made from the image: nginx:1.29 → nginx, then nginx-2. */
export function nameFor(image: string, taken: string[]): string {
  const base = (image.split('/').pop() ?? '').split(/[:@]/)[0].replace(/[^a-zA-Z0-9_.-]/g, '').replace(/^[^a-zA-Z0-9]+/, '')
  if (!base) return ''
  let name = base
  for (let i = 2; taken.includes(name); i++) name = `${base}-${i}`
  return name
}

const NAME = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/

/** Why the new container cannot be made yet ('' when it can). The daemon checks it all again. */
export function specProblem(s: ContainerSpec, taken: string[], host: { memoryMiB: number; cpus: number }): '' | 'image' | 'name' | 'taken' | 'memory' | 'cpus' | 'env' | 'ports' | 'ports-twice' | 'mounts' {
  if (!/^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$/.test(s.image.trim())) return 'image'
  if (!NAME.test(s.name)) return 'name'
  if (taken.includes(s.name)) return 'taken'
  if (s.memoryMiB < 0 || (s.memoryMiB > 0 && s.memoryMiB < 6) || (host.memoryMiB > 0 && s.memoryMiB > host.memoryMiB)) return 'memory'
  if (s.cpus < 0 || (host.cpus > 0 && s.cpus > host.cpus)) return 'cpus'
  if (s.env.some((e) => !/^[A-Za-z_][A-Za-z0-9_.-]*=/.test(e))) return 'env'
  const port = (n?: number) => Number.isInteger(n) && n! >= 1 && n! <= 65535
  if (s.ports.some((p) => !port(p.hostPort) || !port(p.containerPort))) return 'ports'
  if (new Set(s.ports.map((p) => `${p.hostIp ?? ''}:${p.hostPort}/${p.protocol}`)).size !== s.ports.length) return 'ports-twice'
  if (s.mounts.some((m) => !/^\/[^,]*[^,/]/.test(m.target) || (m.type === 'bind' ? !m.source.startsWith('/') : !NAME.test(m.source)))) return 'mounts'
  return ''
}
