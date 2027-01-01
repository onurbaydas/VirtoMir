<script lang="ts">
  // Electricity: what the hosts draw, which machine causes it, what it costs (docs/energy.md).
  import { untrack } from 'svelte'
  import Zap from '@lucide/svelte/icons/zap'
  import { errorText } from '../api'
  import { cluster } from '../cluster.svelte'
  import { co2, cost, energy, kWh, together, type EnergySettings, type EnergySettingsView, type HostEnergy, type PowerSource } from '../energy'
  import { t } from '../i18n.svelte'
  import { session } from '../session.svelte'
  import { toasts } from '../toast.svelte'

  const SOURCE: Record<PowerSource, string> = {
    '': t('nothing here can be read'),
    bmc: t('measured by the BMC'),
    meter: t('measured by the mainboard'),
    platform: t('measured by the processor for the whole board'),
    parts: t('processor, memory and graphics cards only'),
    estimate: t('worked out from the load'),
  }
  const CURRENCIES = ['EUR', 'USD', 'GBP', 'TRY', 'CHF', 'BRL', 'INR', 'PLN', 'SEK', 'RUB', 'JPY']
  const TOP = 8

  let hosts = $state<HostEnergy[]>([])
  let failed = $state<string[]>([])
  let set = $state<EnergySettingsView | null>(null)
  let form = $state<EnergySettings | null>(null)
  let month = $state('')
  let error = $state('')
  let saving = $state(false)
  let all = $state(false)
  let admin = $derived(session.can('admin'))
  let sum = $derived(together(hosts))
  let months = $derived([...new Set(hosts.flatMap((h) => h.months))].sort().reverse())
  let top = $derived(Math.max(...sum.days.map((d) => d.kWh), 0.001))
  let partly = $derived(hosts.filter((h) => !h.whole))
  let any = $derived(hosts.some((h) => h.source || h.kWh > 0))
  let who = $derived(cluster.members.map((m) => `${m.id}${m.reachable}`).join())
  // What the room adds is paid too.
  const paid = (k: number) => k * (set?.overhead ?? 1) * (set?.pricePerKWh ?? 0)

  async function load() {
    const got: HostEnergy[] = []
    try {
      const res = await cluster.everywhere(async (h) => void got.push(await energy.month(month, h)))
      hosts = got.sort((a, b) => a.host.localeCompare(b.host))
      failed = res.filter((r) => r.error).map((r) => `${r.host}: ${r.error}`)
      set = await energy.settings()
      form ??= edit(set)
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  function edit(s: EnergySettingsView): EnergySettings {
    const f: EnergySettings = { pricePerKWh: s.pricePerKWh, currency: s.currency, country: s.country ?? '', gramsPerKWh: s.gramsPerKWh, overhead: s.overhead, hosts: {} }
    for (const h of hosts) f.hosts[h.hostId] = { ...(s.hosts[h.hostId] ?? { idle: 0, full: 0 }) }
    for (const [id, v] of Object.entries(s.hosts)) f.hosts[id] ??= { ...v }
    return f
  }
  $effect(() => {
    void month
    void who
    untrack(() => void load())
    const timer = setInterval(() => void load(), 60_000)
    return () => clearInterval(timer)
  })

  async function save() {
    if (!form) return
    saving = true
    try {
      const num = (v: unknown) => Number(v) || 0
      set = await energy.save({
        ...form, pricePerKWh: num(form.pricePerKWh), gramsPerKWh: num(form.gramsPerKWh), overhead: num(form.overhead) || 1,
        hosts: Object.fromEntries(Object.entries(form.hosts).map(([id, h]) => [id, { idle: num(h.idle), full: num(h.full) }])),
      })
      form = edit(set)
      toasts.push({ kind: 'info', title: t('Energy settings saved') })
    } catch (e) {
      toasts.push({ kind: 'error', title: t('Not saved'), detail: errorText(e) })
    }
    saving = false
  }
</script>

{#if error}
  <div class="ui-error-box">{error}</div>
{:else if set && (any || admin)}
  <section class="ui-panel card">
    <header>
      <h3><Zap size={16} /> {t('Electricity')}</h3>
      {#if months.length > 1}
        <select class="ui-input" bind:value={month} aria-label={t('Month')}>
          {#each months as m, i (m)}<option value={i ? m : ''}>{m}</option>{/each}
        </select>
      {/if}
    </header>
    {#if any}
      <div class="facts">
        <div><b>{Math.round(sum.watts)} W</b><span>{t('now')}</span></div>
        <div><b>{kWh(sum.kWh)}</b><span>{t('in this month')}</span></div>
        {#if set.pricePerKWh}<div><b>{cost(paid(sum.kWh), set)}</b><span>{t('costs')}</span></div>{/if}
        {#if set.grams}<div><b>{co2(sum.kWh, set)}</b><span>CO₂</span></div>{/if}
      </div>
      {#if sum.days.length > 1}
        <div class="bars" role="img" aria-label={t('kWh per day')}>
          {#each sum.days as d (d.date)}<i style:height="{Math.max(2, (d.kWh / top) * 100)}%" title="{d.date}: {kWh(d.kWh)}"></i>{/each}
        </div>
      {/if}
    {:else}
      <p class="muted">{t('No sensor of this host can be read (that is normal inside a virtual machine). Enter what the host draws below and VirtoMir works it out from the load.')}</p>
    {/if}

    <div class="wrap">
      <table class="t">
        <thead><tr><th>{t('Host')}</th><th>{t('Now')}</th><th>kWh</th>{#if set.pricePerKWh}<th>{t('Cost')}</th>{/if}<th>{t('Where it comes from')}</th></tr></thead>
        <tbody>
          {#each hosts as h (h.hostId)}
            <tr><td>{h.host}</td><td class="num">{h.source ? `${Math.round(h.watts)} W` : '—'}</td><td class="num">{kWh(h.kWh)}</td>
              {#if set.pricePerKWh}<td class="num">{cost(paid(h.kWh), set)}</td>{/if}
              <td class="muted">{SOURCE[h.source]}</td></tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#each failed as f (f)}<p class="muted small">{f}</p>{/each}

    {#if sum.machines.length}
      <h4>{t('Which machine causes it')}</h4>
      <div class="wrap">
        <table class="t">
          <thead><tr><th>{t('Machine')}</th><th>{t('Host')}</th><th>{t('Now')}</th><th>kWh</th>{#if set.pricePerKWh}<th>{t('Cost')}</th>{/if}{#if set.grams}<th>CO₂</th>{/if}</tr></thead>
          <tbody>
            {#each all ? sum.machines : sum.machines.slice(0, TOP) as m (m.uuid)}
              <tr><td>{m.name}{#if m.gone} <span class="muted small">{t('(gone)')}</span>{/if}</td><td>{m.host}</td><td class="num">{m.watts ? `${m.watts.toFixed(m.watts < 10 ? 1 : 0)} W` : '—'}</td>
                <td class="num">{kWh(m.kWh)}</td>{#if set.pricePerKWh}<td class="num">{cost(paid(m.kWh), set)}</td>{/if}{#if set.grams}<td class="num">{co2(m.kWh, set)}</td>{/if}</tr>
            {/each}
          </tbody>
        </table>
      </div>
      {#if sum.machines.length > TOP}<button class="ui-btn sm ghost" onclick={() => (all = !all)}>{all ? t('Show fewer') : t('Show all {n}', { n: sum.machines.length })}</button>{/if}
      <p class="muted small">{t('What a host draws with nothing to do is shared out by memory, what the load adds by CPU time. The rest is the host itself.')}</p>
    {/if}

    {#if admin && form}
      <details open={!any}>
        <summary>{t('Price, CO₂ and hosts without a sensor')}</summary>
        <div class="grid">
          <label class="ui-field"><span class="label">{t('Price of a kWh')}</span><input class="ui-input" type="number" min="0" step="any" bind:value={form.pricePerKWh} /></label>
          <label class="ui-field"><span class="label">{t('Currency')}</span>
            <select class="ui-input" bind:value={form.currency}>{#each CURRENCIES.includes(form.currency) ? CURRENCIES : [form.currency, ...CURRENCIES] as c (c)}<option>{c}</option>{/each}</select></label>
          <label class="ui-field"><span class="label">{t('Electricity of')}</span>
            <select class="ui-input" bind:value={form.country}>
              <option value="">{t('no country: no CO₂')}</option>
              {#each set.countries as c (c.code)}<option value={c.code}>{c.name} · {c.grams} g/kWh ({c.year})</option>{/each}
            </select></label>
          <label class="ui-field"><span class="label">{t('CO₂ of your own tariff (g/kWh)')}</span><input class="ui-input" type="number" min="0" step="any" bind:value={form.gramsPerKWh} />
            <span class="hint">{t('0 takes the value of the country.')}</span></label>
          <label class="ui-field"><span class="label">{t('Cooling and the room (PUE)')}</span><input class="ui-input" type="number" min="1" max="5" step="0.05" bind:value={form.overhead} />
            <span class="hint">{t('1 adds nothing; 1.5 adds half as much again to cost and CO₂.')}</span></label>
        </div>
        {#each partly as h (h.hostId)}
          {#if form.hosts[h.hostId]}
            <div class="grid host">
              <p><b>{h.host}</b><br /><span class="muted small">{t('Its sensors do not cover all of it. Enter what a power meter or the data sheet says.')}</span></p>
              <label class="ui-field"><span class="label">{t('With nothing to do (W)')}</span><input class="ui-input" type="number" min="0" bind:value={form.hosts[h.hostId].idle} /></label>
              <label class="ui-field"><span class="label">{t('Under full load (W)')}</span><input class="ui-input" type="number" min="0" bind:value={form.hosts[h.hostId].full} /></label>
            </div>
          {/if}
        {/each}
        <button class="ui-btn primary" disabled={saving} onclick={save}>{saving ? t('Saving…') : t('Save settings')}</button>
      </details>
    {/if}
  </section>
{/if}

<style>
  header { display: flex; justify-content: space-between; align-items: center; gap: 12px; }
  h3 { display: flex; align-items: center; gap: 6px; }
  h4 { margin: 16px 0 6px; font-size: 13px; }
  header select { width: auto; }
  .facts { display: flex; flex-wrap: wrap; gap: 12px 32px; margin: 8px 0 14px; }
  .facts div { display: flex; flex-direction: column; }
  .facts b { font-size: 22px; font-variant-numeric: tabular-nums; }
  .facts span { color: var(--text-2); font-size: 12px; }
  .bars { display: flex; align-items: flex-end; gap: 3px; height: 72px; margin-bottom: 14px; border-bottom: 1px solid var(--border); }
  .bars i { flex: 1; max-width: 28px; background: var(--accent); }
  .wrap { overflow-x: auto; }
  .num { font-variant-numeric: tabular-nums; white-space: nowrap; }
  details { margin-top: 14px; }
  summary { cursor: pointer; font-weight: 600; margin-bottom: 10px; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(190px, 1fr)); gap: 12px; margin-bottom: 12px; }
  .host { border-top: 1px solid var(--border); padding-top: 10px; }
  p { margin: 0 0 6px; }
  .hint { color: var(--text-2); font-size: 12px; }
</style>
