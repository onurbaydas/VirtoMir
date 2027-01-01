// The demo's containers elsewhere, kept in the page.
import type { AwayPlace, AwayRegistry, ClusterThings, CloudApp, Pod, Workload } from '../away'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const done = { status: 204, body: '', type: 'application/json' }
const no = (error: string, status = 422) => json({ error }, status)
const ago = (h: number) => new Date(Date.now() - h * 3_600_000).toISOString()

const places: AwayPlace[] = [
  { id: 'away-build', name: 'Build server', kind: 'docker', address: 'build.example.com:2376', until: ago(-24 * 400) },
  { id: 'away-shop', name: 'Shop cluster', kind: 'kubernetes', address: 'k8s.example.com:6443' },
]
const clusters: AwayPlace[] = [{ id: 'cloud-eks1', name: 'web-prod', kind: 'kubernetes', address: 'a1b2.gr7.eu-central-1.eks.amazonaws.com', account: 'Company AWS', cloud: 'EKS', region: 'eu-central-1', version: '1.34', state: 'active' }]
let registries: AwayRegistry[] = [{ host: 'docker.io', user: 'example' }, { host: 'ghcr.io', user: 'example' }]
let apps: CloudApp[] = [
  { id: 'cloud-ecs1', account: 'Company AWS', kind: 'ecs', name: 'checkout', region: 'eu-central-1', cluster: 'main', containers: [{ name: 'web', image: 'ghcr.io/example/checkout:4.2' }], state: 'ready', min: 0, max: 0, want: 3, running: 3 },
  { id: 'cloud-ecs2', account: 'Company AWS', kind: 'ecs', name: 'mailer', region: 'eu-central-1', cluster: 'main', containers: [{ name: 'mailer', image: 'ghcr.io/example/mailer:1.9' }], state: 'changing', why: '(service mailer) has started 1 tasks: (task 4f1c).', min: 0, max: 0, want: 2, running: 1 },
]
let n = 0
const podsOf = (w: Workload): Pod[] =>
  Array.from({ length: w.want }, (_, i) => ({ namespace: w.namespace, name: `${w.name}-7979d7f589-${'abcdefghjk'[i % 10]}${i}x4p`, state: 'Running', ok: true, ready: w.containers.length, restarts: 0, node: `node-${(i % 2) + 1}`, address: `10.42.${i % 2}.${20 + i}`, containers: w.containers, created: w.created, system: w.system }))
const wl = (namespace: string, name: string, image: string, want: number, h: number, kind: Workload['kind'] = 'deployments', system = false): Workload => ({ kind, namespace, name, want, ready: want, containers: [{ name, image }], created: ago(h), system })
const world = new Map<string, ClusterThings>()
function of(id: string): ClusterThings {
  let s = world.get(id)
  if (!s) {
    s = {
      workloads: [wl('default', 'web', 'nginx:1.29-alpine', 2, 300), wl('shop', 'api', 'ghcr.io/example/api:2.7', 3, 90), wl('shop', 'database', 'postgres:18', 1, 900, 'statefulsets'), wl('kube-system', 'coredns', 'rancher/mirrored-coredns-coredns:1.12.3', 1, 2000, 'deployments', true)],
      pods: [], hidden: [],
      entries: [{ kind: 'services', namespace: 'default', name: 'web', type: 'LoadBalancer', addresses: ['203.0.113.20'], ports: ['80:31080'] }, { kind: 'services', namespace: 'shop', name: 'api', type: 'ClusterIP', addresses: ['10.43.12.9'], ports: ['8080'] }, { kind: 'ingresses', namespace: 'shop', name: 'shop', type: 'Ingress', addresses: ['shop.example.com'], ports: ['443'] }],
      warnings: [{ namespace: 'shop', about: 'Pod api-7979d7f589-a0x4p', reason: 'Unhealthy', message: 'Readiness probe failed: HTTP probe failed with statuscode: 503', count: 2, at: ago(3) }],
    }
    world.set(id, s)
  }
  return s
}

export const awayNames = () => [...places, ...clusters]

export function awayDemo(method: string, parts: string[], q: URLSearchParams, body: any) {
  const [what, id, ns, kind, name, extra] = parts
  if (!what) return json({ places, registries })
  if (what === 'places') {
    const i = places.findIndex((p) => p.id === (method === 'DELETE' ? id : body.id))
    if (method === 'DELETE') {
      if (i < 0) return no('there is no such place', 404)
      places.splice(i, 1)
      return done
    }
    if (body.kind === 'kubernetes' ? !body.kubeconfig && i < 0 : !/^[\w.-]+(:\d+)?$/.test(body.address.replace(/^tcp:\/\//, ''))) return no(body.kind === 'kubernetes' ? "paste the cluster's kubeconfig" : 'an address looks like docker.example.com:2376')
    if (body.kind !== 'kubernetes' && i < 0 && !(body.cert && body.key)) return no('paste the client certificate and its key too: an engine that lets everybody in who reaches it gives away its host')
    const address = body.kind === 'kubernetes' ? (places[i]?.address ?? (/server:\s*https:\/\/(\S+)/.exec(body.kubeconfig)?.[1] ?? 'cluster.example.com:6443')) : body.address
    const p: AwayPlace = { id: i < 0 ? `away-${++n}` : body.id, name: body.name || address.split(':')[0], kind: body.kind, address }
    if (i < 0) places.push(p)
    else places[i] = { ...places[i], ...p }
    return json(p)
  }
  if (what === 'registries') {
    if (method === 'DELETE') registries = registries.filter((r) => r.host !== id)
    else registries = [...registries.filter((r) => r.host !== body.host), { host: body.host, user: body.user }]
    return done
  }
  if (what === 'services') {
    if (method === 'GET') return json({ services: apps, errors: {}, accounts: [] })
    if (method === 'POST') return no('choose a Google Cloud account')
    const a = apps.find((x) => x.id === id)
    if (!a) return no('there is no such service', 404)
    if (method === 'DELETE') apps = apps.filter((x) => x !== a)
    else {
      if (body.want !== undefined) a.want = a.running = body.want
      if (body.image) a.containers = a.containers.map((c) => (c.name === body.container ? { ...c, image: body.image } : c))
      a.state = 'ready'
      a.why = undefined
    }
    return done
  }
  if (what !== 'clusters') return null
  if (!id) return json({ clusters, errors: {} })
  const c = awayNames().find((x) => x.id === id && x.kind === 'kubernetes')
  if (!c) return no('there is no such cluster', 404)
  const s = of(id)
  if (!ns) {
    const node = (i: number) => ({ name: `node-${i}`, ready: true, version: '1.34.1', cpus: '4', memory: '16384000Ki', system: 'Debian GNU/Linux 13 (trixie)' })
    return json({ name: c.name, address: c.address, version: '1.34.1', nodes: [node(1), node(2)], namespaces: ['default', 'kube-system', 'shop'], hidden: [] })
  }
  if (ns === 'things') {
    const only = <T extends { namespace: string }>(l: T[]) => l.filter((x) => !q.get('namespace') || x.namespace === q.get('namespace'))
    return json({ workloads: only(s.workloads), pods: only(s.workloads.flatMap(podsOf)), entries: only(s.entries), warnings: only(s.warnings), hidden: [] })
  }
  if (ns === 'deploy') {
    if (s.workloads.some((w) => w.namespace === body.namespace && w.name === body.name)) return no(`${body.namespace} already has ${body.name}`, 409)
    s.workloads.push(wl(body.namespace, body.name, body.image, body.replicas, 0))
    if (body.port) s.entries.push({ kind: 'services', namespace: body.namespace, name: body.name, type: { '': 'ClusterIP', node: 'NodePort', public: 'LoadBalancer' }[body.reach as string] ?? 'ClusterIP', addresses: [`10.43.7.${++n}`], ports: [String(body.port)] })
    return done
  }
  if (ns === 'apply') {
    const objects = String(body.yaml).split(/^---$/m).filter((x) => x.trim()).map((x) => ({ object: `${/^kind:\s*(\S+)/m.exec(x)?.[1] ?? '?'} ${/name:\s*([\w.-]+)/.exec(x)?.[1] ?? '?'}` }))
    return objects.some((x) => x.object.includes('?')) ? no('every object needs apiVersion, kind and metadata.name') : json({ objects })
  }
  if (extra === 'logs') return { status: 200, type: 'text/plain; charset=utf-8', body: `[notice] 1#1: ${q.get('container')} started\n[notice] 1#1: ready for connections\n` }
  const w = s.workloads.find((x) => x.kind === kind && x.namespace === ns && x.name === name)
  if (method === 'DELETE') {
    s.workloads = s.workloads.filter((x) => x !== w)
    s.entries = s.entries.filter((x) => !(x.kind === kind && x.namespace === ns && x.name === name))
    return done
  }
  if (!w) return no('not found', 404)
  if (body.replicas !== undefined) w.want = w.ready = body.replicas
  if (body.image) w.containers = w.containers.map((x) => (x.name === body.container ? { ...x, image: body.image } : x))
  if (body.restart) w.created = ago(0)
  return done
}
