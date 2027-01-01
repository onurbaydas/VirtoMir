// KVKK, ISO 27001 and PCI DSS in the demo. frameworks.json is the daemon's own catalogue; a Go test
// (internal/compliance) fails when the two differ.
import type { ComplianceCheck } from '../api'
import type { ControlStatus, Evidence, Framework, FrameworksView } from '../frameworks'
import catalogue from './frameworks.json'

const OWN: Evidence[] = [
  { id: 'sign-in', title: 'Everybody signs in as themselves', status: 'pass', detail: 'Accounts of this host, LDAP or a sign-in provider, with the roles administrator, operator and viewer and rights on single machines' },
  { id: 'second-factor', title: 'Administrators use a second factor', status: 'fail', detail: '1 of 2 administrators who signed in within 90 days have no one-time code in VirtoMir: demo' },
  { id: 'encrypted-access', title: 'VirtoMir is reached over an encrypted connection', status: 'pass', detail: 'TLS 1.2 or newer' },
  { id: 'activity-log', title: 'Every change is logged, and the log shows when it was altered', status: 'pass', detail: 'Who did what, when and from where; the chain of checksums adds up' },
  { id: 'second-person', title: 'Risky actions need a second administrator', status: 'warn', detail: 'Switched off; one administrator can do everything alone' },
  { id: 'alerts', title: 'Somebody is told when something goes wrong', status: 'pass', detail: 'Alerts go to 2 channels' },
  { id: 'machine-backups', title: 'Machines are backed up automatically', status: 'warn', detail: 'Not for 1 of 4 machines: ci-runner-03' },
  { id: 'restore-tests', title: 'Backups are restored as a test', status: 'warn', detail: 'Not for 3 of 4 machines: ci-runner-03, gpu-train-01, win11-design' },
  { id: 'disk-encryption', title: 'Disks of machines are encrypted', status: 'warn', detail: 'Not for 3 of 4 machines: ci-runner-03, gpu-train-01, win11-design' },
  { id: 'machine-firewalls', title: 'Machines have a firewall of their own', status: 'warn', detail: 'Not for 2 of 4 machines: ci-runner-03, gpu-train-01' },
  { id: 'restart-elsewhere', title: 'Machines start again on another host when this one fails', status: 'warn', detail: 'Not for 2 of 4 machines: ci-runner-03, gpu-train-01' },
]
const RANK: ControlStatus[] = ['pass', 'warn', 'error', 'fail']

export function frameworksDemo(host: { name: string }, checks: ComplianceCheck[], q: URLSearchParams) {
  const evidence: Evidence[] = [...checks.map(({ id, title, status, detail }) => ({ id, title, status, detail })), ...OWN]
  const of = new Map(evidence.map((e) => [e.id, e]))
  const frameworks: Framework[] = catalogue.map((f) => ({
    ...f,
    controls: f.controls.map((c) => ({
      ...c,
      status: c.evidence.length ? c.evidence.map((id): ControlStatus => of.get(id)?.status ?? 'error').reduce((a, b) => (RANK.indexOf(b) > RANK.indexOf(a) ? b : a)) : 'yours',
    })),
  }))
  if (q.get('format') === 'csv') {
    const f = frameworks.find((x) => x.id === q.get('framework'))
    if (!f) return { status: 422, body: JSON.stringify({ error: 'choose one of the standards' }), type: 'application/json' }
    const cell = (s: string) => `"${s.replaceAll('"', '""')}"`
    const rows = f.controls.map((c) => [f.name, c.ref ?? '', c.title, c.status, c.evidence.map((id) => of.get(id)?.detail ?? '').join('\n'), c.yours ?? ''].map(cell).join(','))
    return { status: 200, body: ['Standard,Ref,Control,Status,Evidence,Left to you', ...rows].join('\n'), type: 'text/csv' }
  }
  const view: FrameworksView = { host: host.name, at: new Date().toISOString(), evidence, frameworks }
  return { status: 200, body: JSON.stringify(view), type: 'application/json' }
}
