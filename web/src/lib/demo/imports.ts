// The demo's Proxmox node, XCP-ng host, Hyper-V server and VMware folder, whatever address is
// typed.

import type { ImportableMachine, ImportKind, ImportRequest } from '../imports'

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
  vmx: [m('Dev PC/Dev PC.vmx', 'Dev PC', 'windows', 4, 8, [100], 'nat', { uefi: true })],
}

const fail = (status: number, error: string) => ({ status, json: { error } })

/** Answers /api/v1/imports/…; machine is what the import makes. */
export function importsDemo(path: string, body: any): { status: number; json?: unknown; machine?: { name: string; vcpus: number; memoryMiB: number } } {
  const all = SOURCES[body?.kind as ImportKind]
  if (!all) return fail(422, `Machines come from proxmox, xen, hyperv or vmx, not "${body?.kind}".`)
  if (!body.address) return fail(422, 'Fill in the address.')
  if (path === 'inventory') {
    const fingerprint = '3A:5F:0C:91:77:E2:4B:D8:16:AA:30:C4:59:8E:F1:02:6D:B7:43:9C:E5:28:71:0F:BE:94:5A:D3:67:12:88:CB'
    if (body.kind === 'xen' && body.fingerprint !== fingerprint) return { status: 200, json: { machines: [], fingerprint } }
    return { status: 200, json: { machines: all } }
  }
  const r = body as ImportRequest
  const src = all.find((x) => x.id === r.machine)
  if (!src) return fail(422, `The source has no machine "${r.machine}" any more.`)
  if (src.blocked) return fail(422, `${src.name}: ${src.blocked}`)
  if (!r.name || !r.pool) return fail(422, 'Choose the machine and the storage pool.')
  return { status: 202, machine: { name: r.name, vcpus: src.vcpus, memoryMiB: src.memoryMiB } }
}
