// Permissions on single objects. Mirrors internal/perm and internal/api/permissions.go.
import { api, type Role } from './api'
import { list } from './reply'

export type Relation = 'can_view' | 'can_console' | 'can_operate' | 'can_edit' | 'can_delete' | 'can_backup'
export type ObjectKind = 'machine' | 'pool' | 'network' | 'project' | 'cluster' | 'server' | 'models' | 'desktops'

export interface PermObject {
  kind: ObjectKind
  id?: string
  name?: string
}
export interface PermRule {
  object: PermObject
  relations: Relation[]
}
export interface Grant extends PermRule {
  id: string
  subject: { kind: 'user' | 'group'; name: string }
  by?: string
  created?: string
}
export interface MyAccess {
  role: Role
  rules: PermRule[]
  /** Machines of this host by UUID. */
  machines: Record<string, Relation[]>
}

const ALL: Relation[] = ['can_view', 'can_console', 'can_operate', 'can_edit', 'can_delete', 'can_backup']
export const RELATIONS_OF: Record<ObjectKind, Relation[]> = {
  machine: ALL,
  project: ALL,
  cluster: ALL,
  pool: ['can_view', 'can_edit', 'can_delete'],
  server: ['can_view', 'can_operate'],
  models: ['can_view', 'can_operate'],
  desktops: ['can_view'],
  network: ['can_view', 'can_operate', 'can_edit', 'can_delete'],
}

/** Untranslated labels; the hints say what each covers. */
export const RELATION_LABEL: Record<Relation, string> = {
  can_view: 'See',
  can_console: 'Console',
  can_operate: 'Operate',
  can_edit: 'Edit',
  can_delete: 'Delete',
  can_backup: 'Read disks (backup)',
}
export function relationHint(kind: ObjectKind, r: Relation): string {
  if (kind === 'pool') return { can_view: 'See it and its volumes', can_edit: 'Create, upload and grow volumes', can_delete: 'Delete its volumes' }[r as 'can_view'] ?? ''
  if (kind === 'server') return { can_view: 'See its system, services and updates', can_operate: 'Start and stop services, install updates, read logs and processes' }[r as 'can_view'] ?? ''
  if (kind === 'models') return { can_view: 'See which models there are', can_operate: 'Ask the models' }[r as 'can_view'] ?? ''
  if (kind === 'desktops') return 'Take a desktop of this pool'
  if (kind === 'network')
    return { can_view: 'See it and its addresses', can_operate: 'Start and stop it', can_edit: 'Change fixed addresses', can_delete: 'Delete it' }[r as 'can_view'] ?? ''
  return {
    can_view: 'See its page, metrics and settings',
    can_console: 'Open its screen and serial console',
    can_operate: 'Start, stop, change CDs, take snapshots and backups',
    can_edit: 'Change its settings, name and firewall, delete snapshots',
    can_delete: 'Delete the machine',
    can_backup: 'Read its whole disks through the backup API, for backup software',
  }[r]
}

/** Ticks or unticks a relation: operating, editing and deleting need seeing. */
export function toggled(have: Relation[], r: Relation): Relation[] {
  let next = have.includes(r) ? have.filter((x) => x !== r) : [...have, r]
  const needsView = (x: Relation) => x !== 'can_view' && x !== 'can_console' && x !== 'can_backup'
  if (r === 'can_view' && have.includes(r)) next = next.filter((x) => !needsView(x))
  else if (next.some(needsView) && !next.includes('can_view')) next.push('can_view')
  return ALL.filter((x) => next.includes(x))
}

const enc = encodeURIComponent
export const permissions = {
  list: async (o?: PermObject) =>
    list((await api.get<{ permissions?: Grant[] | null }>('/api/v1/permissions' + (o ? `?kind=${o.kind}&id=${enc(o.id ?? '')}` : ''))).permissions),
  save: (g: Omit<Grant, 'id'>) => api.post<Grant>('/api/v1/permissions', g),
  remove: (id: string) => api.delete<void>(`/api/v1/permissions/${enc(id)}`),
  subjects: async () => {
    const r = await api.get<{ users?: string[] | null; groups?: string[] | null }>('/api/v1/permissions/subjects')
    return { users: list(r.users), groups: list(r.groups) }
  },
  mine: () => api.get<MyAccess>('/api/v1/account/access'),
}
