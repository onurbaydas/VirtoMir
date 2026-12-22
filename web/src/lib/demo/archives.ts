// The demo's machine archives and its one other installation (docs/machine-archive.md).
import type { ArchiveCheck, ArchiveTargets, Remote } from '../archives'

const GiB = 2 ** 30
const FINGERPRINT = '7c1f0a52be3d4e8896a1c04b7f25d9e36b80aa17c2f4915de03b68a7f1e95c2d'
let remotes: Remote[] = [{ name: 'Lab', url: 'https://virtomir.lab.example:8420', token: '••••••••', fingerprint: FINGERPRINT }]

const check = (here: ArchiveTargets): ArchiveCheck => ({
  name: 'wiki', vcpus: 2, memoryMiB: 4096, firmware: 'efi', created: new Date(Date.now() - 2 * 86400e3).toISOString(), live: false,
  disks: [{ target: 'vda', sizeBytes: 40 * GiB, dataBytes: 9.4 * GiB }], networks: ['network:default'], notes: [],
  nameTaken: here.machines.includes('wiki'), missing: [],
})

export interface ArchiveDemo {
  status: number
  json?: unknown
  /** A job to start, and what an import makes. */
  job?: { kind: string; title: string; result?: string }
  machine?: { name: string; vcpus: number; memoryMiB: number }
}

/** Answers the archive and remotes calls; undefined: not one of them. */
export function archivesDemo(method: string, path: string, q: URLSearchParams, body: any, here: ArchiveTargets, nameOf: (uuid: string) => string | undefined): ArchiveDemo | undefined {
  if (path === '/archives') return { status: 200, json: here }
  if (path === '/archives/check') return { status: 200, json: check(here) }
  if (path === '/domains/import-archive') {
    const o = body?.options
    if (!o) return { status: 422, json: { error: 'The demo cannot take uploads; pick the archive from the storage pool.' } }
    if (here.machines.includes(o.name)) return { status: 409, json: { error: `A machine named ${o.name} exists already.` } }
    return { status: 202, job: { kind: 'import', title: `Import ${o.name}` }, machine: { name: o.name, vcpus: 2, memoryMiB: 4096 } }
  }
  if (path === '/remotes' && method === 'GET') return { status: 200, json: { remotes } }
  if (path === '/remotes' && method === 'PUT') {
    if (!body?.fingerprint) return { status: 409, json: { error: 'The certificate is not signed by an authority this host trusts.', fingerprint: FINGERPRINT } }
    remotes = [...remotes.filter((r) => r.name !== body.name), { ...body, token: '••••••••' }].sort((a, b) => a.name.localeCompare(b.name))
    return { status: 200, json: { remotes } }
  }
  const one = path.match(/^\/remotes\/([^/]+)(\/targets)?$/)
  if (one) {
    const name = decodeURIComponent(one[1])
    if (!remotes.some((r) => r.name === name)) return { status: 404, json: { error: 'no such installation' } }
    if (method === 'DELETE') {
      remotes = remotes.filter((r) => r.name !== name)
      return { status: 204 }
    }
    const targets: ArchiveTargets = { host: 'lab-kvm', pools: [{ name: 'default', availableBytes: 812 * GiB, files: true }], networks: ['network:default', 'bridge:br0'], machines: ['web-01'], archives: [] }
    return { status: 200, json: { targets, networks: ['network:default'], missing: [], nameTaken: targets.machines.includes(nameOf(q.get('machine') ?? '') ?? '') } }
  }
  const m = path.match(/^\/domains\/([^/]+)\/(export|copy-to)$/)
  if (!m) return undefined
  const name = nameOf(m[1])
  if (!name) return { status: 404, json: { error: 'no such machine' } }
  if (method === 'GET') return { status: 422, json: { error: 'The demo has no disks to download; this needs a real host.' } }
  if (m[2] === 'export') return { status: 202, job: { kind: 'export', title: `Export ${name}`, result: `${name}.vm.tar.zst` } }
  return { status: 202, job: { kind: 'copy', title: `Copy ${name} to ${body?.remote}`, result: `${body?.options?.name ?? name} is on ${body?.remote}.` } }
}
