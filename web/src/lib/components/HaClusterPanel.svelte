<script lang="ts">
  import { t } from '../i18n.svelte'
  // High availability (ADR-0031): what every member sees, how each is fenced, which machines
  // are protected and where they run, and what HA did. All of it comes from /ha/status.
  import ShieldCheck from '@lucide/svelte/icons/shield-check'
  import ShieldAlert from '@lucide/svelte/icons/shield-alert'
  import Power from '@lucide/svelte/icons/power'
  import FlaskConical from '@lucide/svelte/icons/flask-conical'
  import Save from '@lucide/svelte/icons/save'
  import Trash from '@lucide/svelte/icons/trash'
  import { api, errorText } from '../api'
  import { cluster } from '../cluster.svelte'
  import { allFailed, list } from '../reply'
  import { ent, PRIORITIES, type FenceAgent, type HASettings, type HAStatus, type Simulation } from '../enterprise'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import { formatKiB } from '../format'
  import ConfirmButton from './ConfirmButton.svelte'
  import Dialog from './Dialog.svelte'

  let status = $state<HAStatus | null>(null)
  let error = $state('')
  let form = $state<HASettings | null>(null)
  let dirty = $state(false)
  let saving = $state(false)
  let sim = $state<Simulation | null>(null)
  let simError = $state('')
  let busyNode = $state('')

  async function load() {
    try {
      status = await ent.haStatus()
      error = ''
      if (!dirty) form = toForm(status)
    } catch (e) {
      error = errorText(e)
    }
  }

  function toForm(s: HAStatus): HASettings {
    const agents: Record<string, FenceAgent> = {}
    for (const n of s.nodes) agents[n.id] = s.config.fenceAgents[n.id] ? { ...s.config.fenceAgents[n.id] } : { driver: '', endpoint: '' }
    return {
      autoFailover: s.config.autoFailover,
      heartbeatIntervalSec: s.config.heartbeatIntervalSec,
      failoverTimeoutSec: s.config.failoverTimeoutSec,
      witness: s.config.witness ?? '',
      witnessSite: s.config.witnessSite ?? '',
      watchdog: s.config.watchdog,
      watchdogTimeoutSec: s.config.watchdogTimeoutSec,
      fenceAgents: agents,
    }
  }

  $effect(() => {
    void load()
    const t = setInterval(() => void load(), 3000)
    return () => clearInterval(t)
  })

  async function save() {
    if (!form) return
    saving = true
    try {
      const wantWatchdog = form.watchdog
      status = await ent.haSettings(form)
      dirty = false
      form = toForm(status)
      toasts.push({ kind: 'info', title: t('HA settings saved'), detail: t('Every member picks them up with its next heartbeat.') })
      // The watchdog needs /dev/watchdog on every member: VirtoMir loads the kernel's software
      // watchdog where there is no hardware one, and keeps it loaded across reboots.
      if (wantWatchdog) {
        const res = await cluster.everywhere((h) => api.enableWatchdog(h))
        const failed = res.filter((r) => r.error)
        if (failed.length)
          toasts.push({
            kind: allFailed(res) ? 'error' : 'warn',
            title: t('The watchdog is not ready on {n} of {total} hosts', { n: failed.length, total: res.length }),
            detail: failed.map((r) => `${r.host}: ${r.error}`).join(' · '),
          })
      }
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) })
    } finally {
      saving = false
    }
  }

  async function fence(node: string, action: 'status' | 'off' | 'reboot') {
    busyNode = node
    try {
      const r = await ent.haFence(node, action)
      toasts.push({ kind: 'info', title: `Fence ${action}`, detail: r.message })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Fence {action} failed', { action: action }), detail: errorText(e) })
    } finally {
      busyNode = ''
      void load()
    }
  }

  async function confirmOff(node: string) {
    try {
      await ent.haConfirmOff(node)
      toasts.push({ kind: 'warn', title: t('Confirmed off'), detail: t('The coordinator restarts its machines elsewhere now.') })
      void load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not confirmed'), detail: errorText(e) })
    }
  }

  async function simulate(node: string) {
    simError = ''
    try {
      sim = await ent.haSimulate(node)
    } catch (e) {
      simError = errorText(e)
    }
  }

  // The daemon says how in English (internal/ha simulate).
  function fencingText(s: string): string {
    const bmc = /^power off through its BMC \((.+)\)$/.exec(s)
    if (bmc) return t('power off through its BMC ({driver})', { driver: bmc[1] })
    const dog = /^wait for its hardware watchdog \((\d+)s\)$/.exec(s)
    if (dog) return t('wait for its watchdog ({n} s)', { n: dog[1] })
    if (s === 'an admin must confirm it is off') return t('an admin must confirm it is off')
    if (s === 'an admin must confirm that its hosts are off') return t('an admin must confirm that its hosts are off')
    if (s === 'nothing to fence') return t('nothing to fence')
    return s
  }

  async function simulateSite(site: string) {
    simError = ''
    try {
      sim = await ent.haSimulateSite(site)
    } catch (e) {
      simError = errorText(e)
    }
  }

  async function setSite(node: string, site: string) {
    if (site.trim() === (status?.nodes.find((n) => n.id === node)?.site ?? '')) return
    try {
      status = await ent.haSetSite(node, site)
      toasts.push({ kind: 'info', title: t('Site saved') })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) })
    }
  }

  async function unprotect(uuid: string, name: string) {
    try {
      await ent.haDeletePolicy(uuid)
      toasts.push({ kind: 'info', title: t('{name} is no longer protected', { name: name }) })
      void load()
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not changed'), detail: errorText(e) })
    }
  }

  const ago = (when?: string) => {
    if (!when) return 'never'
    const s = Math.max(0, Math.round((Date.now() - Date.parse(when)) / 1000))
    return s < 90 ? `${s}s ago` : s < 5400 ? t('{v} min ago', { v: Math.round(s / 60) }) : new Date(when).toLocaleString()
  }
  const recoveryText: Record<string, string> = {
    fencing: t('Fencing through its BMC…'),
    'waiting-confirmation': t('Waiting for an admin to confirm it is off'),
    'waiting-watchdog': t('Waiting for its watchdog to reset it'),
    'waiting-auto': t('Automatic failover is off'),
    restarting: t('Restarting its machines elsewhere…'),
    done: t('Its machines run elsewhere'),
    failed: t('Recovery failed (see the log)'),
  }
  let admin = $derived(session.can('admin'))
  let nameOf = $derived((id?: string) => status?.nodes.find((n) => n.id === id)?.name ?? id ?? '—')

  // What would go wrong if a host died now, worked out from the saved settings (P3: say it
  // where it matters instead of explaining HA in general).
  const isLease = (w?: string) => !!w?.trim().startsWith('lease://')
  let sites = $derived(list(status?.sites))
  let siteNames = $derived([...new Set((status?.nodes ?? []).map((n) => n.site ?? '').filter(Boolean))].sort())
  let risks = $derived.by(() => {
    if (!status?.clustered) return []
    const c = status.config
    const out: string[] = []
    if (status.nodes.length === 2 && !c.witness)
      out.push( t('Two hosts and no witness: when one dies, the other has no quorum and restarts nothing. Add a witness below.'))
    else if (status.nodes.length === 2 && !isLease(c.witness))
      out.push(t('A TCP witness answers both hosts: if they lose sight of each other but not of it, both may start the same machines. Use a lease witness (lease://host:port) instead.'))
    for (const n of status.nodes) {
      const d = c.fenceAgents[n.id]?.driver ?? ''
      if (n.machines && (d === '' || d === 'manual') && !c.watchdog)
        out.push(`${n.name}: no BMC and no watchdog. If it dies, its ${n.machines} protected machine${n.machines === 1 ? '' : 's'} wait${n.machines === 1 ? 's' : ''} until an admin confirms it is off.`)
    }
    for (const s of sites) {
      if (!s.quorate)
        out.push(
          s.witnessHere
            ? t('Site {site}: the witness stands there too. Without that site the others have {votes} of {total} votes ({required} needed) and restart nothing. Move the witness to a third place.', { site: s.name, votes: s.votes, total: s.totalVotes, required: s.required })
            : c.witness
              ? t('Site {site} has most of the hosts: without it the others have {votes} of {total} votes ({required} needed) and restart nothing. Put the same number of hosts in both places.', { site: s.name, votes: s.votes, total: s.totalVotes, required: s.required })
              : t('Site {site}: without it the others have {votes} of {total} votes ({required} needed) and restart nothing. Add a lease witness at a third place.', { site: s.name, votes: s.votes, total: s.totalVotes, required: s.required }),
        )
      else if (s.byHand.length)
        out.push(
          s.split
            ? t('Site {site}: this witness votes for both sides when the sites lose sight of each other, so its machines would wait until an admin confirms that its hosts are off. Use a lease witness (lease://host:port).', { site: s.name })
            : t('Site {site}: a BMC loses its power together with its site, so its machines would wait until an admin confirms that its hosts are off. Turn on the watchdog below.', { site: s.name }),
        )
    }
    if (!c.autoFailover && status.machines.some((m) => m.enabled)) out.push( t('Automatic failover is off: machines of a dead host are only restarted by hand.'))
    return out
  })
</script>

{#if error}
  <div class="ui-error-box">{error}</div>
{:else if !status || !form}
  <p class="muted">{t('Reading the HA state…')}</p>
{:else}
  {@const q = status.quorum}
  <section class="ui-panel banner" class:ok={q.quorate} class:bad={!q.quorate && status.clustered}>
    {#if q.quorate || !status.clustered}<ShieldCheck size={22} />{:else}<ShieldAlert size={22} />{/if}
    <div>
      {#if !status.clustered}
        <strong>{t('Standalone host')}</strong>
        <span>{t('HA needs at least two members (Cluster → Add a host). Protected machines here are still started again after this host reboots.')}</span>
      {:else if q.quorate}
        <strong>{t('Quorum: {votes} of {totalVotes} votes', { votes: q.votes, totalVotes: q.totalVotes })}</strong>
        <span>
          {t('{required} needed · coordinator {coordinator}', { required: q.required, coordinator: nameOf(q.coordinator) })}
          {#if q.witness}· {t('witness {w}', { w: q.witness })} {isLease(q.witness) ? (q.witnessReachable ? t('(lease held by this host)') : t('(lease held elsewhere or not reachable)')) : q.witnessReachable ? t('reachable') : t('NOT reachable')}{/if}
          {status.config.autoFailover ? t('· automatic failover on') : t('· automatic failover off')}
        </span>
      {:else}
        <strong>{t('No quorum: this host sees {votes} of {totalVotes} votes ({required} needed)', { votes: q.votes, totalVotes: q.totalVotes, required: q.required })}</strong>
        <span>{t('It has stopped its protected machines; the members that still have quorum restart them.')}</span>
      {/if}
    </div>
    {#if status.watchdogArmed}<span class="chip mono">{t('Watchdog armed')}</span>{/if}
  </section>
  {#if status.watchdogError}<div class="ui-error-box">Watchdog: {status.watchdogError}</div>{/if}
  {#each risks as r (r)}<p class="risk">{r}</p>{/each}

  <h2 class="sub">{t('Members and fencing')}</h2>
  <section class="ui-panel table-wrap">
    <table class="t">
      <thead><tr><th>{t('Host')}</th>{#if status.clustered}<th title={t('The building or data center it stands in')}>{t('Site')}</th>{/if}<th>{t('State')}</th><th>{t('Protected')}</th><th>{t('Memory free')}</th><th>{t('Fencing')}</th><th></th></tr></thead>
      <tbody>
        {#each status.nodes as n (n.id)}
          {@const a = form.fenceAgents[n.id]}
          <tr>
            <td><b>{n.name}</b>{#if n.self} <span class="muted">{t('(this host)')}</span>{/if}{#if q.coordinator === n.id} <span class="chip mono">{t('coordinator')}</span>{/if}</td>
            {#if status.clustered}
              <td>
                {#if admin}
                  <input class="ui-input site" list="ha-sites" value={n.site ?? ''} placeholder={t('none')} aria-label={t('Site of {name}', { name: n.name })} onchange={(e) => setSite(n.id, e.currentTarget.value)} />
                {:else}{n.site ?? '—'}{/if}
              </td>
            {/if}
            <td>
              <span class="dot {n.status}"></span>{n.status}
              <div class="muted small">{n.self ? '' : `heartbeat ${ago(n.lastSeen)}`}</div>
              {#if n.recovery}<div class="rec {n.recovery}">{recoveryText[n.recovery] ?? n.recovery}</div>{/if}
              {#if n.fence}<div class="muted small mono">{n.fence.message}</div>{/if}
            </td>
            <td class="mono">{n.machines}</td>
            <td class="mono">{n.report?.memTotalKiB ? `${formatKiB(n.report.memFreeKiB)} / ${formatKiB(n.report.memTotalKiB)}` : '—'}</td>
            <td class="agent">
              {#if a}
                <select class="ui-input" bind:value={a.driver} disabled={!admin} onchange={() => (dirty = true)}>
                  <option value="">{t('None (watchdog or confirmation)')}</option>
                  <option value="ipmi">{t('IPMI (ipmitool)')}</option>
                  <option value="redfish">{t('Redfish')}</option>
                  <option value="manual">{t('Manual confirmation')}</option>
                </select>
                {#if a.driver === 'ipmi' || a.driver === 'redfish'}
                  <input class="ui-input mono" placeholder={a.driver === 'ipmi' ? 'BMC address (host[:port])' : 'https://bmc-address'} bind:value={a.endpoint} oninput={() => (dirty = true)} disabled={!admin} />
                  <div class="row2">
                    <input class="ui-input" placeholder={t('user')} bind:value={a.username} oninput={() => (dirty = true)} disabled={!admin} autocomplete="off" />
                    <input class="ui-input" type="password" placeholder={t('password')} bind:value={a.password} oninput={() => (dirty = true)} disabled={!admin} autocomplete="new-password" />
                  </div>
                  {#if a.driver === 'redfish'}
                    <label class="ui-switch small"><input type="checkbox" bind:checked={a.insecureTls} onchange={() => (dirty = true)} disabled={!admin} /> {t('Accept self-signed certificate')}</label>
                  {/if}
                {/if}
              {/if}
            </td>
            <td class="acts">
              {#if admin && !n.self}
                {#if status.config.fenceAgents[n.id]?.driver === 'ipmi' || status.config.fenceAgents[n.id]?.driver === 'redfish'}
                  <button class="ui-btn sm" disabled={busyNode === n.id} onclick={() => fence(n.id, 'status')}>{t('Test BMC')}</button>
                  <ConfirmButton label={t('Power off')} confirm={t('Really power it off?')} icon={Power} run={() => fence(n.id, 'off')} />
                {/if}
                {#if n.status === 'dead'}
                  <ConfirmButton label={t('Confirm it is off')} confirm={t('I checked: it is powered off')} run={() => confirmOff(n.id)} />
                {/if}
              {/if}
              <button class="ui-btn sm ghost" onclick={() => simulate(n.id)}><FlaskConical size={13} /> {t('If it died…')}</button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
    <datalist id="ha-sites">{#each siteNames as s (s)}<option value={s}></option>{/each}</datalist>
  </section>

  {#if sites.length}
    <h2 class="sub">{t('If a whole site goes')}</h2>
    <section class="ui-panel table-wrap">
      <table class="t">
        <thead><tr><th>{t('Site')}</th><th>{t('Hosts')}</th><th>{t('Protected')}</th><th>{t('Votes left')}</th><th>{t('Its machines')}</th><th></th></tr></thead>
        <tbody>
          {#each sites as s (s.name)}
            <tr>
              <td><b>{s.name}</b>{#if s.witnessHere} <span class="muted small">{t('with the witness')}</span>{/if}</td>
              <td>{s.nodes.map(nameOf).join(', ')}</td>
              <td class="mono">{s.machines}</td>
              <td class="mono" class:bad={!s.quorate}>{t('{votes} of {total} ({required} needed)', { votes: s.votes, total: s.totalVotes, required: s.required })}</td>
              <td class:bad={!s.quorate || s.byHand.length > 0}>
                {!s.quorate ? t('stay down: no quorum') : !s.machines ? t('none to restart') : s.byHand.length ? t('wait for an admin') : status.config.autoFailover ? t('restart at the other site') : t('wait: automatic failover is off')}
              </td>
              <td class="acts"><button class="ui-btn sm ghost" onclick={() => simulateSite(s.name)}><FlaskConical size={13} /> {t('If it went…')}</button></td>
            </tr>
          {/each}
        </tbody>
      </table>
    </section>
  {/if}

  <h2 class="sub">{t('Settings')} <span class="muted">{t('· the same on every member (version {version})', { version: status.config.version })}</span></h2>
  <section class="ui-panel settings">
    <label class="ui-switch"><input type="checkbox" bind:checked={form.autoFailover} onchange={() => (dirty = true)} disabled={!admin} /> {t('Restart the machines of a dead host automatically')}</label>
    <div class="grid">
      <label class="ui-field"><span class="label">{t('Heartbeat every (s)')}</span>
        <input class="ui-input" type="number" min="1" max="30" bind:value={form.heartbeatIntervalSec} oninput={() => (dirty = true)} disabled={!admin} /></label>
      <label class="ui-field"><span class="label">{t('Dead after silence of (s)')}</span>
        <input class="ui-input" type="number" min="10" bind:value={form.failoverTimeoutSec} oninput={() => (dirty = true)} disabled={!admin} />
        <span class="hint">{t('Shorter also fails over on a network hiccup.')}</span></label>
      <label class="ui-field"><span class="label">{t('Witness')}</span>
        <input class="ui-input mono" placeholder="lease://10.0.0.9:8421" bind:value={form.witness} oninput={() => (dirty = true)} disabled={!admin} />
        <span class="hint">{t('An extra vote. lease://host:port is a third machine running virtomird -witness :8421: it votes for one host at a time, so it is safe when the hosts lose sight of each other. host:port (any TCP port, e.g. 22) votes for whoever reaches it.')}</span></label>
      {#if sites.length && form.witness.trim()}
        <label class="ui-field"><span class="label">{t('The witness stands')}</span>
          <select class="ui-input" bind:value={form.witnessSite} onchange={() => (dirty = true)} disabled={!admin}>
            <option value="">{t('at a place of its own')}</option>
            {#each siteNames as s (s)}<option value={s}>{t('at site {site}', { site: s })}</option>{/each}
          </select></label>
      {/if}
    </div>
    <label class="ui-switch"><input type="checkbox" bind:checked={form.watchdog} onchange={() => (dirty = true)} disabled={!admin} /> {t('Arm the hardware watchdog on hosts with protected machines')}</label>
    {#if form.watchdog}
      <div class="grid">
        <label class="ui-field"><span class="label">{t('Watchdog timeout (s)')}</span>
          <input class="ui-input" type="number" min="10" max="600" bind:value={form.watchdogTimeoutSec} oninput={() => (dirty = true)} disabled={!admin} /></label>
        <p class="hint warn">{t('A host that hangs or loses quorum')} <b>{t('resets itself')}</b>. {t('VirtoMir sets up the watchdog on every host when you save (the kernel\'s software watchdog where there is no hardware one).')}</p>
      </div>
    {/if}
    <p class="hint">{t('Protected machines\' disks must be on storage every member reaches.')}</p>
    {#if admin}
      <div class="actions"><button class="ui-btn primary" disabled={!dirty || saving} onclick={save}><Save size={14} /> {saving ? 'Saving…' : t('Save settings')}</button>
        {#if dirty}<button class="ui-btn ghost" onclick={() => { dirty = false; form = toForm(status!) }}>{t('Discard')}</button>{/if}</div>
    {/if}
  </section>

  <h2 class="sub">{t('Protected machines')}</h2>
  <section class="ui-panel table-wrap">
    {#if status.machines.length === 0}
      <p class="muted pad">{t('No machine is protected. Protect one on its Settings tab (High availability).')}</p>
    {:else}
      <table class="t">
        <thead><tr><th>{t('Machine')}</th><th>{t('Priority')}</th><th>{t('Runs on')}</th><th>{t('Preferred host')}</th><th>{t('Definition copied')}</th><th></th></tr></thead>
        <tbody>
          {#each status.machines as m (m.uuid)}
            <tr>
              <td><b>{m.name || m.uuid}</b>{#if !m.enabled} <span class="muted">{t('(off)')}</span>{/if}</td>
              <td><span class="prio {m.priority}">{m.priority}</span>{#if m.restartDelaySec} <span class="muted small">+{m.restartDelaySec}s</span>{/if}</td>
              <td>{m.ownerName ?? '—'} {#if m.known}<span class="muted small">{m.running ? 'running' : 'stopped'}</span>{/if}</td>
              <td>{m.targetNode ? nameOf(m.targetNode) : 'most free memory'}</td>
              <td class="muted small">{m.known ? ago(m.updated) : 'not yet — it cannot be recovered until its host sends it'}</td>
              <td>{#if admin}<ConfirmButton label={t('Unprotect')} confirm={t('Stop protecting it?')} icon={Trash} run={() => unprotect(m.uuid, m.name)} />{/if}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  </section>

  <h2 class="sub">{t('What HA did')} <span class="muted">{t('· on this host')}</span></h2>
  <section class="ui-panel log mono">
    {#each status.events.slice(0, 60) as e, i (i)}
      <div class="ev {e.level}"><span class="t">{new Date(e.time).toLocaleString()}</span>{#if e.node}<span class="who">{e.node}</span>{/if}<span>{e.message}</span></div>
    {:else}
      <p class="muted">{t('Nothing yet.')}</p>
    {/each}
  </section>
{/if}

<Dialog open={!!sim || !!simError} title={sim ? (sim.site ? t('If site {site} went now', { site: sim.site }) : t('If {name} died now', { name: sim.node.name })) : 'Simulation'} onclose={() => { sim = null; simError = '' }} width={620}>
  {#if simError}
    <div class="ui-error-box">{simError}</div>
  {:else if sim}
    <ul class="facts">
      {#if sim.hosts?.length}<li>{t('Gone with it: {hosts}.', { hosts: sim.hosts.join(', ') })}</li>{/if}
      <li class:bad={!sim.quorate}>{sim.quorate ? t('The others keep quorum.') : t('The others would NOT have quorum.')}</li>
      <li>{t('It would be fenced: {fencing}.', { fencing: fencingText(sim.fencing) })}</li>
      <li class:bad={!sim.canRecover}>{sim.canRecover ? t('Its protected machines would be restarted as below.') : t('Its machines would NOT all be restarted automatically.')}</li>
    </ul>
    {#if sim.steps?.length}
      <table class="t">
        <thead><tr><th>#</th><th>{t('Machine')}</th><th>{t('Priority')}</th><th>{t('Restarts on')}</th></tr></thead>
        <tbody>
          {#each sim.steps as s (s.uuid)}
            <tr><td>{s.order}</td><td>{s.name}</td><td>{s.priority}</td><td class:bad={!!s.problem}>{s.target ?? s.problem}</td></tr>
          {/each}
        </tbody>
      </table>
    {:else}
      <p class="muted">{t('No protected machine runs there: nothing would be fenced or restarted.')}</p>
    {/if}
  {/if}
</Dialog>

<style>
  .banner { display: flex; gap: 12px; align-items: center; padding: 14px 16px; margin-bottom: 12px; border-left: 4px solid var(--idle); }
  .banner.ok { border-left-color: var(--ok); }
  .banner.bad { border-left-color: var(--danger); background: var(--danger-soft); }
  .banner div { display: flex; flex-direction: column; gap: 2px; flex: 1; }
  .banner span { color: var(--text-2); font-size: 13px; }
  .sub { font-size: 14px; margin: 20px 0 8px; }
  .table-wrap { overflow-x: auto; padding: 0; }
  .t { width: 100%; border-collapse: collapse; font-size: 13px; }
  .t th { text-align: left; font: 500 12px var(--font-sans); color: var(--text-2); padding: 8px 10px; border-bottom: 1px solid var(--border); }
  .t td { padding: 8px 10px; border-bottom: 1px solid var(--border); vertical-align: top; }
  .dot { display: inline-block; width: 8px; height: 8px; margin-right: 6px; background: var(--idle); }
  .dot.online { background: var(--ok); }
  .dot.suspect { background: var(--warn); }
  .dot.dead { background: var(--danger); }
  .rec { font-size: 12px; margin-top: 4px; color: var(--warn); }
  .rec.done { color: var(--ok); }
  .rec.failed, .rec.waiting-confirmation { color: var(--danger); font-weight: 600; }
  .agent { min-width: 240px; display: flex; flex-direction: column; gap: 4px; }
  .site { width: 130px; }
  .row2 { display: grid; grid-template-columns: 1fr 1fr; gap: 4px; }
  .acts { white-space: nowrap; }
  .acts :global(.ui-btn) { margin: 0 4px 4px 0; }
  .settings { display: flex; flex-direction: column; gap: 12px; padding: 16px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(200px, 1fr)); gap: 12px; }
  .hint { color: var(--text-2); font-size: 12px; margin: 0; }
  .hint.warn { color: var(--warn); }
  .risk { margin: 0 0 8px; padding: 8px 12px; border: 2px solid var(--warn); font-size: 13px; }
  .actions { display: flex; gap: 8px; }
  .prio { font: 500 12px var(--font-sans); }
  .prio.critical { color: var(--danger); }
  .prio.high { color: var(--warn); }
  .small { font-size: 11px; }
  .pad { padding: 14px; margin: 0; }
  .log { max-height: 320px; overflow: auto; font-size: 12px; padding: 8px 12px; }
  .ev { display: flex; gap: 10px; padding: 3px 0; border-bottom: 1px dashed var(--border); }
  .ev .t { color: var(--text-2); white-space: nowrap; }
  .ev .who { font-weight: 600; }
  .ev.warn { color: var(--warn); }
  .ev.error { color: var(--danger); }
  .facts { margin: 0 0 12px; padding-left: 18px; }
  .bad { color: var(--danger); font-weight: 600; }
  .chip { border: 1px solid currentColor; padding: 1px 6px; font-size: 10px; }
  .muted { color: var(--text-2); }
</style>
