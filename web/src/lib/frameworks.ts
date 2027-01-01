// KVKK, ISO 27001 and PCI DSS next to what this host can show. Mirrors internal/api/frameworks.go.
import { api, scoped, type CheckStatus } from './api'
import { t } from './i18n.svelte'
import { list } from './reply'

export type ControlStatus = CheckStatus | 'yours'
export interface Evidence { id: string; title: string; status: CheckStatus; detail: string }
export interface Control { ref?: string; title: string; english?: string; evidence: string[]; yours?: string; status: ControlStatus }
export interface Framework { id: string; name: string; scope: string; controls: Control[] }
export interface FrameworksView { host: string; at: string; evidence: Evidence[]; frameworks: Framework[] }

const path = '/api/v1/compliance/frameworks'
export const frameworks = {
  get: async (): Promise<FrameworksView> => {
    const v = await api.get<FrameworksView>(path)
    return { ...v, evidence: list(v.evidence), frameworks: list(v.frameworks).map((f) => ({ ...f, controls: list(f.controls).map((c) => ({ ...c, evidence: list(c.evidence) })) })) }
  },
  csv: async (id: string): Promise<Blob> => {
    const res = await fetch(scoped(`${path}?format=csv&framework=${encodeURIComponent(id)}`))
    if (!res.ok) throw new Error(((await res.json().catch(() => null)) as { error?: string } | null)?.error ?? res.statusText)
    return res.blob()
  },
}

/** Where to go to change something. */
export const WHERE: Record<string, string> = {
  'second-factor': '/account', 'second-person': '/approvals', 'machine-backups': '/backups', 'restore-tests': '/backups',
  'disk-encryption': '/storage-rules', alerts: '/alerts', 'restart-elsewhere': '/cluster', 'activity-log': '/activity',
}

export const count = (f: Framework, ...s: ControlStatus[]) => f.controls.filter((c) => s.includes(c.status)).length

/** The daemon's own sentences in the language of the UI; unknown ones stay as they are. */
export function say(text: string): string {
  const known: Record<string, string> = {
    'Who may do what has to be written down, and reviewed from time to time.': t('Who may do what has to be written down, and reviewed from time to time.'),
    'The systems inside the machines need the same; VirtoMir looks at the host.': t('The systems inside the machines need the same; VirtoMir looks at the host.'),
    'Somebody has to read the logs, and they have to be kept as long as the rule asks.': t('Somebody has to read the logs, and they have to be kept as long as the rule asks.'),
    'Decide how long backups are kept, and keep a copy at another place.': t('Decide how long backups are kept, and keep a copy at another place.'),
    'Decide who holds the recovery key and where it is kept.': t('Decide who holds the recovery key and where it is kept.'),
    'The firewall at the edge of your network and a drawing of it.': t('The firewall at the edge of your network and a drawing of it.'),
    'Changes outside VirtoMir, and a note of why each change was made.': t('Changes outside VirtoMir, and a note of why each change was made.'),
    'A penetration test by somebody independent.': t('A penetration test by somebody independent.'),
    'An intrusion detection system; VirtoMir does not inspect traffic for attacks.': t('An intrusion detection system; VirtoMir does not inspect traffic for attacks.'),
    'Protection against malware inside the machines.': t('Protection against malware inside the machines.'),
    'This is about the data in your applications, which VirtoMir does not see.': t('This is about the data in your applications, which VirtoMir does not see.'),
    'A written plan for an outage, and a practice run.': t('A written plan for an outage, and a practice run.'),
    'How card numbers are stored is decided in your application and database.': t('How card numbers are stored is decided in your application and database.'),
    'Accounts of people who left have to be closed in Linux, LDAP or your sign-in provider.': t('Accounts of people who left have to be closed in Linux, LDAP or your sign-in provider.'),
    'Everybody signs in as themselves': t('Everybody signs in as themselves'),
    'Administrators use a second factor': t('Administrators use a second factor'),
    'VirtoMir is reached over an encrypted connection': t('VirtoMir is reached over an encrypted connection'),
    'Every change is logged, and the log shows when it was altered': t('Every change is logged, and the log shows when it was altered'),
    'Risky actions need a second administrator': t('Risky actions need a second administrator'),
    'Somebody is told when something goes wrong': t('Somebody is told when something goes wrong'),
    'Machines are backed up automatically': t('Machines are backed up automatically'),
    'Backups are restored as a test': t('Backups are restored as a test'),
    'Disks of machines are encrypted': t('Disks of machines are encrypted'),
    'Machines have a firewall of their own': t('Machines have a firewall of their own'),
    'Machines start again on another host when this one fails': t('Machines start again on another host when this one fails'),
  }
  return known[text] ?? text
}
