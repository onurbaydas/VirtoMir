// "Why is it slow?", incidents and "what if" (internal/diagnose): types, calls and the texts the
// daemon answers with. It sends every sentence as its English template with values, so the page
// shows it in the chosen language.
import { describe } from './activity'
import { api, type Alert, type SaveResult, type Settings } from './api'
import { t } from './i18n.svelte'

/** A sentence of the daemon: English template and the values of its {placeholders}. */
export interface Msg { t: string; v?: Record<string, string> }
export interface Evidence { what: Msg; value: string }
export interface Action {
  kind: 'call' | 'settings' | 'link'
  label: Msg
  role?: 'operator' | 'admin'
  method?: string
  path?: string
  body?: unknown
  set?: Partial<Settings>
  href?: string
}
export interface Finding {
  code: string
  area: string
  confidence: number
  cause: Msg
  remedy: Msg
  evidence: Evidence[]
  action?: Action
}
export interface Change { time: string; user?: string; machine?: string; method?: string; path?: string; outside?: boolean }
export interface Answer {
  state: 'found' | 'nothing' | 'off'
  causes: Finding[]
  hints: Finding[]
  since?: string
  changes: Change[]
  looked: Evidence[]
  missing: Msg[]
  time: string
}
export type HostAlert = Alert & { hostId?: string; host?: string }
export interface Incident {
  id: string
  severity: Alert['severity']
  started: string
  ended?: string
  cause: Msg
  confidence: number
  root: HostAlert
  alerts: HostAlert[]
  changes: Change[]
}
export interface Fate { uuid: string; name: string; host: string; to?: string; memMiB: number; why: Msg; backup?: string }
export interface Death { hostId: string; host: string; fits: boolean; shortMiB: number; noRoom: string[]; machines: number; memMiB: number; stay: Fate[] }
export interface Target { kind: 'host' | 'pool' | 'network'; host: string; name: string; planned: boolean }
export interface WhatIf extends Target {
  summary: Msg
  stops: Fate[]
  moves: Fate[]
  cut: Fate[]
  off: string[]
  hosts: { id: string; name: string; memMiB: number; freeNowMiB: number; freeMiB: number; arrive: number }[]
  quorum?: { votes: number; total: number; need: number; kept: boolean }
  next?: Death
  services: Msg[]
  backups: Msg[]
  advice: Msg[]
  silent: string[]
}
export interface Capacity { enough: boolean; summary: Msg; hosts: Death[]; silent: string[] }

export const say = (m: Msg) => t(m.t, m.v)

/** How sure the daemon is, in words; the number stays in the title. */
export const sure = (percent: number) => (percent >= 80 ? t('Very likely') : percent >= 60 ? t('Likely') : t('Possible'))

export const diagnosis = (uuid?: string) => api.get<Answer>(uuid ? `/api/v1/domains/${encodeURIComponent(uuid)}/diagnosis` : '/api/v1/host/diagnosis')
export const incidents = () => api.get<{ incidents: Incident[]; silent: string[] }>('/api/v1/incidents')
export const whatIf = (x: Target) => api.get<WhatIf>(`/api/v1/whatif?${new URLSearchParams({ kind: x.kind, host: x.host, name: x.name, planned: String(x.planned) })}`)
export const capacity = () => api.get<Capacity>('/api/v1/whatif/capacity')

/** Applies a remedy through the calls the pages use; true when it waits for the next start. */
export async function applyAction(a: Action, uuid: string): Promise<boolean> {
  if (a.kind === 'settings') {
    const { bootDevices: _b, hotplugMemoryMiB: _h, ...set } = await api.settings(uuid)
    const res: SaveResult = await api.saveSettings(uuid, { ...set, ...a.set } as Settings)
    return !!res.appliesOnNextBoot
  }
  if (a.kind !== 'call' || !a.path) throw new Error(t('This remedy is a page, not a change.'))
  if (a.method === 'PUT') await api.put(a.path, a.body)
  else await api.post(a.path, a.body)
  return false
}

/** What a change was, in the words of the activity page. */
export function changeText(c: Change, names: Map<string, string>): string {
  if (c.outside || !c.path) return t('Changed outside this panel')
  const d = describe({ time: c.time, user: c.user ?? '', remote: '', method: c.method ?? '', path: c.path, status: 200 }, names)
  return `${d.before}${d.machineName ?? ''}${d.after}`.trim()
}

/** Every sentence the daemon may send (internal/diagnose/texts_test.go compares). */
export const texts = () => [
  t('{subject} is the likely cause; {n} other alerts follow from it.'),
  t('{subject} is the likely cause; another alert follows from it.'),
  t('These alerts came together and have something in common, but none of them explains the others.'),
  t('A single alert; nothing else happened around it.'),
  t('Something was changed shortly before it began; look there first.'),
  t('It became busier than usual shortly after something was changed.'),
  t('Look at that change in the machine\'s history; an earlier definition can be restored there.'),
  t('Changed'),
  t('Unusual since'),
  t('Processor use of the machine'),
  t('Time its vCPUs waited for a processor'),
  t('How long its vCPUs waited for a processor could not be read.'),
  t('Memory in use in the guest'),
  t('The guest does not report its memory use (it needs the balloon driver).'),
  t('Answer time of disk {disk}'),
  t('Processor use of the host'),
  t('Memory in use on the host'),
  t('There are only a few seconds of measurements yet; look again in a minute.'),
  t('There is no metric history, so nothing can be said about what is usual.'),
  t('State'),
  t('The machine is paused, so nothing in it runs.'),
  t('Resume it.'),
  t('Resume'),
  t('The machine was stopped by an error of its storage: a write to its disk failed.'),
  t('Make the storage work again or free space on it, then resume the machine.'),
  t('Full storage pool'),
  t('The machine runs without hardware virtualisation: every instruction is emulated.'),
  t('Switch on VT-x or AMD-V in the host\'s firmware, then set the machine\'s type to kvm.'),
  t('Virtualisation'),
  t('The machine has reached its own processor limit of {limit} %.'),
  t('Raise or remove its processor limit.'),
  t('Its limit'),
  t('Remove the limit'),
  t('vCPUs given to running machines'),
  t('It is pinned to the same processors as {name}, and both want them at once.'),
  t('Pin the two machines to different processors, or remove the pinning.'),
  t('Shared processors'),
  t('The host has too few processors for all of its machines: this one waits {pct} % of the time for one.'),
  t('Move a machine to another host, or give the busiest ones fewer vCPUs.'),
  t('Busiest other machine'),
  t('The processors of the host are busy: {pct} %.'),
  t('The machine uses all of its {n} vCPUs.'),
  t('Give it more vCPUs, or find the program in it that uses them.'),
  t('Usual over the last day'),
  t('It already has as many vCPUs as the host has processors: find the program in it that uses them, or move it to a bigger host.'),
  t('Give it {n} vCPUs'),
  t('One of its vCPUs is fully busy while the others are not: a program in it uses only one.'),
  t('More vCPUs do not help; a faster processor or a program that uses several does.'),
  t('Busiest vCPU'),
  t('The host has moved {size} of this machine\'s memory to its swap, which is as slow as a disk.'),
  t('Free memory on the host: stop or move a machine, or give some less memory.'),
  t('In the host\'s swap'),
  t('Pages swapped per second'),
  t('It has now'),
  t('It may have'),
  t('The balloon took memory away from the machine: it has {now} of {all}, and that is full.'),
  t('Give it all of its memory back.'),
  t('Give the memory back'),
  t('Give it all of its memory back; the host needs free memory for that first.'),
  t('The memory of the machine is full ({pct} %), so it has no room to cache and may swap.'),
  t('Give it more memory, or find the program in it that uses it.'),
  t('The storage pool {pool} is almost full ({pct} %): writing gets slow and then fails.'),
  t('Free space in the pool or make it bigger.'),
  t('Used in {pool}'),
  t('Free'),
  t('Disk {disk} has reached its own I/O limit of {limit}.'),
  t('Raise the limit of the disk, if the storage has room for it.'),
  t('Disk {disk} now'),
  t('Time the host stalled on disks'),
  t('{name} keeps the storage busy that this machine shares with it.'),
  t('Give its disk an I/O limit, or move one of the two to other storage.'),
  t('Its share of the pool\'s traffic'),
  t('Disk {disk} waits for every write to reach the storage (cache mode {mode}).'),
  t('Use the cache mode none, which is as safe with a guest that flushes, as every current one does.'),
  t('Disk {disk} is on an emulated {bus} controller, which is much slower than VirtIO.'),
  t('Install the VirtIO drivers in the guest, then connect the disk by VirtIO.'),
  t('Disk {disk} is read through {n} layers of snapshots.'),
  t('Delete snapshots that are no longer needed; that joins the layers.'),
  t('The storage behind disk {disk} answers slowly: {ms} ms for each request.'),
  t('The storage pool {pool} answers slowly: {ms} ms for each request of disk {disk}.'),
  t('Look at the health of the disks behind it, or move the disk to faster storage.'),
  t('Its network adapter has reached its own limit.'),
  t('Raise the limit of the adapter.'),
  t('Into the machine'),
  t('Out of the machine'),
  t('Its network adapter is an emulated {model}, which is much slower than VirtIO.'),
  t('Install the VirtIO drivers in the guest, then change the adapter\'s model to VirtIO.'),
  t('Traffic'),
  t('Its network adapter loses {n} packets a second.'),
  t('The guest does not take packets fast enough: give it more vCPUs, or an adapter with several queues.'),
  t('Lost packets per second'),
  t('The network link {link} of the host is full.'),
  t('Limit the machine that sends the most, move big copies to the night, or add a faster link.'),
  t('Speed of the link'),
  t('A big copy runs on the host right now, and it uses the same disks.'),
  t('Wait until it is done; move it to a quieter hour if it happens often.'),
  t('Running now'),
  t('Busiest machine'),
  t('{name} alone uses {pct} % of the host\'s processors.'),
  t('Look at why it is busy, give it a processor limit, or move it to another host.'),
  t('The memory of the host is running out ({pct} % in use).'),
  t('Time the host stalled on memory'),
  t('The disks of the host cannot keep up: work waited for them {pct} % of the time.'),
  t('Give the machine that reads and writes the most an I/O limit, or move it to other storage.'),
  t('Disk traffic of the host'),
  t('Most traffic'),
  t('Open the change history'),
  t('Open storage'),
  t('Open the definition'),
  t('Open the settings'),
  t('Open the machines'),
  t('Open the pool'),
  t('Open that machine'),
  t('Open the hardware'),
  t('Open the snapshots'),
  t('Open the networks'),
  t('Open the activity'),
  t('Double the limit'),
  t('No other host has {n} MiB of memory free.'),
  t('There is no other host.'),
  t('The hosts with room do not have its network {network}.'),
  t('A placement rule forbids every host with room.'),
  t('It uses a device of its host.'),
  t('It is a container, and those do not move while they run.'),
  t('It is a linked clone and needs the template on its host.'),
  t('Its disk is on its host only.'),
  t('It is not protected by high availability.'),
  t('High availability only reports failures here; restarting by itself is switched off.'),
  t('The hosts that are left have no majority, so nothing is started there.'),
  t('Is moved there while it runs.'),
  t('Is started again there after a short outage.'),
  t('Is started again there once somebody confirms that the host is off.'),
  t('The DNS zone {zone} is not answered by this host any more.'),
  t('The overlay network {network} loses its gateway and DHCP server, on every host.'),
  t('{n} backup schedules of this host do not run.'),
  t('The backups of {n} machines are on this host; only the copies elsewhere ({where}) are left.'),
  t('The backups of {n} machines are on this host only and are out of reach.'),
  t('Keep backups outside the host whose machines they are of: on network storage, or as off-site copies.'),
  t('The replication of {source} to {host} stops.'),
  t('The replication of {source} from {host} loses its target.'),
  t('Protect the important machines with high availability: {n} of them are not.'),
  t('Machines whose disks are on one host only cannot start elsewhere: move the disks to shared storage or replicate them.'),
  t('Set up a fence agent or the watchdog for this host, so its machines are restarted without a person.'),
  t('Move the machines away first; switching the host off now would stop them.'),
  t('No running machine is affected.'),
  t('All {n} running machines go on: the other hosts have room for them.'),
  t('{n} running machines stop.'),
  t('{stops} running machines stop, {moves} go on elsewhere.'),
  t('Port {port}/{protocol} of {host} no longer leads to {machine}.'),
  t('There is only one host: when it dies, everything stops.'),
  t('Yes: when any one host dies, the others have the memory for its machines.'),
  t('No: when {host} dies, {size} of memory are missing on the others.'),
  t('A disk of it is in the pool: it stops at its next write.'),
  t('The backups of {host} are in this pool: they are gone with it, and new ones fail.'),
  t('Keep the backups in another place than the disks they are of.'),
  t('Machines without a backup outside this pool would be lost; back them up.'),
  t('It keeps running but nobody reaches it: this is its only network.'),
  t('It loses this network and keeps its others.'),
  t('{n} running machines lose this network; none of them stops.'),
]
