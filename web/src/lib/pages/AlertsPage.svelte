<script lang="ts">
  import { physnet } from '../physnet'
  import { allFailed } from '../reply'
  import { t } from '../i18n.svelte'
  import BellRing from '@lucide/svelte/icons/bell-ring'
  import Check from '@lucide/svelte/icons/check'
  import CircleCheck from '@lucide/svelte/icons/circle-check'
  import Plus from '@lucide/svelte/icons/plus'
  import Send from '@lucide/svelte/icons/send'
  import Trash from '@lucide/svelte/icons/trash'
  import Save from '@lucide/svelte/icons/save'
  import Pencil from '@lucide/svelte/icons/pencil'
  import { api, errorText, type Alert, type AlertChannel, type AlertConfig, type AlertKind, type AlertRule } from '../api'
  import { alerts, type HostAlert } from '../alerts.svelte'
  import { cluster } from '../cluster.svelte'
  import { live } from '../live.svelte'
  import { cephOn } from '../ceph'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import Dialog from '../components/Dialog.svelte'
  import IncidentsList from '../components/IncidentsList.svelte'

  let { tab = '' }: { tab?: string } = $props()
  let view = $derived(tab === 'rules' || tab === 'notifications' ? tab : 'alerts')
  const go = (t: string) => router.navigate(`/alerts${t ? '#' + t : ''}`, { replace: true })

  // ---- Alerts ---------------------------------------------------------------------------
  $effect(() => {
    void alerts.refresh()
  })
  let resolved = $derived(alerts.list.filter((a) => a.resolved))

  async function ack(a: HostAlert) {
    try {
      await api.ackAlert(a.id, a.hostId)
      await alerts.refresh()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Could not acknowledge'), detail: errorText(e) })
    }
  }
  const since = (s: string) => {
    const m = Math.round((Date.now() - Date.parse(s)) / 60000)
    return m < 1 ? t('just now') : m < 60 ? t('{m} min', { m }) : m < 1440 ? t('{h} h', { h: Math.round(m / 60) }) : t('{d} d', { d: Math.round(m / 1440) })
  }
  const lasted = (a: Alert) => {
    const m = Math.round((Date.parse(a.resolved!) - Date.parse(a.started)) / 60000)
    return m < 1 ? t('<1 min') : m < 60 ? t('{m} min', { m }) : t('{h} h', { h: Math.round(m / 60) })
  }
  const when = (s: string) => new Date(s).toLocaleString(undefined, { dateStyle: 'short', timeStyle: 'short' })
  // In a cluster an alert belongs to a member: links open that member's page.
  const memberOf = (a: HostAlert) => cluster.members.find((m) => m.id === a.hostId)
  const hostOf = (a: HostAlert) => {
    const m = memberOf(a)
    return !m || m.self ? null : m.id
  }
  const hrefOn = (a: HostAlert, path: string) => (a.hostId ? router.hostHref(hostOf(a), path) : router.scoped(path))
  function goOn(e: MouseEvent, a: HostAlert, path: string) {
    if (!a.hostId) return router.link(e)
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    e.preventDefault()
    router.go(hostOf(a), path)
  }

  const isVM = (a: Alert) => !!a.subjectId && /^[0-9a-f-]{36}$/.test(a.subjectId)

  // ---- Config -----------------------------------------------------------------------------
  let cfg = $state<AlertConfig | null>(null)
  let saved = $state('')
  let cfgErr = $state('')
  let saving = $state(false)
  async function loadCfg() {
    if (!session.can('admin')) return
    try {
      const c = await api.alertConfig()
      cfg = c
      saved = JSON.stringify(c)
      cfgErr = ''
    } catch (e) {
      cfgErr = errorText(e)
    }
  }
  $effect(() => {
    if (view !== 'alerts' && !cfg) void loadCfg()
  })
  let dirty = $derived(!!cfg && JSON.stringify(cfg) !== saved)
  /** Save the rules and channels on every cluster host, not just the one shown. */
  let everywhere = $state(true)

  async function saveCfg() {
    if (!cfg) return
    saving = true
    cfgErr = ''
    try {
      const snap = $state.snapshot(cfg)
      if (cluster.clustered && everywhere) {
        const res = await cluster.everywhere((h) => api.saveAlertConfig(snap, h))
        const failed = res.filter((r) => r.error)
        if (allFailed(res)) throw new Error(failed.map((r) => `${r.host}: ${r.error}`).join(' · '))
        saved = JSON.stringify(snap)
        toasts.push({
          kind: failed.length ? 'warn' : 'info',
          title: failed.length ? t('Saved on {v} of {length} hosts', { v: res.length - failed.length, length: res.length }) : t('Alert settings saved on every host'),
          detail: failed.map((r) => `${r.host}: ${r.error}`).join(' · ') || undefined,
        })
      } else {
        const c = await api.saveAlertConfig(snap)
        cfg = c
        saved = JSON.stringify(c)
        toasts.push({ kind: 'info', title: t('Alert settings saved') })
      }
    } catch (e) {
      cfgErr = errorText(e)
    } finally {
      saving = false
    }
  }

  const KINDS: Record<AlertKind, { label: string; unit?: string; above?: boolean; target?: 'vm' | 'pool' }> = {
    'host.cpu': { label: t('Host CPU above'), unit: '%', above: true },
    'host.mem': { label: t('Host memory above'), unit: '%', above: true },
    'vm.cpu': { label: t('Machine CPU above'), unit: '%', above: true, target: 'vm' },
    'vm.crashed': { label: t('Machine crashed'), target: 'vm' },
    'vm.down': { label: t('Autostart machine not running'), target: 'vm' },
    'pool.free': { label: t('Pool free space below'), unit: '%', target: 'pool' },
    'libvirt.down': { label: t('libvirt unreachable') },
    'vm.anomaly': { label: t('Machine behaves unusually (CPU, disk or network far from its usual)'), target: 'vm' },
    'ceph.health': { label: t('Ceph cluster not healthy (critical on HEALTH_ERR)') },
    'bgp.session': { label: t('BGP neighbor not connected') },
    'hypervisor.down': { label: t('Added server does not answer') },
    'vm.attack': { label: t('Machine behaves as if it were broken into (when Traffic looks for attacks)'), target: 'vm' },
    'host.trust': { label: t('Another host does not prove that it started what was accepted (Compliance, Boot trust)') },
    'server.down': { label: t('Watched server does not answer') },
    'server.service': { label: t('A service of a watched server failed') },
    'server.disk': { label: t('File system of a watched server fuller than'), unit: '%', above: true },
    'server.cert': { label: t('Certificate of a watched server expires within'), unit: t('days') },
    'server.updates': { label: t('Security updates wait on a watched server') },
    'backup.failed': { label: t('Automatic backup failed (cleared by its next success)') },
  }
  const machines = $derived(live.snapshot?.domains ?? [])
  let pools = $state<string[]>([])
  // The Ceph health rule only means something on a host that manages a Ceph cluster.
  let cephManaged = $state(false)
  let bgpOn = $state(false)
  $effect(() => {
    if (view !== 'rules') return
    void api.pools().then((p) => (pools = p.map((x) => x.name))).catch(() => {})
    void physnet.bgp().then((b) => (bgpOn = b.config.enabled)).catch(() => (bgpOn = false))
    void cephOn().status().then((s) => (cephManaged = s.managed)).catch(() => (cephManaged = false))
  })
  const shown = (kind: string) => (kind !== 'ceph.health' || cephManaged) && (kind !== 'bgp.session' || bgpOn)

  function addRule(kind: AlertKind) {
    cfg?.rules.push({ id: '', kind, enabled: true, threshold: KINDS[kind].unit ? 90 : undefined, forSec: 300, severity: 'warning', target: '' })
  }

  // ---- Channels ---------------------------------------------------------------------------
  let editing = $state<AlertChannel | null>(null)
  let editIndex = $state(-1)
  let testing = $state(false)
  function newChannel(kind: AlertChannel['kind']) {
    editIndex = -1
    editing = kind === 'webhook'
      ? { id: '', name: '', kind, enabled: true, minSeverity: 'warning', url: '', format: 'json', resolved: true }
      : { id: '', name: '', kind, enabled: true, minSeverity: 'warning', to: '', resolved: true, ...(kind === 'snmp' ? { format: 'v2c' as const } : {}) }
    if (kind === 'snmp') void loadEngine()
  }
  /** SNMPv3 receivers have to know who sends. */
  let engineId = $state('')
  const loadEngine = () => api.snmp().then((r) => (engineId = r.engineId)).catch(() => {})
  function editChannel(i: number) {
    editIndex = i
    if (cfg?.channels[i].kind === 'snmp') void loadEngine()
    editing = structuredClone($state.snapshot(cfg!.channels[i]))
  }
  function keepChannel(e: SubmitEvent) {
    e.preventDefault()
    if (!cfg || !editing) return
    if (editIndex >= 0) cfg.channels[editIndex] = editing
    else cfg.channels.push(editing)
    editing = null
    // Saved at once: a channel that only lives in the page until a second Save is easily lost.
    void saveCfg()
  }
  // Unsaved rule changes: ask before the tab is closed or reloaded.
  $effect(() => {
    if (!dirty) return
    const warn = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  })
  async function test(ch: AlertChannel) {
    testing = true
    try {
      await api.testChannel($state.snapshot(ch))
      toasts.push({ kind: 'info', title: t('Test sent to {v}', { v: ch.name || t('the channel') }) })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Test failed'), detail: errorText(e) })
    } finally {
      testing = false
    }
  }
  // Every webhook format; url: the address VirtoMir uses when none is given (shown as the
  // placeholder), secret/target: the labels of the extra fields the service needs.
  type FormatKey = NonNullable<AlertChannel['format']>
  const FORMATS: { key: FormatKey; label: string; group: 'chat' | 'push' | 'oncall' | 'other'; hint: string; url?: string; secret?: string; target?: string }[] = [
    { key: 'slack', label: 'Slack', group: 'chat', hint: t('Incoming webhook URL') },
    { key: 'mattermost', label: 'Mattermost', group: 'chat', hint: t('Incoming webhook URL') },
    { key: 'rocketchat', label: 'Rocket.Chat', group: 'chat', hint: t('Incoming webhook URL') },
    { key: 'discord', label: 'Discord', group: 'chat', hint: t('Channel webhook URL') },
    { key: 'teams', label: 'Microsoft Teams', group: 'chat', hint: t('URL of a Teams workflow that posts webhook requests to a channel') },
    { key: 'googlechat', label: 'Google Chat', group: 'chat', hint: t('Incoming webhook URL of the space') },
    { key: 'telegram', label: 'Telegram', group: 'chat', hint: t('A bot made with @BotFather, and the chat it writes to'), url: 'https://api.telegram.org', secret: t('Bot token'), target: t('Chat ID') },
    { key: 'matrix', label: 'Matrix', group: 'chat', hint: t('Your homeserver, an access token of the bot account and the room'), secret: t('Access token'), target: t('Room ID') },
    { key: 'ntfy', label: 'ntfy', group: 'push', hint: 'https://ntfy.sh/<topic> or your own server — push to your phone' },
    { key: 'gotify', label: 'Gotify', group: 'push', hint: t('Your Gotify server and an application token'), secret: t('Application token') },
    { key: 'pushover', label: 'Pushover', group: 'push', hint: t('An application token and your user key'), url: 'https://api.pushover.net', secret: t('Application token'), target: t('User key') },
    { key: 'pagerduty', label: 'PagerDuty', group: 'oncall', hint: t('Integration key of an Events API v2 integration; resolved alerts resolve the incident'), url: 'https://events.pagerduty.com', secret: t('Integration key') },
    { key: 'opsgenie', label: 'Opsgenie', group: 'oncall', hint: t('API key of an API integration; EU accounts use https://api.eu.opsgenie.com'), url: 'https://api.opsgenie.com', secret: t('API key') },
    { key: 'alertmanager', label: 'Alertmanager', group: 'oncall', hint: t('Address of your Prometheus Alertmanager') },
    { key: 'json', label: t('Generic JSON'), group: 'other', hint: t('Any webhook receiver, n8n, Home Assistant…') },
  ]
  const GROUPS = [
    { key: 'chat', label: t('Chat') },
    { key: 'push', label: t('Phone push') },
    { key: 'oncall', label: t('On-call') },
    { key: 'other', label: t('Other') },
  ] as const
  const fmt = $derived(FORMATS.find((f) => f.key === editing?.format) ?? FORMATS[FORMATS.length - 1])
</script>

<svelte:head><title>{t('Alerts · VirtoMir')}</title></svelte:head>

<header class="page-head">
  <div>
    <h1>{t('Alerts')}</h1>
    <p class="lead">
      {#if cluster.clustered}
        {t('Every host watches itself and its machines; this list shows all hosts.')}{#if view !== 'alerts'} {t('Rules and notifications below are those of')} <b>{cluster.current?.name}</b> {t('— switch host in the sidebar to change another one\'s.')}{/if}
      {:else}
        {t('VirtoMir watches the host and its machines and tells you when something needs attention.')}
      {/if}
    </p>
  </div>
</header>

<div class="tabs" role="tablist">
  <button role="tab" aria-selected={view === 'alerts'} class:on={view === 'alerts'} onclick={() => go('')}>
    {t('Alerts')} {#if alerts.active.length}<span class="count">{alerts.active.length}</span>{/if}
  </button>
  {#if session.can('admin')}
    <button role="tab" aria-selected={view === 'rules'} class:on={view === 'rules'} onclick={() => go('rules')}>{t('Rules')}</button>
    <button role="tab" aria-selected={view === 'notifications'} class:on={view === 'notifications'} onclick={() => go('notifications')}>{t('Notifications')}</button>
  {/if}
</div>

{#if view === 'alerts'}
  {#if alerts.active.length}<IncidentsList />{/if}
  {#if alerts.active.length === 0}
    <div class="ok ui-panel">
      <CircleCheck size={30} strokeWidth={1.5} />
      <strong>{t('All clear')}</strong>
      <span>{t('Nothing needs attention right now.')}</span>
    </div>
  {:else}
    <section class="list">
      {#each alerts.active as a (a.key)}
        <article class="alert ui-panel {a.severity}" class:acked={!!a.ackedBy}>
          <span class="sev"><BellRing size={16} /></span>
          <div class="body">
            <div class="top">
              <span class="badge {a.severity}">{a.severity}</span>
              {#if a.hostName}<span class="host-chip" title={t('Host')}>{a.hostName}</span>{/if}
              {#if isVM(a)}
                <a href={hrefOn(a, `/machines/${a.subjectId}`)} onclick={(e) => goOn(e, a, `/machines/${a.subjectId}`)} class="subj">{a.subject}</a>
              {:else if a.kind === 'pool.free'}
                <a href={hrefOn(a, `/storage#${a.subjectId}`)} onclick={(e) => goOn(e, a, `/storage#${a.subjectId}`)} class="subj">{a.subject}</a>
              {:else}
                <span class="subj">{a.subject}</span>
              {/if}
              <span class="since">for {since(a.started)}</span>
            </div>
            <p>{a.message}</p>
            {#if a.ackedBy}<span class="acked-by"><Check size={12} /> Seen by {a.ackedBy}</span>{/if}
          </div>
          {#if !a.ackedBy}
            <button class="ui-btn sm" disabled={!session.can('operator')} title={session.why('operator') || t('Mark as seen; it stays until the problem is gone')} onclick={() => ack(a)}>
              <Check size={14} /> {t('Acknowledge')}
            </button>
          {/if}
        </article>
      {/each}
    </section>
  {/if}

  {#if resolved.length}
    <h2 class="sub">{t('Recently resolved')}</h2>
    <div class="ui-panel history">
      {#each resolved.slice(0, 50) as a (a.key)}
        <div class="h-row">
          <span class="badge {a.severity} small">{a.severity}</span>
          {#if a.hostName}<span class="host-chip">{a.hostName}</span>{/if}
          <span class="h-msg">{a.message}</span>
          <span class="h-meta">{when(a.started)} · lasted {lasted(a)}</span>
        </div>
      {/each}
    </div>
  {/if}
{:else if !cfg}
  {#if cfgErr}<div class="ui-error-box">{cfgErr}</div>{:else}<p class="muted">{t('Loading…')}</p>{/if}
{:else if view === 'rules'}
  <section class="ui-panel card">
    <div class="rules">
      {#each cfg.rules as r, i (r.id || i)}
        {#if shown(r.kind)}
        {@const k = KINDS[r.kind]}
        <div class="rule" class:off={!r.enabled}>
          <label class="ui-switch"><input type="checkbox" bind:checked={r.enabled} aria-label={t('Enabled')} /></label>
          <span class="rname">{k.label}</span>
          {#if k.unit}
            <span class="inline"><input class="ui-input num" type="number" min="1" max="100" bind:value={r.threshold} /> {k.unit}</span>
          {/if}
          <span class="inline">
            {k.unit || r.kind === 'vm.down' || r.kind === 'libvirt.down' ? 'for' : 'after'}
            <select class="ui-input dur" bind:value={r.forSec}>
              <option value={0}>{t('at once')}</option>
              <option value={60}>{t('1 min')}</option>
              <option value={120}>{t('2 min')}</option>
              <option value={300}>{t('5 min')}</option>
              <option value={600}>{t('10 min')}</option>
              <option value={1800}>{t('30 min')}</option>
              <option value={3600}>1 h</option>
            </select>
          </span>
          {#if k.target === 'vm'}
            <select class="ui-input tgt" bind:value={r.target} aria-label={t('Which machine')}>
              <option value="">{t('any machine')}</option>
              {#each machines as m (m.uuid)}<option value={m.uuid}>{m.name}</option>{/each}
            </select>
          {:else if k.target === 'pool'}
            <select class="ui-input tgt" bind:value={r.target} aria-label={t('Which pool')}>
              <option value="">{t('any pool')}</option>
              {#each pools as p (p)}<option value={p}>{p}</option>{/each}
            </select>
          {:else}
            <span class="tgt"></span>
          {/if}
          <select class="ui-input sevsel {r.severity}" bind:value={r.severity} aria-label={t('Severity')}>
            <option value="warning">{t('warning')}</option>
            <option value="critical">{t('critical')}</option>
          </select>
          <button class="ui-btn sm ghost icon" aria-label={t('Remove rule')} title={t('Remove rule')} onclick={() => cfg?.rules.splice(i, 1)}><Trash size={14} /></button>
        </div>
        {/if}
      {/each}
    </div>
    <div class="add">
      <span class="muted">{t('Add a rule:')}</span>
      {#each Object.entries(KINDS).filter(([kind]) => shown(kind)) as [kind, k] (kind)}
        <button class="chip-btn" onclick={() => addRule(kind as AlertKind)}><Plus size={12} /> {k.label}</button>
      {/each}
    </div>
  </section>
{:else}
  <section class="ui-panel card">
    <header class="ch-head">
      <h2>{t('Channels')}</h2>
      <div class="ch-add">
        <button class="ui-btn sm" onclick={() => newChannel('webhook')}><Plus size={14} /> {t('Webhook')}</button>
        <button class="ui-btn sm" onclick={() => newChannel('email')}><Plus size={14} /> {t('Email')}</button>
        <button class="ui-btn sm" onclick={() => newChannel('snmp')}><Plus size={14} /> {t('SNMP trap')}</button>
      </div>
    </header>
    {#if cfg.channels.length === 0}
      <p class="muted">{t('No channels yet: alerts only show up here. Add ntfy for phone pushes, a chat webhook, or email.')}</p>
    {:else}
      {#each cfg.channels as ch, i (ch.id || i)}
        <div class="channel" class:off={!ch.enabled}>
          <label class="ui-switch"><input type="checkbox" bind:checked={ch.enabled} aria-label={t('Enabled')} /></label>
          <div class="ch-text">
            <strong>{ch.name}</strong>
            <span class="muted mono">{ch.kind === 'webhook' ? `${ch.format} · ${ch.url}` : ch.kind === 'snmp' ? `SNMP ${ch.format} · ${ch.to}` : `email · ${ch.to}`}</span>
          </div>
          <span class="badge {ch.minSeverity} small">{ch.minSeverity === 'critical' ? t('critical only') : t('all')}</span>
          <button class="ui-btn sm ghost" disabled={testing} onclick={() => test(ch)}><Send size={14} /> {t('Test')}</button>
          <button class="ui-btn sm ghost icon" aria-label={t('Edit')} onclick={() => editChannel(i)}><Pencil size={14} /></button>
          <button class="ui-btn sm ghost icon" aria-label={t('Remove')} onclick={() => cfg?.channels.splice(i, 1)}><Trash size={14} /></button>
        </div>
      {/each}
    {/if}
  </section>

  <section class="ui-panel card">
    <h2>{t('Mail server')}</h2>
    <p class="muted">{t('Used by email channels.')}</p>
    <div class="smtp">
      <label class="ui-field"><span class="label">{t('Server')}</span><input class="ui-input" bind:value={cfg.smtp.host} placeholder={t('smtp.example.com')} /></label>
      <label class="ui-field"><span class="label">{t('Security')}</span>
        <select class="ui-input" bind:value={cfg.smtp.tls}>
          <option value="starttls">{t('STARTTLS (587)')}</option>
          <option value="tls">{t('TLS (465)')}</option>
          <option value="none">{t('None (local relay)')}</option>
        </select>
      </label>
      <label class="ui-field"><span class="label">{t('Port')}</span><input class="ui-input" type="number" bind:value={cfg.smtp.port} placeholder={t('auto')} /></label>
      <label class="ui-field"><span class="label">{t('From')}</span><input class="ui-input" bind:value={cfg.smtp.from} placeholder="VirtoMir <virtomir@example.com>" /></label>
      <label class="ui-field"><span class="label">{t('User')}</span><input class="ui-input" bind:value={cfg.smtp.username} autocomplete="off" /></label>
      <label class="ui-field"><span class="label">{t('Password')}</span><input class="ui-input" type="password" bind:value={cfg.smtp.password} autocomplete="new-password" /></label>
    </div>
  </section>
{/if}

{#if view !== 'alerts' && cfg}
  <footer class="ui-panel bar">
    <span class="status">{cfgErr || (dirty ? t('Unsaved changes') : t('Everything is saved'))}</span>
    {#if cluster.clustered}
      <label class="everywhere"><input type="checkbox" bind:checked={everywhere} /> {t('Same on every host')}</label>
    {/if}
    <button class="ui-btn ghost" disabled={!dirty || saving} onclick={() => (cfg = JSON.parse(saved))}>{t('Reset')}</button>
    <button class="ui-btn primary" disabled={!dirty || saving} onclick={saveCfg}><Save size={14} /> {saving ? t('Saving…') : t('Save')}</button>
  </footer>
{/if}

<Dialog open={editing !== null} title={editIndex >= 0 ? t('Edit channel') : editing?.kind === 'email' ? t('New email channel') : editing?.kind === 'snmp' ? t('New SNMP trap receiver') : t('New webhook')} onclose={() => (editing = null)} width={520}>
  {#if editing}
    <form id="ch-form" class="form" onsubmit={keepChannel}>
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={editing.name} placeholder={editing.kind === 'email' ? t('Ops team') : editing.kind === 'snmp' ? t('Network monitoring') : t('My phone')} required /></label>
      {#if editing.kind === 'webhook'}
        <label class="ui-field"><span class="label">{t('Service')}</span>
          <select class="ui-input" bind:value={editing.format}>
            {#each GROUPS as g (g.key)}
              <optgroup label={g.label}>
                {#each FORMATS.filter((f) => f.group === g.key) as f (f.key)}<option value={f.key}>{f.label}</option>{/each}
              </optgroup>
            {/each}
          </select>
          <span class="muted hint">{fmt.hint}</span>
        </label>
        <label class="ui-field"><span class="label">{fmt.url ? t('Address (optional)') : t('URL')}</span><input class="ui-input mono" bind:value={editing.url} placeholder={fmt.url ?? (editing.format === 'ntfy' ? 'https://ntfy.sh/my-virtomir-alerts' : 'https://…')} required={!fmt.url} /></label>
        {#if fmt.secret}
          <label class="ui-field"><span class="label">{fmt.secret}</span><input class="ui-input mono" type="password" autocomplete="off" bind:value={editing.secret} required /></label>
        {/if}
        {#if fmt.target}
          <label class="ui-field"><span class="label">{fmt.target}</span><input class="ui-input mono" bind:value={editing.target} required /></label>
        {/if}
      {:else if editing.kind === 'snmp'}
        <label class="ui-field"><span class="label">{t('Trap receiver')}</span><input class="ui-input mono" bind:value={editing.to} placeholder="10.0.0.5" required />
          <span class="muted hint">{t('The monitoring server, with :port if it is not 162.')}</span></label>
        <label class="ui-field"><span class="label">{t('SNMP version')}</span>
          <select class="ui-input" bind:value={editing.format}>
            <option value="v2c">{t('v2c, with a community')}</option>
            <option value="v3">{t('v3, signed and encrypted')}</option>
          </select>
        </label>
        {#if editing.format === 'v3'}
          <label class="ui-field"><span class="label">{t('User')}</span><input class="ui-input mono" bind:value={editing.target} autocomplete="off" required /></label>
          <label class="ui-field"><span class="label">{t('Passphrase')}</span><input class="ui-input mono" type="password" autocomplete="off" minlength="8" bind:value={editing.secret} required />
            <span class="muted hint">{t('Used for authentication (SHA-256) and encryption (AES).')}</span></label>
          {#if engineId}<p class="muted hint">{t('The receiver needs this host\'s engine ID. In snmptrapd.conf:')} <code class="mono">createUser -e {engineId} {editing.target || 'USER'} SHA-256 PASSPHRASE AES PASSPHRASE</code></p>{/if}
        {:else}
          <label class="ui-field"><span class="label">{t('Community')}</span><input class="ui-input mono" type="password" autocomplete="off" bind:value={editing.secret} required /></label>
        {/if}
      {:else}
        <label class="ui-field"><span class="label">{t('Recipients')}</span><input class="ui-input" bind:value={editing.to} placeholder={t('ops@example.com, me@example.com')} required /></label>
      {/if}
      <div class="two">
        <label class="ui-field"><span class="label">{t('Send')}</span>
          <select class="ui-input" bind:value={editing.minSeverity}>
            <option value="warning">{t('warnings and critical alerts')}</option>
            <option value="critical">{t('critical alerts only')}</option>
          </select>
        </label>
        <label class="ui-switch resolved"><input type="checkbox" bind:checked={editing.resolved} /> {t('Also when resolved')}</label>
      </div>
    </form>
  {/if}
  {#snippet footer()}
    <button class="ui-btn ghost" type="button" disabled={testing || !editing} onclick={() => editing && test(editing)}><Send size={14} /> {t('Send test')}</button>
    <span class="spacer"></span>
    <button class="ui-btn ghost" onclick={() => (editing = null)}>{t('Cancel')}</button>
    <button class="ui-btn primary" form="ch-form">{editIndex >= 0 ? t('Keep changes') : t('Add channel')}</button>
  {/snippet}
</Dialog>

<style>
  .everywhere {
    display: flex;
    align-items: center;
    gap: 6px;
    font-size: 13px;
    color: var(--text-2);
  }
  .host-chip {
    padding: 1px 8px;
    border-radius: var(--radius-sm);
    background: var(--surface-2);
    color: var(--text-2);
    font-size: 11px;
    font-weight: 600;
  }
  .lead {
    margin: 0;
    color: var(--text-3);
    font-size: 13.5px;
  }
  .tabs {
    display: flex;
    gap: 4px;
    margin-bottom: 16px;
    border-bottom: 1px solid var(--border);
  }
  .tabs button {
    display: flex;
    align-items: center;
    gap: 7px;
    height: 38px;
    padding: 0 12px;
    margin-bottom: -1px;
    border: 0;
    border-bottom: 2px solid transparent;
    background: none;
    color: var(--text-2);
    font-size: 13.5px;
    font-weight: 500;
    cursor: pointer;
  }
  .tabs button.on {
    color: var(--text);
    border-bottom-color: var(--accent);
  }
  .count {
    padding: 0 7px;
    border-radius: var(--radius-sm);
    border: 1px solid #000;
    background: var(--hazard);
    color: #000;
    font-size: 11.5px;
    font-weight: 700;
  }
  .ok {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 6px;
    padding: 48px 16px;
    color: var(--ok);
    text-align: center;
  }
  .ok strong {
    color: var(--text);
    font-size: 15px;
  }
  .ok span {
    color: var(--text-3);
  }
  .list {
    display: grid;
    gap: 10px;
  }
  .alert {
    --c: var(--warn);
    display: flex;
    align-items: flex-start;
    gap: 12px;
    padding: 14px 16px;
    border-left: 3px solid var(--c);
  }
  .alert.critical {
    --c: var(--danger);
  }
  .alert.acked {
    opacity: 0.75;
  }
  .sev {
    display: grid;
    color: var(--c);
    padding-top: 2px;
  }
  .body {
    flex: 1;
    min-width: 0;
  }
  .top {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .subj {
    font-weight: 600;
    color: var(--text);
    text-decoration: none;
  }
  a.subj:hover {
    color: var(--accent);
  }
  .since {
    color: var(--text-3);
    font-size: 12.5px;
  }
  .body p {
    margin: 4px 0 0;
    color: var(--text-2);
    font-size: 13.5px;
  }
  .acked-by {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    margin-top: 6px;
    color: var(--text-3);
    font-size: 12px;
  }
  .badge {
    padding: 1px 8px;
    border-radius: var(--radius-sm);
    font-size: 11.5px;
    font-weight: 600;
    letter-spacing: 0.03em;
  }
  .badge.small {
    font-size: 10.5px;
  }
  .badge.warning {
    background: color-mix(in srgb, var(--warn) 18%, transparent);
    color: var(--warn);
  }
  .badge.critical {
    background: var(--danger-soft);
    color: var(--danger);
  }
  .sub {
    margin: 22px 0 8px;
    color: var(--text-3);
    font-size: 12px;
    font-weight: 600;
  }
  .history {
    padding: 4px 0;
  }
  .h-row {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 8px 16px;
    border-top: 1px solid var(--border);
    font-size: 13px;
  }
  .h-row:first-child {
    border-top: 0;
  }
  .h-msg {
    flex: 1;
    min-width: 0;
    color: var(--text-2);
  }
  .h-meta {
    color: var(--text-3);
    font-size: 12px;
    white-space: nowrap;
  }
  .card {
    padding: 14px 16px;
    margin-bottom: 14px;
  }
  .card h2 {
    margin: 0;
    font-size: 15px;
    font-weight: 600;
  }
  .rules {
    display: grid;
  }
  .rule {
    display: grid;
    grid-template-columns: 40px minmax(180px, 1.4fr) 110px 150px minmax(130px, 1fr) 110px 36px;
    gap: 10px;
    align-items: center;
    padding: 8px 0;
    border-top: 1px solid var(--border);
    font-size: 13.5px;
  }
  .rule:first-child {
    border-top: 0;
  }
  .rule.off .rname,
  .channel.off .ch-text {
    opacity: 0.5;
  }
  .rname {
    font-weight: 500;
  }
  .inline {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    color: var(--text-3);
    font-size: 12.5px;
  }
  .num {
    width: 64px;
    height: 32px;
  }
  .dur,
  .tgt,
  .sevsel {
    height: 32px;
    font-size: 12.5px;
  }
  .sevsel.critical {
    color: var(--danger);
  }
  .sevsel.warning {
    color: var(--warn);
  }
  .icon {
    width: 32px;
    padding: 0;
  }
  .add {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-wrap: wrap;
    padding-top: 12px;
    border-top: 1px solid var(--border);
  }
  .chip-btn {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    height: 28px;
    padding: 0 10px;
    border: 1px dashed var(--border-strong);
    border-radius: var(--radius-sm);
    background: transparent;
    color: var(--text-2);
    font-size: 12.5px;
    cursor: pointer;
  }
  .chip-btn:hover {
    color: var(--accent);
    border-color: var(--accent);
  }
  .ch-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 10px;
  }
  .ch-add {
    display: flex;
    gap: 6px;
  }
  .channel {
    display: flex;
    align-items: center;
    gap: 10px;
    padding: 10px 0;
    border-top: 1px solid var(--border);
  }
  .ch-text {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
  }
  .ch-text span {
    font-size: 12px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .smtp {
    display: grid;
    grid-template-columns: 2fr 1fr 1fr;
    gap: 12px;
    margin-top: 10px;
  }
  .muted {
    color: var(--text-3);
    font-size: 13px;
  }
  .bar {
    position: sticky;
    bottom: 12px;
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 10px 12px;
    box-shadow: var(--shadow-pop);
  }
  .status {
    flex: 1;
    color: var(--text-3);
    font-size: 13px;
  }
  .form {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }
  .hint {
    font-size: 12px;
    margin-top: 4px;
  }
  .two {
    display: grid;
    grid-template-columns: 1fr auto;
    gap: 12px;
    align-items: end;
  }
  .resolved {
    padding-bottom: 8px;
  }
  .spacer {
    flex: 1;
  }
  @media (max-width: 1000px) {
    .rule {
      grid-template-columns: 40px 1fr auto;
    }
    .rule > :nth-child(n + 3) {
      grid-column: 2 / -1;
    }
    .smtp {
      grid-template-columns: 1fr;
    }
  }
</style>
