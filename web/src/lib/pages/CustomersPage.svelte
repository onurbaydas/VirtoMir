<script lang="ts">
  // Customers: who owns which projects, how their portal looks, what things cost and budgets.
  import '../deck.css'
  import Plus from '@lucide/svelte/icons/plus'
  import Pencil from '@lucide/svelte/icons/pencil'
  import Trash from '@lucide/svelte/icons/trash'
  import { api, errorText, type Project } from '../api'
  import { asPNG, business, money, toDecimal, toMinor, type Business, type Customer, type PriceList } from '../business'
  import { t } from '../i18n.svelte'
  import { router } from '../router.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'

  const METRIC: Record<string, string> = {
    cpu: t('Processor'), memory: t('Memory'), disk: t('Disk space'), backup: t('Backup space'), trafficOut: t('Traffic sent'), trafficIn: t('Traffic received'), gpu: t('GPU'), address: t('Public addresses'), fee: t('Monthly fee'),
  }
  const UNIT: Record<string, string> = {
    'vCPU hour': t('per vCPU and hour'), 'GiB hour': t('per GiB and hour'), 'GiB month': t('per GiB and month'), GiB: t('per GiB'), 'GPU hour': t('per GPU and hour'), 'address month': t('per address and month'), month: t('per customer and month'),
  }

  let b = $state<Business | null>(null)
  let projects = $state<Project[]>([])
  let error = $state('')
  let tab = $state<'customers' | 'prices' | 'budgets'>('customers')
  async function load() {
    try {
      b = await business.overview()
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void load()
    api.projects().then((p) => (projects = p)).catch(() => {})
  })
  const projectName = (id: string) => projects.find((p) => p.id === id)?.name ?? id
  const today = new Date().toISOString().slice(0, 10)

  let busy = $state(false)
  let formError = $state('')
  async function run(f: () => Promise<unknown>) {
    busy = true
    formError = ''
    try {
      await f()
      customer = prices = budget = null
      await load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }

  // ---- A customer --------------------------------------------------------------------------
  let customer = $state<(Customer & { picture?: File | null; dropLogo?: boolean }) | null>(null)
  function editCustomer(c?: Customer) {
    formError = ''
    customer = c ? { ...$state.snapshot(c), brand: { ...c.brand } } : { id: '', name: '', address: '', taxId: '', email: '', projects: [], discount: '0', brand: {} }
  }
  // A project has one customer: those of others are not offered.
  let free = $derived(projects.filter((p) => !b?.customers.some((c) => c.id !== customer?.id && c.projects.includes(p.id))))
  let customerProblem = $derived(
    !customer ? '' : !customer.name.trim() ? t('Give the customer a name.') : toDecimal(customer.discount) === null || Number(toDecimal(customer.discount)) > 100 ? t('The discount is a percentage from 0 to 100.') : customer.taxFree && !customer.taxNote?.trim() ? t('Say why no tax is charged; it is printed on the invoice.') : '',
  )
  const saveCustomer = () =>
    run(async () => {
      const { picture, dropLogo, ...c } = $state.snapshot(customer!) as typeof customer & object
      const saved = await business.saveCustomer({ ...c, discount: toDecimal(c.discount)! })
      if (picture) await business.saveLogo(saved.id, await asPNG(customer!.picture!))
      else if (dropLogo) await business.removeLogo(saved.id)
    })

  // ---- Prices ------------------------------------------------------------------------------
  let prices = $state<{ id: string; name: string; currency: string; versions: { from: string; prices: Record<string, string> }[] } | null>(null)
  function editPrices(l?: PriceList) {
    formError = ''
    prices = l ? $state.snapshot(l) : { id: '', name: '', currency: b?.prices[0]?.currency ?? 'EUR', versions: [{ from: today.slice(0, 8) + '01', prices: {} }] }
  }
  let pricesProblem = $derived(
    !prices ? '' : !prices.name.trim() ? t('Give the price list a name.') : prices.versions.some((v) => !v.from) ? t('Say from which day the prices hold.') : prices.versions.some((v) => Object.values(v.prices).some((p) => p !== '' && toDecimal(p) === null)) ? t('A price looks like 0.0125, with at most six digits behind the point.') : '',
  )
  const savePrices = () =>
    run(() => {
      const l = $state.snapshot(prices!)
      return business.savePrices({ ...l, versions: l.versions.map((v) => ({ from: v.from, prices: Object.fromEntries(Object.entries(v.prices).filter(([, p]) => p !== '').map(([k, p]) => [k, toDecimal(p)!])) })) })
    })

  // ---- Budgets -----------------------------------------------------------------------------
  let budget = $state<{ project: string; amount: string; digits: number; currency: string; stopOrders: boolean; old: boolean } | null>(null)
  const listOf = (project: string) => {
    const own = b?.customers.find((c) => c.projects.includes(project))?.priceList || b?.settings.priceList
    return b?.prices.find((p) => p.id === own)
  }
  let noBudget = $derived(projects.filter((p) => !b?.budgets.some((x) => x.project === p.id)))
  // Known from budgets there are; two digits otherwise, which the daemon checks again.
  const digitsOf = (project: string) => b?.budgets.find((x) => x.project === project)?.digits ?? (['JPY', 'KRW', 'ISK', 'VND', 'CLP'].includes(listOf(project)?.currency ?? '') ? 0 : ['KWD', 'BHD', 'OMR', 'JOD', 'TND'].includes(listOf(project)?.currency ?? '') ? 3 : 2)
  let budgetMinor = $derived(budget ? toMinor(budget.amount, digitsOf(budget.project)) : null)
</script>

<svelte:head><title>{t('Customers · VirtoMir')}</title></svelte:head>
<div class="deck">
  <header class="page-head">
    <div>
      <h1>{t('Customers')}</h1>
      <p class="muted">{t('Who owns which projects, what they pay, and how their portal looks.')}</p>
    </div>
    <a class="ui-btn" href={router.scoped('/invoices')} onclick={router.link}>{t('Invoices')}</a>
  </header>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if !b}
    {#if !error}<p class="muted">{t('Loading…')}</p>{/if}
  {:else}
    {#if b.damaged}<div class="ui-error-box">{t('Issued documents do not add up: {why}', { why: b.damaged })}</div>{/if}
    {#if b.warning}<div class="ui-error-box">{b.warning}</div>{/if}
    <div class="tabs">
      <button class:on={tab === 'customers'} onclick={() => (tab = 'customers')}>{t('Customers')}</button>
      <button class:on={tab === 'prices'} onclick={() => (tab = 'prices')}>{t('Price lists')}</button>
      <button class:on={tab === 'budgets'} onclick={() => (tab = 'budgets')}>{t('Budgets')}</button>
    </div>
    {#if tab === 'customers'}
      <div class="bar"><p class="muted">{t('The members of a project are the people of its customer. They see only its machines.')}</p><button class="ui-btn primary" onclick={() => editCustomer()}><Plus size={14} /> {t('New customer')}</button></div>
      <div class="grid">
        {#each b.customers as c (c.id)}
          <section class="ui-panel card">
            <h3>{c.name}</h3>
            <dl>
              <dt>{t('Projects')}</dt><dd>{c.projects.map(projectName).join(', ') || t('none yet')}</dd>
              <dt>{t('Prices')}</dt><dd>{b.prices.find((p) => p.id === (c.priceList || b!.settings.priceList))?.name ?? t('none yet')}{#if c.discount !== '0'}{' '}{t('less {n} %', { n: c.discount })}{/if}</dd>
              {#if c.brand.domain}<dt>{t('Portal')}</dt><dd class="mono">{c.brand.domain}</dd>{/if}
            </dl>
            <div class="right">
              <button class="ui-btn sm ghost" onclick={() => editCustomer(c)}><Pencil size={13} /> {t('Edit')}</button>
              <ConfirmButton label={t('Delete')} icon={Trash} confirm={t('Delete; projects and invoices stay')} run={async () => { await business.removeCustomer(c.id); await load() }} />
            </div>
          </section>
        {:else}<p class="muted">{t('No customers yet. Make a project for each, then name its customer here.')}</p>{/each}
      </div>
    {:else if tab === 'prices'}
      <div class="bar"><p class="muted">{t('Usage is metered every minute in UTC. What has no price is free. A machine that is off pays for its disks only.')}</p><button class="ui-btn primary" onclick={() => editPrices()}><Plus size={14} /> {t('New price list')}</button></div>
      <div class="grid">
        {#each b.prices as l (l.id)}
          {@const now = l.versions.findLast((v) => v.from <= today) ?? l.versions[0]}
          <section class="ui-panel card">
            <h3>{l.name} <span class="tag">{l.currency}</span>{#if l.id === b.settings.priceList}<span class="tag">{t('usual')}</span>{/if}</h3>
            <dl>{#each b.metrics.filter((m) => now.prices[m.id] && now.prices[m.id] !== '0') as m (m.id)}<dt>{METRIC[m.id]}</dt><dd>{now.prices[m.id]} <span class="muted">{UNIT[m.unit]}</span></dd>{:else}<dt class="muted">{t('Everything is free')}</dt><dd></dd>{/each}</dl>
            {#if l.versions.length > 1}<p class="muted small">{t('New prices on: {days}', { days: l.versions.map((v) => v.from).join(', ') })}</p>{/if}
            <div class="right">
              <button class="ui-btn sm ghost" onclick={() => editPrices(l)}><Pencil size={13} /> {t('Edit')}</button>
              <ConfirmButton label={t('Delete')} icon={Trash} confirm={t('Delete this price list')} run={async () => { await business.removePrices(l.id); await load() }} />
            </div>
          </section>
        {:else}<p class="muted">{t('No price list yet. Without one nothing can be billed; metering runs anyway.')}</p>{/each}
      </div>
    {:else}
      <div class="bar"><p class="muted">{t('Admins are told at 50, 80 and 100 %. Machines that exist are never switched off by a budget.')}</p><button class="ui-btn primary" disabled={!b.prices.length || !noBudget.length} title={!b.prices.length ? t('Make a price list first') : !noBudget.length ? t('Every project has a budget') : ''} onclick={() => { formError = ''; budget = { project: noBudget[0].id, amount: '', digits: 2, currency: '', stopOrders: false, old: false } }}><Plus size={14} /> {t('New budget')}</button></div>
      <section class="ui-panel">
        <table class="t"><thead><tr><th>{t('Project')}</th><th>{t('This month')}</th><th>{t('Budget')}</th><th></th><th></th></tr></thead>
          <tbody>
            {#each b.budgets as x (x.project)}
              <tr>
                <td>{projectName(x.project)}</td>
                <td>{#if x.error}<span class="problem">{x.error}</span>{:else}{money(x.spent, x.digits, x.currency)}<div class="meter" class:warn={x.percent >= 80} class:danger={x.percent >= 100}><span style:width="{Math.min(100, x.percent)}%"></span></div>{x.percent} %{/if}</td>
                <td>{money(x.amount, x.digits, x.currency)}</td>
                <td>{#if x.stopped}<span class="pill drop">{t('New orders are refused')}</span>{:else if x.stopOrders}{t('Refuses new orders at 100 %')}{:else}{t('Warns only')}{/if}</td>
                <td class="right-cell"><button class="ui-btn sm ghost" onclick={() => { formError = ''; budget = { project: x.project, amount: money(x.amount, x.digits), digits: x.digits, currency: x.currency, stopOrders: x.stopOrders, old: true } }}><Pencil size={13} /> {t('Edit')}</button> <ConfirmButton label={t('Delete')} icon={Trash} confirm={t('Delete this budget')} run={async () => { await business.saveBudget(x.project, 0, false); await load() }} /></td>
              </tr>
            {:else}<tr><td colspan="5" class="muted">{t('No budgets yet.')}</td></tr>{/each}
          </tbody></table>
      </section>
    {/if}
  {/if}
</div>

<Dialog open={!!customer} title={customer?.id ? t('Edit {name}', { name: b?.customers.find((c) => c.id === customer?.id)?.name ?? '' }) : t('New customer')} width={580} onclose={() => (customer = null)}>
  {#if customer && b}
    <form id="customer" class="deck-form" onsubmit={(e) => (e.preventDefault(), void saveCustomer())}>
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={customer.name} maxlength="120" /></label>
      <label class="ui-field"><span class="label">{t('Address on invoices')}</span><textarea class="ui-input" rows="2" bind:value={customer.address}></textarea></label>
      <div class="row">
        <label class="ui-field"><span class="label">{t('Tax number')}</span><input class="ui-input" bind:value={customer.taxId} /></label>
        <label class="ui-field"><span class="label">{t('E-mail')}</span><input class="ui-input" type="email" bind:value={customer.email} /></label>
      </div>
      <fieldset><legend>{t('Projects')}</legend>
        {#each free as p (p.id)}<label class="check"><input type="checkbox" value={p.id} bind:group={customer.projects} /> {p.name}</label>{:else}<p class="hint">{t('Every project has a customer.')} <a href={router.scoped('/projects')} onclick={router.link}>{t('Projects')}</a></p>{/each}
      </fieldset>
      <div class="row">
        <label class="ui-field"><span class="label">{t('Prices')}</span><select class="ui-input" bind:value={customer.priceList}><option value={undefined}>{t('the usual ones')}</option>{#each b.prices as p (p.id)}<option value={p.id}>{p.name} ({p.currency})</option>{/each}</select></label>
        <label class="ui-field"><span class="label">{t('Discount (%)')}</span><input class="ui-input" inputmode="decimal" bind:value={customer.discount} /></label>
      </div>
      <label class="check"><input type="checkbox" bind:checked={customer.taxFree} /> {t('No tax is charged')}</label>
      {#if customer.taxFree}<label class="ui-field"><span class="label">{t('Reason, printed on the invoice')}</span><input class="ui-input" bind:value={customer.taxNote} /></label>{/if}
      <fieldset><legend>{t('Portal')}</legend>
        <div class="row">
          <label class="ui-field"><span class="label">{t('Title')}</span><input class="ui-input" bind:value={customer.brand.title} placeholder={customer.name} maxlength="40" /></label>
          <label class="ui-field"><span class="label">{t('Colour')}</span><input class="ui-input" type="color" value={customer.brand.accent || '#2343b8'} oninput={(e) => (customer!.brand.accent = e.currentTarget.value)} /></label>
        </div>
        <label class="ui-field"><span class="label">{t('Domain name')}</span><input class="ui-input mono" bind:value={customer.brand.domain} placeholder="cloud.example.com" autocapitalize="off" spellcheck="false" /></label>
        <label class="ui-field"><span class="label">{t('Logo')}</span><input class="ui-input" type="file" accept="image/png,image/jpeg,image/webp" onchange={(e) => (customer!.picture = e.currentTarget.files?.[0] ?? null)} /></label>
        {#if customer.brand.logo}<label class="check"><input type="checkbox" bind:checked={customer.dropLogo} /> {t('Remove the logo')}</label>{/if}
        <p class="hint">{t('The colour is made darker or lighter where it could not be read. The domain has to point to this host, with a certificate for it on a proxy in front.')}</p>
      </fieldset>
      {#if customerProblem}<p class="problem">{customerProblem}</p>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}<button class="ui-btn ghost" onclick={() => (customer = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="customer" disabled={busy || !!customerProblem} title={customerProblem}>{t('Save')}</button>{/snippet}
</Dialog>

<Dialog open={!!prices} title={prices?.id ? t('Edit prices') : t('New price list')} subtitle={t('Prices that are on invoices stay; new ones begin on a later day')} width={620} onclose={() => (prices = null)}>
  {#if prices && b}
    <form id="prices" class="deck-form" onsubmit={(e) => (e.preventDefault(), void savePrices())}>
      <div class="row">
        <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={prices.name} placeholder={t('Standard')} /></label>
        <label class="ui-field"><span class="label">{t('Currency')}</span><select class="ui-input" bind:value={prices.currency}>{#each b.currencies as c (c)}<option>{c}</option>{/each}</select></label>
      </div>
      {#each prices.versions as v, i (i)}
        <fieldset><legend>{t('From')} <input class="ui-input date" type="date" bind:value={v.from} aria-label={t('From')} /></legend>
          <div class="prices">{#each b.metrics as m (m.id)}<label class="ui-field"><span class="label">{METRIC[m.id]} <span class="muted">{UNIT[m.unit]}</span></span><input class="ui-input mono" inputmode="decimal" placeholder="0" value={v.prices[m.id] ?? ''} oninput={(e) => (v.prices[m.id] = e.currentTarget.value)} /></label>{/each}</div>
          {#if prices.versions.length > 1}<button type="button" class="ui-btn sm ghost" onclick={() => prices!.versions.splice(i, 1)}><Trash size={13} /> {t('Remove')}</button>{/if}
        </fieldset>
      {/each}
      <button type="button" class="ui-btn sm" onclick={() => prices!.versions.push({ from: '', prices: { ...prices!.versions.at(-1)!.prices } })}><Plus size={13} /> {t('New prices from a later day')}</button>
      {#if pricesProblem}<p class="problem">{pricesProblem}</p>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}<button class="ui-btn ghost" onclick={() => (prices = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="prices" disabled={busy || !!pricesProblem} title={pricesProblem}>{t('Save')}</button>{/snippet}
</Dialog>

<Dialog open={!!budget} title={budget?.old ? t('Budget of {name}', { name: projectName(budget.project) }) : t('New budget')} subtitle={t('Per calendar month, before discount and tax')} onclose={() => (budget = null)}>
  {#if budget}
    <form id="budget" class="deck-form" onsubmit={(e) => (e.preventDefault(), void run(() => business.saveBudget(budget!.project, budgetMinor!, budget!.stopOrders)))}>
      {#if !budget.old}<label class="ui-field"><span class="label">{t('Project')}</span><select class="ui-input" bind:value={budget.project}>{#each noBudget as p (p.id)}<option value={p.id}>{p.name}</option>{/each}</select></label>{/if}
      <label class="ui-field"><span class="label">{t('Amount')} ({listOf(budget.project)?.currency ?? ''})</span><input class="ui-input mono" inputmode="decimal" bind:value={budget.amount} /></label>
      <label class="check"><input type="checkbox" bind:checked={budget.stopOrders} /> {t('Refuse new orders when it is used up')}</label>
      <p class="hint">{t('What runs goes on running and costing.')}</p>
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}<button class="ui-btn ghost" onclick={() => (budget = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="budget" disabled={busy || !budgetMinor} title={budgetMinor ? '' : t('Give an amount.')}>{t('Save')}</button>{/snippet}
</Dialog>

<style>
  .tabs {
    overflow-y: hidden;
  }
  .check {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 3px 0;
  }
  fieldset {
    border: 1px solid var(--border);
    padding: 10px 12px;
    margin: 0;
  }
  .prices {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(230px, 1fr));
    gap: 8px 12px;
    margin-bottom: 8px;
  }
  .date {
    display: inline-block;
    width: auto;
  }
</style>
