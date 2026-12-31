// What the demo finds on every other platform, whatever address is typed, and its cloud account.

import { type Cloud, CLOUD_NAMES, type ImportableMachine, type ImportKind, type ImportRequest, importWay } from '../imports'

const GiB = 1024 ** 3
const TPM = "Its TPM starts empty here: have BitLocker's recovery key at hand."
const RESCUE = 'Its disks become SATA disks. A Red Hat, Fedora or SUSE system may only start with its rescue entry the first time; run dracut -f --regenerate-all there.'

const m = (id: string, name: string, os: ImportableMachine['os'], vcpus: number, gib: number, disks: number[], network: string, more: Partial<ImportableMachine> = {}): ImportableMachine => ({
  id, name, os, vcpus, memoryMiB: gib * 1024, state: 'off', uefi: false, secureBoot: false, tpm: false, notes: [],
  disks: disks.map((d, i) => ({ name: `disk ${i}`, capacityBytes: d * GiB })), nics: [{ network, mac: `bc:24:11:00:00:${id.slice(-2).padStart(2, '0')}` }], ...more,
})
const running = { state: 'running' as const, blocked: 'Shut it down first: a disk in use would be copied half written.' }

const SOURCES: Record<ImportKind, ImportableMachine[]> = {
  proxmox: [
    m('100', 'nextcloud', 'linux', 4, 8, [32, 500], 'vmbr0', { host: 'pve-01', uefi: true }),
    m('101', 'pihole', 'linux', 1, 1, [8], 'vmbr0 (VLAN 20)', { host: 'pve-01' }),
    m('102', 'win-fileserver', 'windows', 4, 16, [120], 'vmbr0', { host: 'pve-01', uefi: true, tpm: true, notes: [TPM] }),
    m('103', 'gitlab', 'linux', 8, 16, [100], 'vmbr0', { host: 'pve-01', ...running }),
    m('110', 'k3s-1', 'linux', 2, 4, [40], 'vmbr0', { host: 'pve-02', blocked: 'It is on node pve-02: connect to that one.' }),
  ],
  xen: [
    m('u-01', 'mail', 'linux', 2, 4, [60], 'Pool-wide network associated with eth0', { notes: [RESCUE] }),
    m('u-02', 'old-ldap', 'linux', 1, 1, [10], 'Pool-wide network associated with eth0', { blocked: 'It is paravirtualized (PV) and has no boot loader of its own for KVM: install a normal kernel and convert it to HVM first.' }),
  ],
  hyperv: [
    m('g-01', 'dc-01', 'windows', 2, 4, [80], 'LAN', { uefi: true, secureBoot: true }),
    m('g-02', 'intranet', '', 2, 4, [60], 'LAN', { notes: [RESCUE] }),
    m('g-03', 'sql-01', 'windows', 8, 32, [120, 400], 'LAN (VLAN 30)', { uefi: true, blocked: 'It has checkpoints: delete them in Hyper-V Manager, which merges them into the disk.' }),
  ],
  libvirt: [m('l-01', 'vme-app-01', 'linux', 4, 8, [80], 'bridge br-mgmt', { host: 'vme-node-1', uefi: true }), m('l-02', 'vme-db-01', 'linux', 8, 32, [40, 300], 'bridge br-mgmt', { host: 'vme-node-1', ...running })],
  ovirt: [m('o-01', 'satellite', 'linux', 4, 16, [120], 'ovirtmgmt', { host: 'Default' }), m('o-02', 'crm', 'windows', 4, 16, [150], 'prod', { host: 'Default', uefi: true, notes: [RESCUE] })],
  nutanix: [m('n-01', 'wsus', 'windows', 4, 8, [80, 400], 'vlan10', { host: 'PHX-01' }), m('n-02', 'elk', 'linux', 8, 32, [500], 'vlan10', { host: 'PHX-01', ...running })],
  openstack: [m('s-01', 'runner', 'linux', 2, 4, [20], 'private', { host: 'nova' }), m('s-02', 'web-blue', 'linux', 2, 2, [20], 'private', { host: 'nova' })],
  incus: [m('default:build-vm', 'build-vm', 'linux', 4, 8, [20], 'incusbr0', { host: 'default', uefi: true }), m('default:git-runner', 'git-runner', 'linux', 2, 2, [20], 'incusbr0', { host: 'default', blocked: 'It is a container; only virtual machines can become one of QEMU/KVM.' })],
  kubevirt: [m('prod:billing', 'billing', 'linux', 2, 4, [30], 'pod network', { host: 'prod' })],
  vma: [m('vzdump-qemu-104-2026_12_20-02_00_04.vma.zst', 'zabbix', 'linux', 2, 4, [40], 'vmbr0')],
  xva: [m('print.xva', 'print', 'windows', 2, 4, [60], 'Pool-wide network associated with eth0', { notes: [RESCUE] })],
  'hyperv-export': [m('intranet', 'intranet', '', 2, 4, [60], 'Hyper-V', { notes: ['Hyper-V keeps processors, memory and adapters in a format of its own: it gets 2 processors, 4 GiB and one adapter. Change them before the first start.'] })],
  vmx: [m('Dev PC/Dev PC.vmx', 'Dev PC', 'windows', 4, 8, [100], 'nat', { uefi: true })],
  virtualbox: [m('lab/lab.vbox', 'lab', 'linux', 2, 4, [40], 'nat')],
  parallels: [m('Windows 11.pvm', 'Windows 11', 'windows', 4, 8, [256], 'shared', { uefi: true, tpm: true, notes: [TPM] })],
  utm: [m('Debian.utm', 'Debian', 'linux', 2, 4, [64], 'shared', { uefi: true })],
  aws: [m('i-0a11', 'shop-web', 'linux', 2, 4, [30], 'subnet-0c1f', { host: 'eu-central-1a' }), m('i-0a12', 'shop-db', 'linux', 4, 16, [30, 200], 'subnet-0c1f', { host: 'eu-central-1a', ...running })],
  azure: [m('az-01', 'erp', 'windows', 4, 16, [127, 256], 'prod / servers', { host: 'westeurope', uefi: true, tpm: true, notes: [TPM] })],
  gcp: [m('gc-01', 'batch-1', 'linux', 4, 15, [50], 'default', { host: 'europe-west3-a', uefi: true })],
  oci: [m('oc-01', 'app', 'linux', 2, 16, [47], 'public-subnet', { host: 'AD-1', uefi: true })],
}

const fail = (status: number, error: string) => ({ status, json: { error } })

let clouds: Cloud[] = [{ name: 'Web shop', kind: 'hetzner', region: 'fsn1', secret: '••••••••' }, { name: 'Company AWS', kind: 'aws', region: 'eu-central-1', id: 'AKIAEXAMPLE', secret: '••••••••' }]

/** Answers /api/v1/clouds…, undefined: no such call. */
export function cloudsDemo(method: string, name: string | undefined, body: any): { status: number; json?: unknown } | undefined {
  if (!name && method === 'GET') return { status: 200, json: { clouds } }
  if (!name && method === 'PUT') {
    if (!body?.name || !(body.kind in CLOUD_NAMES) || !body.secret) return fail(422, 'Fill in the secret.')
    clouds = [...clouds.filter((c) => c.name !== body.name), { ...body, secret: '••••••••' }].sort((a, b) => a.name.localeCompare(b.name))
    return { status: 200, json: { clouds, machines: SOURCES[body.kind as ImportKind]?.length ?? 0 } }
  }
  if (name && method === 'DELETE') {
    if (!clouds.some((c) => c.name === name)) return fail(404, 'no such account')
    clouds = clouds.filter((c) => c.name !== name)
    return { status: 204 }
  }
  return undefined
}
export const cloudAccounts = () => clouds
export const cloudOf = (name: string) => clouds.find((c) => c.name === name)

/** Answers /api/v1/imports/…; machine is what the import makes. */
export function importsDemo(path: string, body: any): { status: number; json?: unknown; machine?: { name: string; vcpus: number; memoryMiB: number } } {
  if (path === 'bundles') return fail(422, 'The demo cannot take uploads; type a folder instead.')
  const kind = body?.kind as ImportKind
  const all = SOURCES[kind]
  if (!all) return fail(422, `VirtoMir does not know the platform "${body?.kind}".`)
  if (importWay(kind) === 'hypervisor') {
    if (!body.account) return fail(422, 'Choose a hypervisor.')
  } else if (importWay(kind) === 'cloud') {
    if (cloudOf(body.account)?.kind !== kind) return fail(422, 'Choose a cloud account.')
  } else if (!body.address) return fail(422, 'Fill in the address.')
  if (path === 'inventory') {
    const fingerprint = '3A:5F:0C:91:77:E2:4B:D8:16:AA:30:C4:59:8E:F1:02:6D:B7:43:9C:E5:28:71:0F:BE:94:5A:D3:67:12:88:CB'
    if (importWay(kind) === 'signin' && kind !== 'openstack' && body.fingerprint !== fingerprint) return { status: 200, json: { machines: [], fingerprint } }
    return { status: 200, json: { machines: all } }
  }
  const r = body as ImportRequest
  const src = all.find((x) => x.id === r.machine)
  if (!src) return fail(422, `The source has no machine "${r.machine}" any more.`)
  if (src.blocked) return fail(422, `${src.name}: ${src.blocked}`)
  if (!r.name || !r.pool) return fail(422, 'Choose the machine and the storage pool.')
  return { status: 202, machine: { name: r.name, vcpus: src.vcpus, memoryMiB: src.memoryMiB } }
}
