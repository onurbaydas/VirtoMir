// Who is signed in. Any 401 from the API flips the app to the sign-in page.

import { api, setUnauthorizedHandler, type Domain, type MyQuota, type Role, type Session } from './api'
import { permissions, type MyAccess, type Relation } from './permissions'
import { router } from './router.svelte'

const RANK: Record<Role, number> = { member: 0, viewer: 1, operator: 2, admin: 3 }

class SessionStore {
  /** null until the first check finished. */
  info = $state<Session | null>(null)
  /** Signed in, or sign-in disabled (development mode). */
  ready = $derived(this.info !== null && (this.info.mode === 'none' || !!this.info.user))
  role = $derived<Role>(this.info?.role ?? (this.info?.mode === 'none' ? 'admin' : 'viewer'))
  /** The user's quota (ADR-0022): operators with one may create and manage their own machines. */
  quota = $state<MyQuota | null>(null)
  /** What the user may do beyond the role: project roles and permissions on single objects. */
  access = $state<MyAccess | null>(null)

  /** Whether the user may do r with a machine. */
  may(uuid: string | null | undefined, r: Relation): boolean {
    const need: Role = r === 'can_view' ? 'viewer' : r === 'can_edit' || r === 'can_delete' || r === 'can_backup' ? 'admin' : 'operator'
    return RANK[this.role] >= RANK[need] || (!!uuid && !!this.access?.machines[uuid]?.includes(r))
  }

  /** The machine the page is about: its controls follow what the user may do with it. */
  private get shown(): string | null {
    const r = router.route
    return r.name === 'machine' || r.name === 'console' ? r.uuid : null
  }

  async loadAccess() {
    try {
      this.access = this.role === 'admin' ? null : await permissions.mine()
    } catch {
      this.access = null
    }
  }

  /** May create machines: admins, and operators with a quota. */
  canCreate = $derived(this.can('admin') || (this.role === 'operator' && !!this.quota?.rule))

  /** May change settings, rename and delete d: admins, or the operator who owns it. */
  canManage(d: (Pick<Domain, 'owner'> & { uuid?: string }) | null | undefined): boolean {
    return this.can('admin') || this.may(d?.uuid ?? this.shown, 'can_edit') || (this.canCreate && !!d?.owner && d.owner === this.info?.user)
  }

  /** May delete d. */
  canDelete(d: (Pick<Domain, 'owner'> & { uuid?: string }) | null | undefined): boolean {
    return this.can('admin') || this.may(d?.uuid ?? this.shown, 'can_delete') || (this.canCreate && !!d?.owner && d.owner === this.info?.user)
  }

  /** Tooltip when canManage is false. */
  whyManage(d: Pick<Domain, 'owner'> | null | undefined): string {
    if (this.canManage(d)) return ''
    return this.canCreate ? 'Only its owner or an admin may change this machine.' : this.why('admin')
  }

  async loadQuota() {
    try {
      this.quota = await api.myQuota()
    } catch {
      this.quota = null
    }
  }

  /** Whether the signed-in user's role includes `need`. */
  /** The operating systems of single servers somebody without the admin role may look into. */
  get serversOnly(): boolean {
    return this.role !== 'admin' && !!this.access?.rules?.some((r) => r.object.kind === 'server')
  }

  /** Start and stop services, install updates, read logs and processes on one server. */
  operatesServer(id: string): boolean {
    return this.role === 'admin' || !!this.access?.rules?.some((r) => r.object.kind === 'server' && r.object.id === id && r.relations.includes('can_operate'))
  }

  can(need: Role): boolean {
    if (RANK[this.role] >= RANK[need]) return true
    return !!this.shown && need !== 'admin' && this.may(this.shown, need === 'operator' ? 'can_operate' : 'can_view')
  }

  /** Tooltip for controls the role does not allow ('' when allowed). */
  why(need: Role): string {
    return this.can(need) ? '' : `Needs the ${need} role — you are ${this.role === 'viewer' || this.role === 'member' ? `a ${this.role}` : `an ${this.role}`}.`
  }

  constructor() {
    setUnauthorizedHandler(() => {
      if (this.info?.mode === 'pam') this.info = { mode: 'pam' }
    })
  }

  async check() {
    try {
      this.info = await api.session()
    } catch {
      // 401 means "pam, not signed in"; anything else (daemon down) is retried by the caller.
      this.info = { mode: 'pam' }
    }
  }

  /** Signs in; with two-factor sign-in on, returns the pending sign-in that waits for a code. */
  async login(user: string, password: string): Promise<string | null> {
    const res = await api.login(user, password)
    if (res.needCode && res.pending) return res.pending
    this.info = res
    return null
  }

  async loginCode(pending: string, code: string) {
    this.info = await api.loginCode(pending, code)
  }

  async logout() {
    try {
      await api.logout()
    } finally {
      this.info = { mode: this.info?.mode ?? 'pam' }
    }
  }
}

export const session = new SessionStore()
