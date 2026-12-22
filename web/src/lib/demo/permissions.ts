// The demo's permissions on single objects (internal/api/permissions.go).
import type { Grant } from '../permissions'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const first = () => w.machines[0]
let grants: Grant[] | null = null
let seq = 0

export function permissionsDemo(method: string, id: string | undefined, query: URLSearchParams, body: Partial<Grant> | null) {
  grants ??= [
    { id: 'perm-1', subject: { kind: 'user', name: 'ayse' }, object: { kind: 'machine', id: first().uuid, name: first().name }, relations: ['can_console'], by: 'onur', created: new Date(Date.now() - 5 * 86400e3).toISOString() },
  ]
  if (id === 'subjects') return json({ users: ['ayse', 'deniz', 'mert', 'zeynep@ldap'], groups: ['developers', 'helpdesk'] })
  if (method === 'GET') return json({ permissions: grants.filter((g) => !query.get('kind') || (g.object.kind === query.get('kind') && (g.object.id ?? '') === (query.get('id') ?? ''))) })
  if (method === 'DELETE') {
    const n = grants.length
    grants = grants.filter((g) => g.id !== id)
    return n === grants.length ? json({ error: 'no permission ' + id }, 404) : { status: 204, body: '', type: 'application/json' }
  }
  const { subject, object, relations } = body ?? {}
  if (!subject?.name || !object?.kind || !relations?.length) return json({ error: 'choose who, what and at least one permission' }, 422)
  const old = grants.find((g) => g.id === id || (g.subject.kind === subject.kind && g.subject.name === subject.name && g.object.kind === object.kind && g.object.id === object.id))
  const next: Grant = { id: old?.id ?? `perm-new-${++seq}`, subject, object, relations, by: 'demo', created: new Date().toISOString() }
  grants = old ? grants.map((g) => (g === old ? next : g)) : [...grants, next]
  return json(next, old ? 200 : 201)
}
