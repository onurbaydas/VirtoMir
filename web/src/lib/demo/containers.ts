// The demo's Docker and Podman: a small shop, a monitoring stack and a few loners on the first
// host; the other hosts have no engine yet, so installing one can be tried there.

import type { Container, ContainerDetail, ContainerImage, ContainerNetwork, ContainerSpec, ContainerStats, ContainerVolume, Engine, EngineID } from '../containers'

const MiB = 1024 * 1024
const DAY = 86400e3
const iso = (ago: number) => new Date(Date.now() - ago).toISOString()
const hex = (n = 64) => Array.from({ length: n }, () => Math.floor(Math.random() * 16).toString(16)).join('')

interface DemoContainer extends ContainerDetail {
  /** What it uses while running. */
  cpu: number
  mem: number
  log: string[]
}

export interface DemoEngines {
  engines: Engine[]
  containers: DemoContainer[]
  images: Omit<ContainerImage, 'usedBy'>[]
  volumes: Omit<ContainerVolume, 'usedBy'>[]
  networks: ContainerNetwork[]
}

function box(engine: EngineID, name: string, image: string, more: Partial<DemoContainer> = {}): DemoContainer {
  const command = more.command ?? ['/docker-entrypoint.sh', name]
  return {
    engine, id: hex(), name, image, state: 'running', created: iso(12 * DAY), started: iso(3 * DAY), ports: [], command, arguments: command.slice(1),
    env: ['PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'], labels: {}, mounts: [], networks: [{ name: engine === 'podman' ? 'podman' : 'bridge', address: '172.17.0.2' }],
    restart: 'unless-stopped', memoryMiB: 0, cpus: 0, cpu: 0.4, mem: 60, log: ['started'], ...more,
  }
}

const compose = (stack: string, service: string) => ({ stack, service, labels: { 'com.docker.compose.project': stack, 'com.docker.compose.service': service } })
const image = (engine: EngineID, tag: string, mib: number, days: number) => ({ engine, id: hex(), tags: tag ? [tag] : [], sizeBytes: mib * MiB, created: iso(days * DAY) })
const builtIn = (engine: EngineID): ContainerNetwork[] => [
  { engine, id: hex(), name: engine === 'podman' ? 'podman' : 'bridge', driver: 'bridge', subnet: engine === 'podman' ? '10.88.0.0/16' : '172.17.0.0/16', gateway: engine === 'podman' ? '10.88.0.1' : '172.17.0.1', builtIn: true },
  { engine, id: hex(), name: 'host', driver: 'host', builtIn: true },
  { engine, id: hex(), name: 'none', driver: 'null', builtIn: true },
]
const volume = (engine: EngineID, name: string) => ({ engine, name, driver: 'local', path: `${engine === 'podman' ? '/var/lib/containers/storage' : '/var/lib/docker'}/volumes/${name}/_data` })

const engine = (id: EngineID, state: Engine['state'], version?: string): Engine => ({ id, name: { docker: 'Docker', podman: 'Podman', containerd: 'containerd' }[id], state, version })

function first(): DemoEngines {
  return {
    engines: [engine('docker', 'running', '29.1.3'), engine('podman', 'running', '5.4.2'), { ...engine('containerd', 'running', '2.2.1'), readOnly: true, message: 'nerdctl is not installed: containers are listed, but starting, stopping and creating them needs it.' }],
    containers: [
      box('docker', 'shop-web-1', 'nginx:1.29', {
        ...compose('shop', 'web'), health: 'healthy', ports: [{ hostPort: 8080, containerPort: 80, protocol: 'tcp' }], networks: [{ name: 'shop_default', address: '172.18.0.4' }],
        command: ['/docker-entrypoint.sh', 'nginx', '-g', 'daemon off;'], mounts: [{ type: 'bind', source: '/srv/shop/nginx.conf', target: '/etc/nginx/nginx.conf', readOnly: true }], cpu: 1.2, mem: 14,
        log: ['10.20.0.71 - - "GET / HTTP/1.1" 200 5123', '10.20.0.71 - - "GET /assets/app.css HTTP/1.1" 200 18211', '10.20.0.84 - - "GET /api/cart HTTP/1.1" 200 412', '10.20.0.84 - - "POST /api/checkout HTTP/1.1" 201 96'],
      }),
      box('docker', 'shop-api-1', 'ghcr.io/example/shop-api:2.7', {
        ...compose('shop', 'api'), networks: [{ name: 'shop_default', address: '172.18.0.3' }], env: ['NODE_ENV=production', 'DATABASE_URL=postgres://shop:demo@db/shop'], memoryMiB: 512, cpus: 1, cpu: 17.4, mem: 212,
        command: ['node', 'server.js'], ports: [{ containerPort: 3000, protocol: 'tcp' }], log: ['listening on :3000', 'connected to postgres', 'GET /api/cart 200 4ms', 'POST /api/checkout 201 38ms'],
      }),
      box('docker', 'shop-db-1', 'postgres:17', {
        ...compose('shop', 'db'), health: 'healthy', networks: [{ name: 'shop_default', address: '172.18.0.2' }], env: ['POSTGRES_USER=shop', 'POSTGRES_PASSWORD=demo'], mounts: [{ type: 'volume', source: 'shop_db', target: '/var/lib/postgresql/data' }],
        command: ['docker-entrypoint.sh', 'postgres'], ports: [{ containerPort: 5432, protocol: 'tcp' }], cpu: 3.1, mem: 341, log: ['database system is ready to accept connections', 'checkpoint starting: time', 'checkpoint complete: wrote 44 buffers (0.3%)'],
      }),
      box('docker', 'uptime-kuma', 'louislam/uptime-kuma:2', { health: 'healthy', ports: [{ hostPort: 3001, containerPort: 3001, protocol: 'tcp' }], mounts: [{ type: 'volume', source: 'uptime-kuma', target: '/app/data' }], cpu: 0.8, mem: 118, log: ['Listening on port 3001', '[MONITOR] web-01: 200 - OK | Interval: 60 seconds'] }),
      box('docker', 'nightly-report', 'python:3.14-slim', { state: 'exited', exitCode: 1, started: iso(9 * 3600e3), finished: iso(9 * 3600e3 - 4000), restart: 'no', command: ['python', 'report.py'], log: ['Traceback (most recent call last):', '  File "/app/report.py", line 41, in <module>', "ConnectionError: smtp.lan: Name or service not known"] }),
      box('podman', 'registry', 'registry:3', { ports: [{ hostIp: '127.0.0.1', hostPort: 5000, containerPort: 5000, protocol: 'tcp' }], managedBy: 'systemd', labels: { PODMAN_SYSTEMD_UNIT: 'registry.service' }, networks: [{ name: 'podman', address: '10.88.0.5' }], mounts: [{ type: 'volume', source: 'registry', target: '/var/lib/registry' }], cpu: 0.1, mem: 22, log: ['listening on [::]:5000'] }),
      box('podman', 'ceph-6f1d2c3a-1b2c-4d5e-8f90-a1b2c3d4e5f6-osd-0', 'quay.io/ceph/ceph:v20', { managedBy: 'ceph', labels: { ceph: 'True' }, hostNetwork: true, networks: [], privileged: true, command: ['/usr/bin/ceph-osd', '-n', 'osd.0', '-f'], cpu: 6.3, mem: 1830, log: ['osd.0 1284 tick checking mon for new map'] }),
    ],
    images: [
      image('docker', 'nginx:1.29', 192, 20), image('docker', 'ghcr.io/example/shop-api:2.7', 341, 13), image('docker', 'postgres:17', 438, 31), image('docker', 'louislam/uptime-kuma:2', 482, 25),
      image('docker', 'python:3.14-slim', 124, 40), image('docker', 'nginx:1.27', 188, 210), image('docker', '', 339, 55), image('podman', 'registry:3', 57, 70), image('podman', 'quay.io/ceph/ceph:v20', 1290, 44),
    ],
    volumes: [volume('docker', 'shop_db'), volume('docker', 'uptime-kuma'), volume('docker', 'old-wiki'), volume('podman', 'registry')],
    networks: [...builtIn('docker'), { engine: 'docker', id: hex(), name: 'shop_default', driver: 'bridge', subnet: '172.18.0.0/16', gateway: '172.18.0.1' }, ...builtIn('podman')],
  }
}

const empty = (): DemoEngines => ({ engines: [engine('docker', 'missing'), engine('podman', 'missing'), engine('containerd', 'missing')], containers: [], images: [], volumes: [], networks: [] })

const byHost = new Map<string, DemoEngines>()
export function enginesOf(host: string, isFirst: boolean): DemoEngines {
  let e = byHost.get(host)
  if (!e) byHost.set(host, (e = isFirst ? first() : empty()))
  return e
}

/** A host of which only its Docker is reached. */
export function dockerOnly(id: string): DemoEngines {
  const e = enginesOf(id, true)
  e.engines = e.engines.filter((x) => x.id === 'docker')
  e.containers = e.containers.filter((x) => x.engine === 'docker')
  return e
}

/** What installing the package does. */
export function engineInstalled(e: DemoEngines, id: EngineID) {
  e.engines = e.engines.map((x) => (x.id === id ? engine(id, 'running', id === 'docker' ? '29.1.3' : '5.4.2') : x))
  e.networks.push(...builtIn(id))
}

/** Which container a shell is for (install.ts). */
export function demoContainer(id: string): { name: string; image: string } | undefined {
  for (const e of byHost.values()) {
    const c = e.containers.find((x) => x.id === id && x.state === 'running')
    if (c) return c
  }
}

type Answer = { status: number; json?: unknown; text?: string; job?: { title: string; ms: number; run: () => string } }
const fail = (status: number, error: string): Answer => ({ status, json: { error } })
const NAME = /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/
const shortRef = (r: string) => {
  const s = r.trim().replace(/^docker\.io\//, '').replace(/^library\//, '')
  return /[:@]/.test(s.split('/').pop() ?? '') ? s : `${s}:latest`
}
const row = ({ engine, id, name, image, state, health, exitCode, created, ports, stack, service, managedBy }: DemoContainer): Container => ({ engine, id, name, image, state, health, exitCode, created, ports, stack, service, managedBy })
const wobble = (v: number) => Math.max(0, v * (0.8 + Math.random() * 0.4))

function setState(c: DemoContainer, action: string): Answer {
  const allowed: Record<string, string[]> = { start: ['created', 'exited', 'dead'], stop: ['running', 'paused', 'restarting'], restart: ['running', 'exited', 'paused'], pause: ['running'], unpause: ['paused'], kill: ['running', 'paused', 'restarting'] }
  if (!allowed[action]) return fail(422, `invalid: unknown action "${action}"`)
  if (!allowed[action].includes(c.state)) return fail(409, `refused: container ${c.name} is ${c.state}`)
  if (action === 'pause') c.state = 'paused'
  else if (action === 'stop' || action === 'kill') Object.assign(c, { state: 'exited', health: undefined, exitCode: action === 'kill' ? 137 : 0, finished: iso(0) })
  else Object.assign(c, { state: 'running', exitCode: undefined }, action === 'unpause' ? {} : { started: iso(0), log: [...c.log, 'started'] })
  return { status: 204 }
}

const OWNED: Record<string, string> = {
  ceph: 'is a Ceph daemon; manage it on the Ceph page, or data may be lost',
  kubernetes: 'belongs to Kubernetes, which would undo the change; use kubectl or the Kubernetes page',
}

/** Answers /api/v1/containers/… (parts after "containers"). */
export function containersDemo(e: DemoEngines, method: string, parts: string[], q: URLSearchParams, body: any, host: { memoryMiB: number; cpus: number }): Answer | null {
  if (method === 'GET' && !parts.length) return { status: 200, json: { containers: e.containers.map(row), errors: {} } }
  if (method === 'GET' && parts[0] === 'stats' && parts.length === 1) {
    const stats: ContainerStats[] = e.containers.filter((c) => c.state === 'running').map((c) => ({ engine: c.engine, id: c.id, cpuPercent: wobble(c.cpu), memoryBytes: wobble(c.mem) * MiB, rxBytes: c.mem * 9 * MiB, txBytes: c.mem * 4 * MiB, pids: 1 + Math.round(c.mem / 25) }))
    return { status: 200, json: { stats, errors: {} } }
  }
  const eng = e.engines.find((x) => x.id === parts[0])
  if (!eng) return null
  if (method === 'POST' && parts.length === 1) return create(e, eng, body, host)
  const c = e.containers.find((x) => x.engine === eng.id && x.id === parts[1])
  if (!c) return fail(404, 'not found: no such container')
  const owned = OWNED[c.managedBy ?? '']
  if (parts.length === 2 && method === 'GET') {
    const { cpu: _cpu, mem: _mem, log: _log, ...d } = c
    return { status: 200, json: d }
  }
  if (parts[2] === 'logs' && method === 'GET') {
    const lines = Array.from({ length: 4 }, () => c.log).flat().slice(-Math.max(1, Number(q.get('tail')) || 500))
    return { status: 200, text: lines.map((l, i) => (q.get('timestamps') === 'true' ? `${iso((lines.length - i) * 61e3)} ${l}` : l)).join('\n') + '\n' }
  }
  if (method !== 'GET' && owned) return fail(409, `refused: ${c.name} ${owned}`)
  if (method === 'POST' && parts[2] === 'actions') return setState(c, parts[3])
  if (method === 'DELETE' && parts.length === 2) {
    if (c.state === 'running' && q.get('force') !== 'true') return fail(409, `refused: container ${c.name} is running`)
    e.containers.splice(e.containers.indexOf(c), 1)
    return { status: 204 }
  }
  if (method === 'PUT' && parts[2] === 'settings') {
    if (body.memoryMiB > host.memoryMiB) return fail(422, `invalid: ${body.memoryMiB} MiB is more memory than this host has (${host.memoryMiB} MiB)`)
    if ((!body.memoryMiB && c.memoryMiB) || (!body.cpus && c.cpus)) return fail(409, 'refused: a limit can be changed but not lifted; raise it, or create the container again without one')
    Object.assign(c, { restart: body.restart, memoryMiB: body.memoryMiB, cpus: body.cpus })
    return { status: 204 }
  }
  return null
}

function create(e: DemoEngines, eng: Engine, s: ContainerSpec, host: { memoryMiB: number; cpus: number }): Answer {
  if (!NAME.test(s?.name ?? '')) return fail(422, 'invalid: the container name takes letters, digits, dots, dashes and underscores, and starts with a letter or digit')
  if (s.memoryMiB > host.memoryMiB) return fail(422, `invalid: ${s.memoryMiB} MiB is more memory than this host has (${host.memoryMiB} MiB)`)
  if (eng.state !== 'running' || eng.readOnly) return fail(409, eng.message ?? `${eng.name} is not running on this host`)
  if (e.containers.some((c) => c.engine === eng.id && c.name === s.name)) return fail(409, `a container is already named ${s.name}`)
  return {
    status: 202,
    job: {
      title: `Create container ${s.name}`, ms: 2500, run: () => {
        const ref = shortRef(s.image)
        const taken = s.ports?.find((p) => e.containers.some((c) => c.state === 'running' && c.ports.some((x) => x.hostPort === p.hostPort && x.protocol === p.protocol)))
        if (taken) throw new Error(`refused: port ${taken.hostPort} is already allocated`)
        if (!e.images.some((i) => i.engine === eng.id && i.tags.includes(ref))) e.images.push(image(eng.id, ref, 142, 9))
        for (const m of s.mounts ?? []) if (m.type === 'volume' && !e.volumes.some((v) => v.engine === eng.id && v.name === m.source)) e.volumes.push(volume(eng.id, m.source))
        const net = s.network || (eng.id === 'podman' ? 'podman' : 'bridge')
        const c = box(eng.id, s.name, ref, {
          created: iso(0), started: iso(0), ports: s.ports ?? [], mounts: s.mounts ?? [], env: s.env ?? [], restart: s.restart, memoryMiB: s.memoryMiB ?? 0, cpus: s.cpus ?? 0,
          command: s.command?.length ? s.command : ['/entrypoint.sh'], arguments: s.command ?? [], hostNetwork: net === 'host', networks: [{ name: net, address: net === 'host' ? undefined : '172.17.0.9' }],
        })
        e.containers.push(c)
        return c.id
      },
    },
  }
}

/** Answers /api/v1/engines/… (parts after "engines"). */
export function enginesDemo(e: DemoEngines, method: string, parts: string[], body: any): Answer | null {
  if (method === 'GET') {
    const usedBy = (test: (c: DemoContainer) => boolean) => e.containers.filter(test).map((c) => c.name)
    switch (parts[0]) {
      case undefined: return { status: 200, json: { engines: e.engines } }
      case 'images': return { status: 200, json: { images: e.images.map((i) => ({ ...i, usedBy: usedBy((c) => c.engine === i.engine && i.tags.includes(c.image)) })), errors: {} } }
      case 'volumes': return { status: 200, json: { volumes: e.volumes.map((v) => ({ ...v, usedBy: usedBy((c) => c.engine === v.engine && c.mounts.some((m) => m.type === 'volume' && m.source === v.name)) })), errors: {} } }
      case 'networks': return { status: 200, json: { networks: e.networks, errors: {} } }
    }
    return null
  }
  const eng = e.engines.find((x) => x.id === parts[0])
  if (!eng) return fail(404, `not found: VirtoMir does not know the container engine "${parts[0]}"`)
  const mine = <T extends { engine: EngineID }>(x: T) => x.engine === eng.id
  const [, what, name] = parts
  if (method === 'POST' && what === 'start') {
    if (eng.state === 'missing') return fail(409, `refused: ${eng.name} is not installed`)
    eng.state = 'running'
    return { status: 200, json: { engines: e.engines } }
  }
  if (eng.state !== 'running' || eng.readOnly) return fail(409, eng.message ?? `refused: ${eng.name} is not running`)
  if (method === 'POST' && what === 'prune') {
    const inUse = (key: (c: DemoContainer) => boolean) => e.containers.some((c) => mine(c) && key(c))
    let freed = 0
    if (name === 'containers') e.containers = e.containers.filter((c) => !mine(c) || c.state === 'running' || c.state === 'paused')
    else if (name === 'volumes') e.volumes = e.volumes.filter((v) => !mine(v) || inUse((c) => c.mounts.some((m) => m.source === v.name)))
    else if (name === 'networks') e.networks = e.networks.filter((n) => !mine(n) || n.builtIn || inUse((c) => c.networks.some((x) => x.name === n.name)))
    else if (name === 'images')
      e.images = e.images.filter((i) => {
        const keep = !mine(i) || inUse((c) => i.tags.includes(c.image))
        if (!keep) freed += i.sizeBytes
        return keep
      })
    else return fail(422, 'invalid: clean up one of containers, images, volumes, networks')
    return { status: 200, json: { freedBytes: freed } }
  }
  if (what === 'images') {
    if (method === 'POST') {
      const ref = shortRef(body?.image ?? '')
      if (!/^[a-zA-Z0-9]/.test(ref)) return fail(422, `invalid: "${body?.image ?? ''}" is not an image name (like nginx or ghcr.io/owner/app:1.2)`)
      return { status: 202, job: { title: `Download ${ref}`, ms: 3000, run: () => (e.images.some((i) => mine(i) && i.tags.includes(ref)) || e.images.push(image(eng.id, ref, 142, 9)), ref) } }
    }
    const i = e.images.find((x) => mine(x) && (x.id === name || x.tags.includes(name)))
    if (!i) return fail(404, 'not found: no such image')
    if (e.containers.some((c) => mine(c) && i.tags.includes(c.image))) return fail(409, 'refused: the image is used by a container')
    e.images.splice(e.images.indexOf(i), 1)
    return { status: 204 }
  }
  if (what === 'volumes') {
    if (method === 'POST') {
      if (!NAME.test(body?.name ?? '')) return fail(422, 'invalid: the volume name takes letters, digits, dots, dashes and underscores, and starts with a letter or digit')
      if (!e.volumes.some((v) => mine(v) && v.name === body.name)) e.volumes.push(volume(eng.id, body.name))
      return { status: 204 }
    }
    const v = e.volumes.find((x) => mine(x) && x.name === name)
    if (!v) return fail(404, 'not found: no such volume')
    if (e.containers.some((c) => mine(c) && c.mounts.some((m) => m.source === name))) return fail(409, 'refused: volume is in use')
    e.volumes.splice(e.volumes.indexOf(v), 1)
    return { status: 204 }
  }
  if (what === 'networks') {
    if (method === 'POST') {
      if (!NAME.test(body?.name ?? '')) return fail(422, 'invalid: the network name takes letters, digits, dots, dashes and underscores, and starts with a letter or digit')
      if (e.networks.some((n) => mine(n) && n.name === body.name)) return fail(409, `refused: network with name ${body.name} already exists`)
      const n = 19 + e.networks.length
      e.networks.push({ engine: eng.id, id: hex(), name: body.name, driver: 'bridge', subnet: body.subnet || `172.${n}.0.0/16`, gateway: body.subnet ? undefined : `172.${n}.0.1`, internal: body.internal || undefined })
      return { status: 204 }
    }
    const n = e.networks.find((x) => mine(x) && x.name === name)
    if (!n) return fail(404, 'not found: no such network')
    if (n.builtIn) return fail(409, `refused: ${name} comes with the engine and stays`)
    if (e.containers.some((c) => mine(c) && c.networks.some((x) => x.name === name))) return fail(409, `refused: network ${name} has active endpoints`)
    e.networks.splice(e.networks.indexOf(n), 1)
    return { status: 204 }
  }
  return null
}

/** A pretend shell in a container. */
export function containerShell(c: { name: string; image: string }, write: (s: string) => void, end: () => void): (input: string) => void {
  const id = hex(12)
  const out = (s: string) => write(s.replace(/\n/g, '\r\n'))
  const prompt = () => out(`root@${id}:/# `)
  const answers: Record<string, () => string> = {
    help: () => `A simulated shell in ${c.name}. Try: ls, ps, env, hostname, cat /etc/os-release, exit\n`,
    ls: () => 'bin  dev  etc  home  lib  media  mnt  opt  proc  root  run  sbin  srv  sys  tmp  usr  var\n',
    ps: () => `PID   USER     TIME  COMMAND\n    1 root      0:04 ${c.image.split(':')[0].split('/').pop()}\n   42 root      0:00 sh\n   49 root      0:00 ps\n`,
    env: () => `HOSTNAME=${id}\nTERM=xterm-256color\nHOME=/root\n`,
    hostname: () => id + '\n',
    whoami: () => 'root\n',
    pwd: () => '/\n',
    'cat /etc/os-release': () => 'PRETTY_NAME="Debian GNU/Linux 13 (trixie)"\nID=debian\n',
  }
  let line = ''
  prompt()
  return (input) => {
    for (const ch of input) {
      if (ch === '\r') {
        out('\n')
        const cmd = line.trim().replace(/\s+/g, ' ')
        line = ''
        if (cmd === 'exit') return end()
        if (cmd) out(answers[cmd]?.() ?? `sh: ${cmd.split(' ')[0]}: not found (the demo shell knows a few commands; try help)\n`)
        prompt()
      } else if (ch === '\x7f') {
        if (line) out('\b \b')
        line = line.slice(0, -1)
      } else if (ch >= ' ') {
        line += ch
        out(ch)
      }
    }
  }
}
