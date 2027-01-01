// The demo's other hypervisors: Incus with a few machines, a Firecracker function, a Proxmox VE
// cluster and a vCenter on servers of their own; the rest is not set up, as on most hosts.

import { CLOUD_NAMES } from '../imports'
import { cloudAccounts } from './imports'
import { isCloud, KIND_NAMES, PLATFORM_KINDS, type CloudRule, type Choice, type HvAction, type HvCan, type HvChange, type HvDetail, type HvHost, type HvNode, type HvOptions, type HvSize, type HvSpec, type HvStore, type HvUsage, type Hypervisor, type HypervisorKind } from '../hypervisors'

const iso = (ago: number) => new Date(Date.now() - ago).toISOString()
const DAY = 86400e3
const GiB = 1024 ** 3

export interface DemoHypervisors {
  list: Hypervisor[]
  machines: HvDetail[]
}

const hyper = (kind: HypervisorKind, state: Hypervisor['state'], more: Partial<Hypervisor> = {}): Hypervisor => ({ id: kind, kind, name: KIND_NAMES[kind], state, ...more })

function actions(m: HvDetail): HvAction[] {
  return m.state === 'running' ? ['shutdown', 'reboot', 'poweroff', ...(inCloud(m.hypervisor) ? [] : (['pause'] as HvAction[]))] : m.state === 'paused' ? ['resume', 'poweroff'] : ['start']
}

const kindOf = (hypervisor: string) => hypervisor.split('@')[0] as HypervisorKind
const inCloud = (hypervisor: string) => isCloud(kindOf(hypervisor))
const isPlatform = (hypervisor: string) => (PLATFORM_KINDS as string[]).includes(kindOf(hypervisor))

/** The nodes and stores behind the added servers. */
const PLACES: Record<string, { product: string; nodes: Omit<HvNode, 'machines' | 'usage'>[]; stores: HvStore[]; networks: string[] }> = {
  'proxmox@pve-01': {
    product: 'Proxmox VE', networks: ['vmbr0', 'vmbr1'],
    nodes: [{ name: 'pve-01', state: 'online', version: '9.1.2', cpus: 32, memoryMiB: 131072 }, { name: 'pve-02', state: 'online', version: '9.1.2', cpus: 32, memoryMiB: 131072 }],
    stores: [{ name: 'local-zfs', node: 'pve-01', type: 'zfspool', totalBytes: 3600 * GiB, usedBytes: 1420 * GiB }, { name: 'ceph-vm', type: 'rbd', totalBytes: 21000 * GiB, usedBytes: 9100 * GiB }],
  },
  'vmware@vcenter': {
    product: 'VMware vCenter Server', networks: ['VM Network', 'DMZ'],
    nodes: [{ name: 'esx-01', state: 'online', version: '8.0.3', cpus: 48, memoryMiB: 262144 }, { name: 'esx-02', state: 'maintenance', version: '8.0.3', cpus: 48, memoryMiB: 262144 }],
    stores: [{ name: 'vsan-01', type: 'vsan', totalBytes: 14000 * GiB, usedBytes: 12900 * GiB }],
  },
}
/** A steady figure per name that moves a little with time. */
function wave(name: string, at: number, low: number, high: number): number {
  const seed = [...name].reduce((n, c) => (n * 31 + c.charCodeAt(0)) % 9973, 7)
  return low + (high - low) * (0.5 + 0.3 * Math.sin(at / 1.7e6 + seed) + 0.2 * Math.sin(at / 2.3e5 + seed * 3))
}
const usage = (name: string, memoryMiB: number, at = Date.now()): HvUsage => ({
  cpuPercent: wave(name + 'c', at, 3, 55), memoryUsedMiB: Math.round(wave(name + 'm', at, 0.35, 0.8) * memoryMiB),
  diskRead: wave(name + 'r', at, 2e4, 9e6), diskWrite: wave(name + 'w', at, 5e4, 1.2e7), netIn: wave(name + 'i', at, 1e4, 6e6), netOut: wave(name + 'o', at, 1e4, 4e6),
})
function history(name: string, memoryMiB: number, hours: number) {
  const step = hours <= 6 ? 60 : hours <= 24 ? 120 : hours <= 168 ? 600 : 3600
  const n = Math.floor((hours * 3600) / step)
  const start = Math.floor(Date.now() / 1000 / step) * step - n * step
  const seen = Array.from({ length: n }, (_, i) => usage(name, memoryMiB, (start + i * step) * 1000))
  const one = (key: string, of: (u: HvUsage) => number) => ({ start, step, series: { [key]: seen.map(of) } })
  return { cpu: one('cpu', (u) => u.cpuPercent), mem: one('mem', (u) => u.memoryUsedMiB), rd: one('rd', (u) => u.diskRead), wr: one('wr', (u) => u.diskWrite), in: one('in', (u) => u.netIn), out: one('out', (u) => u.netOut) }
}
function cans(m: HvDetail): HvCan[] {
  if (inCloud(m.hypervisor)) return ['change', 'link', 'firewall', 'delete']
  if (!isPlatform(m.hypervisor)) return ['delete', ...(m.type === 'vm' ? (['import'] as HvCan[]) : [])]
  return ['change', 'clone', ...(m.nodes?.length ? (['migrate'] as HvCan[]) : []), 'screen', 'backup', 'import', 'delete']
}
const live = (m: HvDetail) => (isPlatform(m.hypervisor) && m.state === 'running' ? { usage: usage(m.name, m.memoryMiB) } : {})
function hostsOf(d: DemoHypervisors): HvHost[] {
  return d.list.filter((h) => h.id.includes('@')).map((h) => {
    const of = d.machines.filter((m) => m.hypervisor === h.id)
    const p = PLACES[h.id]
    return {
      ...h, product: p?.product, seen: iso(9000), machines: of.length, running: of.filter((m) => m.state === 'running').length, stores: p?.stores ?? [],
      nodes: (p?.nodes ?? []).map((n) => ({ ...n, machines: of.filter((m) => m.node === n.name).length, usage: usage(n.name, n.memoryMiB) })),
    }
  })
}
type Tagged = { project?: string }

function machine(hypervisor: string, name: string, type: HvDetail['type'], more: Partial<HvDetail> = {}): HvDetail {
  const incus = hypervisor === 'incus'
  const mac = '52:54:00:' + [1, 2, 3].map(() => Math.floor(Math.random() * 256).toString(16).padStart(2, '0')).join(':')
  const m: HvDetail = {
    hypervisor, id: incus ? `default:${name}` : name, name, type, state: 'running', vcpus: 2, memoryMiB: 2048, addresses: [], autostart: true, created: iso(20 * DAY),
    ...(incus ? { group: 'default' } : {}),
    disks: [incus ? { name: 'root (/)', source: 'default', sizeBytes: 20 * GiB } : { name: hypervisor.startsWith('xen') ? 'hda' : '/dev/vda', source: `/var/lib/${type === 'microvm' ? `virtomir/microvm/firecracker/${name}/rootfs.ext4` : `libvirt/images/${name}.raw`}`, sizeBytes: 10 * GiB }],
    nics: [{ name: 'eth0', network: incus ? 'incusbr0' : 'default', mac }], actions: [], console: !isPlatform(hypervisor), canSnapshot: incus || isPlatform(hypervisor), can: [], snapshots: [], definition: '', ...more,
  }
  m.definition = incus
    ? `config:\n    boot.autostart: "${m.autostart}"\n    limits.cpu: "${m.vcpus}"\n    limits.memory: ${m.memoryMiB}MiB\ndevices:\n    eth0:\n        network: incusbr0\n        type: nic\n    root:\n        path: /\n        pool: default\n        type: disk\nname: ${name}\ntype: ${type === 'vm' ? 'virtual-machine' : 'container'}\n`
    : kindOf(hypervisor) === 'proxmox' ? `cores: ${m.vcpus}\nmemory: ${m.memoryMiB}\nname: ${name}\nnet0: virtio=${mac},bridge=vmbr0\nscsi0: ceph-vm:vm-${m.id}-disk-0,size=${(m.disks[0].sizeBytes ?? 0) / GiB}G\nscsihw: virtio-scsi-single\n`
    : kindOf(hypervisor) === 'vmware' ? JSON.stringify({ name, numCPU: m.vcpus, memoryMB: m.memoryMiB, guestId: 'otherGuest64' }, null, 2)
    : type === 'microvm'
      ? JSON.stringify({ 'boot-source': { boot_args: 'console=ttyS0 reboot=k panic=1 root=/dev/vda rw ip=dhcp' }, 'machine-config': { vcpu_count: m.vcpus, mem_size_mib: m.memoryMiB } }, null, 2)
      : `<domain type='xen'>\n  <name>${name}</name>\n  <memory unit='MiB'>${m.memoryMiB}</memory>\n  <vcpu>${m.vcpus}</vcpu>\n  <os><type>hvm</type><boot dev='hd'/></os>\n</domain>\n`
  return m
}

/** A machine on a server of another platform. */
function on(hypervisor: string, id: string, name: string, node: string, vcpus: number, memoryMiB: number, addresses: string[], state: HvDetail['state'] = 'running'): HvDetail {
  const p = PLACES[hypervisor]
  return machine(hypervisor, name, 'vm', {
    id, node, state, vcpus, memoryMiB, addresses, nodes: p.nodes.filter((n) => n.name !== node && n.state === 'online').map((n) => n.name),
    disks: [{ name: hypervisor.startsWith('vmware') ? 'Hard disk 1' : 'scsi0', source: p.stores[p.stores.length - 1].name, sizeBytes: 60 * GiB }],
    nics: [{ name: hypervisor.startsWith('vmware') ? 'Network adapter 1' : 'net0', network: p.networks[0], mac: `bc:24:11:4e:${id.slice(-2)}:07` }],
  })
}

const choice = (value: string, label = value, types?: string[]): Choice => ({ value, label, types })
/** What the demo's Hetzner sells. */
const SIZES: HvSize[] = [
  { name: 'cx23', vcpus: 2, memoryMiB: 4096, diskGiB: 40, arch: 'x86_64', monthly: 3.49 }, { name: 'cax11', vcpus: 2, memoryMiB: 4096, diskGiB: 40, arch: 'arm64', monthly: 3.79 },
  { name: 'cx33', vcpus: 4, memoryMiB: 8192, diskGiB: 80, arch: 'x86_64', monthly: 5.49 }, { name: 'cx43', vcpus: 8, memoryMiB: 16384, diskGiB: 160, arch: 'x86_64', monthly: 9.49 },
  { name: 'cx53', vcpus: 16, memoryMiB: 32768, diskGiB: 320, arch: 'x86_64', monthly: 17.5 },
]
// Round numbers, not a price list.
const AWS_SIZES: HvSize[] = [
  { name: 't3.medium', vcpus: 2, memoryMiB: 4096, arch: 'x86_64', monthly: 35 }, { name: 'm7i.xlarge', vcpus: 4, memoryMiB: 16384, arch: 'x86_64', monthly: 175 },
  { name: 'm7i.2xlarge', vcpus: 8, memoryMiB: 32768, arch: 'x86_64', monthly: 350 },
]
const SOLD = [...SIZES, ...AWS_SIZES]
const REGIONS = [choice('fsn1', 'Falkenstein, DE (fsn1)'), choice('hel1', 'Helsinki, FI (hel1)')]
let rules = 0
const rule = (protocol: string, ports: string, more: Partial<CloudRule> = {}): CloudRule => ({ id: `r${++rules}`, protocol, ports, source: '0.0.0.0/0', ...more })
const STARTER = () => [rule('tcp', '22'), rule('icmp', '')]
function rented(hypervisor: string, id: string, name: string, size: string, region: string, address: string, more: Partial<HvDetail> = {}): HvDetail {
  const s = SOLD.find((x) => x.name === size)!
  return machine(hypervisor, name, 'vm', {
    id, node: region, vcpus: s.vcpus, memoryMiB: s.memoryMiB, size, monthly: s.monthly, currency: 'EUR', image: 'Debian 13', autostart: false, addresses: [address], disks: [{ name: 'disk', source: '', sizeBytes: (s.diskGiB ?? 0) * GiB }],
    nics: [{ name: 'public', network: 'Public network' }], canSnapshot: true, console: false, firewall: { on: false, rules: [] }, definition: JSON.stringify({ id: Number(id), name, server_type: { name: size }, location: { name: region } }, null, 2), ...more,
  })
}

const worlds = new Map<string, DemoHypervisors>()
export function hypervisorsOf(host: string, isFirst: boolean): DemoHypervisors {
  let d = worlds.get(host)
  if (!d) {
    const missing: Hypervisor[] = [
      hyper('ch', 'missing', { message: "Install cloud-hypervisor and libvirt's driver for it (Fedora: dnf install cloud-hypervisor libvirt-daemon-driver-ch, then systemctl enable --now virtchd.socket). Debian and Ubuntu do not package the driver." }),
      hyper('crosvm', 'missing', { message: 'crosvm is not installed and has no official packages: build it from source and put it into /usr/local/bin.' }),
      hyper('kubevirt', 'missing', { message: 'No Kubernetes cluster on this host. Paste the kubeconfig of the one that runs KubeVirt.' }),
      hyper('xen', 'missing', { message: 'This host is not running on Xen. Add a host that is (Debian: apt install xen-system-amd64 libvirt-daemon-driver-xen, then reboot into Xen).' }),
      hyper('bhyve', 'missing', { message: 'bhyve runs on FreeBSD. Add a FreeBSD host with libvirt (pkg install libvirt bhyve-firmware, service libvirtd enable, service libvirtd start).' }),
    ]
    d = isFirst
      ? {
          list: [hyper('incus', 'running', { version: '6.0.5' }), missing[0], hyper('firecracker', 'running', { version: '1.14.0' }), ...missing.slice(1), 
            hyper('proxmox', 'running', { id: 'proxmox@pve-01', name: 'pve-01', address: 'pve-01.example.com', version: '9.1.2' }), hyper('vmware', 'running', { id: 'vmware@vcenter', name: 'vcenter', address: 'vcenter.example.com', version: '8.0.3' }),
            hyper('hetzner', 'running', { id: 'hetzner@web-shop', name: 'Web shop', address: 'fsn1', product: 'Hetzner Cloud', cloud: true }),
            hyper('aws', 'running', { id: 'aws@company-aws', name: 'Company AWS', address: 'eu-central-1', product: 'Amazon Web Services', cloud: true })],
          machines: [
            machine('incus', 'git-runner', 'container', { image: 'Debian trixie amd64', addresses: ['10.47.86.12'], snapshots: [{ name: 'before-upgrade', created: iso(4 * DAY) }] }),
            machine('incus', 'build-vm', 'vm', { image: 'Ubuntu noble amd64', vcpus: 4, memoryMiB: 8192, addresses: ['10.47.86.31'] }),
            machine('incus', 'old-wiki', 'container', { image: 'Alpine Linux 3.22', state: 'stopped', vcpus: 1, memoryMiB: 512, autostart: false }),
            machine('firecracker', 'resize-images', 'microvm', { image: 'ubuntu-24.04.ext4', vcpus: 1, memoryMiB: 256, addresses: ['192.168.122.77'] }),
            on('proxmox@pve-01', '101', 'mail-01', 'pve-01', 4, 8192, ['10.20.0.21']),
            on('proxmox@pve-01', '102', 'shop-db', 'pve-02', 8, 32768, ['10.20.0.30']),
            on('proxmox@pve-01', '110', 'win-print', 'pve-01', 2, 4096, [], 'stopped'),
            on('vmware@vcenter', 'vm-1042', 'legacy-erp', 'esx-01', 4, 16384, ['10.30.4.8']),
            rented('hetzner@web-shop', '4711001', 'shop-front', 'cx33', 'fsn1', '203.0.113.17', { firewall: { on: true, rules: [...STARTER(), rule('tcp', '443'), rule('tcp', '80', { shared: true, note: 'all-web' })] }, snapshots: [{ name: 'before-sale', created: iso(9 * DAY) }] }),
            rented('hetzner@web-shop', '4711002', 'shop-worker', 'cax11', 'hel1', '203.0.113.44'),
            on('vmware@vcenter', 'vm-1077', 'file-server', 'esx-01', 4, 12288, ['10.30.4.12']),
          ],
        }
      : { list: [hyper('incus', 'missing', { message: 'Incus is not installed (Debian 13, Ubuntu 24.04: apt install incus; Fedora: dnf install incus), or not set up yet.' }), missing[0], hyper('firecracker', 'missing', { message: 'Not installed. VirtoMir can download it.' }), ...missing.slice(1)], machines: [] }
    worlds.set(host, d)
  }
  return d
}

type Answer = { status: number; json?: unknown; job?: { title: string; ms: number; run: () => string } }
const fail = (status: number, error: string): Answer => ({ status, json: { error } })
const NEEDS_HOST = 'the demo has no other hosts or clusters to reach; this needs a real host'

function options(h: Hypervisor): HvOptions {
  const none = { types: [], images: [], kernels: [], networks: [], storages: [], groups: [] }
  const aws = h.kind === 'aws'
  if (h.cloud) return { ...none, types: [choice('vm', 'Virtual machine')], groups: aws ? [choice('eu-central-1', 'Europe (Frankfurt)')] : REGIONS, region: aws ? 'eu-central-1' : 'fsn1', regional: true, sizes: aws ? AWS_SIZES : SIZES, currency: aws ? 'USD' : 'EUR', chooseDisk: aws, minDiskGiB: aws ? 8 : undefined, images: [{ ...choice('1', 'Debian 13'), arch: 'x86_64' }, { ...choice('2', 'Debian 13 · ARM'), arch: 'arm64' }, { ...choice('3', 'Ubuntu 24.04'), arch: 'x86_64' }], networks: [choice('public', 'Public addresses only')], sshKey: true, sshKeyNeeded: true, autostart: false }
  const p = PLACES[h.id]
  if (p) return { ...none, types: [choice('vm', 'Virtual machine')], images: [choice('none', 'Nothing: an empty disk'), choice('iso:debian-13.2.0-amd64-netinst.iso', 'debian-13.2.0-amd64-netinst.iso')], networks: p.networks.map((n) => choice(n)), storages: p.stores.map((s) => choice(s.name)), groups: p.nodes.filter((n) => n.state === 'online').map((n) => choice(n.name)), autostart: h.kind === 'proxmox', sshKey: false }
  if (h.kind === 'incus')
    return { ...none, types: [choice('container', 'System container'), choice('vm', 'Virtual machine')], images: [choice('debian/13/cloud', 'Debian 13'), choice('ubuntu/24.04/cloud', 'Ubuntu 24.04 LTS'), choice('fedora/43/cloud', 'Fedora 43'), choice('alpine/3.22/cloud', 'Alpine Linux 3.22')], networks: [choice('incusbr0')], storages: [choice('default', 'default (zfs)')], sshKey: true, autostart: true }
  if (h.kind === 'firecracker')
    return { ...none, types: [choice('microvm', 'MicroVM (Linux)')], images: [choice('ubuntu-24.04.ext4', 'ubuntu-24.04')], kernels: [choice('vmlinux-6.1.155')], networks: [choice('default')], sshKey: true, autostart: true }
  return { ...none, types: [choice('hvm', 'HVM (any system)'), choice('pvh', 'PVH (Linux, light and isolated by the CPU)'), choice('pv', 'PV (Linux, boots with pygrub)')], images: [choice('default/debian-13.qcow2', 'debian-13.qcow2 (default)')], networks: [choice('default')], storages: [choice('default')], sshKey: false, autostart: true }
}

/** Every cloud account is one of the servers. */
export function cloudHypervisors(d: DemoHypervisors) {
  const now = cloudAccounts()
  const idOf = (c: { kind: string; name: string }) => `${c.kind}@${c.name.toLowerCase().replace(/[^a-z0-9]+/g, '-')}`
  d.list = d.list.filter((h) => !h.cloud || now.some((c) => idOf(c) === h.id))
  for (const c of now) if (!d.list.some((h) => h.id === idOf(c))) d.list.push(hyper(c.kind, 'running', { id: idOf(c), name: c.name, address: c.region || CLOUD_NAMES[c.kind], product: CLOUD_NAMES[c.kind], cloud: true }))
  d.machines = d.machines.filter((m) => d.list.some((h) => h.id === m.hypervisor))
}

/** Answers /api/v1/hypervisors/… (parts after "hypervisors"). */
export function hypervisorsDemo(d: DemoHypervisors, method: string, parts: string[], body: any, host: { memoryMiB: number; cpus: number }, q: URLSearchParams = new URLSearchParams()): Answer | null {
  if (method === 'GET' && !parts.length) return { status: 200, json: { hypervisors: d.list } }
  if (method === 'GET' && parts[0] === 'machines') {
    const rows = d.machines.map(({ disks: _d, nics: _n, actions: _a, console: _c, canSnapshot: _s, snapshots: _p, definition: _x, can: _y, nodes: _z, ...m }) => ({ ...m, ...live(d.machines.find((x) => x.hypervisor === m.hypervisor && x.id === m.id)!) }))
    return { status: 200, json: { machines: rows, errors: {} } }
  }
  if (parts[0] === 'remotes' && method === 'DELETE') {
    const i = d.list.findIndex((h) => h.id === parts[1] && h.id.includes('@'))
    if (i < 0) return fail(404, 'not found: no such host')
    d.list.splice(i, 1)
    d.machines = d.machines.filter((m) => m.hypervisor !== parts[1])
    return { status: 204 }
  }
  if (method === 'GET' && parts[0] === 'hosts') return { status: 200, json: { hosts: hostsOf(d) } }
  if (['remotes', 'kubeconfig', 'detect', 'scan', 'install'].includes(parts[0])) return fail(422, NEEDS_HOST)
  const h = d.list.find((x) => x.id === parts[0])
  if (!h) return fail(404, `not found: VirtoMir does not know the hypervisor "${parts[0]}"`)
  if (parts[1] === 'options' && method === 'GET') return h.state === 'running' ? { status: 200, json: { ...options(h), ...(h.cloud && REGIONS.some((r) => r.value === q.get('region')) ? { region: q.get('region') } : {}) } } : fail(409, `refused: ${h.message}`)
  if (parts[1] === 'history' && method === 'GET') {
    const n = PLACES[h.id]?.nodes.find((x) => x.name === q.get('node'))
    return n ? { status: 200, json: history(n.name, n.memoryMiB, parseFloat(q.get('range') ?? '1')) } : fail(404, 'not found: no such node')
  }
  if (parts[1] === 'inventory' && method === 'GET') {
    const p = hostsOf(d).find((x) => x.id === h.id)
    return p ? { status: 200, json: { nodes: p.nodes, stores: p.stores, networks: (PLACES[h.id]?.networks ?? []).map((name) => ({ name })) } } : fail(422, 'this platform has no inventory')
  }
  if (parts[1] === 'prepare') return fail(422, NEEDS_HOST)
  if (parts[1] !== 'machines') return null
  if (parts.length === 2 && method === 'POST') {
    const s = body as HvSpec
    if (h.state !== 'running') return fail(409, `refused: ${h.message}`)
    return {
      status: 202, job: {
        title: `Create machine ${s.name}`, ms: 3500, run: () => {
          if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(s.name)) throw new Error('invalid: the name takes small letters, digits and dashes (at most 42)')
          if (d.machines.some((m) => m.hypervisor === h.id && m.name === s.name)) throw new Error(`refused: there is already a machine called ${s.name}`)
          if (s.memoryMiB > host.memoryMiB) throw new Error(`invalid: the memory must be between 64 MiB and what the host has (${host.memoryMiB} MiB)`)
          const p = PLACES[h.id]
          if (h.cloud) {
            if (!SOLD.some((x) => x.name === s.size)) throw new Error('invalid: choose the size from the list')
            if (!s.sshKey) throw new Error('invalid: give an SSH key: without one nobody could sign in')
            const made = rented(h.id, String(4711100 + d.machines.length), s.name, s.size!, s.group, '203.0.113.99', { created: iso(0), state: s.start ? 'running' : 'stopped' })
            d.machines.push(made)
            return made.id
          }
          const m = p ? Object.assign(on(h.id, String(200 + d.machines.length), s.name, s.group || p.nodes[0].name, s.vcpus, s.memoryMiB, [], s.start ? 'running' : 'stopped'), { created: iso(0), autostart: s.autostart }) : machine(h.id, s.name, h.kind === 'incus' ? (s.type as HvDetail['type']) : h.kind === 'firecracker' ? 'microvm' : 'vm', {
            created: iso(0), state: s.start ? 'running' : 'stopped', vcpus: s.vcpus, memoryMiB: s.memoryMiB, autostart: s.autostart, image: options(h).images.find((i) => i.value === s.image)?.label,
          })
          m.disks[0].sizeBytes = s.diskGiB * GiB
          d.machines.push(m)
          return m.id
        },
      },
    }
  }
  const m = d.machines.find((x) => x.hypervisor === h.id && x.id === parts[2])
  if (!m) return fail(404, `not found: no machine called "${parts[2]}"`)
  if (parts.length === 3 && method === 'GET') return { status: 200, json: { ...m, ...live(m), actions: actions(m), can: cans(m), console: m.console && m.state === 'running' } }
  if (parts.length === 3 && method === 'DELETE') {
    if (m.state !== 'stopped') return fail(409, `refused: ${m.name} is running; stop it first`)
    d.machines.splice(d.machines.indexOf(m), 1)
    return { status: 204 }
  }
  if (parts[3] === 'history' && method === 'GET') return { status: 200, json: history(m.name, m.memoryMiB, parseFloat(q.get('range') ?? '1')) }
  if (parts[3] === 'project' && method === 'PUT') {
    ;(m as Tagged).project = body?.project || undefined
    return { status: 204 }
  }
  if (parts[3] === 'firewall' && m.firewall) {
    if (method === 'POST') {
      if (!/^(tcp|udp|icmp|any)$/.test(body?.protocol)) return fail(422, 'Choose the protocol from the list.')
      if (!m.firewall.on) m.firewall = { on: true, rules: STARTER() }
      m.firewall.rules.push(rule(body.protocol, body.ports ?? '', { source: body.source || '0.0.0.0/0' }))
      return { status: 204 }
    }
    const r = m.firewall.rules.find((x) => x.id === parts[4])
    if (!r) return fail(404, 'the cloud does not know this rule (any more)')
    if (r.shared) return fail(422, 'Other machines use this rule too.')
    m.firewall.rules = m.firewall.rules.filter((x) => x !== r)
    return { status: 204 }
  }
  if (h.cloud && parts[3] === 'address') return fail(409, 'refused: addresses of this cloud always stay')
  if (h.cloud && parts[3] === 'hardware' && method === 'PUT') {
    const s = SOLD.find((x) => x.name === body?.size)
    if (!s) return fail(422, 'a cloud has sizes: choose one')
    if (m.state !== 'stopped') return fail(422, 'Switch the machine off first: its size can only be changed then.')
    Object.assign(m, { size: s.name, vcpus: s.vcpus, memoryMiB: s.memoryMiB, monthly: s.monthly })
    return { status: 204 }
  }
  if (['hardware', 'clone', 'migrate'].includes(parts[3]) && !isPlatform(h.id)) return fail(422, 'this platform has no such thing from here')
  if (parts[3] === 'hardware' && method === 'PUT') {
    const c = body as HvChange
    const disk = m.disks.find((x) => x.name === c.growDisk)
    if (c.growDisk && (!disk || (c.growToGiB ?? 0) * GiB < (disk.sizeBytes ?? 0))) return fail(422, 'a disk can only grow')
    if (c.vcpus) m.vcpus = c.vcpus
    if (c.memoryMiB) m.memoryMiB = c.memoryMiB
    if (disk) disk.sizeBytes = (c.growToGiB ?? 0) * GiB
    if (c.addDiskGiB) m.disks.push({ name: h.kind === 'vmware' ? `Hard disk ${m.disks.length + 1}` : `scsi${m.disks.length}`, source: c.storage ?? '', sizeBytes: c.addDiskGiB * GiB })
    const nic = m.nics.find((n) => n.name === c.nic)
    if (nic && c.network) nic.network = c.network
    return { status: 204 }
  }
  if (parts[3] === 'clone' && method === 'POST') {
    if (d.machines.some((x) => x.hypervisor === h.id && x.name === body?.name)) return fail(409, `refused: there is already a machine called ${body.name}`)
    return { status: 202, job: { title: `Clone as ${body.name}`, ms: 3500, run: () => {
      const made = Object.assign(on(h.id, String(200 + d.machines.length), body.name, m.node!, m.vcpus, m.memoryMiB, [], 'stopped'), { created: iso(0), disks: m.disks.map((x) => ({ ...x })) })
      d.machines.push(made)
      return made.id
    } } }
  }
  if (parts[3] === 'migrate' && method === 'POST') {
    if (!m.nodes?.includes(body?.node)) return fail(422, 'no such node')
    return { status: 202, job: { title: `Move to ${body.node}`, ms: 4000, run: () => {
      m.nodes = [...m.nodes!.filter((n) => n !== body.node), m.node!]
      m.node = body.node
      return body.node
    } } }
  }
  if (['backup', 'import', 'screen', 'link'].includes(parts[3])) return fail(422, 'the demo has no real machine behind this one; this needs a real host')
  if (parts[3] === 'actions' && method === 'POST') {
    const a = parts[4] as HvAction
    if (!actions(m).includes(a)) return fail(409, `refused: ${m.name} is ${m.state}`)
    m.state = a === 'pause' ? 'paused' : a === 'shutdown' || a === 'poweroff' ? 'stopped' : 'running'
    if (m.state === 'stopped' && !h.cloud) m.addresses = []
    return { status: 204 }
  }
  if (parts[3] === 'snapshots') {
    if (!m.canSnapshot) return fail(409, 'refused: libvirt has no snapshots for this hypervisor')
    const known = m.snapshots.findIndex((s) => s.name === (parts[4] ?? body?.name))
    if (method === 'POST' && parts.length === 4) {
      if (known >= 0) return fail(409, `refused: snapshot ${body.name} already exists`)
      m.snapshots.push({ name: body.name, created: iso(0) })
      return { status: 204 }
    }
    if (known < 0) return fail(404, 'not found: no such snapshot')
    if (method === 'DELETE') m.snapshots.splice(known, 1)
    return { status: 204 }
  }
  return null
}

/** A QEMU/KVM machine copied to one of them; the job's result is its ID there. */
export function copyToHvDemo(d: DemoHypervisors, from: { name: string; vcpus: number; memoryMiB: number }, body: any): Answer {
  const h = d.list.find((x) => x.id === body?.hypervisor)
  if (!h) return fail(404, `not found: VirtoMir does not know the hypervisor "${body?.hypervisor}"`)
  if (!['incus', 'kubevirt', 'proxmox', 'xcpng'].includes(h.kind)) return fail(422, 'Machines cannot be copied to this platform.')
  if (d.machines.some((m) => m.hypervisor === h.id && m.name === body.name)) return fail(409, `refused: there is already a machine called ${body.name}`)
  return {
    status: 202, job: {
      title: `Copy ${from.name} to ${h.name}`, ms: 5000, run: () => {
        const m = PLACES[h.id] ? on(h.id, String(200 + d.machines.length), body.name, body.group || PLACES[h.id].nodes[0].name, from.vcpus, from.memoryMiB, [], 'stopped') : machine(h.id, body.name, 'vm', { created: iso(0), state: 'stopped', autostart: false, vcpus: from.vcpus, memoryMiB: from.memoryMiB })
        d.machines.push(m)
        return m.id
      },
    },
  }
}

/** The machine a demo console belongs to. */
export function demoHvMachine(host: string, isFirst: boolean, hypervisor: string, id: string): HvDetail | undefined {
  return hypervisorsOf(host, isFirst).machines.find((m) => m.hypervisor === hypervisor && m.id === id && m.state === 'running')
}
