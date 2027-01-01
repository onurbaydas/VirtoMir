// The demo's connections: one private network, one published site, one tunnel to another firewall and one from behind NAT, which can be
// added to and taken away.
import type { Exit, Gateway, PrivateNetwork, Proxy, ReverseTunnel, Service, Tailnet } from '../connect'

export interface ConnectDemo {
  status: number
  json?: unknown
  job?: { title: string; ms: number; run: () => void }
}
interface Here { id: string; name: string; address: string }

const DAY = 86400e3
const iso = (ms = 0) => new Date(Date.now() + ms).toISOString()
const id = () => Math.floor(Math.random() * 2 ** 32).toString(16).padStart(8, '0')
const key = (s: string) => (s.replace(/[^A-Za-z0-9]/g, '') + 'demodemodemodemodemodemodemodemodemodemodemo').slice(0, 43) + '='
const REAL = { status: 422, json: { error: 'This needs a real host; the demo has no servers to ask.' } }

let st: { networks: PrivateNetwork[]; proxies: Proxy[]; tunnels: ReverseTunnel[]; gateways: Gateway[]; tailnets: Tailnet[]; services: Service[]; exits: Exit[] } | null = null

const signedIn = new Set<string>()

function state(here: Here[]) {
  if (st) return st
  const two = here.slice(0, 2)
  const web = here[1] ?? here[0]
  st = {
    networks: [{
      id: '3f1c0a2e', name: 'Office and lab', device: 'vwg3f1c0a2e', cidr: '10.86.0.0/24', port: 51820, created: iso(-20 * DAY),
      members: two.map((s, i) => ({ server: s.id, address: `10.86.0.${i + 1}`, endpoint: i ? '' : s.address, publicKey: key(s.id), keyMade: iso(-20 * DAY) })),
      devices: [{ id: 'a1b2c3d4', name: 'My phone', address: '10.86.0.20', publicKey: key('phone'), gateway: here[0].id, full: false, created: iso(-9 * DAY), expires: iso(356 * DAY) }],
    }],
    proxies: [{ id: '5d6e7f80', server: here[0].id, engine: 'nginx', guard: 'watch', fine: [], domains: ['shop.example.com'], backends: [{ address: web.address, machine: web.id.startsWith('vm-') ? web.id.slice(3) : undefined, port: 80 }], balance: 'round', https: 'auto', email: 'admin@example.com', last: { at: iso(-3600e3), status: 200, millis: 14, leads: true }, changed: iso(-4 * DAY) }],
    tunnels: [{ id: '90abcdef', name: 'Branch office', relay: here[0].id, address: 'vpn.example.com', sshPort: 22, port: 22100, publicKey: 'ssh-ed25519 AAAA', created: iso(-2 * DAY) }],
    gateways: [{ id: '7c8d9e0f', name: 'Ankara office', server: here[0].id, address: '203.0.113.5', peer: '198.51.100.9', ours: ['192.168.50.0/24'], theirs: ['192.168.70.0/24'], changed: iso(-5 * DAY) }],
    exits: [{ server: here[0].id, port: 1080, allow: ['192.168.50.0/24'], changed: iso(-4 * DAY) }],
    tailnets: [{ server: here[0].id, routes: ['192.168.50.0/24'], changed: iso(-3 * DAY) }],
    services: [{ id: '1b2c3d4e', name: 'PostgreSQL', server: here[0].id, port: 5432, balance: 'spare', backends: [{ address: web.address, machine: web.id.startsWith('vm-') ? web.id.slice(3) : undefined, port: 5432 }, { address: '192.168.50.32', port: 5432 }], allow: ['192.168.50.0/24'], changed: iso(-6 * DAY) },
      ...(here[1] ? [{ id: '1b2c3d4f', name: 'DNS', server: here[0].id, partner: here[1].id, address: '192.168.50.250', port: 53, protocol: 'udp' as const, once: true, balance: 'round' as const, backends: [{ address: '192.168.50.53', port: 53 }, { address: '192.168.50.54', port: 53 }], changed: iso(-2 * DAY) }] : [])],
  }
  return st
}

/** Answers what is below /connections; undefined: not one of its calls. */
export function connectDemo(here: Here[], method: string, parts: string[], body: any): ConnectDemo | undefined {
  const s = state(here)
  const [what, one, sub, who, act] = parts
  const op = `${method} ${parts.length}`
  const gone = { status: 404, json: { error: 'there is no such connection' } }
  if (!what) return method === 'GET' ? { status: 200, json: s } : undefined
  if (what === 'servers' && op === 'GET 2') {
    const h = here.find((x) => x.id === one)
    return h ? { status: 200, json: { addresses: [h.address], suggested: h.address, private: false, routes: [{ network: '192.168.50.0/24', device: 'eth1', direct: true }], tools: ['wg-quick', 'curl', 'ssh'], udpPorts: [], tcpPorts: [22] } } : gone
  }
  if (what === 'networks') {
    if (op === 'POST 1') {
      const n: PrivateNetwork = { id: id(), name: body.name, device: 'vwg', cidr: body.cidr || `10.86.${s.networks.length}.0/24`, port: 51820 + s.networks.length, hub: body.hub || undefined, created: iso(), devices: [], members: [] }
      const base = n.cidr.replace(/\.\d+\/\d+$/, '')
      n.members = body.members.map((m: any, i: number) => ({ ...m, address: `${base}.${i + 1}`, publicKey: key(m.server), keyMade: iso() }))
      return { status: 202, job: { title: `Private network ${body.name}`, ms: 3000, run: () => s.networks.push(n) } }
    }
    const n = s.networks.find((x) => x.id === one)
    if (!n) return gone
    const next = () => `${n.cidr.replace(/\.\d+\/\d+$/, '')}.${Math.max(...[...n.members, ...n.devices].map((x) => Number(x.address.split('.')[3]))) + 1}`
    if (op === 'DELETE 2') return { status: 202, job: { title: 'Delete a private network', ms: 1500, run: () => s.networks.splice(s.networks.indexOf(n), 1) } }
    if (op === 'GET 3' && sub === 'health') {
      const links = n.members.flatMap((a) => n.members.filter((b) => b !== a && (!n.hub || a.server === n.hub || b.server === n.hub)).map((b) => ({ from: a.server, to: b.server, seen: iso(-60e3), up: true, receivedBytes: 48_000_000, sentBytes: 31_000_000 })))
      return { status: 200, json: { links: [...links, ...n.devices.map((d) => ({ from: d.gateway, to: d.id, seen: iso(-7200e3), up: false, receivedBytes: 2_100_000, sentBytes: 9_400_000 }))], down: {} } }
    }
    if (op === 'PUT 3' && sub === 'members') return { status: 202, job: { title: 'A server in a private network', ms: 2000, run: () => n.members.push({ ...body, address: next(), publicKey: key(body.server), keyMade: iso() }) } }
    if (op === 'DELETE 4' && sub === 'members') return { status: 202, job: { title: 'Take a server out of a private network', ms: 1500, run: () => (n.members = n.members.filter((m) => m.server !== who)) } }
    if (op === 'POST 5' && act === 'new-key') return { status: 202, job: { title: 'New key', ms: 1500, run: () => n.members.forEach((m) => m.server === who && (m.keyMade = iso())) } }
    if (op === 'POST 3' && sub === 'devices') {
      const d = { id: id(), name: body.name, address: next(), publicKey: key(body.name), gateway: body.gateway, full: !!body.full, created: iso(), expires: body.days ? iso(body.days * DAY) : undefined }
      n.devices.push(d)
      const at = n.members.find((m) => m.server === body.gateway)?.endpoint
      const text = `[Interface]\nPrivateKey = (the demo makes no keys)\nAddress = ${d.address}/32\n\n[Peer]\nPublicKey = (the demo makes no keys)\nEndpoint = ${at}:${n.port}\nAllowedIPs = ${d.full ? '0.0.0.0/0, ::/0' : n.cidr}\nPersistentKeepalive = 25\n`
      const picture = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 300 300"><rect width="300" height="300" fill="#fff"/><text x="150" y="145" text-anchor="middle" font-family="sans-serif" font-size="20">Demo</text><text x="150" y="172" text-anchor="middle" font-family="sans-serif" font-size="13">A real host shows the QR code here</text></svg>'
      return { status: 200, json: { device: d, text, qr: 'data:image/svg+xml,' + encodeURIComponent(picture) } }
    }
    if (op === 'DELETE 4' && sub === 'devices') {
      n.devices = n.devices.filter((d) => d.id !== who)
      return { status: 204 }
    }
  }
  if (what === 'proxies') {
    if (op === 'PUT 1') {
      const p: Proxy = { ...body, id: body.id || id(), users: body.users?.map((u: any) => ({ name: u.name })), changed: iso(), last: { at: iso(), status: 200, millis: 18 } }
      p.backends = p.backends.map((b) => (b.machine ? { ...b, address: here.find((x) => x.id === 'vm-' + b.machine)?.address ?? '' } : b))
      return { status: 202, job: { title: `Publish ${p.domains[0]}`, ms: 2500, run: () => (s.proxies = [...s.proxies.filter((x) => x.id !== p.id), p]) } }
    }
    if (one === 'preview') return REAL
    const p = s.proxies.find((x) => x.id === one)
    if (!p) return gone
    if (op === 'POST 3' && sub === 'test') return { status: 200, json: (p.last = { at: iso(), status: 200, millis: 9 + Math.floor(Math.random() * 20), leads: true }) }
    if (op === 'GET 3' && sub === 'caught') {
      if (!p.guard) return { status: 409, json: { error: 'this site has no web application firewall' } }
      const caught = [
        { rule: 942100, what: 'SQL Injection Attack Detected via libinjection', times: 41, stopped: 41, last: iso(-2 * 3600e3), paths: ['/search', '/login'], from: ['203.0.113.50', '198.51.100.7'], example: "Matched Data: s&sos found within ARGS:q: 1' OR '1'='1" },
        { rule: 930120, what: 'OS File Access Attempt', times: 9, stopped: 9, last: iso(-9 * 3600e3), paths: ['/download'], from: ['203.0.113.50'], example: 'Matched Data: etc/passwd found within ARGS:file: ../../etc/passwd' },
        { rule: 941160, what: 'NoScript XSS InjectionChecker: HTML Injection', times: 6, stopped: 6, last: iso(-DAY), paths: ['/admin/pages'], from: ['192.168.1.23'], example: 'Matched Data: <iframe found within ARGS:body: <p>Our map</p><iframe' },
      ].filter((c) => !p.fine?.some((f) => f.rule === c.rule && !f.path))
      const n = caught.reduce((a, c) => a + c.times, 0)
      return { status: 200, json: { mode: p.guard, requests: n + 23, stopped: n, since: iso(-6 * DAY), catches: caught } }
    }
    if (op === 'DELETE 2') {
      s.proxies = s.proxies.filter((x) => x !== p)
      return { status: 204 }
    }
  }
  if (what === 'services') {
    if (op === 'PUT 1') {
      if (s.services.some((x) => x.id !== body.id && x.port === body.port && (x.protocol || '') === (body.protocol || '') && [x.server, x.partner].some((y) => y && [body.server, body.partner].includes(y)))) return { status: 409, json: { error: `port ${body.port} is used already` } }
      const x: Service = { ...body, id: body.id || id(), changed: iso() }
      x.backends = x.backends.map((b) => (b.machine ? { ...b, address: here.find((y) => y.id === 'vm-' + b.machine)?.address ?? '' } : b))
      return { status: 202, job: { title: `Service ${x.name}`, ms: 2500, run: () => (s.services = [...s.services.filter((y) => y.id !== x.id), x]) } }
    }
    if (op === 'GET 2') {
      const own = s.services.filter((x) => x.server === one || x.partner === one)
      if (!own.length) return gone
      return { status: 200, json: { has: own.filter((x) => x.server === one && x.address).map((x) => x.address), services: Object.fromEntries(own.map((x) => [x.id, x.protocol === 'udp' ? { connections: 0, total: 0, refused: 0, receivedBytes: 0, sentBytes: 0, backends: [] } : { connections: 14, total: 20931, refused: 3, receivedBytes: 1_900_000_000, sentBytes: 7_400_000_000,
        backends: x.backends.map((_, i) => ({ up: true, seconds: 5 * 86400, connections: x.balance === 'spare' ? (i ? 0 : 14) : Math.ceil(14 / x.backends.length), total: x.balance === 'spare' ? (i ? 212 : 20719) : Math.ceil(20931 / x.backends.length) })) }])) } }
    }
    const x = s.services.find((y) => y.id === one)
    if (!x) return gone
    if (op === 'DELETE 2') return { status: 202, job: { title: 'Delete a service', ms: 1500, run: () => (s.services = s.services.filter((y) => y !== x)) } }
  }
  if (what === 'exits') {
    if (op === 'PUT 1') {
      if (!body.allow?.length) return { status: 422, json: { error: 'say which networks may use it' } }
      const x: Exit = { ...body, changed: iso() }
      return { status: 202, job: { title: 'A way out', ms: 2500, run: () => (s.exits = [...s.exits.filter((o) => o.server !== x.server), x]) } }
    }
    const x = s.exits.find((y) => y.server === one)
    if (!x) return gone
    if (op === 'GET 2') return { status: 200, json: { running: true, connections: 6, addresses: [here.find((h) => h.id === one)?.address || '192.168.50.11'] } }
    if (op === 'DELETE 2') return { status: 202, job: { title: 'No way out any more', ms: 1500, run: () => (s.exits = s.exits.filter((y) => y !== x)) } }
  }
  if (what === 'tailnets') {
    if (op === 'PUT 1') {
      const { key, ...b } = body
      const x: Tailnet = { ...b, changed: iso() }
      return { status: 202, job: { title: 'A server in a tailnet', ms: 3000, run: () => {
        if (key || s.tailnets.some((o) => o.server === x.server)) signedIn.add(x.server)
        s.tailnets = [...s.tailnets.filter((o) => o.server !== x.server), x]
      } } }
    }
    const x = s.tailnets.find((y) => y.server === one)
    if (!x) return gone
    if (op === 'GET 2') {
      // One without a key waits for somebody to sign in, which the demo cannot.
      if (x.server !== here[0].id && !signedIn.has(x.server)) return { status: 200, json: { state: 'NeedsLogin', signIn: 'https://login.tailscale.com/', addresses: [], waiting: [], peers: [], health: [] } }
      return { status: 200, json: { state: 'Running', name: 'example.com', host: here.find((h) => h.id === one)?.name ?? '', addresses: [`100.101.5.${s.tailnets.indexOf(x) + 2}`], waiting: x.changed && Date.parse(x.changed) > Date.now() - DAY ? x.routes : [], health: [], peers: [
        { name: 'ada-laptop', os: 'macOS', addresses: ['100.101.5.20'], online: true, direct: true, networks: [], receivedBytes: 91_000_000, sentBytes: 640_000_000 },
        { name: 'phone', os: 'iOS', addresses: ['100.101.5.21'], online: false, seen: iso(-5 * 3600e3), networks: [], receivedBytes: 1_200_000, sentBytes: 8_000_000 },
      ] } }
    }
    if (op === 'DELETE 2') return { status: 202, job: { title: 'Take a server out of its tailnet', ms: 1500, run: () => (s.tailnets = s.tailnets.filter((y) => y !== x)) } }
  }
  if (what === 'gateways') {
    if (op === 'PUT 1') {
      const { key: _, ...b } = body
      const g: Gateway = { ...b, id: b.id || id(), changed: iso() }
      return { status: 202, job: { title: `Tunnel ${g.name}`, ms: 3000, run: () => (s.gateways = [...s.gateways.filter((x) => x.id !== g.id), g]) } }
    }
    const g = s.gateways.find((x) => x.id === one)
    if (!g) return gone
    if (op === 'GET 2' || (op === 'POST 3' && sub === 'test')) {
      const of = g.ours.length * g.theirs.length
      // One made here waits for its other side, as it would on a host.
      if (g.id !== '7c8d9e0f') return { status: 200, json: { up: 0, of, receivedBytes: 0, sentBytes: 0, what: 'silent', why: 'The other device does not answer: its address, or UDP ports 500 and 4500 on the way.' } }
      return { status: 200, json: { up: of, of, receivedBytes: 812_000_000, sentBytes: 264_000_000 } }
    }
    if (op === 'GET 3' && sub === 'other-side') return REAL
    if (op === 'DELETE 2') return { status: 202, job: { title: 'Delete a tunnel', ms: 1500, run: () => (s.gateways = s.gateways.filter((x) => x !== g)) } }
  }
  if (what === 'tunnels') {
    if (op === 'POST 1') return REAL
    const x = s.tunnels.find((y) => y.id === one)
    if (!x) return gone
    if (op === 'GET 2') return { status: 200, json: { up: true } }
    if (op === 'DELETE 2') {
      s.tunnels = s.tunnels.filter((y) => y !== x)
      return { status: 204 }
    }
  }
  return undefined
}
