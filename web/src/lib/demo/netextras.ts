// The demo's port forwards, DNS server and shared rule sets (internal/api/netextras.go).
import type { DnsZoneConfig, NetAcl, PortForward } from '../netextras'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const none = { status: 204, body: '', type: 'application/json' }
const ADDRESSES = ['192.168.10.11', '10.20.0.11']

const forwards: (PortForward & { host: string })[] = []
let zone: DnsZoneConfig = { enabled: false, zone: '', listen: [], transfer: [], networks: [], ttl: 60 }
const acls: Omit<NetAcl, 'machines'>[] = [
  {
    id: 'admin-access', name: 'Admin access', description: 'SSH and ping from the office only',
    rules: [
      { direction: 'in', action: 'accept', protocol: 'tcp', ports: '22', remote: '192.168.10.0/24' },
      { direction: 'in', action: 'accept', protocol: 'icmp', remote: '192.168.10.0/24' },
    ],
    updated: new Date(Date.now() - 86400_000 * 9).toISOString(),
  },
]

/** The address the demo gives a machine. */
export function demoAddress(m: w.DemoMachine): string {
  return `192.168.122.${20 + (w.machines.indexOf(m) % 200)}`
}

function view(f: PortForward): PortForward {
  const m = w.machines.find((x) => x.uuid === f.machine)
  if (f.address) return { ...f, to: f.address }
  if (!m) return { ...f, problem: 'The machine is not on this host, or has no adapter on this network.' }
  return m.state === 'running' ? { ...f, to: demoAddress(m) } : { ...f, problem: 'The machine has no address yet: it is off, or still starting.' }
}

export function forwardsDemo(host: string, method: string, id: string | undefined, body: any) {
  if (method === 'GET') return json({ forwards: forwards.filter((f) => f.host === host).map(view), hostAddresses: ADDRESSES })
  const i = forwards.findIndex((f) => f.id === id)
  if (id && i < 0) return json({ error: `not found: no port forward ${id}` }, 404)
  if (method === 'DELETE') {
    forwards.splice(i, 1)
    return none
  }
  if (['22', '8420'].includes(body.hostPort)) return json({ error: `exists: a program of this host uses TCP port ${body.hostPort}; choose another host port` }, 409)
  if (forwards.some((f) => f.host === host && f.id !== id && f.protocol === body.protocol && f.hostPort === body.hostPort)) return json({ error: `exists: ${body.protocol.toUpperCase()} port ${body.hostPort} is forwarded on network ${body.network}` }, 409)
  const f = { ...body, host, id: id ?? Math.random().toString(16).slice(2, 14), port: body.port || (body.hostPort.includes('-') ? 0 : Number(body.hostPort)) }
  if (id) forwards[i] = f
  else forwards.push(f)
  return json(view(f), id ? 200 : 201)
}

const named = () => w.machines.filter((m) => m.state === 'running').map((m) => ({ name: m.name.toLowerCase().replace(/[^a-z0-9]+/g, '-'), addresses: [demoAddress(m)] }))

export function zoneDemo(method: string, sub: string | undefined, body: any) {
  if (sub === 'names') return json({ names: named() })
  if (method === 'PUT') zone = { ...zone, ...body }
  const on = zone.enabled
  return json({ config: zone, addresses: ADDRESSES, status: { running: on ? zone.listen : [], errors: [], names: on ? named().length : 0, serial: on ? Math.floor(Date.now() / 1000) : undefined, questions: on ? 42 : 0 } })
}

export function aclsDemo(host: string, method: string, rest: string[], body: any) {
  const [id, sub, uuid] = rest
  const users = (a: string, anywhere = false) => w.machines.filter((m) => (anywhere || m.host === host) && m.firewall.acls?.includes(a)).map((m) => m.uuid)
  const i = acls.findIndex((a) => a.id === id)
  if (id && i < 0) return json({ error: `not found: no rule set ${id}` }, 404)
  if (sub === 'machines') {
    const m = w.machines.find((x) => x.uuid === uuid)
    if (!m) return json({ error: 'no such machine' }, 404)
    m.firewall.acls = (m.firewall.acls ?? []).filter((x) => x !== id)
    if (method === 'PUT') m.firewall = { ...m.firewall, enabled: true, acls: [...m.firewall.acls, id] }
    return json({})
  }
  if (method === 'GET') return json({ acls: acls.map((a) => ({ ...a, machines: users(a.id) })) })
  if (method === 'DELETE') {
    if (users(id, true).length) return json({ error: 'machines follow this rule set: take it off them first' }, 409)
    acls.splice(i, 1)
    return none
  }
  const a = { ...body, id: id ?? body.id, updated: new Date().toISOString() }
  if (id) acls[i] = a
  else if (acls.some((x) => x.id === a.id)) return json({ error: `exists: a rule set ${a.id} exists already` }, 409)
  else acls.push(a)
  return json(a, id ? 200 : 201)
}
