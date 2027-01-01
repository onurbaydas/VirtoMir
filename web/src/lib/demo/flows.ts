// The demo's Traffic page (internal/api/flows.go): made-up connections of the demo's machines,
// segments that watch and block, and trials that end by themselves, all kept in the page.
import type { Firewall, FirewallRule } from '../enterprise'
import type { Allow, Answer, Attack, AttackState, Blocked, Flow, ProposedRule, Segment, TrafficSettings, TrafficTag } from '../flows'
import { demoAddress } from './netextras'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const DAY = 86400_000
const ago = (ms: number) => new Date(Date.now() - ms).toISOString()

type Tag = Omit<TrafficTag, 'members'>
type Saved = Pick<Segment, 'tag' | 'allow' | 'mode' | 'ping' | 'since'>
interface State {
  attacks?: AttackState
  settings: TrafficSettings
  bytes: boolean
  tags: Tag[]
  segments: Saved[]
  before: Map<string, Firewall>
  trial?: { what: string; until: number; undo: () => void }
}
const states = new Map<string, State>()

const here = (host: string) => w.machines.filter((m) => m.host === host)
const on = (m: w.DemoMachine) => m.state === 'running'
const has = (x: Tag, m: w.DemoMachine) => x.machines.includes(m.uuid) || (!!x.prefix && m.name.toLowerCase().startsWith(x.prefix.toLowerCase())) || !!m.profiles?.some((p) => x.profiles?.includes(p)) || (!!m.project && !!x.projects?.includes(m.project))

/** The machine the demo's others talk to. */
const server = (host: string) => here(host).find((m) => on(m) && m.name.startsWith('db')) ?? here(host).find(on)

function stateOf(host: string): State {
  let s = states.get(host)
  if (!s) {
    const db = server(host)
    s = { settings: { sniff: false, keepDays: 28 }, bytes: true, tags: [{ id: 'web', name: 'Web', machines: [], prefix: 'web-' }], segments: [], before: new Map() }
    if (db) {
      s.tags.push({ id: 'db', name: 'Databases', machines: [db.uuid] })
      s.segments.push({ tag: 'db', allow: [{ from: 'tag:web', protocol: 'tcp', ports: '5432' }], mode: 'watch', ping: true, since: ago(9 * DAY) })
    }
    states.set(host, s)
  }
  if (s.trial && Date.now() > s.trial.until) {
    s.trial.undo()
    s.trial = undefined
  }
  return s
}

function flowsOf(host: string): Flow[] {
  const db = server(host)
  const out: Flow[] = []
  const add = (from: string, to: string, protocol: string, port: number, conns: number, bytes: number, last = 60_000, unanswered = 0) =>
    out.push({ from, to, protocol, port, conns, bytes: stateOf(host).bytes ? bytes : undefined, unanswered: unanswered || undefined, first: ago(12 * DAY), last: ago(last) })
  const mine = here(host).filter(on)
  mine.forEach((m, i) => {
    if (m !== db) {
      add('a:198.51.100.' + (20 + i), 'm:' + m.uuid, 'tcp', 443, 420 - i * 37, 8.1e9 / (i + 1))
      if (i < 4 && db) add('m:' + m.uuid, 'm:' + db.uuid, 'tcp', i === 3 ? 9100 : 5432, 260 - i * 50, 3.4e9 / (i + 1))
    }
    add('m:' + m.uuid, 'a:9.9.9.9', 'udp', 53, 900 - i * 60, 9e6)
  })
  if (db) {
    for (const m of w.machines.filter((x) => on(x) && x.host !== host && x.name.startsWith('web'))) add('m:' + m.uuid, 'm:' + db.uuid, 'tcp', 5432, 5200, 41e9)
    add('host', 'm:' + db.uuid, 'tcp', 22, 14, 3.1e6, 5 * 3600_000)
    add('a:203.0.113.77', 'm:' + db.uuid, 'tcp', 3389, 6, 0, DAY, 6)
  }
  return out.sort((a, b) => (b.bytes ?? 0) - (a.bytes ?? 0) || b.conns - a.conns)
}

const names = () => Object.fromEntries(w.machines.map((m) => [m.uuid, m.name]))
const machineOf = (p: string) => w.machines.find((m) => 'm:' + m.uuid === p)
const inPorts = (ports: string | undefined, n = 0) => {
  if (!ports) return true
  const [a, b = a] = ports.split('-').map(Number)
  return n >= a && n <= b
}

function allowed(s: State, g: { allow: Allow[] }, f: { from: string; protocol: string; port?: number }): boolean {
  return g.allow.some((a) => {
    const from = machineOf(f.from)
    const who = a.from === 'any' || (a.from.startsWith('tag:') ? !!from && s.tags.some((x) => 'tag:' + x.id === a.from && has(x, from)) : f.from === 'a:' + a.from || (!!from && demoAddress(from) === a.from))
    return who && (a.protocol === 'all' || a.protocol === f.protocol) && inPorts(a.ports, f.port)
  })
}

const blocked = (host: string, s: State, g: Saved): Blocked[] => {
  const x = s.tags.find((y) => y.id === g.tag)
  return flowsOf(host).filter((f) => {
    const m = machineOf(f.to)
    return !!m && m.host === host && !!x && has(x, m) && !allowed(s, g, f)
  })
}

function overview(host: string) {
  const s = stateOf(host)
  return json({
    source: 'netlink',
    missing: [
      ...(s.settings.sniff ? [] : [{ id: 'bridge', text: 'Machines on the same bridge talk to each other without the connection table seeing it.' }]),
      ...(s.bytes ? [] : [{ id: 'bytes', text: 'The kernel does not count bytes per connection, so amounts are missing.' }]),
    ],
    since: ago(12 * DAY),
    settings: s.settings,
    trial: s.trial && { what: s.trial.what, until: new Date(s.trial.until).toISOString(), seconds: Math.round((s.trial.until - Date.now()) / 1000) },
    tags: s.tags.map((x) => ({ ...x, members: w.machines.filter((m) => has(x, m)).map((m) => m.uuid) })),
    segments: s.segments.map((g) => ({ ...g, blocks: blocked(host, s, g).length })),
    machines: w.machines.map((m) => ({ id: m.uuid, name: m.name, on: on(m), host: m.host === host ? undefined : w.HOSTS.find((h) => h.id === m.host)?.name, project: m.project, profiles: m.profiles })),
    counters: [],
  })
}

/** Gives the machines of segments in force their set, and the others their firewall back. */
function settle(host: string, s: State) {
  for (const m of here(host)) {
    const sets = s.segments.filter((g) => g.mode === 'enforce' && s.tags.some((x) => x.id === g.tag && has(x, m))).map((g) => `seg-${g.tag}-demo`)
    if (sets.length) {
      if (!s.before.has(m.uuid)) s.before.set(m.uuid, m.firewall)
      const old = s.before.get(m.uuid)!
      m.firewall = { ...old, enabled: true, defaultIn: 'drop', rules: old.enabled ? old.rules : [], acls: [...(old.acls ?? []), ...sets] }
    } else if (s.before.has(m.uuid)) {
      m.firewall = s.before.get(m.uuid)!
      s.before.delete(m.uuid)
    }
  }
}

const error = (status: number, text: string, more = {}) => json({ error: text, ...more }, status)

function begin(s: State, what: string, undo: () => void) {
  s.trial = { what, until: Date.now() + 120_000, undo }
}
const waits = (s: State) => error(409, `exists: another change waits to be kept or undone first: ${s.trial?.what}`)

function proposal(host: string, m: w.DemoMachine) {
  const seen = flowsOf(host).filter((f) => f.to === 'm:' + m.uuid)
  const good = seen.filter((f) => !f.unanswered)
  const rules = good.map((f): ProposedRule => {
    const from = machineOf(f.from)
    const source = from?.name ?? (f.from === 'host' ? 'this host' : f.from.slice(2))
    return { direction: 'in', action: 'accept', protocol: f.protocol as FirewallRule['protocol'], ports: String(f.port), remote: from ? demoAddress(from) : f.from === 'host' ? '192.168.122.1' : f.from.slice(2), comment: `from ${source}`, source, conns: f.conns, bytes: f.bytes, last: f.last }
  })
  return {
    machine: m.uuid, name: m.name, rules, since: ago(12 * DAY), ports: [], warnings: [],
    sentence: rules.length ? `${m.name} is reached only by ${rules.slice(0, 4).map((r) => `${r.source} on ${r.protocol} ${r.ports}`).join('; ')}: allow this and block the rest.` : `Nothing was seen that ${m.name} answers, so there is nothing to propose yet.`,
    skipped: seen.filter((f) => f.unanswered).map((f) => ({ ...f, reason: 'nobody answered' })),
  }
}

function explain(host: string, q: URLSearchParams): Answer | string {
  const s = stateOf(host)
  const m = w.machines.find((x) => x.uuid === q.get('to'))
  const from = w.machines.find((x) => x.uuid === q.get('from'))
  const protocol = q.get('protocol') ?? 'tcp'
  const port = Number(q.get('port') ?? 0)
  if (q.get('from') === q.get('to')) return 'invalid: choose two different ends'
  if (protocol !== 'icmp' && !(port >= 1 && port <= 65535)) return 'invalid: the port is 1 to 65535'
  const what = port ? `${protocol} ${port}` : protocol
  const a: Answer = { verdict: 'open', sentence: '', steps: [] }
  const ok = (x: string, text: string) => a.steps.push({ what: x, state: 'ok', text })
  const no = (x: string, text: string, fix: string) => {
    a.steps.push({ what: x, state: 'blocked', text })
    if (a.verdict !== 'blocked') Object.assign(a, { verdict: 'blocked', sentence: text, fix })
  }
  for (const x of [m, from]) {
    if (!x) continue
    if (on(x)) ok('Machine', `${x.name} runs and has the address ${demoAddress(x)}.`)
    else no('Machine', `${x.name} is off.`, `Start ${x.name}.`)
  }
  if (m && !from && q.get('from') !== 'host') no('Network', `${m.name} is behind the NAT network default, and no port forward leads to ${what}.`, `Add a port forward for ${what} on the Networks page and connect to this host.`)
  else if (m) ok('Network', `${from?.name ?? 'This host'} and ${m.name} are on the same network.`)
  if (m) {
    const g = s.segments.find((y) => y.mode === 'enforce' && s.tags.some((x) => x.id === y.tag && has(x, m)))
    if (g && !allowed(s, g, { from: from ? 'm:' + from.uuid : 'a:', protocol, port })) no('Machine firewall', `The segment that protects ${m.name} does not allow ${what} from there.`, 'Add it to the segment on the Traffic page.')
    else ok('Machine firewall', m.firewall.enabled ? `The firewall of ${m.name} lets ${what} through.` : `${m.name} has no firewall switched on.`)
  }
  if (a.verdict === 'open') {
    a.sentence = `Nothing stops ${what}${m ? ` to ${m.name}` : ''}.`
    if (m && port) a.fix = `If it still fails, check in ${m.name} that a program listens on ${what} and not only on 127.0.0.1.`
  }
  return a
}

const ATTACKS: Attack[] = [
  { rule: 2024897, what: 'ET USER_AGENTS Go HTTP Client User-Agent to a known miner pool', category: 'Crypto Currency Mining Activity Detected', severity: 2, from: '192.168.122.23', to: '203.0.113.80', port: 3333, protocol: 'tcp', bridge: 'virbr0', times: 212, first: '', last: '' },
  { rule: 2009582, what: 'ET SCAN NMAP -sS window 1024', category: 'Attempted Information Leak', severity: 2, from: '198.51.100.7', to: '192.168.122.20', port: 443, protocol: 'tcp', bridge: 'virbr0', times: 18, first: '', last: '' },
  { rule: 2010935, what: 'ET SCAN Suspicious inbound to MSSQL port 1433', category: 'Potentially Bad Traffic', severity: 2, from: '198.51.100.7', to: '192.168.122.20', port: 1433, protocol: 'tcp', bridge: 'virbr0', times: 3, first: '', last: '' },
]
const attacksOf = (host: string): AttackState => (stateOf(host).attacks ??= { on: false, running: false, installed: false, bridges: [], rules: 0, quiet: [], found: [] })
/** What switching it on brings at the end of its job. */
export function attacksOn(host: string) {
  const ago = (h: number) => new Date(Date.now() - h * 3600e3).toISOString()
  const a = attacksOf(host)
  Object.assign(a, { on: true, running: true, installed: true, bridges: ['virbr0', 'br-lan'], rules: 40608, rulesFrom: ago(0) })
  const ends = [{ fromMachine: { id: '', name: 'ci-runner-03' } }, { toMachine: { id: '', name: 'web-01' } }, { toMachine: { id: '', name: 'web-01' } }]
  a.found = ATTACKS.map((x, i) => ({ ...x, ...ends[i], first: ago(30 - i), last: ago(i + 0.2) })).filter((x) => !a.quiet.some((q) => q.rule === x.rule))
}
function attacksDemo(host: string, method: string, act: string | undefined, body: any) {
  const a = attacksOf(host)
  if (method === 'POST' && act === 'off') Object.assign(a, { on: false, running: false })
  else if (method === 'PUT' && act === 'quiet') {
    a.quiet = a.quiet.filter((q) => q.rule !== body.rule || (q.address ?? '') !== (body.address ?? ''))
    if (!body.heard) {
      a.quiet.push({ rule: body.rule, address: body.address || undefined, what: body.what })
      a.found = a.found.filter((x) => x.rule !== body.rule || (body.address && x.from !== body.address && x.to !== body.address))
    }
  } else if (method === 'DELETE') a.found = []
  return json(a)
}

/** Answers /api/v1/traffic/…; parts is the path after it. */
export function trafficDemo(host: string, method: string, parts: string[], q: URLSearchParams, body: any) {
  const s = stateOf(host)
  const [what, id, act] = parts
  if (!what) return overview(host)
  if (what === 'attacks') return attacksDemo(host, method, id, body)
  if (what === 'flows') return json({ flows: flowsOf(host), names: names() })
  if (what === 'settings') {
    s.settings = { sniff: !!body.sniff, keepDays: body.keepDays || 28 }
    return overview(host)
  }
  if (what === 'count-bytes') {
    s.bytes = true
    return overview(host)
  }
  if (what === 'explain') {
    const a = explain(host, q)
    return typeof a === 'string' ? error(422, a) : json(a)
  }
  if (what === 'trial') {
    if (!s.trial) return error(404, 'not found: there is no change to decide on: it was undone, or kept already')
    if (id === 'undo') s.trial.undo()
    s.trial = undefined
    return overview(host)
  }
  if (what === 'proposals') {
    const m = here(host).find((x) => x.uuid === id)
    if (!m) return error(404, `not found: no machine ${id} on this host`)
    if (act !== 'apply') return json(proposal(host, m))
    if (s.trial) return waits(s)
    const old = m.firewall
    begin(s, `firewall of ${m.name}`, () => (m.firewall = old))
    m.firewall = { ...old, enabled: true, defaultIn: 'drop', rules: [...(old.enabled ? old.rules : []), ...body.rules, { direction: 'in', action: 'accept', protocol: 'udp', ports: '68', comment: 'DHCP answers' }] }
    return overview(host)
  }
  if (what === 'tags') {
    const i = s.tags.findIndex((x) => x.id === id)
    if (act === 'proposal') {
      if (i < 0) return error(404, `not found: no tag ${id}`)
      const allow: Allow[] = []
      const skipped: unknown[] = []
      for (const m of here(host).filter((x) => has(s.tags[i], x))) {
        skipped.push(...proposal(host, m).skipped)
        for (const f of flowsOf(host).filter((y) => y.to === 'm:' + m.uuid && !y.unanswered)) {
          const from = machineOf(f.from)
          const g = from && s.tags.find((x) => has(x, from))
          const a = { from: g ? 'tag:' + g.id : from ? demoAddress(from) : f.from === 'host' ? '192.168.122.1' : f.from.slice(2), protocol: f.protocol, ports: String(f.port), comment: g ? undefined : from?.name }
          if (!allow.some((x) => x.from === a.from && x.ports === a.ports && x.protocol === a.protocol)) allow.push(a)
        }
      }
      return json({ segment: { tag: id, allow, mode: 'watch', ping: true }, skipped, warnings: [] })
    }
    if (method === 'DELETE') {
      if (s.segments.some((g) => g.tag === id || g.allow.some((a) => a.from === 'tag:' + id))) return error(409, 'exists: a segment uses this tag: change that first')
      if (i >= 0) s.tags.splice(i, 1)
      return overview(host)
    }
    const x = { ...body, id, machines: body.machines ?? [] }
    if (i >= 0) {
      const old = s.tags[i]
      if (s.segments.some((g) => g.mode === 'enforce')) {
        if (s.trial) return waits(s)
        begin(s, `tag ${x.name}`, () => {
          s.tags = s.tags.map((y) => (y.id === id ? old : y))
          settle(host, s)
        })
      }
      s.tags[i] = x
    } else s.tags.push(x)
    settle(host, s)
    return overview(host)
  }
  if (what === 'segments') {
    const old = s.segments.find((g) => g.tag === id)
    if (act === 'blocked') return old ? json({ blocked: blocked(host, s, old) }) : error(404, `not found: no segment for tag ${id}`)
    if (method === 'DELETE' || act === 'watch') {
      if (s.trial) return waits(s)
      s.segments = method === 'DELETE' ? s.segments.filter((g) => g !== old) : s.segments.map((g) => (g === old ? { ...g, mode: 'watch' as const } : g))
      settle(host, s)
      return overview(host)
    }
    const next: Saved = act === 'enforce' ? { ...old!, mode: 'enforce' } : { tag: id, allow: body.allow ?? [], ping: !!body.ping, mode: old?.mode ?? 'watch', since: old?.since ?? ago(0) }
    if (next.mode === 'enforce') {
      const bs = blocked(host, s, next)
      if (bs.length && !body?.confirmed) return error(409, `${bs.length} kinds of traffic seen in the last 14 days would be blocked: look at them first`, { blocked: bs })
      if (s.trial) return waits(s)
      const was = s.segments
      begin(s, `segment ${id}`, () => {
        s.segments = was
        settle(host, s)
      })
    }
    s.segments = old ? s.segments.map((g) => (g === old ? next : g)) : [...s.segments, next]
    settle(host, s)
    return overview(host)
  }
  return error(404, 'no such API endpoint')
}
