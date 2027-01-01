// Where a machine can go, how, and what it costs there a month (docs/moving.md).
import type { HvOptions, HvSize } from './hypervisors'

export interface Needs {
  vcpus: number
  memoryMiB: number
  /** All its disks together. */
  diskGiB: number
  /** x86_64 or aarch64, as libvirt says it. */
  arch: string
}

export interface CloudOffer {
  /** The cheapest size that is big enough; none: this region has none. */
  size?: HvSize
  currency: string
  region: string
  regionName: string
  /** The size comes without a disk or with a smaller one: that costs extra. */
  diskExtra: boolean
  /** Nobody could say what the sizes cost. */
  unpriced: boolean
}

const archOf = (a: string) => (a === 'aarch64' || a === 'arm64' ? 'arm64' : a === 'x86_64' || a === 'amd64' ? 'x86_64' : a)

/** The cheapest size of a region that holds the machine. Sizes without a price count only when none has one. */
export function offerFor(o: HvOptions, n: Needs): CloudOffer {
  const fits = (o.sizes ?? []).filter((s) => s.vcpus >= n.vcpus && s.memoryMiB >= n.memoryMiB && (!s.arch || archOf(s.arch) === archOf(n.arch)))
  const priced = fits.filter((s) => s.monthly)
  const small = (a: HvSize, b: HvSize) => a.vcpus - b.vcpus || a.memoryMiB - b.memoryMiB
  const whole = (s: HvSize) => !o.chooseDisk && (s.diskGiB ?? 0) >= n.diskGiB
  // A size whose own disk is large enough comes first: with the others the disk costs extra.
  const size = priced.length
    ? [...priced].sort((a, b) => Number(whole(b)) - Number(whole(a)) || a.monthly! - b.monthly! || small(a, b))[0]
    : [...fits].sort(small)[0]
  const region = o.region ?? o.groups[0]?.value ?? ''
  return {
    size, region, currency: o.currency ?? '', regionName: o.groups.find((g) => g.value === region)?.label ?? region,
    diskExtra: !!size && !whole(size), unpriced: !!size && !size.monthly,
  }
}

/** What the machine's electricity costs a month when it goes on like now. */
export const electricityPerMonth = (watts: number, s: { pricePerKWh: number; overhead: number }) => (watts / 1000) * 730 * s.overhead * s.pricePerKWh
