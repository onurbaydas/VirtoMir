// Turns raw API activity (method + path) into sentences people can read.

import type { ActivityEntry } from './api'

interface Rule {
  method: string
  re: RegExp
  /** $1… are the regex groups; {vm} is replaced by the machine's name. */
  text: string
}

const RULES: Rule[] = [
  { method: 'POST', re: /^\/api\/v1\/auth\/login$/, text: 'signed in' },
  { method: 'POST', re: /^\/api\/v1\/domains$/, text: 'created a machine' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/actions\/start$/, text: 'started {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/actions\/shutdown$/, text: 'shut down {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/actions\/reboot$/, text: 'rebooted {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/actions\/force-off$/, text: 'forced {vm} off' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/actions\/pause$/, text: 'paused {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/actions\/resume$/, text: 'resumed {vm}' },
  { method: 'DELETE', re: /^\/api\/v1\/domains\/([^/]+)$/, text: 'deleted {vm}' },
  { method: 'PUT', re: /^\/api\/v1\/domains\/([^/]+)\/xml$/, text: 'edited the XML of {vm}' },
  { method: 'PUT', re: /^\/api\/v1\/domains\/([^/]+)\/settings$/, text: 'changed the settings of {vm}' },
  { method: 'PUT', re: /^\/api\/v1\/domains\/([^/]+)\/autostart$/, text: 'changed autostart of {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/rename$/, text: 'renamed {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/clone$/, text: 'cloned {vm}' },
  { method: 'PUT', re: /^\/api\/v1\/domains\/([^/]+)\/media$/, text: 'changed the CD/DVD of {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/disks$/, text: 'added storage to {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/disks\/([^/]+)\/resize$/, text: 'grew disk $2 of {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/disks\/([^/]+)\/move$/, text: 'moved disk $2 of {vm} to another pool' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/guest\/password$/, text: 'set a password inside {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/guest\/exec$/, text: 'ran a command inside {vm}' },
  { method: 'PUT', re: /^\/api\/v1\/domains\/([^/]+)\/guest\/files$/, text: 'copied a file into {vm}' },
  { method: 'GET', re: /^\/api\/v1\/domains\/([^/]+)\/guest\/files$/, text: 'copied a file out of {vm}' },
  { method: 'PUT', re: /^\/api\/v1\/domains\/([^/]+)\/interfaces\/([^/]+)\/bandwidth$/, text: 'changed the traffic limits of adapter $2 of {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/interfaces$/, text: 'added a network adapter to {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/devices\/detach$/, text: 'removed a device from {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/snapshots$/, text: 'took a snapshot of {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/snapshots\/([^/]+)\/revert$/, text: 'reverted {vm} to snapshot $2' },
  { method: 'DELETE', re: /^\/api\/v1\/domains\/([^/]+)\/snapshots\/([^/]+)$/, text: 'deleted snapshot $2 of {vm}' },
  { method: 'PUT', re: /^\/api\/v1\/domains\/([^/]+)\/template$/, text: 'changed the template status of {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/deploy$/, text: 'created a machine from template {vm}' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/backup$/, text: 'backed up {vm}' },
  { method: 'POST', re: /^\/api\/v1\/backups\/restore$/, text: 'restored a backup' },
  { method: 'DELETE', re: /^\/api\/v1\/backups$/, text: 'deleted a backup' },
  { method: 'PUT', re: /^\/api\/v1\/backups\/settings$/, text: 'changed the backup location' },
  { method: 'PUT', re: /^\/api\/v1\/schedules$/, text: 'changed an automatic snapshot or backup schedule' },
  { method: 'DELETE', re: /^\/api\/v1\/schedules\/([^/]+)$/, text: 'removed a schedule' },
  { method: 'POST', re: /^\/api\/v1\/schedules\/([^/]+)\/run$/, text: 'ran a schedule now' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools$/, text: 'created a storage pool' },
  { method: 'DELETE', re: /^\/api\/v1\/storage\/pools\/([^/]+)$/, text: 'removed pool $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/actions\/(\w+)$/, text: '$2 pool $1' },
  { method: 'PUT', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/autostart$/, text: 'changed autostart of pool $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/volumes$/, text: 'created a volume in $1' },
  { method: 'DELETE', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/volumes\/([^/]+)$/, text: 'deleted volume $2 from $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/volumes\/([^/]+)\/resize$/, text: 'grew volume $2 in $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/upload$/, text: 'uploaded an image to $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/discover$/, text: 'looked for storage on the network' },
  { method: 'POST', re: /^\/api\/v1\/storage\/connect$/, text: 'connected network storage as a pool' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/carve$/, text: 'made a pool from free space' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/files\/upload$/, text: 'uploaded a file to $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/files\/folder$/, text: 'made a folder in $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/files\/rename$/, text: 'renamed a file in $1' },
  { method: 'POST', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/files\/copy$/, text: 'copied or moved a file from $1' },
  { method: 'DELETE', re: /^\/api\/v1\/storage\/pools\/([^/]+)\/files$/, text: 'deleted a file in $1' },
  { method: 'POST', re: /^\/api\/v1\/networks$/, text: 'created a network' },
  { method: 'DELETE', re: /^\/api\/v1\/networks\/([^/]+)$/, text: 'deleted network $1' },
  { method: 'POST', re: /^\/api\/v1\/networks\/([^/]+)\/actions\/(\w+)$/, text: '$2 network $1' },
  { method: 'PUT', re: /^\/api\/v1\/networks\/([^/]+)\/autostart$/, text: 'changed autostart of network $1' },
  { method: 'POST', re: /^\/api\/v1\/host\/network\/interfaces$/, text: 'made a host bridge, bond or VLAN' },
  { method: 'DELETE', re: /^\/api\/v1\/host\/network\/interfaces\/([^/]+)$/, text: 'removed host interface $1' },
  { method: 'POST', re: /^\/api\/v1\/host\/network\/pending\/([^/]+)\/confirm$/, text: 'confirmed a host network change' },
  { method: 'POST', re: /^\/api\/v1\/host\/network\/pending\/([^/]+)\/rollback$/, text: 'rolled back a host network change' },
  { method: 'POST', re: /^\/api\/v1\/networks\/([^/]+)\/dhcp-hosts$/, text: 'reserved an address on $1' },
  { method: 'DELETE', re: /^\/api\/v1\/networks\/([^/]+)\/dhcp-hosts\/([^/]+)$/, text: 'removed the reservation for $2 on $1' },
  { method: 'POST', re: /^\/api\/v1\/domains\/([^/]+)\/move$/, text: 'moved {vm} to another host' },
  { method: 'POST', re: /^\/api\/v1\/domains\/import$/, text: 'received a machine from another host' },
  { method: 'POST', re: /^\/api\/v1\/migrate\/check$/, text: 'checked this host for an incoming live migration' },
  { method: 'POST', re: /^\/api\/v1\/migrate\/prepare$/, text: 'prepared this host for a live migration' },
  { method: 'POST', re: /^\/api\/v1\/migrate\/finish$/, text: 'finished a live migration onto this host' },
  { method: 'POST', re: /^\/api\/v1\/cluster\/invite$/, text: 'created a cluster join code' },
  { method: 'POST', re: /^\/api\/v1\/cluster\/join$/, text: 'joined this host to a cluster' },
  { method: 'DELETE', re: /^\/api\/v1\/cluster\/members\/([^/]+)$/, text: 'removed a host from the cluster' },
  { method: 'POST', re: /^\/api\/v1\/cluster\/pools$/, text: 'created a storage pool on every host' },
  { method: 'POST', re: /^\/api\/v1\/cluster\/peer\/join$/, text: 'admitted a new host to the cluster' },
  { method: 'PUT', re: /^\/api\/v1\/cluster\/peer\/members$/, text: 'updated the cluster member list' },
  { method: 'POST', re: /^\/api\/v1\/tokens$/, text: 'created an API token' },
  { method: 'DELETE', re: /^\/api\/v1\/tokens\/([^/]+)$/, text: 'revoked an API token' },
]

const VERBS: Record<string, string> = { start: 'started', stop: 'stopped', refresh: 'rescanned' }

export interface Described {
  /** Text before and after the machine name (after is '' when there is no machine). */
  before: string
  after: string
  /** Machine UUID and display name, when the action is about one machine. */
  machine?: string
  machineName?: string
}

/** "started web-1" for an entry; names maps machine UUIDs to names. */
export function describe(e: ActivityEntry, names: Map<string, string>): Described {
  // Requests forwarded to another cluster member are logged with the member prefix.
  const path = e.path.replace(/^\/api\/v1\/hosts\/[0-9a-f]{16}\//, '/api/v1/')
  for (const r of RULES) {
    if (r.method !== e.method) continue
    const m = r.re.exec(path)
    if (!m) continue
    const groups = m.slice(1).map(decodeURIComponent)
    const machine = r.text.includes('{vm}') ? groups[0] : undefined
    let text = r.text.replace(/\$(\d)/g, (_, i) => {
      const g = groups[Number(i) - 1] ?? ''
      return VERBS[g] ?? g
    })
    if (!machine) return { before: text, after: '' }
    const [before, after = ''] = text.split('{vm}')
    return { before, after, machine, machineName: names.get(machine) ?? `a deleted machine (${machine.slice(0, 8)})` }
  }
  return { before: `${e.method} ${path}`, after: '' }
}
