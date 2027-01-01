// The demo's approvals and limited rights (internal/api/approvals.go).
import type { AccessAsk, Approval, ApprovalPolicy, TimedAccess } from '../approvals'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const from = (min: number) => new Date(Date.now() + min * 60e3).toISOString()
const m = (i: number) => w.machines[i % w.machines.length]

type Policy = Pick<ApprovalPolicy, 'enabled' | 'kinds' | 'hours' | 'approvers'>
let policy: Policy = { enabled: true, kinds: ['machine', 'disk', 'backup', 'firewall-off', 'access'], hours: 24, approvers: [] }
// The texts are those of internal/approval/kinds.go: the UI translates them by their English.
const all: ApprovalPolicy['all'] = [
  { id: 'machine', title: 'Delete machines', hint: 'Virtual machines, containers and Kubernetes clusters, here and on other hypervisors' },
  { id: 'disk', title: 'Delete disks and pools', hint: 'Volumes, files and pools, and machines deleted with their disks' },
  { id: 'backup', title: 'Delete backups and snapshots', hint: 'And changing or removing the schedules and the place that keep them' },
  { id: 'restore', title: 'Go back over a machine', hint: 'Reverting to a snapshot, starting or reversing a replica, failover: what is there now is lost' },
  { id: 'firewall-off', title: 'Switch firewalls off', hint: 'A machine\'s firewall off, or a rule set deleted or taken off a machine. A rule that lets everything in does the same: choose “Change firewalls” to hold that too' },
  { id: 'firewall', title: 'Change firewalls', hint: 'Every change of a machine\'s rules, of shared rule sets and of security groups' },
  { id: 'connections', title: 'Ways into servers', hint: 'Private networks between servers, tunnels to other firewalls, sites published to the Internet, and deleting tunnels. New devices and tunnels are not held: their key is shown only once, in the answer' },
  { id: 'access', title: 'Users, roles and permissions', hint: 'Sign-in settings, permissions, projects and quotas, other people\'s second factor, accounts on servers, cluster members' },
  { id: 'raw', title: 'Raw definitions and commands', hint: 'XML and QEMU arguments, commands and files inside machines and on servers. With these an admin gets around the other rules; a shell or console does too, and is not held' },
  { id: 'watch', title: 'What watches over all this', hint: 'Where the activity log and the alerts go' },
  { id: 'policy', title: 'The approval rules', hint: 'Changing or switching off what is on this page', always: true },
]
let held: Approval[] | null = null
let timed: TimedAccess[] = []
let asks: AccessAsk[] = []

function start(): Approval[] {
  timed = [{ id: 'until-1', subject: { kind: 'user', name: 'ayse' }, object: { kind: 'machine', id: m(1).uuid, name: m(1).name }, relations: ['can_view', 'can_operate'], by: 'onur', until: from(95) }]
  asks = [{ id: 'ask-1', user: 'mert', object: { kind: 'machine', id: m(2).uuid, name: m(2).name }, relations: ['can_view', 'can_console'], minutes: 120, reason: 'Update of the shop, tonight', created: from(-12) }]
  return [
    { id: 'req-1', kinds: ['machine', 'disk'], user: 'deniz', remote: '192.0.2.24', method: 'DELETE', path: `/api/v1/domains/${m(3).uuid}?storage=remove`, object: m(3).name, fingerprint: '7f3a91c2d4e85b06', created: from(-18), expires: from(1422), note: 'Moved to the new cluster last week', state: 'waiting', mine: false },
    { id: 'req-2', kinds: ['backup'], user: 'demo', method: 'DELETE', path: '/api/v1/schedules/nightly', object: 'nightly', fingerprint: '19bc44e07a2d6f35', created: from(-50), expires: from(1390), state: 'waiting', mine: true, why: 'nobody approves their own request' },
    { id: 'req-3', kinds: ['firewall-off'], user: 'mert', method: 'PUT', path: `/api/v1/domains/${m(0).uuid}/firewall`, object: m(0).name, body: '{"enabled":false}', fingerprint: 'a0d25e6cc1f94873', created: from(-1500), expires: from(-60), state: 'done', by: 'mert', decided: from(-1498), answer: 'The shop is unreachable and nobody answers the phone', status: 200, glass: true, mine: false },
  ]
}

/** Drops its state, for tests. */
export function resetApprovalsDemo() {
  held = null
}

export function approvalsDemo(method: string, parts: string[], body: Record<string, unknown> | null) {
  held ??= start()
  const [first, action] = parts
  const view = () => ({ ...policy, all, admins: ['demo', 'deniz', 'mert'] })
  if (!first) return json({ approvals: held.map((a) => ({ ...a, body: undefined })), enabled: policy.enabled })
  if (first === 'policy') {
    if (method === 'GET') return json(view())
    // On a host this waits for a second administrator itself, once approvals are on.
    policy = { ...policy, ...(body as Partial<Policy>) }
    return json(view())
  }
  const a = held.find((x) => x.id === first)
  if (!a) return json({ error: 'no such request' }, 404)
  if (method === 'GET') return json(a)
  const reason = String(body?.reason ?? '').trim()
  const now = new Date().toISOString()
  if (action === 'acknowledge') {
    if (!a.glass) return json({ error: 'there is nothing to take note of' }, 409)
    Object.assign(a, { seen: 'demo' })
    return json(a)
  }
  if (a.state !== 'waiting') return json({ error: 'it does not wait any more' }, 409)
  if (action === 'note' && a.mine) Object.assign(a, { note: reason })
  else if (action === 'refuse') {
    if (!a.mine && !reason) return json({ error: 'say why' }, 422)
    Object.assign(a, { state: a.mine ? 'withdrawn' : 'refused', by: 'demo', decided: now, answer: reason })
  } else if (action === 'approve') {
    if (a.mine) return json({ error: a.why }, 409)
    if (body?.fingerprint !== a.fingerprint) return json({ error: 'this is not the request you were shown' }, 409)
    Object.assign(a, { state: 'done', by: 'demo', decided: now, answer: reason, status: 200 })
  } else if (action === 'break-glass') {
    if (!a.mine) return json({ error: 'only who asked can do this' }, 409)
    if (reason.length < 10) return json({ error: 'say why this cannot wait, in at least 10 characters' }, 422)
    Object.assign(a, { state: 'done', by: 'demo', decided: now, answer: reason, status: 200, glass: true })
  } else return json({ error: 'no such action' }, 404)
  return json(a)
}

export function accessDemo(method: string, parts: string[], body: Record<string, unknown> | null) {
  held ??= start()
  const [what, id, answer] = parts
  if (what === 'timed') {
    if (method === 'GET') return json({ timed: timed.filter((g) => Date.parse(g.until) > Date.now()), asks })
    if (method === 'DELETE') {
      timed = timed.filter((g) => g.id !== id)
      return { status: 204, body: '', type: 'application/json' }
    }
    const g = { id: `until-${Date.now()}`, by: 'demo', ...body } as unknown as TimedAccess
    if (!g.subject?.name || !g.object?.id || !g.relations?.length || !(Date.parse(g.until) > Date.now())) return json({ error: 'choose who, what and until when' }, 422)
    timed = [...timed, g]
    return json(g, 201)
  }
  if (what !== 'asks') return json({ error: 'no such API endpoint' }, 404)
  if (!id) {
    const k = { id: `ask-${Date.now()}`, user: 'demo', created: new Date().toISOString(), ...body } as unknown as AccessAsk
    if (!k.reason || !k.object?.id || !k.relations?.length) return json({ error: 'say why' }, 422)
    asks = [...asks, k]
    return json(k, 201)
  }
  const k = asks.find((x) => x.id === id)
  if (!k) return json({ error: 'no such request' }, 404)
  if (answer !== 'withdraw' && k.user === 'demo') return json({ error: 'nobody answers their own request' }, 409)
  asks = asks.filter((x) => x !== k)
  if (answer !== 'give') return { status: 204, body: '', type: 'application/json' }
  const g: TimedAccess = { id: `until-${Date.now()}`, subject: { kind: 'user', name: k.user }, object: k.object, relations: k.relations, by: 'demo', until: from(k.minutes) }
  timed = [...timed, g]
  return json(g)
}
