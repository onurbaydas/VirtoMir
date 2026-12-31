// The demo's operating systems (ADR-0087): every running machine answers through its guest
// agent, and one server was added over SSH. What people try first keeps its state; the rest
// says that it needs a real host.

import type { Package, Process, ServerRow, System, Unit } from '../servers.svelte'

const GiB = 1024 ** 3
const MiB = 1024 ** 2
const iso = (ago = 0) => new Date(Date.now() - ago).toISOString()
const DAY = 86400e3

export interface DemoOS { id: string; name: string; kind: ServerRow['kind']; os: string; cpus: number; memoryMiB: number; diskGiB: number; address: string; running: boolean }
interface State {
  units: (Unit & { own?: boolean; text?: string })[]
  updates: Package[]
  installed: Package[]
  automatic: string
  users: { name: string; uid: number; group: string; groups: string[]; about: string; home: string; shell: string; system: boolean; admin: boolean; password: string; last?: string; keys: number }[]
  keys: Record<string, string[]>
  files: Record<string, { text: string; versions: string[] }>
  software: Set<string>
  shares: Record<string, unknown>[]
  sites: Record<string, unknown>[]
  rules: { id: string; allow: boolean; port?: string; proto?: string; service?: string; source?: string }[]
  firewall: boolean
  trial: { what: string; until: number; undo: () => void } | null
  projects: { name: string; engine: string; file: string; status: string; ours: boolean }[]
  cron: string
  banned: string[]
  ssh: Record<string, unknown>
  watched: boolean
}
const states = new Map<string, State>()
const added: { id: string; name: string; address: string; user: string }[] = [{ id: 'ssh-5f1c0d2e', name: 'mail.example.com', address: '192.0.2.25', user: 'root' }]
const bySSH = new Map<string, { address: string; user: string }>()

const PROGRAMS: Record<string, [string, string][]> = {
  web: [['nginx', 'A high performance web server and a reverse proxy server'], ['php8.4-fpm', 'The PHP 8.4 FastCGI Process Manager']],
  db: [['postgresql', 'PostgreSQL database server']],
  mail: [['postfix', 'Postfix Mail Transport Agent'], ['dovecot', 'Dovecot IMAP/POP3 email server']],
  host: [['libvirtd', 'libvirt legacy monolithic daemon'], ['docker', 'Docker Application Container Engine'], ['virtomird', 'VirtoMir']],
}
const roleOf = (o: DemoOS) => (o.kind === 'host' ? 'host' : /web|shop/.test(o.name) ? 'web' : /db|sql/.test(o.name) ? 'db' : /mail/.test(o.name) ? 'mail' : '')
const NGINX = 'server {\n    listen 80;\n    server_name shop.example.com;\n    root /var/www/shop;\n    index index.html;\n}\n'

function state(o: DemoOS): State {
  let s = states.get(o.id)
  if (s) return s
  const unit = (name: string, description: string, active = 'active', sub = 'running', startup = 'enabled'): Unit => ({ name, type: name.split('.').at(-1)!, description, active, sub, startup })
  const role = roleOf(o)
  s = {
    units: [
      ...(PROGRAMS[role] ?? []).map(([n, d]) => unit(n + '.service', d)),
      unit('cron.service', 'Regular background program processing daemon'), unit('ssh.service', 'OpenBSD Secure Shell server'), unit('qemu-guest-agent.service', 'QEMU Guest Agent'), unit('systemd-journald.service', 'Journal Service', 'active', 'running', 'static'),
      unit('unattended-upgrades.service', 'Unattended Upgrades Shutdown'), unit('bluetooth.service', 'Bluetooth service', 'inactive', 'dead', 'disabled'), ...(role === 'web' ? [unit('certbot.service', 'Certbot', 'failed', 'failed', 'static')] : []),
      unit('apt-daily.timer', 'Daily apt download activities', 'active', 'waiting'), unit('logrotate.timer', 'Daily rotation of log files', 'active', 'waiting'), unit('ssh.socket', 'OpenBSD Secure Shell server socket', 'inactive', 'dead', 'disabled'),
    ],
    updates: [
      { name: 'openssl', version: '3.5.4-1', newVersion: '3.5.4-1+deb13u2', summary: 'Secure Sockets Layer toolkit', security: true, installed: true },
      { name: 'linux-image-amd64', version: '6.12.57-1', newVersion: '6.12.63-1', summary: 'Linux for 64-bit PCs', security: true, installed: true },
      { name: 'curl', version: '8.14.1-2', newVersion: '8.14.1-2+deb13u2', summary: 'Command line tool for transferring data', security: false, installed: true },
    ],
    installed: ['bash', 'coreutils', 'curl', 'htop', 'nginx', 'openssh-server', 'openssl', 'python3', 'rsync', 'systemd', 'tar', 'vim'].map((name, i) => ({ name, version: `${i + 1}.${(i * 7) % 10}-1`, summary: '', sizeBytes: (i + 2) * 740_000, installed: true })),
    automatic: 'security',
    users: [
      { name: 'root', uid: 0, group: 'root', groups: [], about: 'root', home: '/root', shell: '/bin/bash', system: false, admin: true, password: 'locked', keys: 1 },
      { name: 'ada', uid: 1000, group: 'ada', groups: ['sudo'], about: 'Ada', home: '/home/ada', shell: '/bin/bash', system: false, admin: true, password: 'set', last: 'Mon 09:12', keys: 1 },
      { name: 'www-data', uid: 33, group: 'www-data', groups: [], about: 'www-data', home: '/var/www', shell: '/usr/sbin/nologin', system: true, admin: false, password: 'locked', keys: 0 },
    ],
    keys: { root: ['ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoKeyOfTheHost virtomir@hv-01'], ada: ['ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDemoKeyOfAda ada@laptop'] },
    files: {
      '/etc/hosts': { text: '127.0.0.1 localhost\n127.0.1.1 ' + o.name + '\n', versions: [] }, '/etc/hostname': { text: o.name + '\n', versions: [] }, '/etc/nginx/nginx.conf': { text: 'user www-data;\nworker_processes auto;\n', versions: ['20261201T091500'] },
      '/etc/nginx/sites-available/shop': { text: NGINX, versions: [] }, '/etc/ssh/sshd_config': { text: 'Include /etc/ssh/sshd_config.d/*.conf\nUsePAM yes\n', versions: [] }, '/etc/fstab': { text: 'UUID=8f3e-demo / ext4 errors=remount-ro 0 1\n', versions: [] },
      '/opt/stacks/wiki/compose.yaml': { text: 'services:\n  wiki:\n    image: ghcr.io/requarks/wiki:2\n    ports: ["3000:3000"]\n', versions: [] }, '/var/log/syslog': { text: 'demo\n', versions: [] }, '/root/notes.txt': { text: 'Things to do\n', versions: [] },
    },
    software: new Set(['sshd', 'chrony', ...(role === 'web' ? ['nginx', 'php', 'certbot', 'fail2ban'] : role === 'db' ? ['postgresql'] : role === 'mail' ? ['postfix', 'dovecot'] : role === 'host' ? ['docker', 'podman', 'samba'] : [])]),
    shares: role === 'host' ? [{ kind: 'samba', name: 'iso', path: '/srv/iso', clients: [], users: ['ada'], guests: false, readOnly: true, comment: 'Installation media', root: false }] : [],
    sites: role === 'web' ? [{ name: 'shop', domains: ['shop.example.com'], kind: 'files', target: '/var/www/shop', port: 80, certificate: '/etc/letsencrypt/live/shop.example.com/fullchain.pem', path: '/etc/nginx/sites-available/shop', enabled: true, ours: true }] : [],
    rules: [{ id: 'allow 22/tcp', allow: true, port: '22', proto: 'tcp' }, ...(role === 'web' ? [{ id: 'allow 80/tcp', allow: true, port: '80', proto: 'tcp' }, { id: 'allow 443/tcp', allow: true, port: '443', proto: 'tcp' }] : [])],
    firewall: true,
    trial: null,
    projects: role === 'web' || role === 'host' ? [{ name: 'wiki', engine: 'docker', file: '/opt/stacks/wiki/compose.yaml', status: 'running(1)', ours: true }] : [],
    cron: '# m h  dom mon dow  command\n30 3 * * *  /usr/local/bin/backup.sh\n',
    banned: ['203.0.113.44'],
    ssh: { port: 22, rootLogin: 'prohibit-password', passwords: true, keys: true, maxTries: 6, allowUsers: [], allowGroups: [], forwarding: true, x11: false, idleSeconds: 120, graceSeconds: 120, keyUsers: ['root', 'ada'] },
    watched: o.kind === 'host' || role === 'web' || role === 'mail',
  }
  states.set(o.id, s)
  return s
}

function system(o: DemoOS, s: State): System {
  const mem = o.memoryMiB * MiB
  const wave = 0.3 + 0.2 * Math.sin(Date.now() / 60000 + o.name.length)
  const windows = o.os === 'windows'
  const names: Record<string, string> = { debian: 'Debian GNU/Linux 13 (trixie)', ubuntu: 'Ubuntu 26.04 LTS', rocky: 'Rocky Linux 10.1', fedora: 'Fedora Linux 44', windows: 'Microsoft Windows 11 Pro' }
  return {
    hostname: o.name, os: names[o.os] ?? names.debian, osId: windows ? 'windows' : (names[o.os] ? o.os : 'debian'), kernel: windows ? '10.0.26200' : '6.12.57+deb13-amd64', arch: 'x86_64', virtual: o.kind === 'machine' ? 'kvm' : undefined, boot: iso(12 * DAY), now: iso(), timezone: 'Europe/Istanbul', ntp: true, synced: true,
    locale: windows ? '' : 'en_US.UTF-8', cpus: o.cpus, cpuModel: 'AMD EPYC 9354', load: [wave * o.cpus * 0.6, wave * o.cpus * 0.5, wave * o.cpus * 0.45], memoryBytes: mem, memoryUsedBytes: mem * (0.35 + wave / 3), swapBytes: 2 * GiB, swapUsedBytes: 0.1 * GiB,
    disks: [{ device: '/dev/vda1', type: windows ? 'NTFS' : 'ext4', path: windows ? 'C:' : '/', totalBytes: o.diskGiB * GiB, usedBytes: o.diskGiB * GiB * (/db/.test(o.name) ? 0.88 : 0.42) }], addresses: [`${o.address}/24`], failedUnits: s.units.filter((u) => u.active === 'failed').map((u) => u.name),
    rebootRequired: false, sessions: ['ada pts/0 09:12'], systemd: !windows, packageManager: windows ? 'windows-update' : 'apt',
  }
}

export interface ServerAnswer { status: number; json?: unknown; text?: string; job?: { title: string; ms: number; run: () => void } }
const ok = (json: unknown): ServerAnswer => ({ status: 200, json })
const done: ServerAnswer = { status: 204 }
const wrong = (error: string, status = 422): ServerAnswer => ({ status, json: { error } })
const work = (title: string, run: () => void, ms = 3500): ServerAnswer => ({ status: 202, job: { title, ms, run } })

const SOFTWARE: [string, string, string, string[], string[]][] = [
  ['nginx', 'Nginx', 'web', ['nginx.service'], ['/etc/nginx/nginx.conf']], ['apache', 'Apache', 'web', ['apache2.service'], ['/etc/apache2/apache2.conf']], ['caddy', 'Caddy', 'web', ['caddy.service'], ['/etc/caddy/Caddyfile']], ['haproxy', 'HAProxy', 'web', ['haproxy.service'], ['/etc/haproxy/haproxy.cfg']], ['php', 'PHP', 'web', ['php8.4-fpm.service'], ['/etc/php']],
  ['mariadb', 'MariaDB / MySQL', 'database', ['mariadb.service'], ['/etc/mysql/my.cnf']], ['postgresql', 'PostgreSQL', 'database', ['postgresql.service'], ['/etc/postgresql']], ['redis', 'Redis / Valkey', 'database', ['redis-server.service'], ['/etc/redis/redis.conf']],
  ['samba', 'Samba', 'sharing', ['smbd.service'], ['/etc/samba/smb.conf']], ['nfs', 'NFS', 'sharing', ['nfs-server.service'], ['/etc/exports']], ['bind', 'BIND', 'network', ['named.service'], ['/etc/bind/named.conf']], ['wireguard', 'WireGuard', 'network', [], ['/etc/wireguard']],
  ['postfix', 'Postfix', 'mail', ['postfix.service'], ['/etc/postfix/main.cf']], ['dovecot', 'Dovecot', 'mail', ['dovecot.service'], ['/etc/dovecot/dovecot.conf']], ['openldap', 'OpenLDAP', 'directory', ['slapd.service'], ['/etc/ldap']], ['sshd', 'OpenSSH', 'system', ['ssh.service'], ['/etc/ssh/sshd_config']],
  ['fail2ban', 'Fail2ban', 'security', ['fail2ban.service'], ['/etc/fail2ban']], ['certbot', 'Certbot', 'security', ['certbot.timer'], ['/etc/letsencrypt']], ['chrony', 'chrony', 'system', ['chrony.service'], ['/etc/chrony/chrony.conf']], ['docker', 'Docker', 'system', ['docker.service'], ['/etc/docker/daemon.json']], ['podman', 'Podman', 'system', [], ['/etc/containers']],
]
const FINDINGS = [['ssh-password', 'warn'], ['certificate', 'warn'], ['security-updates', 'bad', '2'], ['ssh-root', 'ok'], ['ssh-empty', 'ok'], ['empty-password', 'ok'], ['second-root', 'ok'], ['firewall', 'ok'], ['open-service', 'ok'], ['clock', 'ok'], ['guessing', 'note', '148'], ['mac', 'ok', 'AppArmor'], ['automatic-updates', 'ok']]
const processes = (o: DemoOS, s: State): Process[] => [
  { pid: 1, parent: 0, user: 'root', state: 'S', nice: 0, threads: 1, cpuPercent: 0.1, memoryBytes: 14 * MiB, seconds: 12 * 86400, command: '/sbin/init' },
  ...s.units.filter((u) => u.type === 'service' && u.active === 'active').map((u, i) => ({ pid: 600 + i * 37, parent: 1, user: u.name.startsWith('postgres') ? 'postgres' : 'root', state: 'S', nice: 0, threads: 2 + (i % 5), cpuPercent: Math.max(0, 6 * Math.sin(Date.now() / 9000 + i) + 4), memoryBytes: (18 + ((i * 53) % 300)) * MiB, seconds: 11 * 86400 + i * 60, command: `/usr/sbin/${u.name.replace('.service', '')}` })),
  { pid: 4242, parent: 1, user: 'ada', state: 'S', nice: 5, threads: 1, cpuPercent: 0.4, memoryBytes: 9 * MiB, seconds: 5400, command: `rsync -a /srv backup@${o.address.replace(/\d+$/, '9')}:/backup` },
]

export function serversDemo(all: DemoOS[], method: string, parts: string[], q: URLSearchParams, body: any): ServerAnswer | null {
  const list = [...all, ...added.map((a): DemoOS => ({ id: a.id, name: a.name, kind: 'server', os: 'debian', cpus: 4, memoryMiB: 8192, diskGiB: 160, address: a.address, running: true }))]
  if (!parts.length) {
    if (method === 'GET')
      return ok({ off: false, servers: list.map((o): ServerRow => {
        const s = state(o)
        const ssh = o.kind === 'server' ? added.find((a) => a.id === o.id) : bySSH.get(o.id)
        const y = system(o, s)
        return { id: o.id, name: o.name, kind: o.kind, state: o.kind === 'machine' ? (o.running ? 'running' : 'shutoff') : undefined, way: o.kind === 'host' ? 'local' : ssh ? 'ssh' : 'agent', address: ssh?.address, user: ssh?.user, entry: ssh ? o.id : undefined, watched: s.watched,
          seen: s.watched && o.running ? { at: iso(90000), system: y, securityUpdates: s.updates.filter((u) => u.security).length, updates: s.updates.length, certificates: {} } : undefined }
      }) })
    if (method === 'POST') {
      if (!body?.address) return wrong('Give an address like 192.168.1.20 or server.example.com:2222, and a user name.')
      if (!body.fingerprint) return { status: 409, json: { error: 'Confirm the identity of this server.', code: 'fingerprint', fingerprint: 'SHA256:jS0Zf3o5kTb7m1demo9QxVq2LwR8nYc4uE6aHhP0dGs' } }
      if (body.vm) bySSH.set('vm-' + body.vm, { address: body.address, user: body.user || 'root' })
      else added.push({ id: 'ssh-' + Math.random().toString(16).slice(2, 10), name: body.name || body.address, address: body.address, user: body.user || 'root' })
      return { status: 201, json: { id: body.vm ? 'vm-' + body.vm : added.at(-1)!.id } }
    }
    return null
  }
  const id = parts[0]
  if (method === 'DELETE' && parts.length === 1) {
    const i = added.findIndex((a) => a.id === id)
    if (i >= 0) added.splice(i, 1)
    bySSH.delete(id)
    return done
  }
  const o = list.find((x) => x.id === id)
  if (!o) return wrong('There is no such server.', 404)
  if (!o.running) return wrong('The machine is not running.', 409)
  const s = state(o)
  if (s.trial && s.trial.until < Date.now()) {
    s.trial.undo()
    s.trial = null
  }
  const trial = (what: string, undo: () => void): ServerAnswer => ((s.trial = { what, until: Date.now() + 90000, undo }), done)
  const rest = parts.slice(1)
  const at = `${method} ${rest[0]}${rest.length > 1 ? '/*' : ''}`
  const unit = rest[0] === 'units' ? s.units.find((u) => u.name === rest[1]) : undefined
  switch (at) {
    case 'GET system': return ok(system(o, s))
    case 'GET zones': return ok({ zones: ['Europe/Istanbul', 'Europe/London', 'UTC'], locales: ['C.UTF-8', 'en_US.UTF-8', 'tr_TR.UTF-8'] })
    case 'GET sysctl': return ok({ settings: [{ key: 'net.ipv4.ip_forward', value: '0', kept: false }, { key: 'vm.swappiness', value: '60', kept: false }].filter((x) => x.key.includes(q.get('q') ?? '')) })
    case 'GET modules': return ok({ modules: [{ name: 'virtio_net', sizeBytes: 90112, usedBy: [], kept: false }, { name: 'br_netfilter', sizeBytes: 36864, usedBy: [], kept: true }] })
    case 'PUT watch': s.watched = !!body?.on; return done
    case 'GET units': return ok({ units: s.units.filter((u) => u.type === (q.get('type') || 'service')) })
    case 'GET units/*':
      if (!unit) return wrong(`The server has no ${rest[1]}.`, 404)
      return ok({ ...unit, path: `/usr/lib/systemd/system/${unit.name}`, text: unit.text ?? `[Unit]\nDescription=${unit.description}\n\n[Service]\nExecStart=/usr/sbin/${unit.name.split('.')[0]}\n\n[Install]\nWantedBy=multi-user.target\n`, dropIns: [], since: iso(3 * DAY), pid: unit.active === 'active' ? 812 : 0, memoryBytes: 48 * MiB, cpuSeconds: 93, tasks: 4, restarts: 0, user: 'root', command: `/usr/sbin/${unit.name.split('.')[0]}`, requires: ['sysinit.target'], after: ['network.target'], neededBy: ['multi-user.target'], triggers: [], documents: [], own: !!unit.own, override: '' })
    case 'PUT units/*':
      if (body?.override) return done
      if (unit) unit.text = body?.text
      else s.units.push({ name: rest[1], type: rest[1].split('.').at(-1)!, description: /Description=(.*)/.exec(body?.text ?? '')?.[1] ?? rest[1], active: 'inactive', sub: 'dead', startup: 'disabled', own: true, text: body?.text })
      return done
    case 'DELETE units/*': s.units = s.units.filter((u) => u !== unit); return done
    case 'POST units/*':
      if (!unit) return wrong(`The server has no ${rest[1]}.`, 404)
      if (rest[3] === 'enable' || rest[3] === 'disable') unit.startup = rest[3] + 'd'
      else if (rest[3] === 'stop') [unit.active, unit.sub] = ['inactive', 'dead']
      else if (rest[3] !== 'mask' && rest[3] !== 'unmask') [unit.active, unit.sub] = ['active', unit.type === 'timer' ? 'waiting' : 'running']
      return done
    case 'GET processes': return ok({ processes: processes(o, s) })
    case 'GET journal': {
      if (q.get('after')) return ok({ entries: Math.random() < 0.4 ? [{ time: iso(), priority: 6, source: 'cron', unit: 'cron.service', message: '(root) CMD (run-parts /etc/cron.hourly)' }] : [], cursor: 'c' })
      const u = q.get('unit')
      const src = u ? [u.replace(/\.\w+$/, '')] : ['systemd', 'sshd', 'cron', 'kernel']
      const e = Array.from({ length: 60 }, (_, i) => ({ time: iso((60 - i) * 65000), priority: i % 23 === 7 ? 3 : i % 11 === 4 ? 4 : 6, source: src[i % src.length], message: i % 23 === 7 ? 'connection to 192.0.2.80 refused' : i % 11 === 4 ? 'retrying in 5 s' : ['Started session.', 'Accepted publickey for ada', 'job finished', 'state changed'][i % 4] }))
      const max = Number(q.get('priority') ?? 7)
      return ok({ entries: e.filter((x) => x.priority <= max && x.message.includes(q.get('text') ?? '')), cursor: 'c' })
    }
    case 'GET journal/*': return ok({ text: 'Archived and active journals take up 184.0M in the file system.' })
    case 'POST journal/*': return done
    case 'GET logfiles': return ok({ files: [{ path: '/var/log/syslog', sizeBytes: 812000, changed: iso(4000) }, { path: '/var/log/auth.log', sizeBytes: 91000, changed: iso(60000) }] })
    case 'GET logfiles/*': return ok({ text: Array.from({ length: 30 }, (_, i) => `${iso((30 - i) * 40000)} ${o.name} cron[${900 + i}]: (root) CMD (true)`).join('\n') })
    case 'GET packages': return ok({ packages: s.installed })
    case 'GET packages/*':
      if (rest[1] === 'updates') return ok({ manager: 'apt', checked: iso(3 * 3600e3), packages: s.updates, rebootRequired: false, automatic: s.automatic })
      return ok({ packages: ['htop', 'btop', 'iotop', 'nginx', 'tmux', 'git'].filter((n) => n.includes(q.get('q') ?? '')).map((name) => ({ name, version: '1.0-1', summary: 'A package of the distribution', installed: s.installed.some((p) => p.name === name) })) })
    case 'PUT packages/*': s.automatic = body?.mode; return done
    case 'POST packages/*': {
      const a = rest[1]
      const names: string[] = body?.names ?? []
      return work(`Packages on ${o.name}: ${a}`, () => {
        if (a === 'upgrade') s.updates = names.length ? s.updates.filter((p) => !names.includes(p.name)) : []
        if (a === 'security') s.updates = s.updates.filter((p) => !p.security)
        if (a === 'install') s.installed.push(...names.map((name) => ({ name, version: '1.0-1', summary: '', installed: true })))
        if (a === 'remove') s.installed = s.installed.filter((p) => !names.includes(p.name))
      })
    }
    case 'GET repositories': return ok({ repositories: [{ id: 'trixie main', name: 'https://deb.debian.org/debian', file: '/etc/apt/sources.list.d/debian.sources', enabled: true }] })
    case 'GET users': return ok({ users: s.users, groups: [{ name: 'sudo', gid: 27, members: s.users.filter((u) => u.groups.includes('sudo')).map((u) => u.name), system: true }, { name: 'ada', gid: 1000, members: [], system: false }], shells: ['/bin/sh', '/bin/bash', '/usr/sbin/nologin'] })
    case 'POST users':
      if (s.users.some((u) => u.name === body?.name)) return wrong(`There is a user ${body.name} already.`, 409)
      s.users.push({ name: body.name, uid: 1000 + s.users.length, group: body.name, groups: body.groups ?? [], about: body.about ?? '', home: `/home/${body.name}`, shell: body.shell ?? '/bin/bash', system: false, admin: !!body.admin, password: body.password ? 'set' : 'locked', keys: 0 })
      return done
    case 'PUT users/*': Object.assign(s.users.find((u) => u.name === rest[1]) ?? {}, { ...(body.about !== undefined && { about: body.about }), ...(body.shell && { shell: body.shell }), ...(body.admin !== undefined && { admin: body.admin }), ...(body.groups && { groups: body.groups }), ...(body.locked !== undefined && { password: body.locked ? 'locked' : 'set' }) }); return done
    case 'DELETE users/*': s.users = s.users.filter((u) => u.name !== rest[1]); return done
    case 'GET users/*': return ok({ keys: s.keys[rest[1]] ?? [] })
    case 'POST users/*': {
      const k = (s.keys[rest[1]] ??= [])
      if (rest[3] === 'delete') s.keys[rest[1]] = k.filter((x) => x !== body.key)
      else k.push(body.key)
      const u = s.users.find((x) => x.name === rest[1])
      if (u) u.keys = s.keys[rest[1]].length
      return done
    }
    case 'GET cron': return ok({ installed: true, tables: [{ owner: 'root', text: s.cron, jobs: s.cron.split('\n').filter((l) => l && !l.startsWith('#')).length }, { path: '/etc/cron.d/e2scrub_all', text: '30 3 * * 0 root test -e /run/systemd/system || /sbin/e2scrub_all_cron\n', jobs: 1 }] })
    case 'PUT cron/*': s.cron = body.text; return done
    case 'GET folder': {
      const dir = (q.get('path') || '/').replace(/\/$/, '')
      const seen = new Map<string, unknown>()
      for (const [p, f] of Object.entries(s.files)) {
        if (!p.startsWith(dir + '/')) continue
        const [name, more] = p.slice(dir.length + 1).split(/\/(.*)/)
        seen.set(name, { name, path: `${dir}/${name}`, type: more ? 'folder' : 'file', sizeBytes: more ? 4096 : f.text.length, mode: more ? '0755' : '0644', owner: 'root', group: 'root', changed: iso(5 * DAY), folder: !!more })
      }
      return seen.size ? ok({ files: [...seen.values()] }) : wrong(`${dir} is not a folder.`, s.files[dir] ? 422 : 404)
    }
    case 'GET text': {
      const p = q.get('path') ?? ''
      const f = s.files[p]
      return ok({ path: p, content: f?.text ?? '', hash: String(f?.text.length ?? 0), exists: !!f, mode: '0644', owner: 'root:root', check: p.startsWith('/etc/nginx') ? 'nginx -t' : p.startsWith('/etc/ssh') ? 'sshd -t' : '', units: p.startsWith('/etc/nginx') ? ['nginx.service'] : [], versions: f?.versions ?? [] })
    }
    case 'GET text/*': return ok({ text: 'user www-data;\nworker_processes 2;\n' })
    case 'PUT text': {
      const f = (s.files[body.path] ??= { text: '', versions: [] })
      if (f.text) f.versions = [new Date().toISOString().slice(0, 19).replace(/[-:]/g, ''), ...f.versions]
      f.text = body.content
      return done
    }
    case 'POST files': {
      if (body?.action === 'delete') for (const p of Object.keys(s.files)) if (body.paths.some((x: string) => p === x || p.startsWith(x + '/'))) delete s.files[p]
      if (body?.action === 'folder') s.files[body.paths[0] + '/.keep'] = { text: '', versions: [] }
      return body?.action === 'delete' || body?.action === 'folder' ? done : wrong('The demo does not move files; this needs a real host.')
    }
    case 'POST files/*': return ok({ path: q.get('path') })
    case 'GET files/*': return { status: 200, text: s.files[q.get('path') ?? '']?.text ?? '' }
    case 'GET software': return ok({ software: SOFTWARE.map(([sid, name, kind, units, configs]) => ({ id: sid, name, kind, about: '', installed: s.software.has(sid), units: s.software.has(sid) ? units.map((n) => s.units.find((u) => u.name === n) ?? { name: n, type: 'service', description: name, active: 'active', sub: 'running', startup: 'enabled' }) : [], configs: s.software.has(sid) ? configs : [], logs: [], offered: true })) })
    case 'POST software/*': return work(`${rest[2] === 'remove' ? 'Remove' : 'Install'} ${rest[1]} on ${o.name}`, () => void (rest[2] === 'remove' ? s.software.delete(rest[1]) : s.software.add(rest[1])))
    case 'GET sites': return s.software.has('nginx') ? ok({ sites: s.sites }) : wrong('Nginx is not installed on this server.', 404)
    case 'PUT sites': s.sites = [...s.sites.filter((x) => x.name !== body.name), { ...body, path: `/etc/nginx/sites-available/${body.name}`, enabled: true, ours: true }]; return done
    case 'POST sites/*': s.sites = rest[3] === 'delete' ? s.sites.filter((x) => x.name !== rest[1]) : s.sites.map((x) => (x.name === rest[1] ? { ...x, enabled: rest[3] === 'enable' } : x)); return done
    case 'GET storage': {
      const size = o.diskGiB * GiB
      return ok({ blocks: [{ path: '/dev/vda', kind: 'disk', sizeBytes: size, table: 'gpt', model: 'VirtIO', rotates: false, readOnly: false, mounts: [], children: [{ path: '/dev/vda1', kind: 'part', sizeBytes: size - GiB, fs: 'ext4', rotates: false, readOnly: false, mounts: ['/'], children: [] }] }, { path: '/dev/vdb', kind: 'disk', sizeBytes: 100 * GiB, model: 'VirtIO', rotates: false, readOnly: false, mounts: [], children: [] }],
        mounts: [{ source: '/dev/vda1', path: '/', type: 'ext4', options: 'rw', mounted: true, boot: true, totalBytes: size, usedBytes: size * 0.42 }], swap: [{ source: '/swapfile', path: '', type: 'swap', options: '', mounted: true, boot: true, totalBytes: 2 * GiB, usedBytes: 0.1 * GiB }], groups: [], arrays: [], smart: [], iscsi: [], tools: ['lsblk', 'lvm', 'mdadm'] })
    }
    case 'GET quotas': return ok({ quotas: [] })
    case 'GET network': return ok({ manager: 'networkd', installed: true, nics: [{ name: 'lo', state: 'up', mtu: 65536, addresses: ['127.0.0.1/8'], dynamic: false }, { name: 'ens2', state: 'up', mac: '52:54:00:2a:11:07', mtu: 1500, addresses: [`${o.address}/24`], dynamic: false, gateway: o.address.replace(/\d+$/, '1') }], routes: [{ to: 'default', via: o.address.replace(/\d+$/, '1'), nic: 'ens2', proto: 'static' }], dns: ['1.1.1.1', '9.9.9.9'], search: ['example.com'], listening: [{ proto: 'tcp', address: '0.0.0.0', port: 22, process: 'sshd', pid: 812, open: true }, ...(roleOf(o) === 'web' ? [{ proto: 'tcp', address: '0.0.0.0', port: 443, process: 'nginx', pid: 901, open: true }] : []), { proto: 'tcp', address: '127.0.0.1', port: 25, process: 'master', pid: 990, open: false }] })
    case 'PUT network': return trial(`Network of ${body.name}`, () => {})
    case 'GET trial': return ok(s.trial ? { pending: true, what: s.trial.what, seconds: Math.round((s.trial.until - Date.now()) / 1000) } : { pending: false })
    case 'POST trial':
      if (!s.trial) return wrong('There is no change to decide on: it was undone, or kept already.', 404)
      if (!body?.keep) s.trial.undo()
      s.trial = null
      return done
    case 'GET firewall': return ok({ tool: 'ufw', active: s.firewall, default: 'deny', rules: s.rules, raw: '', ssh: 22 })
    case 'POST firewall': {
      if (s.trial) return wrong('Another change waits to be kept or undone first.', 409)
      const was = [s.rules, s.firewall] as const
      if (body.action === 'add') s.rules = [...s.rules, { ...body.rule, id: `${body.rule.allow ? 'allow' : 'deny'} ${body.rule.port}/${body.rule.proto} ${body.rule.source ?? ''}` }]
      if (body.action === 'delete') s.rules = s.rules.filter((r) => r.id !== body.rule.id)
      if (body.action === 'on' || body.action === 'off') s.firewall = body.action === 'on'
      return trial('Firewall', () => void ([s.rules, s.firewall] = was))
    }
    case 'GET ssh': return ok(s.ssh)
    case 'PUT ssh': {
      const was = s.ssh
      s.ssh = { ...body, keyUsers: was.keyUsers }
      return trial('SSH settings', () => void (s.ssh = was))
    }
    case 'GET jails': return ok({ jails: s.software.has('fail2ban') ? [{ name: 'sshd', failed: 3, total: 148, banned: s.banned }] : [] })
    case 'POST jails': s.banned = body.ban ? [...s.banned, body.address] : s.banned.filter((a) => a !== body.address); return done
    case 'GET certificates': return ok({ certificates: roleOf(o) === 'web' ? [{ path: '/etc/letsencrypt/live/shop.example.com/fullchain.pem', key: '/etc/letsencrypt/live/shop.example.com/privkey.pem', subject: 'shop.example.com', names: ['shop.example.com'], issuer: "Let's Encrypt", expires: iso(-12 * DAY), days: 12, certbot: 'shop.example.com', selfSigned: false, usedBy: ['nginx'] }] : [] })
    case 'GET mac': return ok({ kind: 'apparmor', mode: 'enforcing', atBoot: 'enforcing', booleans: [], profiles: [{ name: '/usr/sbin/cupsd', value: 'enforce' }, { name: '/usr/bin/man', value: 'enforce' }], denials: [] })
    case 'GET scan': return ok({ findings: FINDINGS.map(([fid, level, detail]) => ({ id: fid, level, detail })) })
    case 'GET databases/*':
      if (rest[3] === 'dump') return { status: 200, text: '-- A dump of the demo\n' }
      if (!s.software.has(({ mysql: 'mariadb', postgresql: 'postgresql', redis: 'redis' } as Record<string, string>)[rest[1]] ?? '')) return wrong('It is not installed on this server.', 404)
      return ok({ engine: rest[1], version: '17.7', sessions: 14, databases: [{ name: 'shop', sizeBytes: 4.2 * GiB, tables: 48 }, { name: 'postgres', sizeBytes: 8 * MiB, tables: 0, system: true }], users: [{ name: 'shop', rights: ['shop'] }, { name: 'postgres', rights: ['superuser'], system: true }] })
    case 'POST databases/*': return rest[2] === 'query' ? ok({ columns: ['id', 'name', 'price'], rows: [['1', 'Coffee', '4.50'], ['2', 'Tea', '3.20']], more: false, text: '' }) : wrong('The demo has no database server; this needs a real host.')
    case 'GET shares': return ok({ shares: s.shares, sambaUsers: ['ada'], samba: s.software.has('samba'), nfs: s.software.has('nfs'), clients: [] })
    case 'PUT shares': s.shares = [...s.shares.filter((x) => (x.name || x.path) !== (body.name || body.path)), body]; return done
    case 'DELETE shares/*': s.shares = s.shares.filter((x) => (x.kind === 'nfs' ? x.path : x.name) !== q.get('key')); return done
    case 'GET tunnels': return s.software.has('wireguard') ? ok({ tunnels: [{ name: 'wg0', address: '10.8.0.1/24', port: 51820, publicKey: 'demo', active: true, peers: [{ name: 'phone', publicKey: 'demoPhoneKey', allowed: ['10.8.0.2/32'], seen: iso(120000), receivedBytes: 42 * MiB, sentBytes: 310 * MiB }] }] }) : wrong('WireGuard is not installed on this server.', 404)
    case 'GET dns': return s.software.has('bind') ? ok({ zones: [{ name: 'example.com', type: 'master', file: '/etc/bind/zones/example.com' }] }) : wrong('BIND is not installed on this server.', 404)
    case 'GET mail': return s.software.has('postfix') ? ok({ settings: { myhostname: o.name, mydestination: 'example.com, localhost', relayhost: '', mynetworks: '127.0.0.0/8', message_size_limit: '20480000' }, queue: [{ id: '4bXyZ1', from: 'shop@example.com', to: ['someone@example.net'], sizeBytes: 4200, reason: 'connect to mx.example.net[198.51.100.9]:25: Connection timed out', queue: 'deferred', at: Date.now() / 1000 - 3600 }], aliases: 'root: ada\n' }) : wrong('Postfix is not installed on this server.', 404)
    case 'GET domain': return wrong('Samba AD is not installed on this server.', 404)
    case 'GET projects': return ok({ installed: true, projects: s.projects })
    case 'GET projects/*': return ok({ images: ['ghcr.io/requarks/wiki:2'] })
    case 'POST projects':
      s.projects.push({ name: body.name, engine: 'docker', file: `/opt/stacks/${body.name}/compose.yaml`, status: '', ours: true })
      s.files[`/opt/stacks/${body.name}/compose.yaml`] = { text: body.text, versions: [] }
      return done
    case 'POST projects/*': return work(`${body.name}: ${body.action}`, () => {
      if (body.action === 'delete') s.projects = s.projects.filter((p) => p.name !== body.name)
      else for (const p of s.projects) if (p.name === body.name) p.status = body.action === 'stop' || body.action === 'down' ? 'exited(1)' : 'running(1)'
    })
    case 'POST run': return ok({ output: body?.command === 'uptime' ? ' 09:14:02 up 12 days,  3:02,  1 user,  load average: 0.42, 0.38, 0.35\n' : `demo: ${body?.command}\n`, code: 0 })
  }
  return method === 'GET' ? null : wrong('The demo does not do this; it needs a real host.')
}
