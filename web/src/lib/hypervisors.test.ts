import { describe, expect, it } from 'vitest'

;(globalThis as any).location = { pathname: '/', hash: '', search: '', origin: 'http://localhost' }
;(globalThis as any).window ??= { addEventListener() {} }
const { costOf, hvHref, hvNameFor, hvProblem, imagesFor } = await import('./hypervisors')
type HvOptions = import('./hypervisors').HvOptions
type HvSpec = import('./hypervisors').HvSpec

const o: HvOptions = { types: [], images: [{ value: 'a', label: 'A' }, { value: 'v', label: 'V', types: ['vm'] }], kernels: [], networks: [{ value: 'n', label: 'n' }], storages: [], groups: [], sshKey: true, autostart: true }
const s: HvSpec = { name: 'web', type: 'vm', image: 'a', kernel: '', vcpus: 2, memoryMiB: 1024, diskGiB: 10, network: 'n', storage: '', group: '', sshKey: '', autostart: false, start: true }
const host = { memoryMiB: 4096, cpus: 4 }

describe('other hypervisors', () => {
  it('names a machine after its image', () => {
    expect(hvNameFor('Debian 13', [])).toBe('debian-13')
    expect(hvNameFor('Debian 13', ['debian-13', 'debian-13-2'])).toBe('debian-13-3')
    expect(hvNameFor('disk.qcow2 (default)', [])).toBe('disk-qcow2')
    expect(hvNameFor('', [])).toBe('machine')
  })
  it('finds what is wrong with a new machine', () => {
    expect(hvProblem(s, o, [], host)).toBe('')
    expect(hvProblem({ ...s, name: 'Web' }, o, [], host)).toBe('name')
    expect(hvProblem(s, o, ['web'], host)).toBe('taken')
    expect(hvProblem({ ...s, vcpus: 8 }, o, [], host)).toBe('cpus')
    expect(hvProblem({ ...s, vcpus: 8, memoryMiB: 9999 }, o, [], { memoryMiB: 0, cpus: 0 })).toBe('')
    expect(hvProblem({ ...s, memoryMiB: 8192 }, o, [], host)).toBe('memory')
    expect(hvProblem({ ...s, sshKey: 'hunter2' }, o, [], host)).toBe('key')
    expect(hvProblem({ ...s, network: '' }, o, [], host)).toBe('network')
  })
  it('checks a new machine in a cloud, and adds up what they cost', () => {
    const c: HvOptions = { ...o, images: [{ value: 'a', label: 'A', arch: 'arm64' }, { value: 'x', label: 'X', arch: 'x86_64' }], sizes: [{ name: 's', vcpus: 2, memoryMiB: 2048, arch: 'x86_64' }], sshKeyNeeded: true, chooseDisk: true, minDiskGiB: 10 }
    const n = { ...s, size: 's', sshKey: 'ssh-ed25519 AAAA a', vcpus: 0, memoryMiB: 0 }
    expect(hvProblem(n, c, [], host)).toBe('')
    expect(hvProblem({ ...n, size: 'z' }, c, [], host)).toBe('size')
    expect(hvProblem({ ...n, sshKey: '' }, c, [], host)).toBe('nokey')
    expect(hvProblem({ ...n, diskGiB: 5 }, c, [], host)).toBe('mindisk')
    expect(imagesFor(c, 'vm', 's').map((i) => i.value)).toEqual(['x'])
    const m = (monthly: number | undefined, currency?: string) => ({ monthly, currency }) as import('./hypervisors').HvMachine
    const sum = costOf([m(3, 'EUR'), m(4.5, 'EUR'), m(undefined, 'USD'), m(undefined)])
    expect(sum.sums).toHaveLength(1)
    expect(sum.sums[0]).toContain('7.50')
    expect(sum.unknown).toBe(1)
  })
  it('offers the images that fit the type, and links with odd IDs', () => {
    expect(imagesFor(o, 'container').map((i) => i.value)).toEqual(['a'])
    expect(imagesFor(o, 'vm')).toHaveLength(2)
    expect(hvHref({ hypervisor: 'xen@a', id: 'default:web' })).toBe('/hypervisors/xen%40a/default%3Aweb')
  })
})
