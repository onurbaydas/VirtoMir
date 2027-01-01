<script lang="ts">
  // Storage rules: what machines' disks must be like and what breaks that, moves between fast
  // and slow pools, disks that slow others down, and the keys of encrypted disks.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import { errorText, type Job } from '../api'
  import { t } from '../i18n.svelte'
  import { track } from '../jobs'
  import { machineHref, router } from '../router.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'
  import { TIERS } from '../storageeff'
  import { demands, problemText, ruleProblem, storageRules, type Mode, type Rule, type RulesView, type Settings, type Verdict, type Violation } from '../storagepolicy'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'
  import DiskKeysPanel from '../components/DiskKeysPanel.svelte'

  let { tab = '' }: { tab?: string } = $props()
  let admin = $derived(session.can('admin'))
  let TABS = $derived([
    { key: 'rules', label: t('Rules') },
    { key: 'tiers', label: t('Busy and idle disks') },
    { key: 'neighbours', label: t('Slowed neighbours') },
    ...(admin ? [{ key: 'keys', label: t('Encryption keys') }] : []),
  ])
  let shown = $derived(TABS.some((x) => x.key === tab) ? tab : 'rules')
  const go = (k: string) => router.navigate(`/storage-rules${k === 'rules' ? '' : '#' + k}`, { replace: true })

  let v = $state<RulesView | null>(null)
  let error = $state('')
  let set = $state<Settings | null>(null)
  async function load() {
    try {
      v = await storageRules.view()
      set ??= structuredClone($state.snapshot(v.settings)) as Settings
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    const iv = setInterval(load, 15_000)
    return () => clearInterval(iv)
  })
  const why = (e: unknown) => toasts.push({ kind: 'error', title: t('Could not do it'), detail: errorText(e) })

  let broken = $derived((v?.verdicts ?? []).filter((x) => x.violations?.length))
  let machines = $derived([...new Map((v?.disks ?? []).map((d) => [d.machine, d.name]))].sort((a, b) => a[1].localeCompare(b[1])))
  const ruleOf = (machine: string, target = '') => v?.assignments.find((a) => a.machine.toLowerCase() === machine.toLowerCase() && (a.target ?? '') === target)?.rule ?? ''

  async function assign(machine: string, target: string, rule: string) {
    try {
      await storageRules.assign({ machine, target: target || undefined, rule })
    } catch (e) {
      why(e)
    }
    void load()
  }
  function follow(job: Job | undefined) {
    if (job?.id) track(job, { success: t('The disk is moved'), onSuccess: load })
    else toasts.push({ kind: 'info', title: t('Corrected') })
    void load()
  }
  const fixLabel = (x: Violation) => (x.fix?.action === 'move' ? t('Move to {pool}', { pool: x.fix.pool ?? '' }) : t('Set the limit'))
  const fix = async (d: Verdict, x: Violation) => follow(await storageRules.fix(d.machine, d.target, x.kind))

  // ---- Rule editor -------------------------------------------------------------------------
  let form = $state<(Omit<Rule, 'id'> & { id?: string; pools: string[] }) | null>(null)
  let busy = $state(false)
  let formError = $state('')
  let missing = $derived(form ? ruleProblem(form) : '')
  const edit = (r?: Rule) => {
    formError = ''
    form = r ? { ...r, pools: [...(r.pools ?? [])], tier: r.tier ?? '' } : { name: '', copies: 0, encrypted: false, pools: [], tier: '' }
  }
  async function save() {
    if (!form) return
    busy = true
    formError = ''
    try {
      const n = (x?: number | null) => Math.max(0, Math.round(x || 0))
      await storageRules.save({ ...form, copies: n(form.copies), maxIops: n(form.maxIops), maxMBps: n(form.maxMBps), minIops: n(form.minIops) })
      form = null
      void load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }

  // ---- Settings ----------------------------------------------------------------------------
  const MODES: { key: Mode; label: string }[] = [
    { key: 'off', label: t('Off') },
    { key: 'propose', label: t('Only propose') },
    { key: 'auto', label: t('By itself') },
  ]
  async function saveSettings() {
    if (!set) return
    busy = true
    try {
      const s = $state.snapshot(set) as Settings
      for (const k of Object.keys(s.copies)) s.copies[k] = Math.round(s.copies[k] || 0)
      set = structuredClone(await storageRules.settings(s))
      toasts.push({ kind: 'info', title: t('Saved') })
      void load()
    } catch (e) {
      why(e)
    } finally {
      busy = false
    }
  }
  const hour = (h: number) => `${String(h).padStart(2, '0')}:00`
  const EVENT = { limit: t('limited'), release: t('limit taken back'), proposal: t('proposal'), move: t('moved'), error: t('failed') }
</script>

{#snippet modeRow(get: () => Mode, put: (m: Mode) => void)}
  <label class="ui-field"><span>{t('What VirtoMir does')}</span>
    <select class="ui-input" value={get()} disabled={!admin} onchange={(e) => put(e.currentTarget.value as Mode)}>
      {#each MODES as m (m.key)}<option value={m.key}>{m.label}</option>{/each}
    </select>
  </label>
{/snippet}
{#snippet saveRow()}
  <div><button class="ui-btn primary sm" disabled={!admin || busy} title={admin ? '' : session.why('admin')} onclick={saveSettings}>{t('Save')}</button></div>
{/snippet}
{#snippet events(kinds: string[])}
  {@const mine = (v?.events ?? []).filter((e) => kinds.includes(e.kind))}
  {#if mine.length}
    <h3>{t('What happened')}</h3>
    <table class="t"><tbody>
      {#each mine.slice(0, 50) as e, i (i)}
        <tr><td class="when">{new Date(e.time).toLocaleString()}</td><td><span class="pill" class:drop={e.kind === 'error'} class:warn={e.kind === 'limit'}>{EVENT[e.kind]}</span></td><td>{e.name} <span class="mono">{e.target}</span></td><td>{e.text}</td></tr>
      {/each}
    </tbody></table>
  {/if}
{/snippet}

<div class="deck page">
  <header class="page-head">
    <div>
      <h1>{t('Storage rules')}</h1>
      <p class="lead">{t('Say what the disks of a machine must be like; VirtoMir shows what does not fit and corrects it. It also finds disks that belong on faster or cheaper storage, and disks that slow others down.')}</p>
    </div>
  </header>
  <div class="tabs" role="tablist">
    {#each TABS as x (x.key)}<button role="tab" aria-selected={shown === x.key} class:on={shown === x.key} onclick={() => go(x.key)}>{x.label}</button>{/each}
  </div>
  {#if error}<div class="ui-error-box">{error}</div>{/if}

  {#if shown === 'keys'}
    <DiskKeysPanel />
  {:else if v && set}
    {#if shown === 'rules'}
      <div class="bar">
        <p class="muted">{broken.length ? t('Disks that do not meet their rule: {n}', { n: broken.length }) : v.verdicts.length ? t('Every disk with a rule meets it.') : t('No machine has a rule yet.')}</p>
        <div class="right"><button class="ui-btn primary sm" disabled={!admin} title={admin ? '' : session.why('admin')} onclick={() => edit()}><Plus size={14} /> {t('New rule')}</button></div>
      </div>
      {#each broken as d (d.machine + d.target)}
        <div class="card ui-panel">
          <div class="card-head"><strong><a href={machineHref(d.machine)}>{d.name}</a> <span class="mono">{d.target}</span></strong><span class="tag">{d.ruleName}</span></div>
          {#each d.violations ?? [] as x (x.kind)}
            <div class="fixrow">
              <span>{problemText(d, x, v.rules.find((r) => r.id === d.rule))}</span>
              {#if x.fix?.action === 'encrypt'}<a class="ui-btn sm" href={machineHref(d.machine) + '#hardware'}>{t('Encrypt it on its page')}</a>
              {:else if x.fix}<ConfirmButton label={fixLabel(x)} confirm={x.fix.action === 'move' ? t('Move it now') : t('Set it now')} disabled={!admin} run={() => fix(d, x)} failure={t('Could not do it')} />
              {:else if x.kind !== 'unknown'}<span class="muted small">{t('No started pool with image files here meets the whole rule and has room.')}</span>{/if}
            </div>
          {/each}
        </div>
      {/each}

      {#if v.rules.length}
        <h3>{t('Rules')}</h3>
        {#each v.rules as r (r.id)}
          <div class="card ui-panel">
            <div class="card-head">
              <strong>{r.name}</strong>
              {#each demands(r) as d (d)}<span class="tag">{d}</span>{/each}
              {#if admin}<div class="right"><button class="ui-btn sm" onclick={() => edit(r)}>{t('Edit')}</button><ConfirmButton label={t('Delete')} confirm={t('Delete the rule')} run={async () => { await storageRules.remove(r.id); void load() }} failure={t('Could not do it')} /></div>{/if}
            </div>
          </div>
        {/each}
        <h3>{t('Which machine has which rule')}</h3>
        <table class="t">
          <thead><tr><th>{t('Machine')}</th><th>{t('Rule')}</th><th>{t('Single disks')}</th></tr></thead>
          <tbody>
            {#each machines as [id, name] (id)}
              {@const disks = v.disks.filter((d) => d.machine === id)}
              <tr>
                <td><a href={machineHref(id)}>{name}</a></td>
                <td><select class="ui-input" aria-label={t('Rule of {name}', { name })} disabled={!admin} value={ruleOf(id)} onchange={(e) => assign(id, '', e.currentTarget.value)}><option value="">{t('none')}</option>{#each v.rules as r (r.id)}<option value={r.id}>{r.name}</option>{/each}</select></td>
                <td><div class="disks">
                  {#if disks.length > 1}
                    {#each disks as d (d.target)}
                      <label><span class="mono">{d.target}</span> <select class="ui-input" disabled={!admin} value={ruleOf(id, d.target)} onchange={(e) => assign(id, d.target, e.currentTarget.value)}><option value="">{t('as the machine')}</option>{#each v.rules as r (r.id)}<option value={r.id}>{r.name}</option>{/each}</select></label>
                    {/each}
                  {/if}
                </div></td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}

      <h3>{t('Copies each pool keeps')}</h3>
      <p class="muted small">{t('How many copies of the data the storage below a pool keeps (a mirror: 2). VirtoMir cannot see this by itself; 0 means not known.')}</p>
      <div class="copies">
        {#each v.pools as p (p.name)}
          <label class="ui-field"><span>{p.name}</span><input class="ui-input" type="number" min="0" max="10" disabled={!admin} value={set.copies[p.name] ?? 0} oninput={(e) => (set!.copies[p.name] = Number(e.currentTarget.value))} /></label>
        {/each}
      </div>
      {@render saveRow()}
    {:else if shown === 'tiers'}
      <p class="muted">{t('Disks that were busy for days belong on fast pools, idle ones on cheap pools. Pools get their tier (nvme, ssd, hdd) on the Storage page. Machines keep running while a disk moves.')}</p>
      {#each v.moves as m (m.machine + m.target)}
        <div class="card ui-panel fixrow">
          <span><a href={machineHref(m.machine)}>{m.name}</a> <span class="mono">{m.target}</span>: {m.from} → {m.to} <span class="tag">{m.tier}</span>
            <span class="muted small">{t('{avg} IOPS on average, {peak} at most', { avg: Math.round(m.heat.average), peak: Math.round(m.heat.peak) })}</span></span>
          <ConfirmButton label={t('Move to {pool}', { pool: m.to })} confirm={t('Move it now')} disabled={!admin} run={async () => follow(await storageRules.move(m.machine, m.target))} failure={t('Could not do it')} />
        </div>
      {:else}
        <p class="muted">{t('Nothing to move. It takes some days of history, and pools of at least two tiers.')}</p>
      {/each}
      <div class="card ui-panel form">
        {@render modeRow(() => set!.tiering.mode, (m) => (set!.tiering.mode = m))}
        <div class="row">
          <label class="ui-field"><span>{t('Days looked at')}</span><input class="ui-input" type="number" min="1" max="7" disabled={!admin} bind:value={set.tiering.days} /></label>
          <label class="ui-field"><span>{t('Busy from (IOPS)')}</span><input class="ui-input" type="number" min="1" disabled={!admin} bind:value={set.tiering.hotIops} /></label>
          <label class="ui-field"><span>{t('Idle up to (IOPS)')}</span><input class="ui-input" type="number" min="0" disabled={!admin} bind:value={set.tiering.coldIops} /></label>
        </div>
        {#if set.tiering.mode === 'auto'}
          <div class="row">
            <label class="ui-field"><span>{t('Move from')}</span><select class="ui-input" disabled={!admin} bind:value={set.tiering.from}>{#each Array(24) as _, h (h)}<option value={h}>{hour(h)}</option>{/each}</select></label>
            <label class="ui-field"><span>{t('until')}</span><select class="ui-input" disabled={!admin} bind:value={set.tiering.to}>{#each Array(24) as _, h (h)}<option value={h}>{hour(h)}</option>{/each}</select></label>
            <label class="ui-field"><span>{t('Disks a day')}</span><input class="ui-input" type="number" min="1" max="50" disabled={!admin} bind:value={set.tiering.perNight} /></label>
            <label class="ui-field"><span>{t('Then it stays for (days)')}</span><input class="ui-input" type="number" min="1" max="365" disabled={!admin} bind:value={set.tiering.restDays} /></label>
          </div>
        {/if}
        {@render saveRow()}
      </div>
      {@render events(['move'])}
    {:else}
      <p class="muted">{t('When one disk does most of the work of a pool and the others there wait much longer than usual, it can be limited for a while. Its own limits come back afterwards, and a restart of the machine lifts the temporary one too.')}</p>
      {#each v.limits as l (l.machine + l.target)}
        <div class="card ui-panel">
          <div class="card-head"><strong><a href={machineHref(l.machine)}>{l.name}</a> <span class="mono">{l.target}</span></strong><span class="pill warn">{l.limit.totalIopsSec ? t('at most {n} IOPS', { n: l.limit.totalIopsSec }) : t('at most {n} MB/s', { n: Math.round((l.limit.totalBytesSec ?? 0) / 1e6) })}</span>
            <div class="right"><ConfirmButton label={t('Take the limit back')} confirm={t('Take it back now')} disabled={!admin} run={async () => { await storageRules.release(l.machine, l.target); void load() }} failure={t('Could not do it')} /></div></div>
          <p class="small">{l.reason}</p>
        </div>
      {/each}
      <div class="card ui-panel form">
        {@render modeRow(() => set!.noisy.mode, (m) => (set!.noisy.mode = m))}
        <div class="row">
          <label class="ui-field"><span>{t('Others wait at least (ms)')}</span><input class="ui-input" type="number" min="1" disabled={!admin} bind:value={set.noisy.slowMs} /></label>
          <label class="ui-field"><span>{t('and so many times the usual')}</span><input class="ui-input" type="number" min="1.5" step="0.5" disabled={!admin} bind:value={set.noisy.factor} /></label>
          <label class="ui-field"><span>{t('for (seconds)')}</span><input class="ui-input" type="number" min="20" disabled={!admin} bind:value={set.noisy.seconds} /></label>
          <label class="ui-field"><span>{t('Limit it for at least (minutes)')}</span><input class="ui-input" type="number" min="1" disabled={!admin} bind:value={set.noisy.minutes} /></label>
        </div>
        {@render saveRow()}
      </div>
      {@render events(['limit', 'release', 'proposal', 'error'])}
    {/if}
  {:else if !error}
    <p class="muted">{t('Loading…')}</p>
  {/if}
</div>

<Dialog open={!!form} title={form?.id ? t('Edit rule') : t('New rule')} subtitle={t('Leave out what does not matter.')} width={560} onclose={() => (form = null)}>
  {#if form}
    <div class="deck-form form">
      <label class="ui-field"><span>{t('Name')}</span><input class="ui-input" bind:value={form.name} placeholder={t('Databases')} /></label>
      <div class="row">
        <label class="ui-field"><span>{t('Copies of the data')}</span><select class="ui-input" bind:value={form.copies}><option value={0}>{t('any')}</option>{#each [2, 3, 4] as n (n)}<option value={n}>{n}</option>{/each}</select></label>
        <label class="ui-field"><span>{t('Tier')}</span><select class="ui-input" bind:value={form.tier}><option value="">{t('any')}</option>{#each TIERS as x (x)}<option value={x}>{x}</option>{/each}</select></label>
      </div>
      <label class="ui-switch"><input type="checkbox" bind:checked={form.encrypted} /> {t('Disks must be encrypted')}</label>
      <fieldset><legend>{t('Allowed pools (none chosen: any)')}</legend>
        {#each v?.pools ?? [] as p (p.name)}<label class="ui-switch"><input type="checkbox" value={p.name} bind:group={form.pools} /> {p.name}</label>{/each}
      </fieldset>
      <div class="row">
        <label class="ui-field"><span>{t('At most IOPS per disk')}</span><input class="ui-input" type="number" min="0" bind:value={form.maxIops} /></label>
        <label class="ui-field"><span>{t('At most MB/s per disk')}</span><input class="ui-input" type="number" min="0" bind:value={form.maxMBps} /></label>
        <label class="ui-field"><span>{t('No limit below (IOPS)')}</span><input class="ui-input" type="number" min="0" bind:value={form.minIops} /></label>
      </div>
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </div>
  {/if}
  {#snippet footer()}
    <span class="muted">{missing}</span>
    <button class="ui-btn primary" disabled={!!missing || busy} onclick={save}>{t('Save')}</button>
  {/snippet}
</Dialog>

<style>
  .fixrow {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 8px 0;
  }
  .card.fixrow {
    padding: 12px 16px;
    margin: 10px 0;
  }
  .copies {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(150px, 1fr));
    gap: 10px;
    margin: 10px 0;
  }
  .disks {
    display: flex;
    flex-wrap: wrap;
    gap: 10px;
  }
  .when {
    white-space: nowrap;
  }
  fieldset {
    display: flex;
    flex-wrap: wrap;
    gap: 12px;
    border: 1px solid var(--border);
    border-radius: var(--radius-sm);
  }
</style>
