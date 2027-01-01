import { describe, expect, it } from 'vitest'
import { electricityPerMonth, offerFor } from './destinations'
import type { HvOptions, HvSize } from './hypervisors'

const size = (name: string, vcpus: number, memoryMiB: number, monthly?: number, more: Partial<HvSize> = {}): HvSize => ({ name, vcpus, memoryMiB, monthly, diskGiB: 40, arch: 'x86_64', ...more })
const options = (sizes: HvSize[], more: Partial<HvOptions> = {}): HvOptions => ({
  types: [], images: [], kernels: [], networks: [], storages: [], groups: [{ value: 'r1', label: 'Region 1' }], sshKey: true, autostart: false, region: 'r1', currency: 'EUR', sizes, ...more,
})
const needs = { vcpus: 2, memoryMiB: 4096, diskGiB: 30, arch: 'x86_64' }

describe('what a machine costs in a cloud', () => {
  it('takes the cheapest size that is big enough and has its architecture', () => {
    const o = offerFor(options([size('tiny', 1, 2048, 1), size('arm', 2, 4096, 2, { arch: 'arm64' }), size('big', 8, 8192, 9), size('right', 2, 4096, 5), size('unknown', 2, 4096)]), needs)
    expect([o.size?.name, o.regionName, o.diskExtra, o.unpriced]).toEqual(['right', 'Region 1', false, false])
    expect(offerFor(options([size('arm', 2, 4096, 2, { arch: 'arm64' })]), { ...needs, arch: 'aarch64' }).size?.name).toBe('arm')
  })
  it('prefers a size whose disk is large enough, and says when the disk costs extra', () => {
    const sizes = [size('small disk', 2, 4096, 3, { diskGiB: 20 }), size('whole', 2, 4096, 5)]
    expect(offerFor(options(sizes), needs).size?.name).toBe('whole')
    const o = offerFor(options(sizes), { ...needs, diskGiB: 500 })
    expect([o.size?.name, o.diskExtra]).toEqual(['small disk', true])
    expect(offerFor(options(sizes, { chooseDisk: true }), needs).diskExtra).toBe(true)
  })
  it('says when nothing fits or no price is known', () => {
    expect(offerFor(options([size('tiny', 1, 1024, 1)]), needs).size).toBeUndefined()
    const o = offerFor(options([size('b', 8, 8192), size('a', 2, 4096)]), needs)
    expect([o.size?.name, o.unpriced]).toEqual(['a', true])
  })
  it('works electricity out for a month', () => expect(electricityPerMonth(100, { pricePerKWh: 0.2, overhead: 1.5 })).toBeCloseTo(21.9))
})
