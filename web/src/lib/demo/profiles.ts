// The demo's profiles: compares and changes the demo machines like internal/api/profiles.go.
import type { Profile, ProfileChange, ProfileResult } from '../profiles'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })

export const items: Profile[] = [
  {
    id: 'web-servers', name: 'Web servers', description: 'Front ends behind the load balancer', memoryMiB: 4096, cpuWeight: 200, autostart: true,
    networks: [{ name: 'backend', network: 'default' }],
    firewall: { enabled: true, defaultIn: 'drop', defaultOut: 'accept', antiSpoof: true, rules: [{ direction: 'in', action: 'accept', protocol: 'tcp', ports: '80' }, { direction: 'in', action: 'accept', protocol: 'tcp', ports: '443' }, { direction: 'in', action: 'accept', protocol: 'icmp' }] },
    ha: { enabled: true, priority: 'high' }, created: new Date(Date.now() - 86400_000 * 30).toISOString(),
  },
]

function plan(m: w.DemoMachine, ids: string[], apply = false): ProfileResult {
  const changes: ProfileChange[] = []
  const have = (m.profileParts ??= [])
  const kept: string[] = []
  const say = (c: ProfileChange, change: () => void) => {
    changes.push(c)
    if (apply) change()
  }
  for (const p of ids.map((id) => items.find((x) => x.id === id)!)) {
    if (p.vcpus && p.vcpus !== m.vcpus) say({ kind: 'vcpus', from: String(m.vcpus), to: String(p.vcpus) }, () => (m.vcpus = p.vcpus!))
    if (p.memoryMiB && p.memoryMiB !== m.memoryMiB) say({ kind: 'memory', from: `${m.memoryMiB} MiB`, to: `${p.memoryMiB} MiB` }, () => (m.memoryMiB = p.memoryMiB!))
    if (p.autostart !== undefined && p.autostart !== m.autostart) say({ kind: 'autostart', from: String(m.autostart), to: String(p.autostart) }, () => (m.autostart = p.autostart!))
    for (const n of p.networks ?? []) {
      const part = `net/${p.id}/${n.name}/${n.network || n.bridge}`
      kept.push(part)
      if (!have.includes(part)) say({ kind: 'network', name: n.name, to: n.network || n.bridge }, () => have.push(part))
    }
    for (const d of p.disks ?? []) {
      const part = `disk/${p.id}/${d.name}`
      if (!have.includes(part)) say({ kind: 'disk', name: d.name, to: `${d.sizeGiB} GiB, ${d.pool}` }, () => have.push(part))
    }
    if (p.firewall && JSON.stringify(p.firewall.rules) !== JSON.stringify(m.firewall.rules)) {
      say({ kind: 'firewall', from: m.firewall.enabled ? `${m.firewall.rules.length} rules` : 'off', to: p.firewall.enabled ? `${p.firewall.rules.length} rules` : 'off' }, () => (m.firewall = { ...p.firewall!, adapters: m.firewall.adapters }))
    }
  }
  for (const part of [...have]) {
    if (part.startsWith('net/') && !kept.includes(part)) say({ kind: 'networkRemoved', name: part.split('/')[2] }, () => have.splice(have.indexOf(part), 1))
  }
  if (apply) m.profiles = ids
  return { uuid: m.uuid, name: m.name, host: w.HOSTS.find((h) => h.id === m.host)?.name, running: m.state === 'running', changes }
}

export function machineProfiles(m: w.DemoMachine, method: string, ids: string[]) {
  const missing = ids.find((id) => !items.some((p) => p.id === id))
  if (missing) return json({ error: `not found: no profile ${missing}` }, 404)
  return json(plan(m, ids, method === 'PUT'))
}

export function profilesDemo(method: string, rest: string[], body: any) {
  const [id, sub] = rest
  if (!id) {
    if (method === 'GET') return json({ profiles: items })
    if (items.some((p) => p.id === body?.id)) return json({ error: `exists: a profile ${body.id} exists already` }, 409)
    items.push({ ...body, created: new Date().toISOString() })
    return json(items.at(-1), 201)
  }
  const i = items.findIndex((p) => p.id === id)
  if (i < 0) return json({ error: 'not found: no profile ' + id }, 404)
  const mine = w.machines.filter((m) => m.profiles?.includes(id))
  if (sub) return json({ machines: mine.map((m) => plan(m, m.profiles!, sub === 'apply')) })
  if (method === 'DELETE') {
    if (mine.length) return json({ error: `machines have this profile: ${mine.map((m) => m.name).join(', ')}; take it off them first` }, 409)
    items.splice(i, 1)
    return { status: 204 }
  }
  items[i] = { ...body, id, created: items[i].created }
  return json(items[i])
}
