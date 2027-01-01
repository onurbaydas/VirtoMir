<script lang="ts">
  // A cloud account as the second site: copies that can be started there, and extra machines
  // while this host is busy.
  import '../deck.css'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import { ago, formatBytes } from '../format'
  import { hypervisors, imagesFor, price, type HvOptions } from '../hypervisors'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { live } from '../live.svelte'
  import { errorText } from '../reply'
  import { router } from '../router.svelte'
  import { standby, type PlanWish, type RuleWish, type Spare, type StandbyPlan, type StandbyRule, type StandbyState } from '../standby'
  import Plus from '@lucide/svelte/icons/plus'

  let { tab = '' }: { tab?: string } = $props()
  const TABS = [
    { key: 'copies', label: t('Copies ready in a cloud') },
    { key: 'extra', label: t('Extra machines when it is busy') },
  ]
  let view = $derived(TABS.some((x) => x.key === tab) ? tab : 'copies')
  const go = (k: string) => router.navigate(`/cloud-standby${k === 'copies' ? '' : '#' + k}`, { replace: true })

  let s = $state<StandbyState | null>(null)
  let error = $state('')
  async function load() {
    try {
      s = await standby.state()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void router.host
    void load()
    const poll = setInterval(() => !document.hidden && void load(), 5000)
    return () => clearInterval(poll)
  })

  let places = $derived(s?.accounts.filter((a) => a.copies) ?? [])
  let domains = $derived((live.snapshot?.domains ?? []).filter((d) => !d.template).sort((a, b) => a.name.localeCompare(b.name)))
  let free = $derived(domains.filter((d) => !s?.plans.some((p) => p.machine === d.uuid)))

  let plan = $state<(PlanWish & { machine: string; isNew: boolean }) | null>(null)
  let rule = $state<RuleWish | null>(null)
  let formError = $state('')
  let busy = $state(false)
  let options = $state<HvOptions | null>(null)

  const EVERY = [[1, t('every hour')], [6, t('every 6 hours')], [12, t('every 12 hours')], [24, t('every day')], [24 * 7, t('every week')]] as const
  const everyText = (h: number) => EVERY.find((x) => x[0] === h)?.[1] ?? t('every {n} hours', { n: h })

  function newPlan() {
    formError = ''
    plan = { isNew: true, machine: free[0]?.uuid ?? '', account: places[0]?.name ?? '', hours: 24, keep: 3, ports: '', size: '' }
  }
  function editPlan({ machine, account, hours, keep, ports, size }: StandbyPlan) {
    formError = ''
    plan = { isNew: false, machine, account, hours, keep, ports, size }
  }
  function newRule() {
    formError = ''
    rule = { id: '', name: '', on: true, account: s?.accounts[0]?.name ?? '', region: '', size: '', image: '', network: '', sshKey: '', metric: 'cpu', machines: [], above: 85, below: 50, minutes: 10, max: 2, service: '', port: 80 }
    void offer(true)
  }
  function editRule(r: StandbyRule) {
    formError = ''
    const { out: _out, now: _now, known: _known, problem: _problem, ...wish } = r
    rule = { ...wish }
    void offer(false)
  }
  /** What the account has in the region; first: nothing was chosen yet. */
  async function offer(first: boolean) {
    const r = rule
    const a = s?.accounts.find((x) => x.name === r?.account)
    options = null
    if (!r || !a) return
    try {
      const o = await hypervisors.options(a.platform, first ? '' : r.region)
      if (rule !== r || r.account !== a.name) return
      options = o
      r.region = o.region ?? r.region
      const sizes = o.sizes ?? []
      if (!sizes.some((x) => x.name === r.size)) r.size = (sizes.find((x) => x.memoryMiB >= 2000 && x.arch !== 'arm64') ?? sizes[0])?.name ?? ''
      if (!o.networks.some((x) => x.value === r.network)) r.network = o.networks[0]?.value ?? ''
      fitImage()
      if (o.missing) formError = o.missing
    } catch (e) {
      formError = errorText(e)
    }
  }
  let images = $derived(options && rule ? imagesFor(options, 'vm', rule.size) : [])
  function fitImage() {
    if (!options || !rule) return
    const fits = imagesFor(options, 'vm', rule.size)
    if (!fits.some((x) => x.value === rule!.image)) rule.image = (fits.find((x) => x.label.includes('(own')) ?? fits[0])?.value ?? ''
  }
  let most = $derived.by(() => {
    const x = options?.sizes?.find((y) => y.name === rule?.size)
    return x?.monthly && rule ? price(x.monthly * rule.max, options?.currency) : ''
  })

  async function send(e: SubmitEvent, fn: () => Promise<unknown>) {
    e.preventDefault()
    busy = true
    try {
      await fn()
      plan = null
      rule = null
      await load()
    } catch (x) {
      formError = errorText(x)
    } finally {
      busy = false
    }
  }
  const savePlan = (e: SubmitEvent) => send(e, () => {
    const { machine, isNew: _isNew, ...wish } = plan!
    return standby.savePlan(machine, wish)
  })
  const saveRule = (e: SubmitEvent) => send(e, () => standby.saveRule($state.snapshot(rule!)))
  const run = async (what: Promise<Parameters<typeof track>[0]>, success: string) => {
    track(await what, { success, onSuccess: () => void load(), onFailure: () => void load() })
    await load()
  }
  const platformOf = (account: string) => s?.accounts.find((a) => a.name === account)?.platform ?? ''
  const pageOf = (account: string, m: Spare) => `/hypervisors/${encodeURIComponent(platformOf(account))}/machines/${encodeURIComponent(m.id)}`
  const DOING: Record<string, string> = { copy: t('a copy is on its way'), start: t('it is being started in the cloud'), delete: t('being deleted') }
  const cost = (m: Spare) => (m.monthly ? t('{price} a month', { price: price(m.monthly, m.currency) }) : t('price not known'))
</script>

<svelte:head><title>{t('Cloud standby')} · VirtoMir</title></svelte:head>

<div class="deck">
  <header class="page-head"><div><h1>{t('Cloud standby')}</h1><p class="lead"><span class="pill warn">{t('experimental')}</span> {t('A cloud account as the second site: start machines there when they are lost here, or let it help when this host is busy.')}</p></div>
    {#if view === 'copies'}<button class="ui-btn primary" disabled={!places.length || !free.length} title={places.length ? '' : t('Needs an account of AWS, Azure, Google Cloud or Oracle Cloud')} onclick={newPlan}><Plus size={14} /> {t('Protect a machine')}</button>
    {:else}<button class="ui-btn primary" disabled={!s?.accounts.length} title={s?.accounts.length ? '' : t('Needs a cloud account')} onclick={newRule}><Plus size={14} /> {t('New rule')}</button>{/if}</header>
  <div class="tabs">{#each TABS as x (x.key)}<button class:on={view === x.key} onclick={() => go(x.key)}>{x.label}</button>{/each}</div>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if s && !s.accounts.length}<div class="ui-panel card"><p>{t('There is no cloud account on this host yet.')} <a href="/hypervisors" onclick={router.link}>{t('Add one under Servers and platforms')}</a></p></div>{/if}

  {#if s && view === 'copies'}
    {#each s.plans as p (p.machine)}
      <section class="ui-panel card">
        <div class="bar"><div><strong>{p.name}</strong> <span class="small muted">→ {p.account}, {everyText(p.hours)}</span><br />
            <span class="small">{#if p.busy}{DOING[p.busy]}{:else if p.copies.length}{t('Newest copy {when}', { when: ago(Date.now() - Date.parse(p.copies[p.copies.length - 1].taken)) })}{' '}<span class="muted">· {t('{n} of {max} kept', { n: p.copies.length, max: p.keep })}</span>{:else}<span class="muted">{t('No copy yet; the first is made within a minute')}</span>{/if}</span></div>
          <span class="acts">
            {#if !p.started}<button class="ui-btn sm" disabled={!!p.busy} onclick={() => run(standby.copy(p.machine), t('{name} is copied', { name: p.name }))}>{t('Copy now')}</button>{/if}
            <button class="ui-btn sm" disabled={!!p.busy} onclick={() => editPlan(p)}>{t('Change')}</button>
            {#if !p.started}
              <ConfirmButton label={t('Delete')} confirm={t('Delete the copies in the cloud too?')} failure={t('Not done')} run={() => run(standby.removePlan(p.machine), t('The copies are deleted'))} />
              {#if p.copies.length && !p.busy}<ConfirmButton label={t('Start there')} confirm={t('Start a machine in the cloud? It costs money')} failure={t('Not done')} run={() => run(standby.start(p.machine), t('{name} runs in the cloud', { name: p.name }))} />{/if}
            {/if}
          </span></div>
        {#if p.problem}<div class="ui-error-box">{t('The last copy failed: {why}', { why: p.problem })}</div>{/if}
        {#if p.started}<div class="runs">
          <p><span class="dot up"></span> {#if p.started.id}<a href={pageOf(p.account, p.started)} onclick={router.link}>{p.started.name}</a>{:else}{p.started.name}{/if} {t('runs in the cloud')}{#if p.started.address} · <span class="mono">{p.started.address}</span>{/if} · {cost(p.started)}</p>
          <p class="small muted">{t('No copies are made meanwhile. To bring back what changed there: switch it off on its page and choose “Copy here”. Then delete it.')}</p>
          <ConfirmButton label={t('Delete it there')} confirm={t('What was written there is lost')} failure={t('Not done')} run={() => run(standby.end(p.machine), t('The machine in the cloud is deleted'))} />
        </div>{/if}
      </section>
    {:else}{#if s.accounts.length}<div class="ui-panel card"><p>{t('No machine has copies in a cloud yet. VirtoMir sends one regularly and keeps the newest; a click starts it there. If this host itself is lost, any VirtoMir with the same account finds the copies among the images of a new machine.')}</p></div>{/if}{/each}
  {:else if s}
    {#each s.rules as r (r.id)}
      <section class="ui-panel card">
        <div class="bar"><div><strong>{r.name}</strong> {#if !r.on}<span class="pill">{t('off')}</span>{/if} <span class="small muted">→ {r.account}, {r.size}</span><br />
            <span class="small">{r.metric === 'cpu' ? t('Processor') : t('Memory')}: {r.known ? `${Math.round(r.now)} %` : '?'}{' '}<span class="muted">· {t('above {a} % for {n} minutes: one more, at most {max}; below {b} %: one less', { a: r.above, b: r.below, n: r.minutes, max: r.max })}</span></span></div>
          <span class="acts"><button class="ui-btn sm" onclick={() => editRule(r)}>{t('Change')}</button><ConfirmButton label={t('Delete')} confirm={t('Delete it with its machines in the cloud?')} failure={t('Not done')} run={() => run(standby.removeRule(r.id), t('The rule is deleted'))} /></span></div>
        {#if r.problem}<div class="ui-error-box">{r.problem}</div>{/if}
        {#each r.out as m (m.name)}<p class="small"><span class="dot" class:up={!!m.id && !m.going} class:warn={!m.id || m.going}></span> {#if m.id}<a href={pageOf(r.account, m)} onclick={router.link}>{m.name}</a>{:else}{m.name}{/if} {m.going ? t('being deleted') : !m.id ? t('being made') : ''} <span class="mono">{m.address ?? ''}</span> <span class="muted">{cost(m)}</span></p>{/each}
      </section>
    {:else}{#if s.accounts.length}<div class="ui-panel card"><p>{t('No rules yet. A rule makes machines in the cloud while this host, or some of its machines, have too much to do, and deletes them afterwards.')}</p></div>{/if}{/each}
  {/if}
</div>

<Dialog open={!!plan} title={plan?.isNew ? t('Protect a machine') : t('Change the plan')} onclose={() => (plan = null)}>
  {#if plan}<form class="deck-form" id="standby-plan" onsubmit={savePlan}>
    {#if plan.isNew}<label>{t('Machine')}<select class="ui-input" bind:value={plan.machine} required>{#each free as d (d.uuid)}<option value={d.uuid}>{d.name}</option>{/each}</select></label>{/if}
    <label>{t('Cloud account')}<select class="ui-input" bind:value={plan.account} required>{#each places as a (a.name)}<option value={a.name}>{a.name}</option>{/each}</select></label>
    <div class="row"><label>{t('A copy')}<select class="ui-input" bind:value={plan.hours}>{#each EVERY as [h, label] (h)}<option value={h}>{label}</option>{/each}{#if !EVERY.some((x) => x[0] === plan?.hours)}<option value={plan.hours}>{everyText(plan.hours)}</option>{/if}</select></label>
      <label>{t('Copies kept')}<input class="ui-input" type="number" min="1" max="30" bind:value={plan.keep} required /></label></div>
    <p class="hint">{places.find((a) => a.name === plan?.account)?.kind === 'aws' ? t('After the first copy only what changed is sent. The cloud charges for the space the copies take.') : t('Every copy sends the whole machine. The cloud charges for the space the copies take.')}</p>
    <label>{t('Ports to open there')}<input class="ui-input mono" bind:value={plan.ports} placeholder="80,443" /><span class="hint">{t('For everybody, once it is started. SSH is always open.')}</span></label>
    <details><summary>{t('More')}</summary><label>{t('Size in the cloud')}<input class="ui-input mono" bind:value={plan.size} placeholder="t3.medium" /><span class="hint">{t('Empty: the cheapest that is large enough.')}</span></label></details>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (plan = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="standby-plan" disabled={busy || !plan?.machine || !plan.account}>{t('Save')}</button>{/snippet}
</Dialog>

<Dialog open={!!rule} title={rule?.id ? t('Change the rule') : t('New rule')} width={640} onclose={() => (rule = null)}>
  {#if rule}<form class="deck-form" id="standby-rule" onsubmit={saveRule}>
    <label>{t('Name')}<input class="ui-input" bind:value={rule.name} placeholder={t('Shop')} maxlength="60" required /></label>
    <div class="row"><label>{t('Watch')}<select class="ui-input" bind:value={rule.metric}><option value="cpu">{t('Processor')}</option><option value="memory">{t('Memory')}</option></select></label>
      <label>{t('of')}<select class="ui-input" value={rule.machines[0] ?? ''} onchange={(e) => (rule!.machines = e.currentTarget.value ? [e.currentTarget.value] : [])}><option value="">{t('the whole host')}</option>{#each domains as d (d.uuid)}<option value={d.uuid}>{d.name}</option>{/each}</select></label></div>
    <div class="row"><label>{t('One more above (%)')}<input class="ui-input" type="number" min="11" max="99" bind:value={rule.above} required /></label>
      <label>{t('One less below (%)')}<input class="ui-input" type="number" min="1" max={rule.above - 10} bind:value={rule.below} required /></label>
      <label>{t('For minutes')}<input class="ui-input" type="number" min="1" max="240" bind:value={rule.minutes} required /></label></div>
    <label>{t('Cloud account')}<select class="ui-input" bind:value={rule.account} onchange={() => offer(true)}>{#each s?.accounts ?? [] as a (a.name)}<option value={a.name}>{a.name}</option>{/each}</select></label>
    {#if options}
      <div class="row"><label>{t('Region')}<select class="ui-input" bind:value={rule.region} onchange={() => offer(false)}>{#each options.groups as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label>
        <label>{t('Network')}<select class="ui-input" bind:value={rule.network}>{#each options.networks as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select></label></div>
      <label>{t('Size')}<select class="ui-input" bind:value={rule.size} onchange={fitImage}>{#each options.sizes ?? [] as x (x.name)}<option value={x.name}>{x.name} · {t('{n} CPUs', { n: x.vcpus })}, {formatBytes(x.memoryMiB * 1048576)}{x.monthly ? ` · ${t('{price} a month', { price: price(x.monthly, options.currency) })}` : ''}</option>{/each}</select></label>
      <label>{t('Image')}<select class="ui-input" bind:value={rule.image} required>{#each images as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select><span class="hint">{t('One that has your application in it and starts it by itself, like a copy of a machine from here. Nothing is installed on it.')}</span></label>
      <label>{t('Public SSH key')}<input class="ui-input mono" bind:value={rule.sshKey} placeholder="ssh-ed25519 AAAA…" spellcheck="false" /></label>
    {:else if !formError}<p class="hint">{t('Loading…')}</p>{/if}
    <div class="row"><label>{t('Machines at most')}<input class="ui-input" type="number" min="1" max="20" bind:value={rule.max} required />{#if most}<span class="hint">{t('All of them together cost at most {price} a month.', { price: most })}</span>{/if}</label>
      <label>{t('They work for')}<select class="ui-input" bind:value={rule.service}><option value="">{t('nothing: I do that myself')}</option>{#each s?.services ?? [] as x (x.id)}<option value={x.id}>{x.name}</option>{/each}</select></label>
      {#if rule.service}<label>{t('Port')}<input class="ui-input" type="number" min="1" max="65535" bind:value={rule.port} required /></label>{/if}</div>
    {#if !s?.services.length}<p class="hint">{t('A TCP service under Connections spreads work over machines; a rule can add its machines to one.')}</p>{/if}
    <label class="check"><input type="checkbox" bind:checked={rule.on} /> {t('On. Switched off, its machines are deleted')}</label>
    {#if formError}<div class="ui-error-box">{formError}</div>{/if}
  </form>{/if}
  {#snippet footer()}<button class="ui-btn" onclick={() => (rule = null)}>{t('Cancel')}</button><button class="ui-btn primary" type="submit" form="standby-rule" disabled={busy || !options || !rule?.image}>{t('Save')}</button>{/snippet}
</Dialog>

<style>
  .acts {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }
  section.card {
    margin-bottom: 16px;
  }
  .runs {
    margin-top: 10px;
    padding-top: 10px;
    border-top: 1px solid var(--border);
  }
</style>
