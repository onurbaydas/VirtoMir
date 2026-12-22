// The demo's other hypervisors: Incus with a few machines, a Firecracker function and a Xen host
// over SSH; the rest is not set up, as on most hosts.

import type { Choice, HvAction, HvDetail, HvOptions, HvSpec, Hypervisor, HypervisorKind } from '../hypervisors'

const iso = (ago: number) => new Date(Date.now() - ago).toISOString()
const DAY = 86400e3
const GiB = 1024 ** 3

export interface DemoHypervisors {
  list: Hypervisor[]
  machines: HvDetail[]
}

const names: Record<HypervisorKind, string> = { incus: 'Incus', ch: 'Cloud Hypervisor', firecracker: 'Firecracker', crosvm: 'crosvm', kubevirt: 'KubeVirt', xen: 'Xen', bhyve: 'bhyve' }
const hyper = (kind: HypervisorKind, state: Hypervisor['state'], more: Partial<Hypervisor> = {}): Hypervisor => ({ id: kind, kind, name: names[kind], state, ...more })

function actions(m: HvDetail): HvAction[] {
  return m.state === 'running' ? ['shutdown', 'reboot', 'poweroff', 'pause'] : m.state === 'paused' ? ['resume', 'poweroff'] : ['start']
}

function machine(hypervisor: string, name: string, type: HvDetail['type'], more: Partial<HvDetail> = {}): HvDetail {
  const incus = hypervisor === 'incus'
  const mac = '52:54:00:' + [1, 2, 3].map(() => Math.floor(Math.random() * 256).toString(16).padStart(2, '0')).join(':')
  const m: HvDetail = {
    hypervisor, id: incus ? `default:${name}` : name, name, type, state: 'running', vcpus: 2, memoryMiB: 2048, addresses: [], autostart: true, created: iso(20 * DAY),
    ...(incus ? { group: 'default' } : {}),
    disks: [incus ? { name: 'root (/)', source: 'default', sizeBytes: 20 * GiB } : { name: hypervisor.startsWith('xen') ? 'hda' : '/dev/vda', source: `/var/lib/${type === 'microvm' ? `virtomir/microvm/firecracker/${name}/rootfs.ext4` : `libvirt/images/${name}.raw`}`, sizeBytes: 10 * GiB }],
    nics: [{ name: 'eth0', network: incus ? 'incusbr0' : 'default', mac }], actions: [], console: true, canSnapshot: incus, snapshots: [], definition: '', ...more,
  }
  m.definition = incus
    ? `config:\n    boot.autostart: "${m.autostart}"\n    limits.cpu: "${m.vcpus}"\n    limits.memory: ${m.memoryMiB}MiB\ndevices:\n    eth0:\n        network: incusbr0\n        type: nic\n    root:\n        path: /\n        pool: default\n        type: disk\nname: ${name}\ntype: ${type === 'vm' ? 'virtual-machine' : 'container'}\n`
    : type === 'microvm'
      ? JSON.stringify({ 'boot-source': { boot_args: 'console=ttyS0 reboot=k panic=1 root=/dev/vda rw ip=dhcp' }, 'machine-config': { vcpu_count: m.vcpus, mem_size_mib: m.memoryMiB } }, null, 2)
      : `<domain type='xen'>\n  <name>${name}</name>\n  <memory unit='MiB'>${m.memoryMiB}</memory>\n  <vcpu>${m.vcpus}</vcpu>\n  <os><type>hvm</type><boot dev='hd'/></os>\n</domain>\n`
  return m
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
          list: [hyper('incus', 'running', { version: '6.0.5' }), missing[0], hyper('firecracker', 'running', { version: '1.14.0' }), ...missing.slice(1), hyper('xen', 'running', { id: 'xen@xen-01', name: 'xen-01', address: 'root@xen-01.example.com', version: '4.20.0' })],
          machines: [
            machine('incus', 'git-runner', 'container', { image: 'Debian trixie amd64', addresses: ['10.47.86.12'], snapshots: [{ name: 'before-upgrade', created: iso(4 * DAY) }] }),
            machine('incus', 'build-vm', 'vm', { image: 'Ubuntu noble amd64', vcpus: 4, memoryMiB: 8192, addresses: ['10.47.86.31'] }),
            machine('incus', 'old-wiki', 'container', { image: 'Alpine Linux 3.22', state: 'stopped', vcpus: 1, memoryMiB: 512, autostart: false }),
            machine('firecracker', 'resize-images', 'microvm', { image: 'ubuntu-24.04.ext4', vcpus: 1, memoryMiB: 256, addresses: ['192.168.122.77'] }),
            machine('xen@xen-01', 'legacy-erp', 'vm', { vcpus: 4, memoryMiB: 16384 }),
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

const choice = (value: string, label = value, types?: string[]): Choice => ({ value, label, types })
function options(h: Hypervisor): HvOptions {
  const none = { types: [], images: [], kernels: [], networks: [], storages: [], groups: [] }
  if (h.kind === 'incus')
    return { ...none, types: [choice('container', 'System container'), choice('vm', 'Virtual machine')], images: [choice('debian/13/cloud', 'Debian 13'), choice('ubuntu/24.04/cloud', 'Ubuntu 24.04 LTS'), choice('fedora/43/cloud', 'Fedora 43'), choice('alpine/3.22/cloud', 'Alpine Linux 3.22')], networks: [choice('incusbr0')], storages: [choice('default', 'default (zfs)')], sshKey: true, autostart: true }
  if (h.kind === 'firecracker')
    return { ...none, types: [choice('microvm', 'MicroVM (Linux)')], images: [choice('ubuntu-24.04.ext4', 'ubuntu-24.04')], kernels: [choice('vmlinux-6.1.155')], networks: [choice('default')], sshKey: true, autostart: true }
  return { ...none, types: [choice('hvm', 'HVM (any system)'), choice('pvh', 'PVH (Linux, light and isolated by the CPU)'), choice('pv', 'PV (Linux, boots with pygrub)')], images: [choice('default/debian-13.qcow2', 'debian-13.qcow2 (default)')], networks: [choice('default')], storages: [choice('default')], sshKey: false, autostart: true }
}

/** Answers /api/v1/hypervisors/… (parts after "hypervisors"). */
export function hypervisorsDemo(d: DemoHypervisors, method: string, parts: string[], body: any, host: { memoryMiB: number; cpus: number }): Answer | null {
  if (method === 'GET' && !parts.length) return { status: 200, json: { hypervisors: d.list } }
  if (method === 'GET' && parts[0] === 'machines') {
    const rows = d.machines.map(({ disks: _d, nics: _n, actions: _a, console: _c, canSnapshot: _s, snapshots: _p, definition: _x, ...m }) => m)
    return { status: 200, json: { machines: rows, errors: {} } }
  }
  if (parts[0] === 'remotes' && method === 'DELETE') {
    const i = d.list.findIndex((h) => h.id === parts[1] && h.id.includes('@'))
    if (i < 0) return fail(404, 'not found: no such host')
    d.list.splice(i, 1)
    d.machines = d.machines.filter((m) => m.hypervisor !== parts[1])
    return { status: 204 }
  }
  if (parts[0] === 'remotes' || parts[0] === 'kubeconfig') return fail(422, NEEDS_HOST)
  const h = d.list.find((x) => x.id === parts[0])
  if (!h) return fail(404, `not found: VirtoMir does not know the hypervisor "${parts[0]}"`)
  if (parts[1] === 'options' && method === 'GET') return h.state === 'running' ? { status: 200, json: options(h) } : fail(409, `refused: ${h.message}`)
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
          const m = machine(h.id, s.name, h.kind === 'incus' ? (s.type as HvDetail['type']) : h.kind === 'firecracker' ? 'microvm' : 'vm', {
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
  if (parts.length === 3 && method === 'GET') return { status: 200, json: { ...m, actions: actions(m), console: m.state === 'running' } }
  if (parts.length === 3 && method === 'DELETE') {
    if (m.state !== 'stopped') return fail(409, `refused: ${m.name} is running; stop it first`)
    d.machines.splice(d.machines.indexOf(m), 1)
    return { status: 204 }
  }
  if (parts[3] === 'actions' && method === 'POST') {
    const a = parts[4] as HvAction
    if (!actions(m).includes(a)) return fail(409, `refused: ${m.name} is ${m.state}`)
    m.state = a === 'pause' ? 'paused' : a === 'shutdown' || a === 'poweroff' ? 'stopped' : 'running'
    if (m.state === 'stopped') m.addresses = []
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
  if (h.kind !== 'incus' && h.kind !== 'kubevirt') return fail(422, 'Machines can be copied to Incus and KubeVirt.')
  if (d.machines.some((m) => m.hypervisor === h.id && m.name === body.name)) return fail(409, `refused: there is already a machine called ${body.name}`)
  return {
    status: 202, job: {
      title: `Copy ${from.name} to ${h.name}`, ms: 5000, run: () => {
        const m = machine(h.id, body.name, 'vm', { created: iso(0), state: 'stopped', autostart: false, vcpus: from.vcpus, memoryMiB: from.memoryMiB })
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
