// The demo's pretend virtomird: answers /api/v1 requests from the in-memory world. Reads come
// from world.ts; the common changes (power actions, snapshots, new machines, clones, rename,
// delete, schedules, alerts) are applied to it, everything else answers "done" without effect.

import type {
  Blueprint,
  CatalogRequest,
  LCMPlan,
  ContentHostConfig,
  ContentItem,
  ContentVersion,
  CreateSpec,
  NICSpec,
  FoundStorage,
  DeploySpec,
  DomainState,
  Job,
  PricingConfig,
  Project,
  ScheduleInfo,
  ShowbackReport,
  SnapshotInfo,
  VMwareConnection,
  VMwareInventory,
  VMwareWave,
  VNetwork,
} from '../api'
import type { DRSHostMetric, DRSMode, DRSRecommendation, DRSStatus, PlacementRule, PlacementViolation } from '../enterprise'
import type { K8sCluster, K8sNode } from '../k8s'
import type { BMHost } from '../baremetal'
import { serversDemo, type DemoOS } from './servers'
import { containersDemo, dockerOnly, engineInstalled, enginesDemo, enginesOf } from './containers'
import { archivesDemo } from './archives'
import { instantDemo } from './instant'
import { connectDemo } from './connect'
import { diagnoseDemo } from './diagnose'
import { journalDemo } from './journal'
import { attestationDemo } from './attestation'
import { nvmeExportsDemo } from './nvmeexports'
import { resilienceDemo } from './resilience'
import { businessDemo } from './business'
import { envsDemo } from './envs'
import { gitopsDemo } from './gitops'
import { workflowsDemo } from './workflows'
import { cloudOf, cloudsDemo, importsDemo } from './imports'
import { cloudHypervisors, copyToHvDemo, hypervisorsDemo, hypervisorsOf } from './hypervisors'
import { simulateSite, withSites } from './sites'
import * as w from './world'

export interface Reply {
  status: number
  body?: string
  type?: string
}

import { machineProfiles, profilesDemo } from './profiles'
import { frameworksDemo } from './frameworks'
import { accessDemo, approvalsDemo } from './approvals'
import { permissionsDemo } from './permissions'
import { rulesDemo } from './storagepolicy'
import { backendsDemo, bucketsDemo } from './buckets'
import { aclsDemo, forwardsDemo, zoneDemo } from './netextras'
import { attacksOn, trafficDemo } from './flows'
import { gpuWorkDemo } from './gpuwork'
import { desktopsDemo } from './desktops'
import { awayDemo } from './away'
import { standbyDemo } from './standby'

const json = (v: unknown, status = 200): Reply => ({ status, body: JSON.stringify(v), type: 'application/json' })
const xml = (s: string): Reply => ({ status: 200, body: s, type: 'application/xml; charset=utf-8' })
const none = (): Reply => ({ status: 204 })
const notFound = (what = 'no such API endpoint'): Reply => json({ error: what }, 404)
const DEMO_ONLY = 'Not available in the demo: this needs a real host.'

const ago = (ms: number) => new Date(Date.now() - ms).toISOString()

// ---- Catalog (ADR-0065) helpers -------------------------------------------------------------

/** Really create the ordered machine + lease (used by instant orders and by the approve job). */
function provision(r: CatalogRequest, bp?: Blueprint) {
  const b = bp ?? w.catalogBlueprints.find((x) => x.id === r.blueprintId)
  if (!b) {
    r.status = 'failed'
    r.errorMessage = `the blueprint ${r.blueprintId} was deleted before this order could be provisioned`
    return
  }
  r.status = 'provisioning'
  const m = addMachine(w.SELF.id, {
    name: r.vmName,
    os: 'ubuntu',
    state: 'running',
    vcpus: r.vcpus,
    memoryMiB: r.memoryMiB,
    diskGiB: r.diskGiB,
    profile: b.sourceType === 'image' ? 'db' : 'web',
    network: r.network || 'default',
    project: r.projectId,
  })
  r.machineUuid = m.uuid
  w.catalogLeases.push({
    requestId: r.id,
    machineUuid: m.uuid,
    projectId: r.projectId,
    expiry: new Date(Date.now() + (r.leaseDays || b.defaultLeaseDays || 30) * 86400e3).toISOString(),
    state: 'active',
    reminderSent: false,
    lastStateChange: new Date().toISOString(),
  })
  r.status = 'active'
}

const MONTH_HOURS = 732

/** A stable 0…1 fraction per machine uuid, so demo showback numbers don't jump between renders. */
function uuidFraction(uuid: string): number {
  let h = 0
  for (const ch of uuid) h = (h * 31 + ch.charCodeAt(0)) >>> 0
  return (h % 1000) / 1000
}

/** Rough per-machine usage estimate: running machines all month, idle ones a fraction. */
function runtimeHours(m: w.DemoMachine): number {
  const f = uuidFraction(m.uuid)
  return m.state === 'running' || m.state === 'blocked' || m.state === 'paused'
    ? MONTH_HOURS * (0.55 + 0.4 * f)
    : MONTH_HOURS * 0.2 * (0.4 + f)
}

const round2 = (v: number) => Math.round(v * 100) / 100

/** Escape untrusted text before it goes into the exported HTML (XSS). */
const escapeHtml = (s: string) =>
  s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;')

/** One CSV cell: quoted RFC 4180 style, and a value that would start a spreadsheet formula
 *  (= + - @ tab CR) is prefixed with an apostrophe so it can only be read as text. */
const csvCell = (v: string | number) => {
  let s = String(v)
  if (/^[=+\-@\t\r]/.test(s)) s = `'${s}`
  return `"${s.replace(/"/g, '""')}"`
}

/** Password-type answers never leave the API: every request response carries them masked,
 *  exactly like the real host renders its other secrets back to the UI. */
function maskedRequest(r: CatalogRequest): CatalogRequest {
  const fields = w.catalogBlueprints.find((x) => x.id === r.blueprintId)?.cloudInitFields ?? []
  if (!r.fieldValues || !fields.some((f) => f.type === 'password' && r.fieldValues![f.key] !== undefined)) return r
  const values: Record<string, string> = {}
  for (const [k, v] of Object.entries(r.fieldValues)) values[k] = fields.find((x) => x.key === k)?.type === 'password' ? '••••••••' : v
  return { ...r, fieldValues: values }
}

/** The checks every stored blueprint passes, so ordering can always resolve a size preset. */
function validateBlueprint(next: Blueprint): string | null {
  if (!next?.name?.trim()) return 'a blueprint needs a name'
  if (!next?.presets?.length) return 'a blueprint needs at least one size preset'
  if (next.presets.some((p) => !p?.id || !p?.name?.trim() || !(p.vcpus > 0) || !(p.memoryMiB > 0) || !(p.diskGiB > 0)))
    return 'every preset needs a name, vCPUs, memory and disk'
  if (next.defaultPresetId && !next.presets.some((p) => p.id === next.defaultPresetId))
    return 'the default preset must be one of the presets'
  if (next.maxLeaseDays && next.defaultLeaseDays && next.defaultLeaseDays > next.maxLeaseDays)
    return 'default lease days cannot exceed the maximum lease days'
  return null
}

/** The monthly showback report, computed from the demo world. */
function showback(q: URLSearchParams): Reply {
  const year = Number(q.get('year')) || new Date().getFullYear()
  const month = Number(q.get('month')) || new Date().getMonth() + 1
  const onlyProject = q.get('project') || ''
  const pc = w.pricing

  const machines = w.machines.filter((m) => !m.template && (!onlyProject || m.project === onlyProject))
  const byProject = new Map<string, w.DemoMachine[]>()
  for (const m of machines) {
    const list = byProject.get(m.project ?? '') ?? []
    list.push(m)
    byProject.set(m.project ?? '', list)
  }

  const projects = [...byProject.entries()].map(([pid, list]) => {
    const ms = list.map((m) => {
      const hours = runtimeHours(m)
      const vcpuCost = round2(hours * m.vcpus * pc.vcpuHour)
      const ramCost = round2(hours * (m.memoryMiB / 1024) * pc.ramGiBHour)
      const diskCost = round2(m.diskGiB * pc.diskGiBMonth)
      return {
        uuid: m.uuid,
        name: m.name,
        projectId: pid,
        vcpus: m.vcpus,
        memoryMiB: m.memoryMiB,
        diskGiB: m.diskGiB,
        state: m.state,
        runtimeHours: Math.round(hours),
        vcpuCost,
        ramCost,
        diskCost,
        totalCost: round2(vcpuCost + ramCost + diskCost),
      }
    })
    const sum = (pick: (x: (typeof ms)[number]) => number) => round2(ms.reduce((acc, x) => acc + pick(x), 0))
    return {
      projectId: pid,
      projectName: w.projects.find((p) => p.id === pid)?.name ?? (pid || 'No project'),
      machineCount: ms.length,
      totalVcpus: ms.reduce((acc, x) => acc + x.vcpus, 0),
      totalMemoryMiB: ms.reduce((acc, x) => acc + x.memoryMiB, 0),
      totalDiskGiB: sum((x) => x.diskGiB),
      vcpuCost: sum((x) => x.vcpuCost),
      ramCost: sum((x) => x.ramCost),
      diskCost: sum((x) => x.diskCost),
      totalCost: sum((x) => x.totalCost),
      machines: ms,
    }
  })
  const rep: ShowbackReport = {
    period: `${year}-${String(month).padStart(2, '0')}`,
    year,
    month,
    generatedAt: new Date().toISOString(),
    currency: pc.currency,
    pricing: pc,
    totalCost: round2(projects.reduce((acc, p) => acc + p.totalCost, 0)),
    totalMachines: machines.length,
    projects,
  }

  const format = (q.get('format') || 'json').toLowerCase()
  // Money formatted with the configured pricing currency symbol, not a fixed USD locale.
  const money = (v: number) => `${escapeHtml(pc.currency)}${v.toFixed(2)}`
  if (format === 'csv') {
    const lines = ['project,machine,project name,vcpus,memory MiB,disk GiB,state,runtime hours,vCPU cost,ram cost,disk cost,total cost']
    for (const p of rep.projects) for (const m of p.machines) lines.push([p.projectId, m.name, p.projectName, m.vcpus, m.memoryMiB, m.diskGiB, m.state, m.runtimeHours, m.vcpuCost, m.ramCost, m.diskCost, m.totalCost].map(csvCell).join(','))
    const csv = lines.join('\n')
    return { status: 200, body: csv, type: 'text/csv; charset=utf-8' }
  }
  if (format === 'html') {
    const rows = rep.projects
      .map((p) => `<tr><td>${escapeHtml(p.projectName)}</td><td>${p.machineCount}</td><td>${money(p.totalCost)}</td></tr>`)
      .join('')
    const html = `<!doctype html><html><head><meta charset="utf-8"><title>Showback ${escapeHtml(rep.period)}</title></head>
<body style="font:14px system-ui;margin:2rem"><h1>Showback ${escapeHtml(rep.period)}</h1><p>${rep.totalMachines} machines · total ${money(rep.totalCost)}</p>
<table border="1" cellpadding="6" style="border-collapse:collapse"><tr><th>Project</th><th>Machines</th><th>Cost</th></tr>${rows}</table></body></html>`
    return { status: 200, body: html, type: 'text/html; charset=utf-8' }
  }
  return json(rep)
}

const oidcCallback = () => `${typeof location === 'undefined' ? 'https://demo.virtomir' : location.origin}/api/v1/auth/oidc/callback`

// ---- Settings the demo keeps while the page is open ----------------------------------------

/** Backup software reading a machine right now. */
const demoSessions = [
  {
    id: 'demo-session', machine: 'web-01', uuid: '4f1c2a7e-9b3d-4c21-8e5f-0a1b2c3d4e01', client: 'bareos', started: ago(4 * 60e3), expires: ago(-26 * 60e3), live: true,
    consistency: 'frozen', incremental: true, from: 'client-bareos-20261221-010000.000', checkpoint: 'client-bareos-20261222-010000.000', disks: [{ target: 'vda', sizeBytes: 42949672960 }],
  },
]
const settings = {
  quotas: [
    { kind: 'group', name: 'ml-team', machines: 6, vcpus: 48, memoryMiB: 196608, diskGiB: 2000 },
    { kind: 'user', name: 'deniz', machines: 3, vcpus: 24, memoryMiB: 65536, diskGiB: 500 },
  ] as unknown[],
  backupDir: '/var/lib/virtomir/backups',
  offsite: { repository: 's3:https://s3.eu-central-1.wasabisys.com/acme-vm-backups', password: '••••••••', env: { AWS_ACCESS_KEY_ID: '••••••••', AWS_SECRET_ACCESS_KEY: '••••••••' }, afterScheduled: true, keepDaily: 14, keepWeekly: 8, keepMonthly: 12, limitUploadKiB: 51200 } as Record<string, unknown>,
  signin: {
          ldap: { enabled: true, url: 'ldaps://dc01.example.com', startTLS: false, insecureSkipVerify: false, bindDN: 'CN=virtomir,OU=Service,DC=example,DC=com', bindPassword: '••••••••', userBase: 'OU=Staff,DC=example,DC=com', userFilter: '(sAMAccountName=%s)', groupAttr: 'memberOf', roles: { admin: ['VirtoMir-Admins'], operator: ['VirtoMir-Operators'], viewer: ['Domain Users'] } },
          oidc: { enabled: true, label: 'Sign in with Keycloak', issuer: 'https://sso.example.com/realms/company', clientId: 'virtomir', clientSecret: '••••••••', usernameClaim: 'preferred_username', groupsClaim: 'groups', roles: { admin: ['virtomir-admins'], operator: [], viewer: [] } },
        } as Record<string, unknown>,
}

/** A new pool, as the host would list it; an error reply when it cannot be made. */
function addPool(spec?: { name?: string; type?: string; path?: string; source?: string; host?: string; export?: string; target?: string }): Reply | undefined {
  const name = spec?.name?.trim() ?? ''
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(name)) return json({ error: 'give the pool a name: letters, digits, ".", "_" or "-"' }, 422)
  if (w.pools.some((p) => p.name === name)) return json({ error: `a pool named ${name} already exists` }, 409)
  const type = spec?.type ?? 'dir'
  const cap = type === 'dir' ? 3.6e12 : 8e12
  if (type === 'btrfs' || type === 'cephfs' || type === 'linstor') {
    w.pools.push({
      name, uuid: newUUID(), type: type === 'linstor' ? 'linstor' : 'dir', active: true, autostart: true, volumes: 0,
      path: type === 'btrfs' ? spec?.path : type === 'cephfs' ? `/srv/virtomir/${name}` : `/dev/virtomir/${name}`,
      source: type === 'linstor' ? `virtomir-${name}` : undefined, fileSystem: type === 'linstor' ? undefined : type,
      capacityBytes: cap, allocationBytes: 0, availableBytes: cap,
    })
    return undefined
  }
  w.pools.push({
    name, uuid: newUUID(), type, active: true, autostart: true, volumes: 0,
    path: type === 'dir' || type === 'netfs' ? spec?.path || `/var/lib/libvirt/${name}` : undefined,
    source: type === 'netfs' ? `${spec?.host}:${spec?.export}` : spec?.target || spec?.source,
    capacityBytes: cap, allocationBytes: 0, availableBytes: cap,
  })
  return undefined
}

function addNetwork(spec?: { name?: string; mode?: string; subnet?: string; bridge?: string; dhcp?: boolean; vni?: number; encrypted?: boolean }): Reply | undefined {
  const name = spec?.name?.trim() ?? ''
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(name)) return json({ error: 'give the network a name: letters, digits, ".", "_" or "-"' }, 422)
  if (w.networks.some((n) => n.name === name)) return json({ error: `a network named ${name} already exists` }, 409)
  const n = w.networks.length
  w.networks.push({
    name, uuid: newUUID(), active: true, autostart: true, persistent: true, mode: spec?.mode ?? 'nat',
    bridge: spec?.bridge || (spec?.mode === 'vxlan' ? `vxbr${spec.vni}` : `virbr${n}`), subnet: spec?.subnet, vni: spec?.vni, encrypted: spec?.encrypted,
    ...(spec?.mode === 'vxlan' ? { peers: w.HOSTS.slice(1).map((_, i) => `10.20.0.1${i + 2}`) } : {}),
    usedBy: [],
    dhcpHosts: [],
  } satisfies VNetwork)
  return undefined
}

// ---- Host chores VirtoMir does itself ---------------------------------------------------------

const setup = {
  features: {
    offsite: { title: 'Off-site copies (restic)', installed: true },
    borg: { title: 'Off-site copies (BorgBackup)', installed: true },
    rclone: { title: 'Off-site copies (rclone)', installed: true },
    physnet: { title: 'BGP / EVPN routing (FRR)', installed: true },
    baremetal: { title: 'Network installs (dnsmasq + iPXE)', installed: false },
    ceph: { title: 'Ceph (cephadm + podman)', installed: true },
    docker: { title: 'Docker', installed: true },
    podman: { title: 'Podman', installed: true },
    snmp: { title: 'SNMP (Net-SNMP)', installed: false },
  } as Record<string, { title: string; installed: boolean }>,
  watchdog: false,
}

function installFeature(name: string, host: w.DemoHost): Reply {
  const f = setup.features[name]
  if (!f) return json({ error: `VirtoMir does not know how to set up ${name}` }, 404)
  return json(job('setup', `Install ${f.title}`, 3000, () => {
    f.installed = true
    if (name === 'docker' || name === 'podman') engineInstalled(enginesOf(host.id, host.id === w.SELF.id), name)
    return name
  }), 202)
}

// ---- Storage found on the network ----------------------------------------------------------

const SMB_SHARES = ['vm-store', 'iso-library']

/** What a scan of the demo's networks finds; the SMB server lists its shares after a sign-in. */
function demoFoundStorage(req?: { server?: string; username?: string; password?: string }): FoundStorage[] {
  const poolFor = (source: string) => w.pools.find((p) => p.source === source)?.name
  const smb = (name: string): FoundStorage => ({ kind: 'smb', server: '10.20.0.40', host: 'files.lan', name, pool: poolFor(`//10.20.0.40/${name}`) })
  if (req?.server === '10.20.0.40') return req.username && req.password ? SMB_SHARES.map(smb) : [{ kind: 'smb', server: '10.20.0.40', host: 'files.lan', name: '', needsAuth: true }]
  return [
    { kind: 'nfs', server: '10.20.0.30', host: 'nas.lan', name: '/export/vms', detail: 'rw, no_root_squash', pool: 'nas-nfs' },
    { kind: 'nfs', server: '10.20.0.30', host: 'nas.lan', name: '/export/backup', detail: 'rw', pool: poolFor('10.20.0.30:/export/backup') },
    { kind: 'iscsi', server: '10.20.0.50', host: 'san.lan', name: 'iqn.2005-10.org.freenas.ctl:vm-lun0', portals: ['10.20.0.50:3260', '10.21.0.50:3260'], sizeBytes: 4e12, pool: poolFor('iqn.2005-10.org.freenas.ctl:vm-lun0') },
    { kind: 'smb', server: '10.20.0.40', host: 'files.lan', name: '', needsAuth: true },
  ]
}

function connectFoundStorage(req?: { kind?: string; server?: string; name?: string; username?: string; password?: string; everywhere?: boolean }): Reply {
  if (!req?.kind || !req.name) return json({ error: 'choose what to connect' }, 422)
  if (req.kind === 'smb' && !(req.username && req.password)) return json({ error: 'this share needs a user name and password' }, 422)
  const source = req.kind === 'nfs' ? `${req.server}:${req.name}` : req.kind === 'smb' ? `//${req.server}/${req.name}` : req.name
  const existing = w.pools.find((p) => p.source === source)
  if (existing) return json({ pool: existing.name })
  const base = (req.kind + '-' + (req.name.split(/[/:]/).filter(Boolean).pop() ?? 'storage')).toLowerCase().replace(/[^a-z0-9-]/g, '-')
  let name = base
  for (let i = 2; w.pools.some((p) => p.name === name); i++) name = `${base}-${i}`
  const cap = req.kind === 'iscsi' ? 4e12 : 8e12
  w.pools.push({
    name, uuid: newUUID(), source, active: true, autostart: true, volumes: 0,
    type: req.kind === 'iscsi' ? 'iscsi' : 'netfs', origin: req.kind === 'smb' ? 'smb' : undefined,
    path: req.kind === 'iscsi' ? undefined : `/mnt/${name}`,
    capacityBytes: cap, allocationBytes: cap * 0.1, availableBytes: cap * 0.9,
  })
  return json({ pool: name, results: req.everywhere ? w.HOSTS.map((h) => ({ host: h.name, ok: true })) : undefined })
}

// ---- DRS (computed from the same simulated load the Overview tiles show) ----------------------

const drsConfig: { mode: DRSMode; thresholdStdDev: number } = { mode: 'manual', thresholdStdDev: 15 }
/** Machines DRS is moving right now: no second recommendation for them until the move ends. */
const drsMoving = new Set<string>()

const isRunning = (m: w.DemoMachine) => m.state === 'running' || m.state === 'blocked' || m.state === 'shutting-down'
const round1 = (v: number) => Math.round(v * 10) / 10

function drsHostMetrics(): DRSHostMetric[] {
  return w.HOSTS.map((h) => {
    const snap = w.snapshotOf(h)
    const vms = w.onHost(h.id)
    return {
      id: h.id,
      name: h.name,
      reachable: true,
      cpuPct: round1(snap.host.cpuPercent),
      memPct: round1((snap.host.memUsedKiB / snap.host.memTotalKiB) * 100),
      memUsedB: snap.host.memUsedKiB * 1024,
      memTotalB: snap.host.memTotalKiB * 1024,
      vmCount: vms.length,
    }
  })
}

const stdDev = (xs: number[]) => {
  const mean = xs.reduce((a, b) => a + b, 0) / xs.length
  return Math.sqrt(xs.reduce((a, x) => a + (x - mean) ** 2, 0) / xs.length)
}

function drsRecommendations(hosts: DRSHostMetric[], maxDev: number): DRSRecommendation[] {
  const recs: DRSRecommendation[] = []
  const byId = new Map(hosts.map((h) => [h.id, h]))
  const load = (h: DRSHostMetric) => h.cpuPct + h.memPct
  const rec = (m: w.DemoMachine, target: DRSHostMetric, priority: number, reason: string, gain: number): DRSRecommendation => ({
    id: `drs-${m.uuid}-${m.host}-${target.id}`,
    priority,
    domainUuid: m.uuid,
    domainName: m.name,
    sourceHostId: m.host,
    sourceName: byId.get(m.host)?.name ?? m.host,
    targetHostId: target.id,
    targetName: target.name,
    reason,
    expectedGain: gain,
    createdAt: new Date().toISOString(),
  })
  const movable = (m: w.DemoMachine) => isRunning(m) && !drsMoving.has(m.uuid)
  const fits = (m: w.DemoMachine, h: DRSHostMetric) => h.id !== m.host && demoPlacementCheck(m.uuid, h.id).hard.length === 0
  // 1. Placement rules that are broken come first.
  for (const v of getDemoViolations()) {
    const m = v.domainUuids.map((u) => w.byUUID(u)).filter((x): x is w.DemoMachine => !!x && movable(x)).pop()
    if (!m || recs.some((r) => r.domainUuid === m.uuid)) continue
    // Only a host that leaves no rule of this machine broken (a soft rule too) fixes it.
    const target = hosts.filter((h) => fits(m, h) && demoPlacementCheck(m.uuid, h.id).soft.length === 0).sort((a, b) => load(a) - load(b))[0]
    if (target) recs.push(rec(m, target, v.hard ? 5 : 2, `Placement rule "${v.ruleName}" is broken: moving ${m.name} to ${target.name} fixes it.`, 15))
  }
  // 2. Then the load skew between the busiest and the idlest host.
  if (maxDev > drsConfig.thresholdStdDev) {
    const sorted = [...hosts].sort((a, b) => load(b) - load(a))
    const busy = sorted[0]
    const idle = sorted[sorted.length - 1]
    const candidates = w
      .onHost(busy.id)
      .filter((m) => movable(m) && !m.template && !recs.some((r) => r.domainUuid === m.uuid) && fits(m, idle))
      .sort((a, b) => b.memoryMiB - a.memoryMiB)
    const m = candidates[0]
    if (m && busy.id !== idle.id)
      recs.push(
        rec(m, idle, maxDev > 25 ? 4 : 3, `Cluster skew: ${busy.name} is the busiest host (CPU ${busy.cpuPct.toFixed(1)}%, RAM ${busy.memPct.toFixed(1)}%) while ${idle.name} is the idlest (CPU ${idle.cpuPct.toFixed(1)}%, RAM ${idle.memPct.toFixed(1)}%).`, round1(Math.min(25, maxDev * 0.7))),
      )
  }
  return recs
}

function demoDRS(): DRSStatus {
  const hosts = drsHostMetrics()
  const cpuStdDev = stdDev(hosts.map((h) => h.cpuPct))
  const memStdDev = stdDev(hosts.map((h) => h.memPct))
  const maxDev = Math.max(cpuStdDev, memStdDev)
  return {
    enabled: true,
    mode: drsConfig.mode,
    balanceScore: round1(Math.max(0, Math.min(100, 100 - maxDev * 2))),
    cpuStdDev: round1(cpuStdDev),
    memStdDev: round1(memStdDev),
    thresholdStdDev: drsConfig.thresholdStdDev,
    lastEvaluationTime: new Date().toISOString(),
    hosts,
    recommendations: drsRecommendations(hosts, maxDev),
    rules: demoPlacementRules.map((r) => ({
      id: r.id,
      name: r.name,
      kind: r.kind === 'vm_host' ? 'vm_host_affinity' : r.kind,
      enabled: r.enabled,
      mandatory: r.strength === 'must',
      domains: r.domains,
      targetHost: r.hosts?.[0],
    })),
  }
}

/** Applies a recommendation the way the daemon does: a live migration, followed as a job. */
function applyDRS(id: string): Reply {
  const r = demoDRS().recommendations.find((x) => x.id === id)
  if (!r) return json({ error: 'recommendation not found or already applied' }, 404)
  const m = w.byUUID(r.domainUuid)
  if (!m) return notFound('no such machine')
  drsMoving.add(m.uuid)
  const j = job('move', `Live-migrate ${m.name} to ${r.targetName}`, 6000, () => {
    m.host = r.targetHostId
    drsMoving.delete(m.uuid)
  })
  return json({ message: `Live migration of ${m.name} to ${r.targetName} started on ${r.sourceName}`, recommendation: r, job: j }, 202)
}

// ---- Background jobs ------------------------------------------------------------------------

const jobs = new Map<string, Job>()
let siem: Record<string, unknown> = { enabled: false, target: '', facility: 1, tag: 'virtomir', hostname: '' }
const zfsReplicas = [
  {
    uuid: '7d2e4c10-3b5a-4f6e-9c81-5a6b7c8d9e10', name: 'intranet-01', sourceId: w.HOSTS[1].id, sourceName: w.HOSTS[1].name,
    disks: [{ dev: 'vda', path: '/dev/zvol/tank/vms/intranet-01', dataset: 'tank/dr/intranet-01', task: 'rep-demo00000002', snapshot: 'virtomir-rep-demo', synced: new Date(Date.now() - 9 * 60e3).toISOString() }],
    missing: [], updated: new Date(Date.now() - 9 * 60e3).toISOString(), source: 'running', here: false, reversed: false,
  },
]
let snmp = { enabled: false, community: '', from: '' }
const snmpReply = () => ({ ...snmp, installed: setup.features.snmp.installed, connected: snmp.enabled, engineId: '0x80001f8804766972746f6d69722d68762d3031', root: '.1.3.6.1.4.1.8072.9999.9999.8420', ...(snmp.enabled && snmp.community ? { listen: '10.20.0.11' } : {}) })
let heartbeat: Record<string, unknown> = { enabled: false, url: '' }

let jobSeq = 0
let reqSeq = 0

/** A job that finishes after ms, running done() at the end (e.g. adding the cloned machine). */
function job(kind: string, title: string, ms: number, done?: () => string | void): Job {
  const j: Job = { id: `job-${++jobSeq}`, kind, title, state: 'running', message: 'Working…', started: new Date().toISOString() }
  jobs.set(j.id, j)
  setTimeout(() => {
    try {
      const result = done?.()
      Object.assign(j, { state: 'succeeded', message: 'Done', finished: new Date().toISOString(), result: result || undefined })
    } catch (e) {
      Object.assign(j, { state: 'failed', message: e instanceof Error ? e.message : String(e), finished: new Date().toISOString() })
    }
  }, ms)
  return j
}

// ---- Placement rules & fault domains (ADR-0062) ---------------------------------------------

export let demoPlacementRules: PlacementRule[] = [
  {
    id: 'a1b2c3d4e5f60001',
    name: 'Separate web frontends',
    kind: 'vm_anti_affinity',
    enabled: true,
    strength: 'must',
    domains: ['4f1c2a7e-9b3d-4c21-8e5f-0a1b2c3d4e01', '4f1c2a7e-9b3d-4c21-8e5f-0a1b2c3d4e02'],
  },
  {
    id: 'a1b2c3d4e5f60002',
    name: 'Keep ERP off hv-01',
    kind: 'vm_host',
    enabled: true,
    strength: 'must',
    exclude: true,
    hosts: [w.HOSTS[0].id],
    domains: ['9c8d7e6f-5a4b-4c3d-8e2f-9a8b7c6d5e03'],
  },
  {
    id: 'a1b2c3d4e5f60003',
    name: 'Prefer databases on hv-02',
    kind: 'vm_host',
    enabled: true,
    strength: 'should',
    exclude: false,
    hosts: [w.HOSTS[1].id],
    domains: ['4f1c2a7e-9b3d-4c21-8e5f-0a1b2c3d4e03'],
  },
]

export let demoHostLabels: Record<string, Record<string, string>> = {
  [w.HOSTS[0].id]: { rack: 'r1', site: 'ankara' },
  [w.HOSTS[1].id]: { rack: 'r1', site: 'ankara' },
  [w.HOSTS[2].id]: { rack: 'r2', site: 'istanbul' },
}

// What a rule counts as one place: the host, or the value of the label it names.
const demoPlace = (r: PlacementRule, host: string) => (r.across && demoHostLabels[host]?.[r.across] ? `${r.across} ${demoHostLabels[host][r.across]}` : `host ${host}`)

export function getDemoViolations(): PlacementViolation[] {
  const violations: PlacementViolation[] = []
  const runningVMs = w.machines.filter((m) => m.state === 'running' || m.state === 'blocked' || m.state === 'shutting-down')
  const vmsByUUID = new Map(runningVMs.map((m) => [m.uuid, m]))

  for (const r of demoPlacementRules) {
    if (!r.enabled) continue
    const hard = r.strength === 'must'

    switch (r.kind) {
      case 'vm_anti_affinity': {
        const hostVMs = new Map<string, string[]>()
        for (const u of r.domains) {
          const m = vmsByUUID.get(u)
          if (m) {
            const list = hostVMs.get(demoPlace(r, m.host)) || []
            list.push(u)
            hostVMs.set(demoPlace(r, m.host), list)
          }
        }
        for (const [place, vms] of hostVMs.entries()) {
          if (vms.length > 1) {
            violations.push({
              ruleId: r.id,
              ruleName: r.name,
              kind: r.kind,
              hard,
              domainUuids: vms,
              hostId: vmsByUUID.get(vms[0])!.host,
              message: `anti-affinity rule "${r.name}" violated: multiple VMs (${vms.join(', ')}) are running on ${place}`,
            })
          }
        }
        break
      }
      case 'vm_affinity': {
        const running = r.domains.filter((u) => vmsByUUID.has(u))
        const hosts = new Set(running.map((u) => vmsByUUID.get(u)!.host))
        if (new Set([...hosts].map((h) => demoPlace(r, h))).size > 1) {
          violations.push({
            ruleId: r.id,
            ruleName: r.name,
            kind: r.kind,
            hard,
            domainUuids: running,
            hostId: '',
            message: `affinity rule "${r.name}" violated: VMs (${running.join(', ')}) are spread across multiple hosts (${[...hosts].join(', ')})`,
          })
        }
        break
      }
      case 'vm_host': {
        for (const u of r.domains) {
          const m = vmsByUUID.get(u)
          if (!m) continue
          if (r.exclude) {
            if (r.hosts?.includes(m.host)) {
              violations.push({
                ruleId: r.id,
                ruleName: r.name,
                kind: r.kind,
                hard,
                domainUuids: [u],
                hostId: m.host,
                message: `vm-host rule "${r.name}" violated: VM ${u} is running on excluded host ${m.host}`,
              })
            }
          } else {
            if (r.hosts && !r.hosts.includes(m.host)) {
              violations.push({
                ruleId: r.id,
                ruleName: r.name,
                kind: r.kind,
                hard,
                domainUuids: [u],
                hostId: m.host,
                message: `vm-host rule "${r.name}" violated: VM ${u} is on host ${m.host}, which is not in allowed hosts (${r.hosts.join(', ')})`,
              })
            }
          }
        }
        break
      }
    }
  }

  return violations
}

export function demoPlacementCheck(domainUuid: string, targetHost: string): { ok: boolean; hard: string[]; soft: string[] } {
  const hard: string[] = []
  const soft: string[] = []
  const runningVMs = w.machines.filter((m) => m.state === 'running' || m.state === 'blocked' || m.state === 'shutting-down')
  const vmsByUUID = new Map(runningVMs.map((m) => [m.uuid, m]))

  for (const r of demoPlacementRules) {
    if (!r.enabled || !r.domains.includes(domainUuid)) continue
    const isHard = r.strength === 'must'

    switch (r.kind) {
      case 'vm_anti_affinity': {
        const conflicting: string[] = []
        for (const u of r.domains) {
          const other = vmsByUUID.get(u)?.host
          if (u !== domainUuid && other && demoPlace(r, other) === demoPlace(r, targetHost)) {
            conflicting.push(u)
          }
        }
        if (conflicting.length > 0) {
          const msg = `anti-affinity rule "${r.name}": placing ${domainUuid} on host ${targetHost} conflicts with ${conflicting.join(', ')} already on that host`
          if (isHard) hard.push(msg)
          else soft.push(msg)
        }
        break
      }
      case 'vm_affinity': {
        const others = r.domains.filter((u) => u !== domainUuid && vmsByUUID.has(u))
        const otherHosts = new Set(others.map((u) => vmsByUUID.get(u)!.host).filter((h) => demoPlace(r, h) !== demoPlace(r, targetHost)))
        if (otherHosts.size > 0) {
          const msg = `affinity rule "${r.name}": placing ${domainUuid} on host ${targetHost} separates it from other hosts (${[...otherHosts].join(', ')})`
          if (isHard) hard.push(msg)
          else soft.push(msg)
        }
        break
      }
      case 'vm_host': {
        if (r.exclude) {
          if (r.hosts?.includes(targetHost)) {
            const msg = `vm-host rule "${r.name}": host ${targetHost} is excluded for VM ${domainUuid}`
            if (isHard) hard.push(msg)
            else soft.push(msg)
          }
        } else {
          if (r.hosts && !r.hosts.includes(targetHost)) {
            const msg = `vm-host rule "${r.name}": host ${targetHost} is not in allowed hosts (${r.hosts?.join(', ')}) for VM ${domainUuid}`
            if (isHard) hard.push(msg)
            else soft.push(msg)
          }
        }
        break
      }
    }
  }

  return { ok: hard.length === 0, hard, soft }
}

// ---- VMware demo state ----------------------------------------------------------------------

let demoConnection: VMwareConnection = {
  url: 'https://vcenter.demo.internal',
  username: 'administrator@vsphere.local',
  password: '••••••••',
  thumbprint: 'AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD',
  insecure: true,
}

const demoLibrary: import('../api').VMwareLibraryItem[] = [
  { id: 'lib-1', name: 'ubuntu-24.04-golden', library: 'Company images', sizeBytes: 3.2 * 1024 ** 3 },
  { id: 'lib-2', name: 'win2022-base', library: 'Company images', sizeBytes: 11 * 1024 ** 3, blocked: 'It is a VM template: import it from the list of machines.' },
]
const demoInventory: VMwareInventory = {
  datacenters: [{ name: 'Datacenter-Frankfurt' }, { name: 'Datacenter-Dublin' }],
  hosts: [
    { name: 'esx-fra-01.corp', datacenter: 'Datacenter-Frankfurt' },
    { name: 'esx-dub-01.corp', datacenter: 'Datacenter-Dublin' },
  ],
  vms: [
    {
      id: 'vm-101',
      name: 'web-frontend',
      datacenter: 'Datacenter-Frankfurt',
      host: 'esx-fra-01.corp',
      powerState: 'off',
      vcpus: 2,
      memoryMiB: 4096,
      guestOs: 'Ubuntu Linux (64-bit)',
      disks: [{ datastore: 'datastore1', capacityBytes: 25 * 1024 ** 3 }],
      nics: [{ network: 'VM Network', mac: '00:50:56:01:01:01' }],
    },
    {
      id: 'vm-102',
      name: 'api-backend',
      datacenter: 'Datacenter-Frankfurt',
      host: 'esx-fra-01.corp',
      powerState: 'off',
      vcpus: 4,
      memoryMiB: 8192,
      guestOs: 'Debian GNU/Linux 12 (64-bit)',
      disks: [{ datastore: 'datastore1', capacityBytes: 40 * 1024 ** 3 }],
      nics: [{ network: 'prod-web', mac: '00:50:56:01:01:02' }],
    },
    {
      id: 'vm-103',
      name: 'db-primary',
      datacenter: 'Datacenter-Frankfurt',
      host: 'esx-fra-01.corp',
      powerState: 'on',
      vcpus: 8,
      memoryMiB: 16384,
      guestOs: 'Red Hat Enterprise Linux 9 (64-bit)',
      disks: [{ datastore: 'datastore2', capacityBytes: 100 * 1024 ** 3 }],
      nics: [{ network: 'prod-web', mac: '00:50:56:01:01:03' }],
    },
    {
      id: 'vm-105',
      name: 'legacy-erp',
      datacenter: 'Datacenter-Frankfurt',
      host: 'esx-fra-01.corp',
      powerState: 'on',
      vcpus: 4,
      memoryMiB: 8192,
      guestOs: 'Microsoft Windows Server 2016 (64-bit)',
      disks: [{ datastore: 'datastore2', capacityBytes: 80 * 1024 ** 3 }],
      nics: [{ network: 'prod-web', mac: '00:50:56:01:01:05' }],
      whyOff: 'it has snapshots, which change tracking cannot start with (delete them to migrate it while it runs)',
    },
    {
      id: 'vm-106',
      name: 'tpl-debian-12',
      datacenter: 'Datacenter-Frankfurt',
      host: 'esx-fra-01.corp',
      powerState: 'off',
      template: true,
      vcpus: 2,
      memoryMiB: 2048,
      guestOs: 'Debian GNU/Linux 12 (64-bit)',
      disks: [{ datastore: 'datastore1', capacityBytes: 10 * 1024 ** 3 }],
      nics: [{ network: 'prod-web', mac: '00:50:56:01:01:06' }],
    },
    {
      id: 'vm-104',
      name: 'win-dc-01',
      datacenter: 'Datacenter-Dublin',
      host: 'esx-dub-01.corp',
      powerState: 'off',
      vcpus: 4,
      memoryMiB: 8192,
      guestOs: 'Microsoft Windows Server 2022 (64-bit)',
      disks: [{ datastore: 'datastore3', capacityBytes: 50 * 1024 ** 3 }],
      nics: [{ network: 'VM Network', mac: '00:50:56:02:01:01' }],
    },
    {
      id: 'vm-105',
      name: 'monitoring-node',
      datacenter: 'Datacenter-Dublin',
      host: 'esx-dub-01.corp',
      powerState: 'suspended',
      vcpus: 2,
      memoryMiB: 4096,
      guestOs: 'CentOS 7 (64-bit)',
      disks: [{ datastore: 'datastore3', capacityBytes: 20 * 1024 ** 3 }],
      nics: [{ network: 'VM Network', mac: '00:50:56:02:01:02' }],
    },
  ],
}

let demoWaves: VMwareWave[] = []

// ---- Machines -------------------------------------------------------------------------------

const ACTION_RESULT: Record<string, { via?: DomainState; to: DomainState; ms: number }> = {
  start: { to: 'running', ms: 1500 },
  shutdown: { via: 'shutting-down', to: 'shutoff', ms: 3500 },
  'force-off': { to: 'shutoff', ms: 500 },
  pause: { to: 'paused', ms: 400 },
  resume: { to: 'running', ms: 400 },
  reboot: { to: 'running', ms: 2500 },
  reset: { to: 'running', ms: 800 },
  save: { to: 'shutoff', ms: 2500 },
}

function act(m: w.DemoMachine, action: string): Reply {
  const r = ACTION_RESULT[action]
  if (!r) return json({ error: `unknown action ${action}` }, 400)
  if (m.template && action === 'start') return json({ error: `${m.name} is a template; deploy a machine from it instead.` }, 409)
  if (r.via) m.state = r.via
  setTimeout(() => (m.state = r.to), r.ms)
  return none()
}

let macSeq = 0x40
// getRandomValues, not randomUUID: the latter exists only in secure contexts (a demo served over plain http has none).
const newUUID = () => {
  const b = crypto.getRandomValues(new Uint8Array(16))
  b[6] = (b[6] & 0x0f) | 0x40
  b[8] = (b[8] & 0x3f) | 0x80
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('')
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`
}

function addMachine(host: string, from: Partial<w.DemoMachine> & { name: string }): w.DemoMachine {
  const m: w.DemoMachine = {
    uuid: newUUID(),
    host,
    os: 'ubuntu',
    state: 'shutoff',
    vcpus: 2,
    memoryMiB: 2048,
    diskGiB: 20,
    autostart: false,
    profile: 'light',
    network: 'default',
    mac: `52:54:00:3a:12:${(macSeq++).toString(16).padStart(2, '0')}`,
    firmware: 'uefi',
    secureBoot: false,
    display: 'vnc',
    cpu: 0,
    cpuTimeNs: 0,
    memUsedFrac: 0.3,
    snapshots: [],
    firewall: { enabled: false, defaultIn: 'accept', defaultOut: 'accept', antiSpoof: true, rules: [], adapters: ['vnet9'] },
    qemuArgs: { args: [], env: {} },
    ...from,
  }
  w.machines.push(m)
  return m
}

function domainRoute(host: w.DemoHost, method: string, rest: string[], q: URLSearchParams, body: any): Reply {
  const m = w.byUUID(rest[0])
  if (!m || m.host !== host.id) return notFound('no such machine')
  const sub = rest.slice(1).join('/')
  const op = `${method} ${sub}`

  switch (true) {
    case op === 'GET ':
      return json(w.detail(m))
    case op === 'GET xml':
      return xml(w.domainXML(m))
    case op === 'PUT xml':
      return json({ appliesOnNextBoot: m.state === 'running' })
    case op === 'GET settings':
      return json(w.settings(m))
    case op === 'GET guest':
      return json(
        m.state !== 'running'
          ? { connected: false, os: '', users: [], filesystems: [] }
          : {
              connected: true,
              os: m.os === 'windows' ? 'Microsoft Windows Server 2025 Standard' : 'Ubuntu 24.04.3 LTS',
              kernel: m.os === 'windows' ? '10.0.26100' : '6.8.0-85-generic',
              hostname: m.name,
              timezone: 'UTC',
              users: [m.os === 'windows' ? 'Administrator' : 'ubuntu'],
              filesystems: [{ mountpoint: m.os === 'windows' ? 'C:\\' : '/', type: m.os === 'windows' ? 'NTFS' : 'ext4', totalBytes: m.diskGiB * 2 ** 30, usedBytes: m.diskGiB * 0.37 * 2 ** 30 }],
            },
      )
    case op === 'POST guest/password':
      return none()
    case op === 'POST guest/exec':
    case op === 'GET guest/files':
    case op === 'PUT guest/files':
      return json({ error: 'The demo has no real machine inside: running programs and copying files needs a real host.' }, 422)
    case op === 'POST settings/preview': {
      const before = w.domainXML(m)
      const after = before
        .replace(/<vcpu placement='static'>\d+<\/vcpu>/, `<vcpu placement='static'>${body?.vcpus ?? m.vcpus}</vcpu>`)
        .replace(/<memory unit='KiB'>\d+<\/memory>/, `<memory unit='KiB'>${(body?.memoryMiB ?? m.memoryMiB) * 1024}</memory>`)
        .replace(/<currentMemory unit='KiB'>\d+<\/currentMemory>/, `<currentMemory unit='KiB'>${(body?.currentMemoryMiB ?? m.memoryMiB) * 1024}</currentMemory>`)
      return json({ before, after })
    }
    case op === 'PUT settings': {
      const live = m.state === 'running'
      if (body?.title !== undefined) m.title = body.title || undefined
      if (body?.description !== undefined) m.description = body.description || undefined
      const changed: string[] = []
      if (body?.vcpus && body.vcpus !== m.vcpus) (m.vcpus = body.vcpus), changed.push('vCPUs')
      if (body?.memoryMiB && body.memoryMiB !== m.memoryMiB) (m.memoryMiB = body.memoryMiB), changed.push('memory')
      return json({ appliesOnNextBoot: false, appliedLive: live ? changed : [], liveErrors: [] })
    }
    case op === 'GET container':
      return m.container ? json(m.container) : json({ error: `${m.name} is a virtual machine, not a container.` }, 409)
    case op === 'PUT container': {
      if (!m.container) return json({ error: `${m.name} is a virtual machine, not a container.` }, 409)
      const later = m.container.nesting !== body.nesting || JSON.stringify(m.container.app) !== JSON.stringify(body.app)
      m.container = { ...m.container, ...body }
      ;[m.vcpus, m.memoryMiB] = [body.cpus, body.memoryMiB]
      return json({ appliesOnNextBoot: later && m.state === 'running' })
    }
    case op === 'GET container/log':
      return { status: 200, type: 'text/plain; charset=utf-8', body: m.state === 'running' ? `[notice] 1#1: ${m.container?.image ?? 'app'} started\n[notice] 1#1: ready for connections\n` : '' }
    case op === 'GET snapshots':
      return json({ snapshots: m.snapshots })
    case op === 'POST snapshots': {
      const name = (body?.name as string) || `snap-${new Date().toISOString().slice(0, 16).replace(/[-:T]/g, '')}`
      const parent = m.snapshots.find((s) => s.current)
      m.snapshots.forEach((s) => (s.current = false))
      const s: SnapshotInfo = { name, description: body?.description || undefined, parent: parent?.name, state: m.state, created: Date.now() / 1000, current: true, memory: m.state === 'running', location: 'internal' }
      m.snapshots.push(s)
      return json({ name })
    }
    case method === 'POST' && rest.length === 4 && rest[1] === 'snapshots' && rest[3] === 'revert': {
      m.snapshots.forEach((s) => (s.current = s.name === rest[2]))
      return json({ safetyNote: 'The demo takes no safety snapshots.' })
    }
    case method === 'DELETE' && rest.length === 3 && rest[1] === 'snapshots':
      m.snapshots = m.snapshots.filter((s) => s.name !== rest[2]).map((s) => (s.parent === rest[2] ? { ...s, parent: undefined } : s))
      return none()
    case method === 'POST' && rest[1] === 'actions':
      return act(m, rest[2])
    case op === 'PUT autostart':
      m.autostart = !!body?.enabled
      return none()
    case op === 'POST rename':
      if (!body?.name) return json({ error: 'give it a name' }, 422)
      m.name = body.name
      return none()
    case op === 'POST template/prepare':
      if (m.state !== 'running') return json({ error: "the machine's guest agent does not answer: start the machine and install qemu-guest-agent in it, or prepare it by hand" }, 409)
      return json(job('template', `Prepare ${m.name} as a template`, 5000, () => {
        m.state = 'shutoff'
        m.template = true
        m.autostart = false
        return m.uuid
      }), 202)
    case op === 'PUT template':
      if (m.state !== 'shutoff') return json({ error: 'Shut the machine down first.' }, 409)
      m.template = !!body?.template
      return none()
    case op === 'DELETE ': {
      w.machines.splice(w.machines.indexOf(m), 1)
      unplugSDN(m.uuid)
      const removeStorage = q.get('storage') === 'remove'
      return json({ removedVolumes: removeStorage ? [`/var/lib/libvirt/images/${m.name}.qcow2`] : [], keptVolumes: [] })
    }
    case op === 'POST clone': {
      const name = body?.name || `${m.name}-clone`
      return json(job('clone', `Clone ${m.name} as ${name}`, 4000, () => addMachine(m.host, { ...m, uuid: newUUID(), name, state: 'shutoff', snapshots: [], autostart: false }).uuid))
    }
    case op === 'POST deploy': {
      const spec = body as DeploySpec
      return json(
        job('deploy', `Deploy ${spec.name} from ${m.name}`, spec.linked ? 2000 : 5000, () =>
          addMachine(m.host, { name: spec.name, os: m.os, vcpus: m.vcpus, memoryMiB: m.memoryMiB, diskGiB: m.diskGiB, linkedFrom: spec.linked ? m.uuid : undefined, state: spec.start ? 'running' : 'shutoff', profile: 'web' }).uuid,
        ),
      )
    }
    case op === 'POST backup':
      return json(job('backup', `Back up ${m.name}`, 4000, () => {
        const created = new Date().toISOString()
        w.backups.unshift({ id: `${created.slice(0, 10)}-${m.name}-${Date.now()}`, domain: m.name, domainUuid: m.uuid, created, live: m.state === 'running', ...(m.state === 'running' ? { consistency: 'frozen' as const } : {}), automatic: false, disks: [{ target: 'vda', file: 'vda.qcow2', source: `/var/lib/libvirt/images/${m.name}.qcow2`, sizeBytes: m.diskGiB * 2 ** 30 * 0.4 }], sizeBytes: m.diskGiB * 2 ** 30 * 0.4, durationSec: 4 })
      }))
    case op === 'POST move': {
      const target = w.HOSTS.find((h) => h.id === body?.host)
      return json(
        job('move', `${m.state === 'running' ? 'Live-migrate' : 'Move'} ${m.name} to ${target?.name ?? 'another host'}`, 6000, () => {
          if (target) m.host = target.id
        }),
      )
    }
    case op === 'GET config-history':
      return json({ versions: w.configVersions(m) })
    case op === 'GET timeline':
      return json({ events: w.machineTimeline(m), missing: [] })
    case method === 'GET' && rest[1] === 'config-history':
      return json({ xml: w.configVersionXML(m, rest[2]) })
    case method === 'POST' && rest[1] === 'config-history':
      return json({ appliesOnNextBoot: m.state === 'running' })
    case op === 'POST profiles/preview':
    case op === 'PUT profiles':
      return machineProfiles(m, method, body?.profiles ?? [])
    case op === 'GET firewall':
      return json(m.firewall)
    case op === 'PUT firewall':
      m.firewall = body
      return json({})
    case op === 'GET qemu-args':
      return json(m.qemuArgs)
    case op === 'PUT qemu-args':
      m.qemuArgs = body
      return json({ appliesOnNextBoot: m.state === 'running' })
    case op === 'GET console/info':
      // The Screen console shows a still picture (demo/vnc.ts), whatever the protocol.
      return json({ running: m.state === 'running' || m.state === 'paused', serial: m.state === 'running' || m.state === 'paused' ? ['pty'] : [], display: m.display, heads: 1, vnc: m.state === 'running' || m.state === 'paused' ? {} : undefined })
    case op === 'PUT display':
      m.display = body?.protocol === 'spice' ? 'spice' : 'vnc'
      return none()
    case op === 'PUT respool':
      for (const p of w.respools) p.machines = p.machines.filter((u) => u !== m.uuid)
      w.respools.find((p) => p.id === body?.pool)?.machines.push(m.uuid)
      return none()
    case op === 'PUT project':
      m.project = body?.project || undefined
      return none()
    case op === 'POST interfaces' && !!(body as NICSpec | undefined)?.ovnSubnet:
      plugSDN(m.uuid, body as NICSpec)
      return json({ appliesOnNextBoot: false, target: '', liveError: '' })
    case op === 'PUT media' || op === 'POST disks' || op === 'POST interfaces' || op === 'POST hostdevs' || op === 'POST devices' || op === 'POST devices/detach':
      return json({ appliesOnNextBoot: false, target: 'vdb', liveError: '' })
    case method === 'POST' && rest[1] === 'disks' && rest[3] === 'resize':
      m.diskGiB = body?.sizeGiB ?? m.diskGiB
      return none()
    case method === 'PUT' && rest[1] === 'interfaces' && rest[3] === 'bandwidth':
      return none()
    case method === 'POST' && rest[1] === 'disks' && rest[3] === 'move':
      return json(job('disk-move', `Move ${rest[2]} to ${body?.pool ?? 'another pool'}`, 3000))
    case method === 'POST' && rest[1] === 'disks' && rest[3] === 'tier': {
      const pool = Object.entries(w.storageTiers).find(([p, tier]) => tier === body?.tier && w.pools.some((x) => x.name === p && ['dir', 'netfs'].includes(x.type)))?.[0]
      if (!pool) return json({ error: `no active file pool of tier ${body?.tier} on this host has room for the disk (label pools with a tier on the Storage page)` }, 409)
      return json(job('disk-move', `Move ${rest[2]} to ${pool}`, 3000, () => pool), 202)
    }
    case method === 'POST' && rest[1] === 'disks' && rest[3] === 'sparsify':
      if (m.state !== 'shutoff') return json({ error: `${m.name} is ${m.state}: shut it down first. A disk is only compacted while nothing writes to it.` }, 409)
      return json(job('disk-sparsify', `Compact ${rest[2]}`, 4000, () => String(Math.round(m.diskGiB * 0.21 * 2 ** 30))), 202)
  }
  return method === 'GET' ? notFound() : json({})
}

// ---- SDN ports of machines ------------------------------------------------------------------

const ip4 = (s: string) => s.split('.').reduce((n, o) => n * 256 + Number(o), 0)
const ip4s = (n: number) => [n >>> 24, (n >>> 16) & 255, (n >>> 8) & 255, n & 255].join('.')

/** plugSDN makes the OVN port a real host makes for an adapter on an SDN subnet. */
function plugSDN(vmUuid: string, nic: NICSpec | undefined) {
  const subnet = nic?.ovnSubnet ? w.sdnSubnets.find((x) => x.id === nic.ovnSubnet) : undefined
  if (!subnet) return
  const mac = `52:54:00:${[0, 0, 0].map(() => Math.floor(Math.random() * 256).toString(16).padStart(2, '0')).join(':')}`
  let ip = nic?.ipAddress
  if (!ip) {
    // The next free address of the subnet's pool (or of the subnet, after its gateway).
    const [net, bits] = subnet.cidr.split('/')
    const first = subnet.allocationPoolStart ? ip4(subnet.allocationPoolStart) : ip4(net) + 2
    const last = subnet.allocationPoolEnd ? ip4(subnet.allocationPoolEnd) : ip4(net) + 2 ** (32 - Number(bits)) - 2
    const used = new Set(w.sdnPorts.filter((p) => p.subnetId === subnet.id).map((p) => p.ip))
    for (let n = first; n <= last; n++) {
      if (!used.has(ip4s(n)) && ip4s(n) !== subnet.gatewayIp) {
        ip = ip4s(n)
        break
      }
    }
  }
  const id = `56744d72-${vmUuid.slice(0, 4)}-8${vmUuid.slice(5, 8)}-9b3d-${mac.replaceAll(':', '')}`
  const groups = (nic?.securityGroups ?? []).filter((g) => w.sdnGroups.some((x) => x.id === g))
  w.sdnPorts.push({ id, subnetId: subnet.id, vmUuid, mac, ip, securityGroups: groups })
  for (const g of w.sdnGroups) if (groups.includes(g.id)) g.memberPorts.push(id)
}

/** unplugSDN removes a deleted machine's ports. */
function unplugSDN(vmUuid: string) {
  const gone = new Set(w.sdnPorts.filter((p) => p.vmUuid === vmUuid).map((p) => p.id))
  w.sdnPorts.splice(0, w.sdnPorts.length, ...w.sdnPorts.filter((p) => !gone.has(p.id)))
  for (const g of w.sdnGroups) g.memberPorts = g.memberPorts.filter((id) => !gone.has(id))
}

const CATALOG_IMAGES = [
  { id: 'debian-13', name: 'Debian 13 (trixie)' },
  { id: 'debian-12', name: 'Debian 12 (bookworm)' },
  { id: 'ubuntu-26.04', name: 'Ubuntu 26.04 LTS' },
  { id: 'ubuntu-24.04', name: 'Ubuntu 24.04 LTS' },
  { id: 'fedora-45', name: 'Fedora Cloud 45' },
  { id: 'almalinux-10', name: 'AlmaLinux 10' },
  { id: 'rocky-10', name: 'Rocky Linux 10' },
  { id: 'alpine-3.24', name: 'Alpine Linux 3.24' },
  { id: 'arch', name: 'Arch Linux' },
  { id: 'opensuse-leap-16.1', name: 'openSUSE Leap 16.1' },
]

/** Pools that hold a build of a catalogue image already. */
const keptImages: Record<string, string[]> = { 'debian-13': ['default'] }
function keepImage(ref: string | undefined, pool: string) {
  if (!ref?.startsWith('catalog:')) return
  const have = (keptImages[ref.slice(8)] ??= [])
  if (!have.includes(pool)) have.push(pool)
}

function createMachine(host: w.DemoHost, spec: CreateSpec): Reply {
  if (w.machines.some((m) => m.host === host.id && m.name === spec.name)) return json({ error: `A machine named ${spec.name} already exists.` }, 409)
  const hostMiB = host.info.memoryKiB / 1024
  if (spec.memoryMiB > hostMiB) return json({ error: `The host has ${hostMiB / 1024} GiB of memory; give the machine at most that much.` }, 422)
  if (spec.baseImage?.startsWith('catalog:') && !CATALOG_IMAGES.some((i) => 'catalog:' + i.id === spec.baseImage)) return json({ error: 'The image catalogue has no such image for this host.' }, 422)
  return json(job('create', `Create machine ${spec.name}`, 2500, () => {
    keepImage(spec.baseImage, spec.pool)
    const m = addMachine(host.id, {
      name: spec.name,
      os: spec.os === 'windows' ? 'windows' : 'ubuntu',
      vcpus: spec.vcpus,
      memoryMiB: spec.memoryMiB,
      diskGiB: spec.diskGiB,
      firmware: spec.firmware,
      secureBoot: spec.secureBoot,
      tpm: spec.tpm,
      network: spec.network?.network ?? 'default',
      project: spec.project,
      state: 'shutoff',
      profile: 'web',
      container: spec.kind === 'container'
        ? { cpus: spec.vcpus, memoryMiB: spec.memoryMiB, nesting: !!spec.nesting, gpus: [], hostGpus: [], hostCpus: host.info.cpus ?? 8, hostMemoryMiB: hostMiB, ...(spec.app ? { app: spec.app, image: spec.image, digest: 'sha256:' + 'd3'.repeat(32), ports: ['80/tcp'] } : {}) }
        : undefined,
    })
    plugSDN(m.uuid, spec.network)
    if (spec.start) setTimeout(() => (m.state = 'running'), 1500)
    return m.uuid
  }), 202)
}

// ---- History --------------------------------------------------------------------------------

const RANGES: Record<string, { span: number; step: number }> = {
  '1h': { span: 3600, step: 10 },
  '6h': { span: 21600, step: 10 },
  '24h': { span: 86400, step: 60 },
  '7d': { span: 604800, step: 600 },
  '30d': { span: 2592000, step: 3600 },
}

function history(host: w.DemoHost, q: URLSearchParams): Reply {
  const r = RANGES[q.get('range') ?? '']
  if (!r) return json({ error: 'range must be one of 1h, 6h, 24h, 7d, 30d' }, 400)
  const n = Math.floor(r.span / r.step)
  const end = Math.floor(Date.now() / 1000 / r.step) * r.step
  const start = end - (n - 1) * r.step
  const series: Record<string, (number | null)[]> = {}
  for (const name of (q.get('series') ?? '').split(',').filter(Boolean)) {
    const vm = /^vm\.([0-9a-f-]{36})\.(.+)$/.exec(name)
    const m = vm ? w.byUUID(vm[1]) : undefined
    const metric = vm ? vm[2] : name.slice('host.'.length)
    const seed = [...name + host.id].reduce((a, c) => a + c.charCodeAt(0), 0)
    let base: number
    switch (metric) {
      case 'cpu':
        base = m ? Math.max(3, m.cpu || 20) : host.baseCpu + 6 + w.onHost(host.id).filter((x) => x.state === 'running').length * 3
        break
      case 'mem':
        base = m ? m.memUsedFrac * 100 : 20 + w.onHost(host.id).filter((x) => x.state === 'running').length * 5
        break
      case 'disk.read':
      case 'disk.write':
        base = (m ? 4e6 : 40e6) * (metric === 'disk.read' ? 1.4 : 1)
        break
      default:
        base = (m ? 3e6 : 30e6) * (metric === 'net.rx' ? 1.3 : 1)
    }
    const pct = metric === 'cpu' || metric === 'mem'
    series[name] = Array.from({ length: n }, (_, i) => {
      const t = start + i * r.step
      // A working-day curve plus noise; stopped machines leave a gap.
      if (m && m.state !== 'running' && i > n * 0.7) return null
      const day = Math.sin(((t / 3600 + seed) % 24) / 24 * 2 * Math.PI - Math.PI / 2) * 0.35 + 1
      const noise = 1 + (Math.sin(t / 97 + seed) + Math.sin(t / 13 + seed * 3)) * 0.12
      const v = base * day * noise
      return pct ? Math.max(0, Math.min(100, v)) : Math.max(0, v)
    })
  }
  return json({ start, step: r.step, series })
}

// ---- Router ---------------------------------------------------------------------------------

const HOST_RE = /^\/api\/v1\/hosts\/([0-9a-f]{16})(\/.*)$/

/** A running demo plan moves on by itself: one step every 3 seconds; when it is done every
 * member runs the target version. */
function advanceLCM(plan: LCMPlan): LCMPlan {
  if (plan.state !== 'running') return plan
  const steps = w.lcmSteps(plan.hostOrder, Date.parse(plan.started), 3000, Date.now())
  const total = plan.hostOrder.length * 6
  if (steps.length === total && steps[total - 1].state === 'done') {
    Object.assign(plan, { state: 'succeeded', finished: steps[total - 1].at, steps })
    for (const id of plan.hostOrder) w.hostVersions[id] = plan.targetVersion
    return plan
  }
  return { ...plan, steps }
}

// ---- SDN on OVN (ADR-0072) --------------------------------------------------------------------

const hex16 = () => Array.from(crypto.getRandomValues(new Uint8Array(8)), (b) => b.toString(16).padStart(2, '0')).join('')

/** /api/v1/sdn/<parts…> in the demo: the world's VPCs, groups and load balancers. */
function sdnDemo(method: string, parts: string[], q: URLSearchParams, body: any): Reply {
  const [kind, id, sub, subId] = parts
  const byVPC = <T extends { vpcId: string }>(list: T[]) => (q.get('vpc') ? list.filter((x) => x.vpcId === q.get('vpc')) : list)
  const now = new Date().toISOString()
  const projectOf = (vpcId: string) => w.sdnVPCs.find((v) => v.id === vpcId)?.projectId
  // The daemon picks the IPv6 networks: a private /48 per VPC, a /64 of it per subnet.
  const ipv6 = (b: any) => {
    if (b?.ipv6Cidr !== 'auto') return b
    if (!b.vpcId) return { ...b, ipv6Cidr: 'fd4e:21b7:90c3::/48' }
    const outer = String(w.sdnVPCs.find((v) => v.id === b.vpcId)?.ipv6Cidr ?? 'fd4e:21b7:90c3::/48').split('::')[0]
    const n = w.sdnSubnets.filter((s) => s.vpcId === b.vpcId && s.ipv6Cidr && s.ipv6Cidr !== 'auto').length + 1
    return { ...b, ipv6Cidr: `${outer}:${n.toString(16)}::/64`, gatewayIpv6: `${outer}:${n.toString(16)}::1` }
  }
  switch (`${method} ${kind}${id ? '/:id' : ''}${sub ? '/' + sub : ''}${subId ? '/:sub' : ''}`) {
    case 'GET status':
      return json(w.sdnStatus)
    case 'POST reconcile':
      return json({ applied: w.sdnVPCs.length + w.sdnSubnets.length + w.sdnPorts.length + w.sdnGroups.length + w.sdnLBs.length + w.sdnFloatingIPs.length, errors: [], orphans: [] })
    case 'GET vpcs':
      return json({ vpcs: w.sdnVPCs.filter((v) => !q.get('project') || v.projectId === q.get('project')).map(({ router: _r, gateway: _g, ...v }) => v) })
    case 'POST vpcs': {
      if (w.sdnVPCs.some((v) => v.id === body?.id)) return json({ error: `exists: a VPC ${body.id} exists already` }, 409)
      const v = { defaultDeny: false, ...ipv6(body), created: now, updated: now, router: { id: 'rtr-' + body.id, vpcId: body.id, name: body.name + ' router', logicalRouter: 'lr-' + body.id, routes: [] } }
      w.sdnVPCs.push(v)
      return json(v, 201)
    }
    case 'GET vpcs/:id':
    case 'PUT vpcs/:id':
    case 'DELETE vpcs/:id': {
      const i = w.sdnVPCs.findIndex((v) => v.id === id)
      if (i < 0) return json({ error: 'no VPC ' + id }, 404)
      if (method === 'GET') return json(w.sdnVPCs[i])
      if (method === 'DELETE') {
        if (w.sdnSubnets.some((s) => s.vpcId === id)) return json({ error: 'in use: the VPC still has subnets' }, 409)
        w.sdnVPCs.splice(i, 1)
        return none()
      }
      w.sdnVPCs[i] = { ...w.sdnVPCs[i], ...ipv6(body), id, projectId: w.sdnVPCs[i].projectId, updated: now }
      return json(w.sdnVPCs[i])
    }
    case 'PUT vpcs/:id/routes': {
      const v = w.sdnVPCs.find((x) => x.id === id)
      if (!v) return json({ error: 'no VPC ' + id }, 404)
      v.router = { ...v.router, routes: body?.routes ?? [] }
      return json(v.router)
    }
    case 'PUT vpcs/:id/gateway': {
      const v = w.sdnVPCs.find((x) => x.id === id)
      if (!v) return json({ error: 'no VPC ' + id }, 404)
      v.gateway = body?.enabled ? { ...body, vpcId: id } : undefined
      return json({ ...body, vpcId: id })
    }
    case 'GET subnets':
      return json({ subnets: byVPC(w.sdnSubnets) })
    case 'POST subnets': {
      if (w.sdnSubnets.some((s) => s.id === body?.id)) return json({ error: `exists: a subnet ${body.id} exists already` }, 409)
      const base = String(body?.cidr ?? '').split('/')[0].split('.')
      const s = { ...ipv6(body), gatewayIp: body?.gatewayIp || `${base[0]}.${base[1]}.${base[2]}.${Number(base[3]) + 1}`, logicalSwitch: 'ls-' + body.id }
      w.sdnSubnets.push(s)
      return json(s, 201)
    }
    case 'PUT subnets/:id':
    case 'DELETE subnets/:id': {
      const i = w.sdnSubnets.findIndex((s) => s.id === id)
      if (i < 0) return json({ error: 'no subnet ' + id }, 404)
      if (method === 'DELETE') {
        const p = w.sdnPorts.find((x) => x.subnetId === id)
        if (p) return json({ error: `in use: machine ${p.vmUuid} is plugged into the subnet` }, 409)
        w.sdnSubnets.splice(i, 1)
        return none()
      }
      w.sdnSubnets[i] = { ...w.sdnSubnets[i], ...ipv6(body), id, vpcId: w.sdnSubnets[i].vpcId }
      return json(w.sdnSubnets[i])
    }
    case 'GET ports':
      return json({ ports: w.sdnPorts.filter((p) => (!q.get('vm') || p.vmUuid === q.get('vm')) && (!q.get('subnet') || p.subnetId === q.get('subnet'))) })
    case 'GET floating-ips':
      return json({ floatingIps: byVPC(w.sdnFloatingIPs) })
    case 'POST floating-ips': {
      if (w.sdnFloatingIPs.some((f) => f.externalIp === body?.externalIp)) return json({ error: `exists: ${body.externalIp} is a floating IP already` }, 409)
      const f = { ...body, id: hex16(), projectId: projectOf(body?.vpcId), created: now }
      w.sdnFloatingIPs.push(f)
      return json(f, 201)
    }
    case 'DELETE floating-ips/:id': {
      const i = w.sdnFloatingIPs.findIndex((f) => f.id === id)
      if (i < 0) return json({ error: 'no floating IP ' + id }, 404)
      if (w.sdnFloatingIPs[i].internalIp) return json({ error: 'in use: unassign it first' }, 409)
      w.sdnFloatingIPs.splice(i, 1)
      return none()
    }
    case 'POST floating-ips/:id/assign':
    case 'POST floating-ips/:id/unassign': {
      const f = w.sdnFloatingIPs.find((x) => x.id === id)
      if (!f) return json({ error: 'no floating IP ' + id }, 404)
      if (sub === 'unassign') {
        f.internalIp = f.portId = undefined
      } else {
        f.internalIp = body?.internalIp
        f.portId = body?.portId || w.sdnPorts.find((p) => p.ip === body?.internalIp)?.id
      }
      return json(f)
    }
    case 'GET security-groups':
      return json({ securityGroups: byVPC(w.sdnGroups) })
    case 'POST security-groups': {
      const g = {
        defaultDeny: false, ...body, id: hex16(), projectId: projectOf(body?.vpcId), memberPorts: [], created: now, updated: now,
        rules: body?.rules?.length ? body.rules : [{ id: hex16(), direction: 'egress', action: 'allow-related', priority: 100, protocol: 'any', description: 'machines may connect out' }],
      }
      w.sdnGroups.push(g)
      return json(g, 201)
    }
    case 'PUT security-groups/:id':
    case 'DELETE security-groups/:id': {
      const i = w.sdnGroups.findIndex((g) => g.id === id)
      if (i < 0) return json({ error: 'no security group ' + id }, 404)
      if (method === 'DELETE') {
        if (w.sdnGroups[i].memberPorts.length) return json({ error: 'in use: machines are in the group' }, 409)
        w.sdnGroups.splice(i, 1)
        return none()
      }
      const g = w.sdnGroups[i]
      w.sdnGroups[i] = { ...g, name: body?.name ?? g.name, description: body?.description, defaultDeny: !!body?.defaultDeny, updated: now }
      return json(w.sdnGroups[i])
    }
    case 'POST security-groups/:id/rules':
    case 'DELETE security-groups/:id/rules/:sub': {
      const g = w.sdnGroups.find((x) => x.id === id)
      if (!g) return json({ error: 'no security group ' + id }, 404)
      if (method === 'DELETE') {
        g.rules = g.rules.filter((r) => r.id !== subId)
        return none()
      }
      const r = { ...body, id: hex16() }
      g.rules.push(r)
      return json(r, 201)
    }
    case 'GET load-balancers':
      return json({ loadBalancers: byVPC(w.sdnLBs) })
    case 'POST load-balancers': {
      const lb = { protocol: 'tcp', ...body, id: hex16(), projectId: projectOf(body?.vpcId), status: 'active', attachedSwitches: w.sdnSubnets.filter((s) => s.vpcId === body?.vpcId).map((s) => s.logicalSwitch ?? 'ls-' + s.id), attachedRouters: ['lr-' + body?.vpcId] }
      w.sdnLBs.push(lb)
      return json(lb, 201)
    }
    case 'PUT load-balancers/:id':
    case 'DELETE load-balancers/:id': {
      const i = w.sdnLBs.findIndex((x) => x.id === id)
      if (i < 0) return json({ error: 'no load balancer ' + id }, 404)
      if (method === 'DELETE') {
        w.sdnLBs.splice(i, 1)
        return none()
      }
      w.sdnLBs[i] = { ...w.sdnLBs[i], ...body, id, vpcId: w.sdnLBs[i].vpcId }
      return json(w.sdnLBs[i])
    }
    case 'GET ipsec':
      return json(w.sdnIPsec)
    case 'PUT ipsec': {
      if (body?.mode === 'psk' || body?.psk) return json({ error: 'invalid: OVN encrypts its tunnels with certificates only; give each host\'s certificate, key and the CA' }, 422)
      Object.assign(w.sdnIPsec, { ...body, mode: 'cert', psk: undefined, status: body?.enabled ? 'active' : 'disabled', lastError: undefined })
      return json(w.sdnIPsec)
    }
  }
  return notFound()
}

/** /api/v1/ceph/<parts…> in the demo: a healthy three-host cluster managed from hv-01. */
function cephDemo(method: string, parts: string[], host: w.DemoHost, body: any): Reply {
  const op = `${method} ${parts.join('/')}`
  if (op === 'GET status') {
    if (host.id !== w.SELF.id) return json({ installed: true, cephadm: true, managed: false, managedBy: { id: w.SELF.id, name: w.SELF.name, fsid: w.cephConfig.fsid } })
    return json({ installed: true, cephadm: true, managed: true, config: w.cephConfig, telemetry: w.cephTelemetry() })
  }
  if (op === 'GET disks') return json({ disks: w.cephSpareDisks[host.id] ?? [] })
  if (host.id !== w.SELF.id) return json({ error: 'this host manages no Ceph cluster: bootstrap one, or open the member that manages it' }, 409)
  switch (op) {
    case 'GET hosts':
      return json({ hosts: w.cephHosts })
    case 'GET pools':
      return json({ pools: w.cephPools })
    case 'POST bootstrap':
    case 'POST adopt':
      return json({ error: 'exists: this host manages a Ceph cluster already' }, 409)
    case 'POST hosts':
      return json({ error: 'every member is a Ceph host already' }, 422)
    case 'POST osds': {
      const h = w.HOSTS.find((x) => x.name === body?.hostname)
      const d = h && w.cephSpareDisks[h.id]?.find((x) => x.path === body?.disk)
      if (!h || !d) return json({ error: 'not found: no such disk' }, 404)
      if (!d.empty) return json({ error: `disk not empty: disk ${d.path} on ${h.name} is not empty (${d.refusalReason}), so it was left untouched. Wipe it yourself if you are sure (wipefs -a)` }, 422)
      return json(job('ceph-add-osd', `Add OSD ${h.name}:${d.path}`, 2500, () => {
        Object.assign(d, { empty: false, fsType: 'ceph_bluestore', refusalReason: 'is already a Ceph OSD' })
        const id = w.cephOSDs.length
        w.cephOSDs.push({ id, name: `osd.${id}`, host: h.name, deviceClass: d.deviceType, weight: d.sizeBytes / 1.1e12, up: true })
        return `${h.name}:${d.path}`
      }), 202)
    }
    case 'PUT noout':
      w.cephConfig.noout = !!body?.enabled
      return none()
    case 'POST maintenance/enter':
    case 'POST maintenance/exit': {
      const h = w.cephHosts.find((x) => x.hostname === body?.hostname)
      if (!h) return json({ error: `not found: ${body?.hostname} is no Ceph host` }, 404)
      const enter = parts[1] === 'enter'
      h.status = enter ? 'maintenance' : 'online'
      const list = (w.cephConfig.maintenanceHosts ?? []).filter((x) => x !== h.hostname)
      w.cephConfig.maintenanceHosts = enter ? [...list, h.hostname] : list
      w.cephConfig.noout = enter || list.length > 0
      return none()
    }
    case 'POST pools': {
      if (w.cephPools.some((p) => p.name === body?.name)) return json({ error: `pool '${body.name}' already exists` }, 502)
      const ec = body?.type === 'erasure'
      const k = body?.ecK ?? 4
      const m = body?.ecM ?? 2
      w.cephPools.push({ id: 10 + w.cephPools.length, name: body.name, type: ec ? 'erasure' : 'replicated', size: ec ? k + m : body?.replicaSize ?? 3, minSize: ec ? k + 1 : 2,
        dataPool: ec ? body.name + '-data' : undefined, storedBytes: 0, percentUsed: 0, maxAvailBytes: 3.7e12, libvirtPool: body?.libvirtPool || undefined,
        compressionMode: 'none', compressedBytes: 0, compressedFromBytes: 0 })
      if (body?.libvirtPool) w.pools.push({ name: body.libvirtPool, uuid: crypto.randomUUID(), type: 'rbd', source: body.name, active: true, autostart: true, capacityBytes: 3.7e12, allocationBytes: 0, availableBytes: 3.7e12, volumes: 0 })
      return json({ name: body.name, results: body?.libvirtPool ? w.HOSTS.map((h) => ({ host: h.name, ok: true })) : undefined }, 201)
    }
  }
  if (method === 'PUT' && parts[0] === 'pools' && parts[2] === 'compression') {
    const p = w.cephPools.find((x) => x.name === parts[1])
    if (!p) return json({ error: 'no RBD pool ' + parts[1] }, 404)
    if (!['none', 'passive', 'aggressive', 'force'].includes(body?.mode)) return json({ error: 'invalid: the compression mode is none, passive, aggressive or force' }, 422)
    Object.assign(p, { compressionMode: body.mode, compressionAlgorithm: body.mode === 'none' ? undefined : body.algorithm || 'zstd' })
    return none()
  }
  if (method === 'DELETE' && parts[0] === 'pools') {
    const i = w.cephPools.findIndex((p) => p.name === parts[1])
    if (i < 0) return json({ error: 'no RBD pool ' + parts[1] }, 404)
    if (w.cephPools[i].libvirtPool) return json({ error: `libvirt pool ${w.cephPools[i].libvirtPool} still uses it: delete that pool on every host first (its disks go with the Ceph pool)` }, 409)
    w.cephPools.splice(i, 1)
    return none()
  }
  return notFound()
}

/** /api/v1/physnet/<parts…> in the demo (ADR-0075). */
function physnetDemo(method: string, parts: string[], body: any): Reply {
  const op = `${method} ${parts.join('/')}`
  const now = new Date().toISOString()
  switch (op) {
    case 'GET sriov':
      return json({ devices: w.sriovDevices })
    case 'GET bgp':
      return json({ ...w.bgpView, config: { ...w.bgpView.config, neighbors: w.bgpView.config.neighbors.map((n) => ({ ...n, password: n.password ? '********' : undefined })) } })
    case 'PUT bgp':
      if (body?.enabled && (!body.localAs || !/^\d+\.\d+\.\d+\.\d+$/.test(body.routerId ?? ''))) return json({ error: 'invalid: the router ID is an IPv4 address (usually this host’s)' }, 422)
      w.bgpView.config = { ...body, appliedAs: body?.enabled ? body.localAs : 0 }
      return none()
    case 'GET ip-pools':
      return json({ pools: w.ipPools })
    case 'POST ip-pools':
      if (w.ipPools.some((p) => p.id === body?.id)) return json({ error: `exists: an IP pool ${body.id} exists already` }, 409)
      w.ipPools.push({ ...body, allocations: [], created: now, updated: now })
      return json(w.ipPools[w.ipPools.length - 1], 201)
    case 'GET dns':
      return json({ config: w.dnsConfig, hasSecret: true })
    case 'PUT dns':
      Object.assign(w.dnsConfig, { ...body, secret: undefined })
      return none()
    case 'POST dns/test':
      return json({ ok: true, message: `added and removed virtomir-test-3f9a1c.${w.dnsConfig.zone}` })
  }
  if (method === 'PUT' && parts[0] === 'sriov') {
    const d = w.sriovDevices.find((x) => x.interface === parts[1])
    if (!d) return json({ error: `not found: ${parts[1]} does not support SR-IOV` }, 404)
    if (body?.vfs < 0 || body?.vfs > d.totalVfs) return json({ error: `invalid: ${d.interface} supports 0 to ${d.totalVfs} virtual functions` }, 422)
    d.currentVfs = body.vfs
    d.persistent = !!body.persistent && body.vfs > 0
    d.vfs = Array.from({ length: body.vfs }, (_, i) => ({ index: i, pci: `${d.pci.slice(0, -1)}${i + 2}`, netdev: `${d.interface}v${i}` }))
    return none()
  }
  if (parts[0] === 'ip-pools' && parts[1]) {
    const p = w.ipPools.find((x) => x.id === parts[1])
    if (!p) return json({ error: `not found: no IP pool ${parts[1]}` }, 404)
    if (method === 'GET' && parts.length === 2) return json(p)
    if (method === 'PUT' && parts.length === 2) {
      Object.assign(p, { ...body, id: p.id, allocations: p.allocations, updated: now })
      return json(p)
    }
    if (method === 'DELETE' && parts.length === 2) {
      if (p.allocations.length) return json({ error: `in use: ${p.allocations.length} machines hold addresses of ${p.name}` }, 409)
      w.ipPools.splice(w.ipPools.indexOf(p), 1)
      return none()
    }
    if (method === 'POST' && parts[2] === 'check') {
      const held = p.allocations.find((a) => a.ip === body?.ip)
      return json({ free: !held && !p.reserved?.includes(body?.ip), reason: held ? `${body.ip} is held by ${held.vmName}` : '' })
    }
    if (method === 'POST' && parts[2] === 'allocations') {
      const last = Number(p.rangeEnd.split('.')[3])
      const base = p.rangeStart.split('.').slice(0, 3).join('.')
      let ip: string | undefined = body?.ip
      for (let i = Number(p.rangeStart.split('.')[3]); !ip && i <= last; i++) {
        const c = `${base}.${i}`
        if (c !== p.gateway && !p.reserved?.includes(c) && !p.allocations.some((a) => a.ip === c)) ip = c
      }
      if (!ip || p.allocations.some((a) => a.ip === ip)) return json({ error: `conflict: ${ip ?? 'no address'} is not free` }, 409)
      const a = { ip, vmName: body?.name, host: w.SELF.name, created: now }
      p.allocations.push(a)
      return json(a, 201)
    }
    if (method === 'DELETE' && parts[2] === 'allocations') {
      p.allocations = p.allocations.filter((a) => a.ip !== parts[3])
      return none()
    }
  }
  return notFound()
}

/** /api/v1/k8s/<parts…> in the demo (ADR-0076): operations finish at once. */
function k8sDemo(method: string, parts: string[], body: any): Reply {
  const versions = ['1.34', '1.35', '1.36', '1.37']
  const list = w.k8sClusters
  const now = () => new Date().toISOString()
  const node = (i: number, role: K8sNode['role'], name: string, version: string): K8sNode => ({
    name, role, hostId: w.HOSTS[i % w.HOSTS.length].id, uuid: crypto.randomUUID(), ip: `10.20.0.${140 + i}`, state: 'ready', version: `v${version}.0`,
  })
  if (parts[0] !== 'clusters') return notFound()
  if (parts.length === 1 && method === 'GET') return json({ enabled: true, clusters: list, versions, defaultVersion: '1.36', cnis: ['flannel', 'calico'] })
  if (parts.length === 1 && method === 'POST') {
    if (!/^[a-z][a-z0-9-]{1,28}[a-z0-9]$/.test(body?.name ?? '')) return json({ error: 'invalid: a cluster name is 3 to 30 lower-case letters, digits and dashes, starting with a letter' }, 422)
    if (list.some((c) => c.spec.name === body.name)) return json({ error: `exists: a cluster is already named ${body.name}` }, 409)
    const version = body.version || '1.36'
    const cps = Number(body.controlPlanes) || 1
    const nodes = [
      ...Array.from({ length: cps }, (_, i) => node(i, 'control-plane', `${body.name}-cp-${i + 1}`, version)),
      ...Array.from({ length: Number(body.workers) || 0 }, (_, i) => node(cps + i, 'worker', `${body.name}-worker-${i + 1}`, version)),
    ]
    const c: K8sCluster = {
      id: crypto.randomUUID().replace(/-/g, '').slice(0, 16), spec: { ...body, version }, state: 'ready', version, endpoint: `https://${nodes[0].ip}:6443`, nodes,
      events: [{ at: now(), message: 'creating the cluster' }, { at: now(), message: 'done' }], createdBy: 'demo', created: now(), updated: now(),
    }
    list.push(c)
    return json(c, 202)
  }
  const c = list.find((x) => x.id === parts[1])
  if (!c) return json({ error: 'no such Kubernetes cluster on this host' }, 404)
  switch (`${method} ${parts.slice(2).join('/')}`) {
    case 'GET ':
      return json(c)
    case 'DELETE ':
      list.splice(list.indexOf(c), 1)
      return { status: 202 }
    case 'POST scale': {
      const want = Number(body?.workers)
      if (!(want >= 0 && want <= 50)) return json({ error: 'invalid: a cluster has 0 to 50 workers' }, 422)
      const cps = c.nodes.filter((x) => x.role === 'control-plane')
      const workers = c.nodes.filter((x) => x.role === 'worker').slice(0, want)
      for (let i = workers.length; i < want; i++) workers.push(node(cps.length + i, 'worker', `${c.spec.name}-worker-${i + 1}`, c.version))
      c.nodes = [...cps, ...workers]
      c.spec.workers = want
      c.events.push({ at: now(), message: `scaled to ${want} workers` })
      return json(c, 202)
    }
    case 'POST upgrade': {
      const next = versions[versions.indexOf(c.version) + 1]
      if (!next) return json({ error: `invalid: Kubernetes ${c.version} is the newest version VirtoMir offers` }, 422)
      c.version = c.spec.version = next
      c.nodes.forEach((x) => (x.version = `v${next}.0`))
      c.events.push({ at: now(), message: `upgraded to ${next}` })
      return json(c, 202)
    }
    case 'GET kubeconfig':
      return { status: 200, type: 'application/yaml', body: `apiVersion: v1\nkind: Config\n# demo: a real host signs a client certificate here\nclusters:\n- name: ${c.spec.name}\n  cluster:\n    server: ${c.endpoint}\n` }
  }
  return notFound()
}

let demoUbuntuReady = false
/** /api/v1/baremetal/<parts…> in the demo (ADR-0077): installs do not really happen. */
function baremetalDemo(method: string, parts: string[], body: any): Reply {
  const now = () => new Date().toISOString()
  const pub = (h: BMHost) => ({ ...h, bmc: { ...h.bmc, password: undefined } })
  if (parts.length === 0 && method === 'GET') {
    return json({ enabled: true, settings: w.netboot, hosts: w.bmHosts.map(pub), status: { installerReady: true, ubuntuReady: demoUbuntuReady, listening: w.netboot.enabled, error: '', ipmitool: true } })
  }
  if (parts[0] === 'settings' && method === 'PUT') {
    if (body?.enabled && !/^\d+\.\d+\.\d+\.\d+$/.test(body.address ?? '')) return json({ error: "invalid: give this host's IPv4 address on the boot network" }, 422)
    Object.assign(w.netboot, body)
    return none()
  }
  if (parts[0] === 'installer' && method === 'POST') {
    const ubuntu = body?.os === 'ubuntu2404'
    return json(job('installer', `Download the installer of ${ubuntu ? 'Ubuntu 24.04 LTS' : 'Debian 13'}`, 3000, () => {
      if (ubuntu) demoUbuntuReady = true
      return ''
    }), 202)
  }
  if (parts[0] !== 'hosts') return notFound()
  if (parts.length === 1 && method === 'POST') {
    if (!/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(body?.name ?? '')) return json({ error: 'invalid: a host name is up to 63 lower-case letters, digits and dashes' }, 422)
    if (w.bmHosts.some((h) => h.name === body.name || h.mac === body.mac?.toLowerCase())) return json({ error: `exists: ${body.name} is registered already` }, 409)
    const h: BMHost = { id: crypto.randomUUID().replace(/-/g, '').slice(0, 16), name: body.name, mac: body.mac.toLowerCase(), os: body.os ?? 'debian13', bmc: body.bmc ?? { driver: '' }, disk: body.disk, static: body.static,
      sshKeys: body.sshKeys, state: 'registered', created: now(), updated: now(), events: [{ at: now(), message: 'registered' }] }
    w.bmHosts.push(h)
    return json(pub(h), 201)
  }
  const h = w.bmHosts.find((x) => x.id === parts[1])
  if (!h) return json({ error: 'not found: no such host' }, 404)
  const log = (message: string) => h.events.push({ at: now(), message })
  switch (`${method} ${parts.slice(2).join('/')}`) {
    case 'PUT ':
      Object.assign(h, { ...body, bmc: { ...body.bmc, password: undefined }, password: undefined, updated: now() })
      return json(pub(h))
    case 'DELETE ':
      w.bmHosts.splice(w.bmHosts.indexOf(h), 1)
      return none()
    case 'POST install':
      if (h.os === 'ubuntu2404' && !demoUbuntuReady) return json({ error: 'download the installer of Ubuntu 24.04 LTS first' }, 409)
      if (h.state === 'joined') return json({ error: `busy: ${h.name} is a member already; remove it from the cluster before installing it again` }, 409)
      h.state = 'installing'
      log('installation started by demo; its disk will be erased')
      log(h.bmc.driver ? `pxe via ${h.bmc.driver}: power is on` : 'no BMC: boot it from the network yourself')
      return json(pub(h), 202)
    case 'POST cancel':
      h.state = 'registered'
      log('installation cancelled by demo')
      return json(pub(h))
    case 'POST power':
      if (!h.bmc.driver) return json({ error: `${h.name} has no BMC` }, 409)
      return json({ power: body?.action === 'off' ? 'off' : 'on', message: `${body?.action} via ${h.bmc.driver}: power is ${body?.action === 'off' ? 'off' : 'on'}` })
  }
  return notFound()
}

/** Storage efficiency, tiers and NVMe/TCP in the demo (ADR-0074). */
function storageEffDemo(host: string, method: string, parts: string[], q: URLSearchParams, body: any): Reply | undefined {
  const op = `${method} ${parts.join('/')}`
  if (op === 'GET storage/tiers') return json({ tiers: w.storageTiers })
  if (method === 'PUT' && parts[1] === 'tiers' && parts[2]) {
    if (body?.tier && !['nvme', 'ssd', 'hdd'].includes(body.tier)) return json({ error: 'invalid: the tier is nvme, ssd or hdd' }, 422)
    if (body?.tier) w.storageTiers[parts[2]] = body.tier
    else delete w.storageTiers[parts[2]]
    return none()
  }
  if (parts[1] === 'pools' && parts[3] === 'efficiency' && method === 'GET') {
    const p = w.pools.find((x) => x.name === parts[2])
    if (!p) return json({ error: 'no storage pool ' + parts[2] }, 404)
    if (p.type === 'zfs') return json({ pool: p.name, kind: 'zfs', zfs: w.zfsEfficiency[p.name] })
    if (p.type === 'rbd') return json({ pool: p.name, kind: 'ceph', ceph: w.cephPools.find((c) => c.name === p.source) })
    return json({ pool: p.name, kind: 'none' })
  }
  if (parts[1] === 'zfs' && parts[2] === 'replicas' && parts[3] && method === 'POST') {
    return json({ error: 'intranet-01 still runs on ' + w.HOSTS[1].name + ': shut it down there first, or migrate it' }, 409)
  }
  if (parts[1] === 'pools' && parts[3] === 'zfs' && method === 'PUT') {
    const z = w.zfsEfficiency[parts[2]]
    if (!z) return json({ error: parts[2] + ' is not a ZFS pool' }, 422)
    if ((body?.dedup === 'on' || body?.dedup === 'verify') && z.dedup === 'off' && !body?.acknowledgeDedupRam)
      return json({ error: 'invalid: ZFS deduplication keeps a table of every block in RAM. Confirm it to turn dedup on.' }, 422)
    Object.assign(z, { compression: body?.compression || z.compression, dedup: body?.dedup || z.dedup })
    return json(z)
  }
  const offered = nvmeExportsDemo(host, method, parts, q, body)
  if (offered) return offered
  if (op === 'GET storage/nvme') return json({ subsystems: w.nvmeSubsystems })
  if (op === 'POST storage/nvme/discover') {
    if (!/^\d+\.\d+\.\d+\.\d+$/.test(body?.portal ?? '')) return json({ error: `invalid: the portal "${body?.portal}" is not an IP address` }, 422)
    return json({ targets: w.nvmeTargets.map((x) => ({ ...x, portal: body.portal })) })
  }
  if (op === 'POST storage/nvme/connect') {
    if (w.nvmeSubsystems.some((s) => s.nqn === body?.nqn)) return none()
    const i = w.nvmeSubsystems.length
    w.nvmeSubsystems.push({ nqn: body.nqn, transport: 'tcp', address: `traddr=${body.portal},trsvcid=${body.port ?? 4420}`, state: 'live', managed: true,
      namespaces: [{ device: `/dev/nvme${i}n1`, nsid: 1, sizeBytes: 1.92e12, model: 'SPDK bdev Controller', serial: `SPDK0000000000000${i}` }] })
    return none()
  }
  if (op === 'POST storage/nvme/disconnect') {
    const i = w.nvmeSubsystems.findIndex((s) => s.nqn === body?.nqn)
    if (i >= 0) w.nvmeSubsystems.splice(i, 1)
    return none()
  }
  return undefined
}

/** /api/v1/storage/policies[/<id>] in the demo. */
function policyDemo(method: string, id: string | undefined, body: any): Reply {
  const now = new Date().toISOString()
  const i = w.storagePolicies.findIndex((p) => p.id === id)
  const onlyDefault = (keep: string) => w.storagePolicies.forEach((p) => p.id !== keep && (p.default = false))
  if (!id && method === 'GET') return json({ policies: [...w.storagePolicies].sort((a, b) => a.name.localeCompare(b.name, 'en')) })
  if (!id && method === 'POST') {
    if (!/^[a-z0-9][a-z0-9-]{0,38}[a-z0-9]$/.test(body?.id ?? '')) return json({ error: 'invalid: the policy ID is 2 to 40 lower-case letters, digits and dashes' }, 422)
    if (i >= 0 || w.storagePolicies.some((p) => p.id === body.id)) return json({ error: `exists: a policy ${body.id} exists already` }, 409)
    const p = { ...body, created: now, updated: now }
    if (p.default) onlyDefault(p.id)
    w.storagePolicies.push(p)
    return json(p, 201)
  }
  if (i < 0) return json({ error: `not found: no policy ${id}` }, 404)
  if (method === 'PUT') {
    w.storagePolicies[i] = { ...w.storagePolicies[i], ...body, id, updated: now }
    if (w.storagePolicies[i].default) onlyDefault(id!)
    return json(w.storagePolicies[i])
  }
  if (method === 'DELETE') {
    w.storagePolicies.splice(i, 1)
    return none()
  }
  return notFound()
}

export function handle(method: string, url: URL, body: any): Reply {
  let path = url.pathname
  let host = w.SELF
  const hm = HOST_RE.exec(path)
  if (hm) {
    const h = w.HOSTS.find((x) => x.id === hm[1])
    if (!h) return json({ error: 'no such host in this cluster' }, 404)
    host = h
    path = '/api/v1' + hm[2]
  }
  const q = url.searchParams
  const op = `${method} ${path}`
  const parts = path.split('/').slice(3).map(decodeURIComponent) // after /api/v1
  const answer = diagnoseDemo(host, method, parts, q)
  if (answer) return answer
  const trust = attestationDemo(host.id, method, parts)
  if (trust) return trust
  const back = journalDemo(host.id, method, parts, q, body, job, (m) => addMachine(host.id, m).uuid)
  if (back) return back
  const rz = resilienceDemo(method, parts, q, body, host.id, job)
  if (rz) return rz
  if (parts[0] === 'containers' || parts[0] === 'engines') {
    // The machines and servers have an engine each, like the hosts.
    const other = q.get('server')
    const e = other?.startsWith('away-') ? dockerOnly(other) : other && other !== 'host' ? enginesOf(other, /web|c4d5e/.test(w.machines.find((m) => 'vm-' + m.uuid === other)?.name ?? '')) : enginesOf(host.id, host.id === w.SELF.id)
    const a = parts[0] === 'engines' ? enginesDemo(e, method, parts.slice(1), body) : containersDemo(e, method, parts.slice(1), q, body, { memoryMiB: Math.floor((host.info.memoryKiB ?? 0) / 1024), cpus: host.info.cpus ?? 0 })
    if (!a) return notFound()
    if (a.job) return json(job('container', a.job.title, a.job.ms, a.job.run), a.status)
    if (a.text !== undefined) return { status: a.status, body: a.text, type: 'text/plain; charset=utf-8' }
    return a.json === undefined ? none() : json(a.json, a.status)
  }
  if (parts[0] === 'servers') {
    const mine = w.machines.filter((x) => x.host === host.id)
    const os: DemoOS[] = [
      { id: 'host', name: host.name, kind: 'host', os: 'debian', cpus: host.info.cpus ?? 8, memoryMiB: Math.floor((host.info.memoryKiB ?? 0) / 1024), diskGiB: 960, address: '192.0.2.10', running: true },
      ...mine.map((m, i): DemoOS => ({ id: 'vm-' + m.uuid, name: m.name, kind: 'machine', os: m.os, cpus: m.vcpus, memoryMiB: m.memoryMiB, diskGiB: m.diskGiB, address: `192.0.2.${30 + i}`, running: m.state === 'running' })),
    ]
    const a = serversDemo(os, method, parts.slice(1), q, body)
    if (!a) return notFound()
    if (a.job) return json(job('server', a.job.title, a.job.ms, a.job.run), a.status)
    if (a.text !== undefined) return { status: a.status, body: a.text, type: 'text/plain; charset=utf-8' }
    return a.json === undefined ? none() : json(a.json, a.status)
  }
  if (parts[0] === 'connections') {
    const here = (JSON.parse(String(handle('GET', new URL('/api/v1/servers', url), null).body)).servers as { id: string; name: string; way: string; state?: string; address?: string }[])
      .filter((x) => x.way && (!x.state || x.state === 'running')).map((x, i) => ({ id: x.id, name: x.name, address: x.address ?? `192.0.2.${10 + i}` }))
    const c = connectDemo(here, method, parts.slice(1), body)
    if (!c) return notFound()
    if (c.job) return json(job('server', c.job.title, c.job.ms, c.job.run), c.status)
    return c.json === undefined ? none() : json(c.json, c.status)
  }
  const inst = instantDemo(method, '/' + parts.join('/'), body, { backups: w.backups, machines: w.machines.map((x) => x.name), query: q })
  if (inst) {
    const { job: j, remove } = inst
    if (remove) w.machines.splice(0, w.machines.length, ...w.machines.filter((x) => x.uuid !== remove))
    if (j)
      return json(job(j.kind, j.title, 4000, () => {
        const uuid = j.machine ? addMachine(host.id, { name: j.machine, state: 'running' }).uuid : ''
        j.done(uuid)
        return j.result ?? uuid
      }), inst.status)
    return inst.json === undefined ? none() : json(inst.json, inst.status)
  }
  const arch = archivesDemo(
    method, '/' + parts.join('/'), q, body,
    {
      host: host.id, networks: w.networks.map((n) => `network:${n.name}`), machines: w.machines.filter((x) => x.host === host.id).map((x) => x.name),
      pools: w.pools.map((p) => ({ name: p.name, availableBytes: p.availableBytes, files: p.type === 'dir' || p.type === 'netfs' })),
      archives: [{ pool: w.pools[0].name, volume: 'wiki-20261201-090000.vm.tar.zst', sizeBytes: 3.8 * 2 ** 30 }],
    },
    (uuid) => w.machines.find((x) => x.uuid === uuid)?.name,
  )
  if (arch) {
    const { job: j, machine: m } = arch
    if (j) return json(job(j.kind, j.title, 5000, () => (m ? addMachine(host.id, m).uuid : j.result)), arch.status)
    return arch.json === undefined ? none() : json(arch.json, arch.status)
  }
  if (parts[0] === 'imports' && method === 'POST') {
    const a = importsDemo(parts[1], body)
    if (!a.machine) return json(a.json, a.status)
    const m = a.machine
    if (w.machines.some((x) => x.host === host.id && x.name === m.name)) return json({ error: `A machine named ${m.name} already exists.` }, 409)
    return json(job('import', `Import ${m.name}`, 4000, () => addMachine(host.id, m).uuid), a.status)
  }
  if (parts[0] === 'clouds') {
    const a = cloudsDemo(method, parts[1] === undefined ? undefined : decodeURIComponent(parts[1]), body)
    if (a && a.status < 300 && method !== 'GET') cloudHypervisors(hypervisorsOf(host.id, host.id === w.SELF.id))
    return a ? json(a.json, a.status) : notFound()
  }
  if (parts[0] === 'domains' && parts[2] === 'copy-to-cloud') {
    const from = w.machines.find((x) => x.uuid === parts[1])
    if (!from) return notFound()
    const to = cloudOf(body?.account)
    if (!to) return json({ error: 'Choose a cloud account.' }, 422)
    return json(job('copy', `Copy ${from.name} to ${to.name}`, 6000, () => `Image ${from.name}-20261222`), 202)
  }
  if (parts[0] === 'domains' && parts[2] === 'copy-to-hypervisor') {
    const from = w.machines.find((x) => x.uuid === parts[1])
    if (!from) return notFound()
    const a = copyToHvDemo(hypervisorsOf(host.id, host.id === w.SELF.id), from, body)
    return a.job ? json(job('copy', a.job.title, a.job.ms, a.job.run), a.status) : json(a.json, a.status)
  }
  if (parts[0] === 'hypervisors') {
    const a = hypervisorsDemo(hypervisorsOf(host.id, host.id === w.SELF.id), method, parts.slice(1), body, { memoryMiB: Math.floor((host.info.memoryKiB ?? 0) / 1024), cpus: host.info.cpus ?? 0 }, q)
    if (!a) return notFound()
    if (a.job) return json(job('create', a.job.title, a.job.ms, a.job.run), a.status)
    return a.json === undefined ? none() : json(a.json, a.status)
  }
  if (parts[0] === 'approvals') return approvalsDemo(method, parts.slice(1), body)
  if (parts[0] === 'access') return accessDemo(method, parts.slice(1), body)
  if (parts[0] === 'permissions') return permissionsDemo(method, parts[1], q, body)
  if (parts[0] === 'backup-sessions') return json({ sessions: demoSessions })
  if (parts[0] === 'restore-sessions') return method === 'GET' ? json({ sessions: [] }) : json({ error: DEMO_ONLY }, 422)
  if (parts[0] === 'domains' && parts[2] === 'backup-sessions') {
    if (method === 'DELETE') {
      demoSessions.splice(0, demoSessions.length, ...demoSessions.filter((x) => x.id !== parts[3]))
      return { status: 204, body: '', type: 'application/json' }
    }
    if (method === 'GET' && !parts[3]) return json({ sessions: demoSessions.filter((x) => x.uuid === parts[1]) })
    return json({ error: DEMO_ONLY }, 422)
  }
  if (parts[0] === 'domains' && parts[2] === 'checkpoints') return method === 'GET' ? json({ checkpoints: [] }) : json({ error: DEMO_ONLY }, 422)
  if (parts[0] === 's3') return bucketsDemo(method, parts.slice(1), body)
  if (parts[0] === 'disk-keys' || (parts[0] === 'storage' && parts[1]?.startsWith('rules')) || (parts[0] === 'domains' && parts[2] === 'encryption')) {
    const r = rulesDemo(method, parts, body, job)
    if (r) return r
  }
  if (parts[0] === 'storage' && parts[1] === 'backends') return backendsDemo()
  if (parts[0] === 'traffic' && parts[1] === 'attacks' && parts[2] === 'on') return json(job('setup', 'Look for attacks in the traffic', 3000, () => attacksOn(host.id)), 202)
  if (parts[0] === 'traffic') return trafficDemo(host.id, method, parts.slice(1), q, body)
  if (parts[0] === 'models' || (parts[0] === 'gpu' && parts[1] === 'jobs')) return gpuWorkDemo(host.id, method, parts, body, job)
  if (parts[0] === 'away') {
    const a = awayDemo(method, parts.slice(1), q, body)
    if (a) return a
  }
  if (parts[0] === 'standby') {
    const list = hypervisorsOf(host.id, host.id === w.SELF.id).list.filter((h) => h.cloud)
    const accounts = list.map((h) => ({ name: h.name, kind: h.kind, copies: ['aws', 'azure', 'google', 'oracle'].includes(h.kind), platform: h.id }))
    return standbyDemo(host.id, method, parts, body, accounts, [], w.snapshotOf(host).host.cpuPercent, job)
  }
  if (parts[0] === 'desktops') return desktopsDemo(host.id, method, parts, body, job)
  if (parts[0] === 'port-forwards') return forwardsDemo(host.id, method, parts[1], body)
  if (parts[0] === 'dns-zone') return zoneDemo(method, parts[1], body)
  if (parts[0] === 'network-acls') return aclsDemo(host.id, method, parts.slice(1), body)
  if (['envs', 'env-copies', 'env-trials', 'env-hooks'].includes(parts[0])) return envsDemo(method, parts, body, job)
  if (parts[0] === 'gitops') return gitopsDemo(method, parts.slice(1), body, job)
  if (['workflows', 'workflow-runs', 'workflow-hooks'].includes(parts[0])) return workflowsDemo(method, parts, body)
  if (parts[0] === 'business') return businessDemo(method, parts.slice(1), q, body)
  if ((parts[0] === 'account' || parts[0] === 'auth') && parts[1] === 'portal') return json({ portal: null })
  if (parts[0] === 'profiles') return profilesDemo(method, parts.slice(1), body)
  if (parts[0] === 'sdn') return sdnDemo(method, parts.slice(1), q, body)
  if (parts[0] === 'ceph') return cephDemo(method, parts.slice(1), host, body)
  if (parts[0] === 'physnet') return physnetDemo(method, parts.slice(1), body)
  if (parts[0] === 'k8s') return k8sDemo(method, parts.slice(1), body)
  if (parts[0] === 'baremetal') return baremetalDemo(method, parts.slice(1), body)
  if (parts[0] === 'storage' && parts[1] === 'policies') return policyDemo(method, parts[2], body)
  if (parts[0] === 'storage') {
    const r = storageEffDemo(host.id, method, parts, q, body)
    if (r) return r
  }

  switch (op) {
    // Session and account
    case 'GET /api/v1/version':
      return json({ version: '0.6.0-demo' })
    case 'GET /api/v1/auth/session':
      return json(session)
    case 'POST /api/v1/auth/login':
      session = { mode: 'pam', user: body?.user || 'demo', role: 'admin' }
      return json(session)
    case 'POST /api/v1/auth/logout':
      session = { mode: 'pam' }
      return none()
    case 'GET /api/v1/auth/methods':
      return json({ ldap: true, oidc: true, oidcLabel: 'Sign in with Keycloak', root: false })
    case 'GET /api/v1/account/2fa':
      return json({ available: true, enabled: true, since: ago(60 * 86400e3), recoveryLeft: 8 })
    case 'GET /api/v1/twofactor/users':
      return json({ users: ['onur', 'deniz'] })
    case 'GET /api/v1/account/access':
      return json({ role: 'admin', rules: [], machines: {} })
    case 'GET /api/v1/tokens':
      return json({
        fingerprint: '3fa91d5c0b7e42d6a8840f1b6cc2e57d914ab03f68de7715c2094be1a6f3d870',
        tokens: [
          { id: 'tok-1', name: 'ci-bot', owner: 'onur', role: 'operator', created: ago(30 * 86400e3), expires: new Date(Date.now() + 60 * 86400e3).toISOString(), lastUsed: ago(6 * 3600e3) },
          { id: 'tok-2', name: 'terraform', owner: 'onur', role: 'admin', created: ago(12 * 86400e3), lastUsed: ago(2 * 86400e3) },
        ],
      })
    case 'POST /api/v1/tokens':
      return json({ token: { id: 'tok-new', name: body?.name ?? 'token', owner: 'demo', role: body?.scope || body?.role === 'backup' ? 'member' : (body?.role ?? 'viewer'), scope: body?.scope ?? (body?.role === 'backup' ? [{ object: { kind: 'cluster' }, relations: ['can_backup'] }] : undefined), created: new Date().toISOString() }, secret: 'vmt_demo_0000000000000000000000000000' })
    case 'GET /api/v1/quotas/mine':
      return json({ unlimited: true })
    case 'GET /api/v1/quotas':
      return json({ rules: settings.quotas })
    case 'PUT /api/v1/quotas':
      if (!Array.isArray(body?.rules)) return json({ error: 'send the rules as a list' }, 422)
      settings.quotas = body.rules
      return json({ rules: settings.quotas })
    case 'POST /api/v1/account/2fa/setup':
    case 'POST /api/v1/account/2fa/confirm':
    case 'POST /api/v1/host/mdevs':
    case 'POST /api/v1/networks/wifi':
      return json({ error: DEMO_ONLY }, 422)
    case 'GET /api/v1/networks/wifi':
      return json({ bridges: [] }) // the demo hosts have no Wi-Fi card
    case 'GET /api/v1/signin-config':
      return json({ redirectUrl: oidcCallback(), config: settings.signin })
    case 'PUT /api/v1/signin-config':
      settings.signin = { ...settings.signin, ...body }
      return json({ redirectUrl: oidcCallback(), config: settings.signin })
    case 'GET /api/v1/update':
      return json({ current: '0.6.0-demo', repo: 'onurbaydas/VirtoMir', available: false, installable: false, reason: 'This is the online demo; install VirtoMir on a host to get updates.', checkedAt: new Date().toISOString() })
    case 'GET /api/v1/setup':
      return json({
        done: true,
        arch: 'x86_64',
        backupDir: '/var/lib/virtomir/backups',
        checks: [
          { id: 'kvm', ok: true, needed: true, title: 'KVM acceleration', detail: '/dev/kvm is there (AMD-V).' },
          { id: 'pool', ok: true, needed: true, title: 'A storage pool', detail: '4 pools, default at /var/lib/libvirt/images.' },
          { id: 'network', ok: true, needed: true, title: 'A network for machines', detail: 'default (NAT, 192.168.122.0/24) starts with the host.' },
          { id: 'backups', ok: true, needed: false, title: 'A backup location', detail: '/var/lib/virtomir/backups' },
          { id: 'image', ok: true, needed: false, title: 'An installer or cloud image', detail: '5 images in pool iso.' },
        ],
      })
    case 'GET /api/v1/openapi.json':
      return json({
        paths: {
          '/api/v1/domains': { get: { summary: 'List machines', description: 'role: viewer' }, post: { summary: 'Create a machine', description: 'role: admin' } },
          '/api/v1/domains/{uuid}': { get: { summary: 'Machine details', description: 'role: viewer' }, delete: { summary: 'Delete a machine', description: 'role: admin' } },
          '/api/v1/domains/{uuid}/actions/{action}': { post: { summary: 'Start, shut down, reboot …', description: 'role: operator' } },
          '/api/v1/domains/{uuid}/snapshots': { get: { summary: 'List snapshots', description: 'role: viewer' }, post: { summary: 'Take a snapshot', description: 'role: operator' } },
          '/api/v1/metrics': { get: { summary: 'Prometheus metrics', description: 'role: viewer' } },
          '/api/v1/stream': { get: { summary: 'Live snapshots (Server-Sent Events)', description: 'role: viewer' } },
        },
      })

    // Cluster
    case 'GET /api/v1/cluster':
      return json({
        enabled: true,
        selfId: w.SELF.id,
        members: w.HOSTS.map((h) => ({ id: h.id, name: h.name, address: `https://10.20.0.1${w.HOSTS.indexOf(h) + 1}:8420`, fingerprint: 'SHA256:' + h.id.repeat(2).slice(0, 43), self: h.self, reachable: true, version: w.hostVersions[h.id] })),
        mixedVersions: new Set(Object.values(w.hostVersions)).size > 1,
        minVersion: Object.values(w.hostVersions).sort()[0],
      })
    case 'GET /api/v1/cluster/lcm': {
      const plans = w.lcmPlans.map(advanceLCM)
      return json({ enabled: true, activePlan: plans.find((p) => p.state === 'running' || p.state === 'paused'), plans: [...plans].reverse() })
    }
    case 'POST /api/v1/cluster/lcm/precheck':
      return json({
        checks: w.HOSTS.map((h) => ({ hostId: h.id, hostName: h.name, ok: true, problems: [] })),
      })
    case 'POST /api/v1/cluster/lcm/start': {
      if (w.lcmPlans.map(advanceLCM).some((p) => p.state === 'running' || p.state === 'paused')) return json({ error: 'a rolling upgrade is already running' }, 409)
      const order = [...w.HOSTS.filter((h) => !h.self), w.SELF].map((h) => h.id)
      const plan = {
        id: `lcm-${String(w.lcmPlans.length + 1).padStart(4, '0')}`, started: new Date().toISOString(), state: 'running' as const, hostOrder: order,
        targetVersion: body?.targetVersion || '0.6.0-demo', osUpdates: !!body?.osUpdates, reboot: !!body?.reboot, moveBack: !!body?.moveBack,
        startedBy: session.user ?? 'demo', maintenance: [], steps: [],
      }
      w.lcmPlans.push(plan)
      return json(advanceLCM(plan), 202)
    }
    case `GET /api/v1/cluster/lcm/plans/${parts[3]}`:
    case `POST /api/v1/cluster/lcm/plans/${parts[3]}/${parts[4]}`: {
      const plan = w.lcmPlans.find((p) => p.id === parts[3])
      if (!plan) return json({ error: 'no such plan' }, 404)
      if (method === 'POST') {
        const cur = advanceLCM(plan)
        if (cur.state !== 'running' && cur.state !== 'paused') return json({ error: 'this plan is not running on this host' }, 409)
        if (parts[4] === 'abort') Object.assign(plan, { state: 'aborted', finished: new Date().toISOString(), steps: cur.steps })
        else plan.state = parts[4] === 'pause' ? 'paused' : 'running'
      }
      return json(advanceLCM(plan))
    }
    case 'GET /api/v1/cluster/cpu-baseline':
      return json({ model: 'EPYC-Genoa', hosts: 3 })
    case 'POST /api/v1/cluster/invite':
      return json({ code: 'VMJ1-DEMO-7Q4K-PX2M-9WTE', address: 'https://10.20.0.11:8420', expires: new Date(Date.now() + 15 * 60e3).toISOString() })
    case 'POST /api/v1/cluster/join':
      return json({ error: DEMO_ONLY }, 422)
    case 'GET /api/v1/images':
      return json({ images: CATALOG_IMAGES.map((i) => ({ ...i, pools: keptImages[i.id] ?? [] })) })
    case 'GET /api/v1/containers/images':
      return json({
        available: true,
        images: [
          { key: 'debian-13', label: 'Debian 13 (trixie)' },
          { key: 'ubuntu-24.04', label: 'Ubuntu 24.04 LTS' },
          { key: 'alpine-3.22', label: 'Alpine Linux 3.22' },
        ],
      })
    case 'GET /api/v1/host/confidential':
      return json({ kinds: ['sev', 'sev-snp'] })
    case 'GET /api/v1/host/ksm':
      return json({ supported: true, active: true, pagesShared: 81234, pagesSharing: 412870, pagesUnshared: 96120, pagesVolatile: 2210, savedBytes: 412870 * 4096, sleepMillisecs: 20, pagesToScan: 100 })
    case 'GET /api/v1/activity/siem':
      return json(siem)
    case 'PUT /api/v1/activity/siem': {
      const { secret, ...rest } = body as Record<string, unknown>
      if (rest.enabled && !/^(udp|tcp|tls|https?):\/\/[^/]+/.test(String(rest.target))) return json({ error: 'target must look like udp://host:514, tcp://host:514 or tls://host:6514' }, 422)
      siem = { ...rest, hasSecret: !!secret || !!rest.hasSecret }
      return json(siem)
    }
    case 'GET /api/v1/host/snmp':
      return json(snmpReply())
    case 'PUT /api/v1/host/snmp':
      if (body?.enabled && body.community && !body.from) return json({ error: 'invalid: say which address or network may ask, like 10.0.0.0/24' }, 422)
      snmp = { enabled: !!body?.enabled, community: String(body?.community ?? ''), from: String(body?.from ?? '') }
      return json(snmpReply())
    case 'GET /api/v1/heartbeat':
      return json(heartbeat)
    case 'PUT /api/v1/heartbeat':
      if (body?.enabled && !/^https?:\/\/[^/]+/.test(String(body.url))) return json({ error: 'the address must look like https://hc-ping.com/your-check' }, 422)
      heartbeat = { enabled: !!body?.enabled, url: String(body?.url ?? ''), ...(body?.enabled ? { lastPing: new Date().toISOString() } : {}) }
      return json(heartbeat)
    case 'GET /api/v1/storage/zfs/replicas':
      return json({ replicas: zfsReplicas })
    case 'GET /api/v1/storage/zfs/replications':
      return json({
        datasets: ['tank/vms', 'tank/vms/db-01-disk0', 'tank/vms/erp-disk0', 'tank/backup'],
        replications: [
          {
            spec: { id: 'rep-demo00000001', sourcePool: 'tank/vms', sourceVolume: 'db-01-disk0', targetHost: 'root@10.20.0.12', targetPool: 'dr', intervalMinutes: 15, enabled: true, keep: 3 },
            state: 'idle',
            lastSync: new Date(Date.now() - 6 * 60e3).toISOString(),
            lastSnapshot: 'virtomir-rep-' + new Date(Date.now() - 6 * 60e3).toISOString().slice(0, 19).replace(/[-:]/g, '').replace('T', '-'),
            bytesTransferred: 184 * 2 ** 20,
          },
        ],
      })
    case 'GET /api/v1/cluster/drs/placement': {
      const best = drsHostMetrics().sort((a, b) => a.cpuPct + a.memPct - (b.cpuPct + b.memPct))[0]
      return json({ hostId: best.id, hostName: best.name, cpuPct: best.cpuPct, memPct: best.memPct })
    }
    case 'GET /api/v1/cluster/drs':
      return json(demoDRS())
    case 'PUT /api/v1/cluster/drs/config':
      Object.assign(drsConfig, { mode: body?.mode ?? drsConfig.mode, thresholdStdDev: body?.thresholdStdDev ?? drsConfig.thresholdStdDev })
      return json({ status: 'ok' })
    case 'POST /api/v1/cluster/drs/rules': {
      const id = newUUID().replace(/-/g, '').slice(0, 16)
      const r: PlacementRule = {
        id,
        name: body?.name || 'Rule',
        kind: body?.kind === 'vm_host_affinity' ? 'vm_host' : body?.kind || 'vm_anti_affinity',
        enabled: body?.enabled !== false,
        strength: body?.mandatory ? 'must' : 'should',
        domains: body?.domains || [],
        hosts: body?.targetHost ? [body.targetHost] : undefined,
      }
      demoPlacementRules.push(r)
      return json({ status: 'created', id: r.id })
    }
    case 'GET /api/v1/cluster/inventory/machines': {
      const all = w.HOSTS.flatMap((h) =>
        w.onHost(h.id).map((m, i) => ({
          ...w.liveDomain(m, i),
          hostId: h.id,
          hostName: h.name,
        })),
      )
      return json({ domains: all })
    }

    // Placement (ADR-0062)
    case 'GET /api/v1/placement':
      return json({ rules: demoPlacementRules, hostLabels: demoHostLabels, violations: getDemoViolations() })
    case 'POST /api/v1/placement/rules': {
      if (!body?.name?.trim()) return json({ error: 'rule name is required' }, 422)
      if (body.kind === 'vm_anti_affinity' && (!body.domains || body.domains.length < 2)) return json({ error: 'anti-affinity rule requires at least two VMs' }, 422)
      if (body.kind === 'vm_host' && (!body.hosts || body.hosts.length < 1)) return json({ error: 'vm-host rule requires at least one host' }, 422)
      if (!body.domains || body.domains.length < 1) return json({ error: 'at least one VM must be assigned to the rule' }, 422)
      const id = body.id || newUUID().replace(/-/g, '').slice(0, 16)
      const rule: PlacementRule = {
        id,
        name: body.name.trim(),
        kind: body.kind,
        enabled: body.enabled !== false,
        strength: body.strength || 'must',
        domains: body.domains || [],
        hosts: body.hosts,
        exclude: !!body.exclude,
        across: body.kind !== 'vm_host' && body.across ? body.across : undefined,
      }
      const existing = demoPlacementRules.findIndex((r) => r.id === id)
      if (existing >= 0) demoPlacementRules[existing] = rule
      else demoPlacementRules.push(rule)
      return json(rule, 201)
    }
    case 'GET /api/v1/placement/violations':
      return json(getDemoViolations())
    case 'POST /api/v1/placement/check':
      return json(demoPlacementCheck(body?.domainUuid ?? '', body?.hostId ?? ''))

    // Live data
    case 'GET /api/v1/summary':
      return json(w.snapshotOf(host))
    case 'GET /api/v1/host':
      return json(host.info)
    case 'GET /api/v1/history':
      return history(host, q)
    case 'GET /api/v1/jobs':
      return json({ jobs: [...jobs.values()].reverse() })

    // Machines
    case 'GET /api/v1/domains':
      return json({ domains: w.onHost(host.id).map((m, i) => w.liveDomain(m, i)) })
    case 'POST /api/v1/domains':
      return createMachine(host, body as CreateSpec)
    case 'POST /api/v1/domains/import':
      return json({ error: DEMO_ONLY }, 422)

    // Projects (ADR-0060)
    case 'GET /api/v1/projects':
      return json({ projects: w.projects })
    case 'POST /api/v1/projects': {
      const p = body as Project
      if (!p?.id || !p?.name) return json({ error: 'a project needs an ID and a name' }, 422)
      if (w.projects.some((x) => x.id === p.id)) return json({ error: `a project named ${p.id} exists already` }, 409)
      const created: Project = { ...p, created: new Date().toISOString() }
      w.projects.push(created)
      return json({ project: created }, 201)
    }

    // Storage and networks
    case 'GET /api/v1/storage/pools':
      return json({ pools: w.pools })
    case 'POST /api/v1/storage/pools':
    case 'POST /api/v1/cluster/pools': {
      const made = addPool(body)
      if (made) return made
      return json(path.includes('/cluster/') ? { results: w.HOSTS.map((h) => ({ host: h.name, ok: true })) } : {})
    }
    case 'POST /api/v1/networks':
    case 'POST /api/v1/cluster/networks': {
      const made = addNetwork(body)
      if (made) return made
      return json(path.includes('/cluster/') ? { results: w.HOSTS.map((h) => ({ host: h.name, ok: true })) } : {})
    }
    case 'GET /api/v1/host/setup':
      return json({ features: setup.features, watchdog: setup.watchdog })
    case 'POST /api/v1/host/setup/iommu':
      return json({ params: ['amd_iommu=on', 'iommu=pt'], method: 'grub', rebootNeeded: true, backup: '/etc/default/grub.virtomir-backup' })
    case 'POST /api/v1/host/setup/watchdog':
      setup.watchdog = true
      return json({ watchdog: true })
    case 'POST /api/v1/host/setup/ssh-authorize':
      return none()
    case 'POST /api/v1/host/setup/ssh-trust': {
      const target = String(body?.target ?? '').replace(/^root@/, '').trim()
      const publicKey = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoDemoDemoDemoDemoDemoDemoDemoDemoDemo virtomir@hv-01'
      if (!/^[A-Za-z0-9.:-]+$/.test(target)) return json({ error: 'the target is a host name or address (or root@host)' }, 422)
      const member = w.HOSTS.find((h, i) => h.name === target || `10.20.0.1${i + 1}` === target)
      return member
        ? json({ authorized: true, verified: true, publicKey })
        : body?.password
          ? json({ authorized: true, verified: true, publicKey })
          : json({ authorized: false, verified: false, needsPassword: true, publicKey, reason: `${target} is not a member of this cluster. Enter root's password on ${target} once: VirtoMir adds this host's key there and does not keep the password.` })
    }
    case 'POST /api/v1/storage/discover':
      return json({ found: demoFoundStorage(body) })
    case 'POST /api/v1/storage/connect':
      return connectFoundStorage(body)
    case 'GET /api/v1/networks':
      return json({ networks: w.networks })

    // Catalog (ADR-0065)
    case 'GET /api/v1/catalog/blueprints': {
      const pj = q.get('project')
      return json({
        blueprints: w.catalogBlueprints.filter((b) => !pj || !b.allowedProjects?.length || b.allowedProjects.includes(pj)),
      })
    }
    case 'POST /api/v1/catalog/blueprints': {
      const bp = body as Blueprint
      if (!bp?.id?.trim() || !bp?.name?.trim()) return json({ error: 'a blueprint needs an ID and a name' }, 422)
      if (w.catalogBlueprints.some((x) => x.id === bp.id)) return json({ error: `a blueprint named ${bp.id} exists already` }, 409)
      const invalid = validateBlueprint(bp)
      if (invalid) return json({ error: invalid }, 422)
      const created = { ...bp, defaultPresetId: bp.defaultPresetId || bp.presets[0].id, created: new Date().toISOString(), updated: new Date().toISOString() }
      w.catalogBlueprints.push(created)
      return json({ blueprint: created }, 201)
    }
    case 'GET /api/v1/catalog/requests': {
      const st = q.get('status')
      const pj = q.get('project')
      const reqUser = q.get('requester')
      return json({
        requests: w.catalogRequests.filter((r) => (!st || r.status === st) && (!pj || r.projectId === pj) && (!reqUser || r.requester === reqUser)).map(maskedRequest),
      })
    }
    case 'POST /api/v1/catalog/requests': {
      const req = body as CatalogRequest
      const bp = w.catalogBlueprints.find((x) => x.id === req?.blueprintId)
      if (!bp) return json({ error: `no blueprint ${req?.blueprintId}` }, 404)
      const proj = w.projects.find((x) => x.id === req?.projectId)
      if (!proj) return json({ error: `no project ${req?.projectId}` }, 404)
      for (const f of bp.cloudInitFields ?? []) {
        if (f.required && !String(req?.fieldValues?.[f.key] ?? '').trim()) {
          return json({ error: `field "${f.label || f.key}" is required` }, 422)
        }
      }
      const preset = bp.presets.find((p) => p.id === req?.presetId) ?? bp.presets[0]
      if (bp.allowedProjects?.length && !bp.allowedProjects.includes(proj.id)) return json({ error: `project ${proj.id} may not order ${bp.id}` }, 422)
      if (req?.network && bp.allowedNetworks?.length && !bp.allowedNetworks.includes(req.network)) return json({ error: `network ${req.network} not allowed by ${bp.id}` }, 422)
      const days: number = req?.leaseDays || bp.defaultLeaseDays || 30
      if (bp.maxLeaseDays && days > bp.maxLeaseDays) return json({ error: `lease of ${days} days exceeds the ${bp.id} maximum of ${bp.maxLeaseDays}` }, 422)
      const created: CatalogRequest = {
        ...req,
        // The suffix keeps IDs unique: two orders in the same millisecond must not collide.
        id: `req-${Date.now().toString(36)}-${++reqSeq}`,
        requester: session.user ?? 'demo',
        presetId: preset.id,
        vcpus: preset.vcpus,
        memoryMiB: preset.memoryMiB,
        diskGiB: preset.diskGiB,
        leaseDays: days,
        status: bp.requireApproval ? 'pending_approval' : 'active',
        createdAt: new Date().toISOString(),
      }
      w.catalogRequests.push(created)
      if (created.status === 'active') provision(created, bp)
      return json(maskedRequest(created), 201)
    }
    case 'GET /api/v1/catalog/pricing':
      return json(w.pricing)
    case 'PUT /api/v1/catalog/pricing': {
      const pc = body as PricingConfig
      if (![pc?.vcpuHour, pc?.ramGiBHour, pc?.diskGiBMonth].every((v) => Number.isFinite(v) && (v as number) >= 0)) return json({ error: 'rates must be non-negative numbers' }, 422)
      const currency = pc.currency?.trim() || w.pricing.currency
      if (!currency || !/^[\p{Sc}\p{L}]{1,6}$/u.test(currency)) return json({ error: 'currency must be 1 to 6 letters or currency symbols' }, 422)
      const next: PricingConfig = { vcpuHour: pc.vcpuHour, ramGiBHour: pc.ramGiBHour, diskGiBMonth: pc.diskGiBMonth, currency }
      w.setPricing(next)
      return json({ pricing: next })
    }
    case 'GET /api/v1/catalog/showback':
      return showback(q)

    // Backups and schedules
    case 'GET /api/v1/backups': {
      const d = q.get('domain')
      return json({ backups: w.backups.filter((b) => !d || b.domain === d || b.domainUuid === d), dir: '/var/lib/virtomir/backups' })
    }
    case 'POST /api/v1/backups/restore':
      return json(job('restore', `Restore ${body?.name ?? 'backup'}`, 5000, () => addMachine(host.id, { name: body?.name || 'restored' }).uuid))
    case 'GET /api/v1/backups/settings':
      return json({ backupDir: settings.backupDir })
    case 'PUT /api/v1/backups/settings':
      if (!String(body?.backupDir ?? '').startsWith('/')) return json({ error: 'the backup folder must be an absolute path' }, 422)
      settings.backupDir = body.backupDir
      return json({ backupDir: settings.backupDir })
    case 'GET /api/v1/offsite':
      return json({ config: settings.offsite, status: { tool: settings.offsite.tool ?? 'restic', version: `${settings.offsite.tool ?? 'restic'} 0.18.1`, configured: !!settings.offsite.repository, key: settings.offsite.tool === 'pbs' } })
    case 'PUT /api/v1/offsite':
      settings.offsite = { ...settings.offsite, ...body }
      return json({ config: settings.offsite, status: { tool: settings.offsite.tool ?? 'restic', version: `${settings.offsite.tool ?? 'restic'} 0.18.1`, configured: !!settings.offsite.repository, key: settings.offsite.tool === 'pbs' } })
    case 'GET /api/v1/offsite/snapshots':
      return json({
        snapshots: w.backups.slice(0, 4).map((b, i) => ({ id: `${i}a1f9c2e7d4b3`.padEnd(64, '0'), shortId: `${i}a1f9c2e`, time: b.created, host: 'hv-01', machine: b.domain, domainUuid: b.domainUuid, backup: b.id, path: `/var/lib/virtomir/backups/${b.id}`, sizeBytes: b.sizeBytes * 0.6 })),
      })
    case 'POST /api/v1/offsite/upload':
      return json(job('offsite', 'Copy backup off-site', 5000))
    case 'POST /api/v1/offsite/restore':
      return json(job('offsite', 'Bring backup back from off-site', 5000))
    case 'POST /api/v1/offsite/check':
      return json({ message: 'The repository answers; 41 snapshots, last check 2 days ago.' })
    case 'GET /api/v1/schedules': {
      const d = q.get('domain')
      return json({ schedules: w.schedules.filter((s) => !d || s.domain === d || w.byUUID(d)?.name === s.domain) })
    }
    case 'PUT /api/v1/schedules': {
      const s = body as ScheduleInfo
      if (!s.id) s.id = `sch-${Date.now()}`
      const i = w.schedules.findIndex((x) => x.id === s.id)
      if (i >= 0) w.schedules[i] = { ...w.schedules[i], ...s }
      else w.schedules.push({ ...s, nextRun: new Date(Date.now() + 3600e3).toISOString() })
      return json(s)
    }

    // Alerts and activity
    case 'GET /api/v1/alerts':
      // Each alert belongs to the host of its machine (pool alerts to this host).
      return json({ alerts: w.alerts.filter((a) => (a.subjectId ? w.byUUID(a.subjectId)?.host : w.SELF.id) === host.id) })
    case 'GET /api/v1/alerts/config':
      return json(w.alertConfig)
    case 'POST /api/v1/alerts/test':
      return none()
    case 'GET /api/v1/activity':
      return json({ entries: host.self ? w.activity : w.activity.slice(4) })

    // Compliance, FIPS and audit verification (ADR-0064)
    case 'GET /api/v1/compliance/checks':
      return json(w.compliance(host.id))
    case 'POST /api/v1/compliance/checks/run':
      return json(w.compliance(host.id, true))
    case 'GET /api/v1/compliance/frameworks':
      return frameworksDemo(host, w.compliance(host.id).results, q)
    case 'GET /api/v1/compliance/fips':
      return json(w.demoFIPS)
    case 'GET /api/v1/cluster/compliance':
      return json(w.HOSTS.map((h) => w.compliance(h.id)))
    case 'POST /api/v1/activity/verify':
      return json(w.demoAuditVerification[host.id] ?? w.demoAuditVerification[w.SELF.id])
    case 'GET /api/v1/activity/export': {
      const rows = host.self ? w.activity : w.activity.slice(4)
      if (q.get('format') === 'csv')
        return {
          status: 200,
          type: 'text/csv; charset=utf-8',
          body: ['time,user,method,path,status,error', ...rows.map((e) => [e.time, e.user, e.method, e.path, String(e.status), e.error ?? ''].map((f) => (/[",]/.test(f) ? '"' + f.replaceAll('"', '""') + '"' : f)).join(','))].join('\n'),
        }
      return { status: 200, type: 'application/jsonl; charset=utf-8', body: rows.map((e) => JSON.stringify(e)).join('\n') }
    }

    // Host
    case 'GET /api/v1/host/devices':
      return json(host.self ? w.hardware : { iommu: true, pci: [], usb: [], mdevs: [] })
    case 'GET /api/v1/host/chassis':
      return json({ ...w.chassis, serial: w.chassis.serial + host.name.slice(-1) })
    case 'GET /api/v1/host/topology':
      return json(w.topology())
    case 'GET /api/v1/host/gpus':
      return json({ gpus: host.self ? w.gpus : (w.memberGPUs[host.id] ?? []) })
    case 'GET /api/v1/cluster/gpus':
      return json({ gpus: w.clusterGPUs() })
    case 'GET /api/v1/gpu/pools':
      return json({ pools: w.gpuPools.map(w.gpuPoolView) })
    case 'POST /api/v1/gpu/pools': {
      if (w.gpuPools.some((p) => p.id === body?.id)) return json({ error: `exists: a GPU pool ${body.id} exists already` }, 409)
      const p = { ...body, created: new Date().toISOString() }
      w.gpuPools.push(p)
      return json(p, 201)
    }
    case `GET /api/v1/gpu/pools/${parts[2]}`:
    case `PUT /api/v1/gpu/pools/${parts[2]}`:
    case `DELETE /api/v1/gpu/pools/${parts[2]}`: {
      const i = w.gpuPools.findIndex((p) => p.id === parts[2])
      if (i < 0) return json({ error: 'no GPU pool ' + parts[2] }, 404)
      if (method === 'GET') return json(w.gpuPoolView(w.gpuPools[i]))
      if (method === 'DELETE') {
        w.gpuPools.splice(i, 1)
        return none()
      }
      w.gpuPools[i] = { ...w.gpuPools[i], ...body, id: parts[2] }
      return json(w.gpuPools[i])
    }
    case `GET /api/v1/gpu/pools/${parts[2]}/availability`: {
      const p = w.gpuPools.find((x) => x.id === parts[2])
      return p ? json({ hosts: w.gpuPoolView(p).hosts }) : json({ error: 'no GPU pool ' + parts[2] }, 404)
    }
    case 'POST /api/v1/gpu/placement': {
      const p = w.gpuPools.find((x) => x.id === body?.poolId)
      if (!p) return json({ error: 'no GPU pool' }, 404)
      const cands = (w.gpuPoolView(p).hosts ?? []).filter((h) => p.kind !== 'mig' && h.free >= (body?.count ?? 1)).sort((a, b) => b.free - a.free)
        .map((h) => ({ hostId: h.hostId, hostName: h.hostName, available: h.free }))
      return cands.length ? json({ best: cands[0], candidates: cands }) : none()
    }
    case 'GET /api/v1/host/interfaces':
      return json({ interfaces: w.interfaces })
    case 'GET /api/v1/host/network':
      return json({ backend: 'netplan', created: [{ kind: 'bridge', name: 'br0', ports: ['bond0'], stp: false, takeAddressFrom: 'bond0', backend: 'netplan', created: ago(120 * 86400e3) }] })
    case 'GET /api/v1/host/capture':
      return json({ error: 'Packet capture needs a real host (tcpdump). It is not part of the online demo.' }, 501)

    // HA, resource pools, reports
    case 'GET /api/v1/ha/status':
      return json(withSites(w.haStatus(), demoHostLabels))
    case 'GET /api/v1/respools':
      return json({ pools: w.respools })
    case 'GET /api/v1/reports':
      return json({ reports: w.reports })
    case 'POST /api/v1/reports': {
      const kind = body?.kind ?? 'capacity'
      const TITLES: Record<string, string> = {
        capacity: 'Capacity — cluster',
        inventory: 'Machine inventory',
        backup_sla: 'Backup compliance',
        compliance: 'Security compliance',
        documentation: 'Documentation',
      }
      if (kind === 'documentation' ? body?.format === 'csv' : body?.format === 'md') return json({ error: 'this report cannot be made in this format' }, 422)
      const r = { id: `rep-${Date.now()}`, kind, title: TITLES[kind] ?? 'Report', format: body?.format ?? 'html', generatedAt: new Date().toISOString(), sizeBytes: 47100, summary: kind === 'compliance' ? '3 hosts · 75% average compliance score · 11 checks per host' : '3 hosts · 14 machines · N+1: yes', by: 'demo' }
      w.reports.unshift(r)
      return json(r)
    }
    case 'GET /api/v1/report-schedules':
      return json({ schedules: w.reportSchedules })
    case 'GET /api/v1/insights': {
      const f = (days: number, confidence: number) => ({ metric: '', slope: 0.4, daysUntilFull: days, confidence, insufficientData: false, seasonal: true })
      const ms = w.machines.filter((m) => m.host === host.id)
      return json({
        host: { cpu: f(-1, 0.62), mem: f(143, 0.81) },
        pools: [
          { name: 'default', capacityBytes: 1.8e12, allocationBytes: 1.31e12, forecast: f(24, 0.9) },
          { name: 'nvme-fast', capacityBytes: 3.6e12, allocationBytes: 0.9e12, forecast: f(-1, 0.4) },
        ],
        machines: ms.map((m, i) => {
          const big = i % 3 === 0 && m.vcpus > 2
          return {
            uuid: m.uuid, name: m.name, state: m.state, currentVcpus: m.vcpus, currentMemMiB: m.memoryMiB,
            suggestedVcpus: big ? Math.max(1, m.vcpus / 2) : m.vcpus, suggestedMemMiB: m.memoryMiB,
            oversized: big, undersized: false,
            reasons: big ? [`CPU is oversized (p95=6.2% < 15%, p99=21.0% < 35%): suggest reducing from ${m.vcpus} to ${Math.max(1, m.vcpus / 2)} vCPUs`] : [],
          }
        }),
      })
    }

    // VMware (ADR-0061)
    case 'GET /api/v1/vmware/connection':
      return json(demoConnection)
    case 'PUT /api/v1/vmware/connection': {
      const c = body as VMwareConnection
      if (c.password && c.password !== '••••••••') demoConnection.password = c.password
      demoConnection = { ...demoConnection, ...c, password: demoConnection.password || '••••••••' }
      return json(demoConnection)
    }
    case 'DELETE /api/v1/vmware/connection':
      demoConnection = {}
      return none()
    case 'POST /api/v1/vmware/connection/test':
      return json({ ok: true, message: 'Connected successfully to vCenter 8.0.2 (demo).' })
    case 'GET /api/v1/vmware/inventory':
      return json(demoInventory)
    case 'POST /api/v1/vmware/preflight': {
      const vmIds = (body?.vmIds as string[]) || []
      const poolName = (body?.pool as string)?.trim()
      if (!poolName) return json({ error: 'choose the storage pool' }, 422)
      const pool = w.pools.find((x) => x.name === poolName)
      if (!pool) return json({ error: `storage pool not found: ${poolName}` }, 422)
      if (!pool.active) return json({ error: `storage pool '${poolName}' is not active` }, 409)

      const issues: Record<string, string[]> = {}
      const items = vmIds.map((id) => {
        const iss: string[] = []
        const vm = demoInventory.vms.find((v) => v.id === id)
        if (!vm) {
          iss.push(`VM "${id}" not found in VMware inventory`)
        } else {
          if (vm.powerState === 'on') {
            if (vm.whyOff) iss.push(`${vm.name} runs in VMware, and ${vm.whyOff}. Shut it down there first.`)
          }
          if (id === 'vm-104') {
            iss.push('Warning: Windows guest detected without custom VirtIO ISO; virt-v2v will attempt automatic driver injection.')
          }
          const totalDiskBytes = vm.disks.reduce((acc, d) => acc + d.capacityBytes, 0)
          if (pool.availableBytes > 0 && totalDiskBytes > pool.availableBytes) {
            iss.push(`Not enough free space in pool "${pool.name}" (${Math.round(totalDiskBytes / 1024 ** 3)} GiB needed, ${Math.round(pool.availableBytes / 1024 ** 3)} GiB available)`)
          }
        }
        issues[id] = iss
        return { vmId: id, issues: iss }
      })
      return json({
        pool: pool.name,
        poolPath: pool.path || '/var/lib/libvirt/images',
        poolFreeBytes: pool.availableBytes,
        issues,
        items,
      })
    }
    case 'POST /api/v1/vmware/import': {
      const vmId = body?.vmId || 'vm-101'
      const name = body?.name || vmId
      const pool = (body?.pool as string)?.trim()
      if (pool) {
        const found = w.pools.find((x) => x.name === pool)
        if (!found) return json({ error: `storage pool not found: ${pool}` }, 422)
      }
      const j = job('vmware-import', `Import ${name}`, 3000, () => addMachine(host.id, { name }).uuid)
      return json(j, 202)
    }
    case 'POST /api/v1/vmware/waves': {
      const vmIds = (body?.vmIds as string[]) || ['vm-101']
      const pool = (body?.pool as string)?.trim()
      if (pool) {
        const found = w.pools.find((x) => x.name === pool)
        if (!found) return json({ error: `storage pool not found: ${pool}` }, 422)
      }
      const waveId = `wave-${Date.now().toString(36)}`
      const wave: VMwareWave = {
        id: waveId,
        parallel: body?.parallel || 2,
        created: new Date().toISOString(),
        items: vmIds.map((id) => {
          const found = demoInventory.vms.find((v) => v.id === id)
          return { vmId: id, name: found?.name || id, state: 'running' as const, message: 'Converting disk images…' }
        }),
      }
      demoWaves.unshift(wave)
      const j = job('vmware-wave', `Migration wave: ${wave.items.length} VMs`, 3500, () => {
        for (const it of wave.items) {
          if ((it.vmId === 'vm-104' && !body?.virtioIso) || it.vmId.includes('fail')) {
            it.state = 'failed'
            it.message = 'virt-v2v: disk conversion failed (missing VirtIO drivers for Windows guest)'
          } else {
            it.state = 'done'
            it.message = ''
            addMachine(host.id, { name: it.name })
          }
        }
        return wave.id
      })
      return json(j, 202)
    }
    case 'GET /api/v1/vmware/library':
      return json({ items: demoLibrary })
    case 'POST /api/v1/vmware/library/import': {
      const item = demoLibrary.find((i) => i.id === body?.item)
      if (!item || !w.pools.some((p) => p.name === body?.pool)) return json({ error: 'choose the item and the storage pool' }, 422)
      return json(job('vmware-import', `Import ${body.name} from the content library`, 4000, () => {
        const m = addMachine(host.id, { name: body.name })
        if (body.template) m.template = true
        return m.uuid
      }), 202)
    }
    case 'GET /api/v1/vmware/waves':
      return json({ waves: demoWaves })
  }

  // Parametrised paths.
  if (parts[0] === 'content') {
    // /api/v1/content/config
    if (parts[1] === 'config') {
      if (method === 'GET') return json(w.contentConfig)
      if (method === 'PUT') {
        Object.assign(w.contentConfig, body ?? {})
        return json(w.contentConfig)
      }
      return notFound()
    }

    // /api/v1/content/items
    if (parts[1] === 'items') {
      // GET /api/v1/content/items
      if (parts.length === 2 && method === 'GET') {
        const summaries = w.contentItems.map((it) => {
          const latest = it.versions && it.versions.length > 0 ? it.versions[it.versions.length - 1] : undefined
          const syncStatus = it.sourceHost === host.id ? 'ready' : (it.id === 'ci-k8s-worker-tpl' ? 'missing' : 'ready')
          return {
            ...it,
            versionCount: it.versions?.length ?? 0,
            latestVersion: latest,
            syncStatus,
          }
        })
        return json({ items: summaries })
      }

      // POST /api/v1/content/items
      if (parts.length === 2 && method === 'POST') {
        const id = body?.id || `ci-${Date.now()}-${++jobSeq}`
        const item: ContentItem = {
          id,
          name: body?.name || 'Untitled Content',
          type: body?.type || 'image',
          description: body?.description || '',
          sourceHost: host.id,
          keepVersions: body?.keepVersions || 3,
          syncPolicy: body?.syncPolicy || { mode: 'all' },
          created: new Date().toISOString(),
          updated: new Date().toISOString(),
          versions: [
            {
              id: `ver-${Date.now()}-${++jobSeq}`,
              version: body?.version || '1.0',
              description: body?.description || '',
              sha256: body?.sha256 || 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855',
              size: body?.size || 1024 * 1024 * 500,
              format: body?.format || (body?.type === 'iso' ? 'iso' : 'qcow2'),
              sourceHost: host.id,
              sourcePool: body?.pool || 'default',
              sourceVol: body?.volume,
              created: new Date().toISOString(),
            },
          ],
        }
        w.contentItems.unshift(item)
        return json({ item }, 201)
      }

      const itemId = parts[2]
      const itemIndex = w.contentItems.findIndex((it) => it.id === itemId)

      // GET /api/v1/content/items/{id}
      if (parts.length === 3 && method === 'GET') {
        if (itemIndex < 0) return notFound('item not found')
        return json(w.contentItems[itemIndex])
      }

      // PUT /api/v1/content/items/{id}
      if (parts.length === 3 && method === 'PUT') {
        if (itemIndex < 0) return notFound('item not found')
        w.contentItems[itemIndex] = { ...w.contentItems[itemIndex], ...(body ?? {}), updated: new Date().toISOString() }
        return json({ item: w.contentItems[itemIndex] })
      }

      // DELETE /api/v1/content/items/{id}
      if (parts.length === 3 && method === 'DELETE') {
        if (itemIndex >= 0) {
          w.contentItems.splice(itemIndex, 1)
        }
        return none()
      }

      // POST /api/v1/content/items/{id}/versions
      if (parts.length === 4 && parts[3] === 'versions' && method === 'POST') {
        if (itemIndex < 0) return notFound('item not found')
        const item = w.contentItems[itemIndex]
        const version: ContentVersion = {
          id: `ver-${Date.now()}-${++jobSeq}`,
          version: body?.version || `${(item.versions?.length ?? 0) + 1}.0`,
          description: body?.description || '',
          sha256: body?.sha256 || 'f4b88235e16f3d99432f81156828a2a7d451270274092b34a9b6c08d1326c9aa',
          size: body?.size || 1024 * 1024 * 512,
          format: body?.format || (item.type === 'iso' ? 'iso' : 'qcow2'),
          sourceHost: host.id,
          sourcePool: body?.pool || 'default',
          sourceVol: body?.volume,
          created: new Date().toISOString(),
        }
        if (!item.versions) item.versions = []
        item.versions.push(version)
        item.updated = new Date().toISOString()
        return json({ item, version }, 201)
      }

      // DELETE /api/v1/content/items/{id}/versions/{vid}
      if (parts.length === 5 && parts[3] === 'versions' && method === 'DELETE') {
        if (itemIndex < 0) return notFound('item not found')
        const item = w.contentItems[itemIndex]
        const vid = parts[4]
        if (item.versions) {
          item.versions = item.versions.filter((v) => v.id !== vid && v.version !== vid)
        }
        item.updated = new Date().toISOString()
        return none()
      }

      // POST /api/v1/content/items/{id}/sync
      if (parts.length === 4 && parts[3] === 'sync' && method === 'POST') {
        if (itemIndex < 0) return notFound('item not found')
        const item = w.contentItems[itemIndex]
        const j = job('content-sync', `Sync ${item.name}`, 3000)
        return json(j, 202)
      }

      // POST /api/v1/content/items/{id}/deploy
      if (parts.length === 4 && parts[3] === 'deploy' && method === 'POST') {
        if (itemIndex < 0) return notFound('item not found')
        const item = w.contentItems[itemIndex]
        const vmName = body?.name || `${item.name.toLowerCase().replace(/[^a-z0-9_-]/g, '-')}-vm`
        const j = job('content-deploy', `Deploy ${vmName} from ${item.name}`, 3500, () => {
          const created = addMachine(host.id, { name: vmName, state: body?.start ? 'running' : 'shutoff' })
          return created.uuid
        })
        return json(j, 202)
      }
    }
  }

  if (parts[0] === 'domains' && parts.length >= 2) return domainRoute(host, method, parts.slice(1), q, body)
  if (parts[0] === 'jobs' && parts.length === 2 && method === 'GET') {
    const j = jobs.get(parts[1])
    return j ? json(j) : notFound('no such job')
  }
  if (parts[0] === 'storage' && parts[1] === 'pools' && parts.length >= 3) {
    const p = w.pools.find((x) => x.name === parts[2])
    if (!p) return notFound('no such pool')
    if (method === 'GET' && parts[3] === 'volumes') return json({ volumes: w.volumes(p.name) })
    if (parts[3] === 'thin') {
      if (method === 'GET') return json({ thinPools: p.thin ? [p.thin] : [] })
      p.thin = body?.name ? { name: body.name, sizeBytes: p.capacityBytes, dataPercent: (100 * p.allocationBytes) / p.capacityBytes, metaPercent: 6, virtualBytes: p.allocationBytes * 3 } : undefined
      return none()
    }
    if (method === 'GET' && parts[3] === 'xml') return xml(w.poolXML(p))
    if (method === 'POST' && parts[3] === 'download') return json(job('download', `Download ${body?.name ?? 'image'} into ${p.name}`, 6000, () => keepImage(body?.url, p.name)))
    if (method === 'POST' && (parts[3] === 'upload' || parts[3] === 'import-ova')) return json({ error: DEMO_ONLY }, 422)
    return method === 'GET' ? notFound() : json({ restartNeeded: false })
  }
  if (parts[0] === 'projects' && parts.length >= 2) {
    const i = w.projects.findIndex((p) => p.id === parts[1])
    if (method === 'GET') return i >= 0 ? json(w.projects[i]) : notFound(`no project ${parts[1]}`)
    if (method === 'PUT') {
      if (i < 0) return notFound(`no project ${parts[1]}`)
      const p = body as Project
      w.projects[i] = { ...p, id: w.projects[i].id, created: w.projects[i].created }
      return json({ project: w.projects[i] })
    }
    if (method === 'DELETE') {
      if (i >= 0) {
        w.projects.splice(i, 1)
        for (const m of w.machines) if (m.project === parts[1]) m.project = undefined
      }
      return none()
    }
  }
  if (parts[0] === 'catalog' && parts[1] === 'blueprints' && parts.length === 3) {
    const i = w.catalogBlueprints.findIndex((p) => p.id === parts[2])
    if (method === 'GET') return i >= 0 ? json(w.catalogBlueprints[i]) : notFound(`no blueprint ${parts[2]}`)
    if (method === 'PUT') {
      if (i < 0) return notFound(`no blueprint ${parts[2]}`)
      const next = body as Blueprint
      const invalid = validateBlueprint(next)
      if (invalid) return json({ error: invalid }, 422)
      w.catalogBlueprints[i] = { ...next, id: w.catalogBlueprints[i].id, defaultPresetId: next.defaultPresetId || next.presets[0].id, created: w.catalogBlueprints[i].created, updated: new Date().toISOString() }
      return json({ blueprint: w.catalogBlueprints[i] })
    }
    if (method === 'DELETE') {
      if (i >= 0) w.catalogBlueprints.splice(i, 1)
      return none()
    }
  }
  if (parts[0] === 'catalog' && parts[1] === 'requests' && parts.length >= 3) {
    const r = w.catalogRequests.find((x) => x.id === parts[2])
    if (!r) return notFound(`no request ${parts[2]}`)
    if (parts.length === 3) {
      if (method === 'GET') {
        const lease = w.catalogLeases.find((l) => l.requestId === r.id)
        const out = maskedRequest(r)
        return json(lease ? { request: out, lease } : { request: out })
      }
      if (method === 'DELETE') {
        w.catalogRequests.splice(w.catalogRequests.indexOf(r), 1)
        return none()
      }
    }
    if (method === 'POST' && parts[3] === 'approve') {
      if (r.status !== 'pending_approval') return json({ error: `request ${r.id} is ${r.status}, not pending_approval` }, 422)
      r.status = 'approved'
      r.reviewedAt = new Date().toISOString()
      r.reviewedBy = session.user ?? 'demo'
      const bp = w.catalogBlueprints.find((x) => x.id === r.blueprintId)
      const j = job('catalog-provision', `Provision ${r.vmName} from ${r.blueprintId}`, 4000, () => {
        provision(r, bp)
        return r.machineUuid ?? ''
      })
      return json(j, 202)
    }
    if (method === 'POST' && parts[3] === 'reject') {
      if (r.status !== 'pending_approval') return json({ error: `request ${r.id} is ${r.status}, not pending_approval` }, 422)
      r.status = 'rejected'
      r.reviewedAt = new Date().toISOString()
      r.reviewedBy = session.user ?? 'demo'
      r.reviewComment = body?.comment ?? ''
      return json(maskedRequest(r))
    }
    if (method === 'POST' && parts[3] === 'extend') {
      const lease = w.catalogLeases.find((l) => l.requestId === r.id)
      if (!lease) return json({ error: `request ${r.id} has no lease to extend` }, 422)
      const days = Number(body?.days)
      if (!Number.isFinite(days) || days <= 0) return json({ error: 'days must be a positive number' }, 422)
      // The total lease, counted from the order, can never exceed the blueprint maximum —
      // otherwise repeated extensions would bypass the cap ordering enforces.
      const bp = w.catalogBlueprints.find((x) => x.id === r.blueprintId)
      if (bp?.maxLeaseDays) {
        const newExpiry = Math.max(Date.parse(lease.expiry), Date.now()) + days * 86400e3
        const maxExpiry = (Date.parse(r.createdAt) || Date.now()) + bp.maxLeaseDays * 86400e3
        if (newExpiry > maxExpiry + 1000 || (r.leaseDays > 0 && r.leaseDays + days > bp.maxLeaseDays))
          return json({ error: `total lease duration exceeds the ${bp.id} maximum of ${bp.maxLeaseDays} days` }, 422)
      }
      lease.expiry = new Date(Math.max(Date.parse(lease.expiry), Date.now()) + days * 86400e3).toISOString()
      lease.lastStateChange = new Date().toISOString()
      r.leaseDays += days
      return json(lease)
    }
  }
  if (parts[0] === 'networks' && parts.length >= 2) {
    const n = w.networks.find((x) => x.name === parts[1])
    if (!n) return notFound('no such network')
    if (method === 'GET' && parts[2] === 'leases') return json({ leases: w.leases(n.name) })
    if (method === 'GET' && parts[2] === 'xml') return xml(w.networkXML(n))
    return method === 'GET' ? notFound() : json({ restartNeeded: false })
  }
  if (parts[0] === 'alerts' && parts[2] === 'ack' && method === 'POST') {
    const a = w.alerts.find((x) => x.id === parts[1])
    if (a) Object.assign(a, { ackedBy: session.user ?? 'demo', ackedAt: new Date().toISOString() })
    return none()
  }
  if (parts[0] === 'schedules' && parts.length >= 2) {
    const i = w.schedules.findIndex((s) => s.id === parts[1])
    if (method === 'DELETE' && i >= 0) w.schedules.splice(i, 1)
    if (method === 'POST' && parts[2] === 'run' && i >= 0) w.schedules[i].lastRun = new Date().toISOString()
    return none()
  }
  if (parts[0] === 'reports' && parts.length === 2 && method === 'GET') {
    return { status: 200, type: 'text/html; charset=utf-8', body: '<!doctype html><title>Report</title><p style="font:16px system-ui;padding:2rem">Reports are generated by a real VirtoMir host. This is the online demo.</p>' }
  }
  if (parts[0] === 'ha' && parts[1] === 'sites' && parts[3] === 'simulate') {
    const sim = simulateSite(withSites(w.haStatus(), demoHostLabels), decodeURIComponent(parts[2]))
    return sim ? json(sim) : notFound('no member stands at that site')
  }
  if (parts[0] === 'ha' && parts[1] === 'nodes' && parts[3] === 'site' && method === 'PUT') {
    if (!w.hostByID(parts[2])) return notFound('no such member')
    const typed = String(body?.site ?? '').trim()
    const site = typed.toLowerCase().replace(/[^a-z0-9._]+/g, '-').replace(/^[-._]+|-+$/g, '').slice(0, 32)
    if (typed && !site) return json({ error: "a site's name needs a letter or a digit" }, 422)
    const { site: _, ...rest } = demoHostLabels[parts[2]] ?? {}
    demoHostLabels[parts[2]] = site ? { ...rest, site } : rest
    return json(withSites(w.haStatus(), demoHostLabels))
  }
  if (parts[0] === 'ha' && parts[1] === 'nodes' && parts[3] === 'simulate') {
    const node = w.HOSTS.find((h) => h.id === parts[2]) ?? w.SELF
    const st = w.haStatus()
    return json({
      node: { id: node.id, name: node.name },
      quorate: true,
      fencing: node.id === w.HOSTS[2].id ? 'power off through its BMC (ipmi)' : 'power off through its BMC (redfish)',
      canRecover: true,
      steps: st.machines
        .filter((m) => m.owner === node.id)
        .map((m, i) => ({ order: i + 1, uuid: m.uuid, name: m.name, priority: m.priority, delaySec: m.restartDelaySec, target: m.targetNode ? w.HOSTS.find((h) => h.id === m.targetNode)?.name : w.HOSTS.find((h) => h.id !== node.id)?.name })),
    })
  }
  if (parts[0] === 'placement') {
    if (parts[1] === 'rules' && parts.length === 3) {
      const id = parts[2]
      const idx = demoPlacementRules.findIndex((r) => r.id === id)
      if (idx < 0) return notFound(`rule "${id}" not found`)
      if (method === 'PUT') {
        if (!body?.name?.trim()) return json({ error: 'rule name is required' }, 422)
        demoPlacementRules[idx] = { ...demoPlacementRules[idx], ...body, id }
        return json(demoPlacementRules[idx])
      }
      if (method === 'DELETE') {
        demoPlacementRules.splice(idx, 1)
        return none()
      }
    }
    if (parts[1] === 'hosts' && parts.length === 4 && parts[3] === 'labels' && method === 'PUT') {
      const id = parts[2]
      const host = w.HOSTS.find((h) => h.id === id)
      if (!host) return notFound(`host "${id}" not found`)
      demoHostLabels[id] = body?.labels || {}
      host.labels = demoHostLabels[id]
      return json({ labels: demoHostLabels[id] })
    }
  }
  if (parts[0] === 'host' && parts[1] === 'setup' && parts[2] === 'packages' && parts.length === 4 && method === 'POST') return installFeature(parts[3], host)
  if (parts[0] === 'cluster' && parts[1] === 'drs' && parts[2] === 'recommendations' && parts[4] === 'apply' && method === 'POST') return applyDRS(parts[3])
  if (parts[0] === 'cluster' && parts[1] === 'drs' && parts[2] === 'rules' && parts.length === 4 && method === 'DELETE') {
    const id = parts[3]
    const idx = demoPlacementRules.findIndex((r) => r.id === id)
    if (idx >= 0) demoPlacementRules.splice(idx, 1)
    return none()
  }

  if (parts[0] === 'vmware' && parts[1] === 'waves' && parts.length === 3 && method === 'GET') {
    const wave = demoWaves.find((w) => w.id === parts[2])
    return wave ? json(wave) : notFound('no such wave')
  }
  if (parts[0] === 'vmware' && parts[1] === 'waves' && parts.length === 4 && parts[3] === 'retry' && method === 'POST') {
    const wave = demoWaves.find((w) => w.id === parts[2])
    if (!wave) return notFound('no such wave')
    for (const it of wave.items) {
      if (it.state === 'failed') {
        it.state = 'running'
        it.message = 'Retrying conversion…'
      }
    }
    const j = job('vmware-wave-retry', `Retry wave ${wave.id}`, 3000, () => {
      for (const it of wave.items) {
        if (it.state === 'running' || it.state === 'failed') {
          it.state = 'done'
          it.message = ''
          addMachine(host.id, { name: it.name })
        }
      }
      return wave.id
    })
    return json(j, 202)
  }

  if (method === 'GET') return notFound()
  // Any other change: accepted, without effect (the demo has no real host behind it).
  return json({})
}

let session: { mode: 'pam'; user?: string; role?: 'admin' } = { mode: 'pam', user: 'demo', role: 'admin' }
