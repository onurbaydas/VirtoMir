<script lang="ts">
  // Invoices: what each customer owes for a month, issuing it, and taking it back.
  import '../deck.css'
  import FileText from '@lucide/svelte/icons/file-text'
  import Settings from '@lucide/svelte/icons/settings'
  import { errorText } from '../api'
  import { business, lastMonth, money, months, openFile, toDecimal, toMinor, type BillingSettings, type Draft, type Invoice } from '../business'
  import { lang, t } from '../i18n.svelte'
  import { router } from '../router.svelte'
  import { toasts } from '../toast.svelte'
  import ConfirmButton from '../components/ConfirmButton.svelte'
  import Dialog from '../components/Dialog.svelte'

  let month = $state(lastMonth())
  let settings = $state<BillingSettings | null>(null)
  let damaged = $state('')
  let drafts = $state<{ over: boolean; drafts: Draft[]; unwatched: number; warning?: string } | null>(null)
  let invoices = $state<Invoice[]>([])
  let error = $state('')
  async function load() {
    const m = month
    try {
      const [d, i, b] = await Promise.all([business.drafts(m), business.invoices(), business.overview()])
      if (m !== month) return
      drafts = d
      invoices = i
      settings = b.settings
      damaged = b.damaged ?? ''
      error = ''
    } catch (e) {
      error = errorText(e)
    }
  }
  $effect(() => {
    void month
    drafts = null
    void load()
  })
  async function issue(d: Draft) {
    const i = await business.issue(d.customerId, month)
    toasts.push({ kind: 'info', title: t('{number} is issued', { number: i.number }) })
    await load()
  }
  const open = (i: Invoice, format: 'html' | 'csv' | 'json') =>
    openFile(`/api/v1/business/invoices/${encodeURIComponent(i.number)}?format=${format}&lang=${lang}`, format === 'html' ? undefined : `${i.number}.${format}`).catch((e) => toasts.push({ kind: 'error', title: t('Not opened'), detail: errorText(e) }))
  const why = (d: Draft) => (!settings?.seller.name ? t('Say first who sends the invoices.') : !drafts?.over ? t('The month is not over yet.') : d.error ? d.error : !d.lines?.length ? t('There is nothing to charge.') : (drafts.warning ?? ''))
  const left = (i: Invoice) => i.net + invoices.filter((x) => x.corrects === i.number).reduce((n, x) => n + x.net, 0)

  let busy = $state(false)
  let formError = $state('')
  let credit = $state<{ of: Invoice; amount: string; reason: string } | null>(null)
  let creditNet = $derived(credit ? toMinor(credit.amount, credit.of.digits) : null)
  let creditProblem = $derived(!credit ? '' : !creditNet || creditNet > left(credit.of) ? t('At most {amount} can be taken back.', { amount: money(left(credit.of), credit.of.digits, credit.of.currency) }) : !credit.reason.trim() ? t('Give a reason; it is printed.') : '')
  let edit = $state<BillingSettings | null>(null)
  let editProblem = $derived(!edit ? '' : !edit.seller.name.trim() ? t('Say who sends the invoices.') : toDecimal(edit.taxRate) === null ? t('The tax is a percentage.') : '')
  async function run(f: () => Promise<unknown>) {
    busy = true
    formError = ''
    try {
      await f()
      credit = edit = null
      await load()
    } catch (e) {
      formError = errorText(e)
    } finally {
      busy = false
    }
  }
</script>

<svelte:head><title>{t('Invoices · VirtoMir')}</title></svelte:head>
<div class="deck">
  <header class="page-head">
    <div>
      <h1>{t('Invoices')}</h1>
      <p class="muted">{t('Made from what was metered. VirtoMir takes no payments, and these are not electronic invoices in the sense of any law: ask whoever does your taxes.')}</p>
    </div>
    <div class="right">
      <a class="ui-btn" href={router.scoped('/customers')} onclick={router.link}>{t('Customers')}</a>
      <button class="ui-btn" disabled={!settings} onclick={() => { formError = ''; edit = { ...$state.snapshot(settings!), seller: { ...settings!.seller }, taxRate: settings!.taxRate || '0', series: settings!.series || 'INV', creditSeries: settings!.creditSeries || 'CN', dueDays: settings!.seller.name ? settings!.dueDays : 14 } }}><Settings size={14} /> {t('Sender and tax')}</button>
    </div>
  </header>
  {#if error}<div class="ui-error-box">{error}</div>{/if}
  {#if damaged}<div class="ui-error-box">{t('Issued documents do not add up: {why}', { why: damaged })}</div>{/if}
  <div class="bar">
    <label class="right">{t('Month')} <select class="ui-input" bind:value={month}>{#each months(24) as m (m)}<option>{m}</option>{/each}</select></label>
    {#if drafts?.unwatched}<span class="muted">{t('{n} hours of this month were not metered, because VirtoMir did not run. They are not charged.', { n: drafts.unwatched })}</span>{/if}
  </div>
  {#if drafts?.warning}<div class="ui-error-box">{drafts.warning}</div>{/if}
  <section class="ui-panel">
    <table class="t">
      <thead><tr><th>{t('Customer')}</th><th class="n">{t('Net')}</th><th class="n">{t('Tax')}</th><th class="n">{t('Total')}</th><th></th></tr></thead>
      <tbody>
        {#each drafts?.drafts ?? [] as d (d.customerId)}
          <tr>
            <td>{d.customer.name}</td>
            {#if d.error}<td colspan="3" class="problem">{d.error}</td>{:else}<td class="n">{money(d.net, d.digits)}</td><td class="n">{money(d.tax, d.digits)}</td><td class="n">{money(d.total, d.digits, d.currency)}</td>{/if}
            <td class="right-cell">{#if d.number}<span class="pill">{d.number}</span>{:else}<ConfirmButton label={t('Issue')} icon={FileText} confirm={t('Issue it for good')} disabled={!!why(d)} title={why(d)} run={() => issue(d)} />{/if}</td>
          </tr>
        {:else}<tr><td colspan="5" class="muted">{drafts ? t('No customers yet.') : t('Loading…')}</td></tr>{/each}
      </tbody>
    </table>
  </section>
  <h3>{t('Issued')}</h3>
  <section class="ui-panel">
    <table class="t">
      <thead><tr><th>{t('Number')}</th><th>{t('Date')}</th><th>{t('Customer')}</th><th>{t('Month')}</th><th class="n">{t('Total')}</th><th></th></tr></thead>
      <tbody>
        {#each invoices as i (i.number)}
          <tr>
            <td class="mono">{i.number}{#if i.corrects}<div class="muted small">{t('corrects {number}', { number: i.corrects })}: {i.reason}</div>{/if}</td>
            <td>{i.issued.slice(0, 10)}</td><td>{i.customer.name}</td><td>{i.period}</td><td class="n">{money(i.total, i.digits, i.currency)}</td>
            <td class="right-cell">
              <button class="ui-btn sm" onclick={() => open(i, 'html')}>{t('Print')}</button>
              <button class="ui-btn sm ghost" onclick={() => open(i, 'csv')}>CSV</button>
              <button class="ui-btn sm ghost" onclick={() => open(i, 'json')}>JSON</button>
              {#if i.kind === 'invoice'}<button class="ui-btn sm ghost" disabled={left(i) <= 0} title={left(i) <= 0 ? t('It was taken back in full') : ''} onclick={() => { formError = ''; credit = { of: i, amount: money(left(i), i.digits), reason: '' } }}>{t('Credit note')}</button>{/if}
            </td>
          </tr>
        {:else}<tr><td colspan="6" class="muted">{t('None yet. An issued invoice cannot be changed, only corrected with a credit note.')}</td></tr>{/each}
      </tbody>
    </table>
  </section>
</div>

<Dialog open={!!credit} title={t('Credit note for {number}', { number: credit?.of.number ?? '' })} subtitle={t('The invoice stays as it is')} onclose={() => (credit = null)}>
  {#if credit}
    <form id="credit" class="deck-form" onsubmit={(e) => (e.preventDefault(), void run(() => business.credit(credit!.of.number, creditNet!, credit!.reason)))}>
      <label class="ui-field"><span class="label">{t('Amount without tax')} ({credit.of.currency})</span><input class="ui-input mono" inputmode="decimal" bind:value={credit.amount} /></label>
      <label class="ui-field"><span class="label">{t('Reason')}</span><input class="ui-input" bind:value={credit.reason} maxlength="300" /></label>
      {#if creditProblem}<p class="hint">{creditProblem}</p>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}<button class="ui-btn ghost" onclick={() => (credit = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="credit" disabled={busy || !!creditProblem} title={creditProblem}>{t('Issue')}</button>{/snippet}
</Dialog>

<Dialog open={!!edit} title={t('Sender and tax')} subtitle={t('For new invoices; issued ones stay')} width={540} onclose={() => (edit = null)}>
  {#if edit}
    <form id="billing" class="deck-form" onsubmit={(e) => (e.preventDefault(), void run(() => business.saveSettings({ ...$state.snapshot(edit!), taxRate: toDecimal(edit!.taxRate)! })))}>
      <label class="ui-field"><span class="label">{t('Name')}</span><input class="ui-input" bind:value={edit.seller.name} /></label>
      <label class="ui-field"><span class="label">{t('Address')}</span><textarea class="ui-input" rows="2" bind:value={edit.seller.address}></textarea></label>
      <div class="row">
        <label class="ui-field"><span class="label">{t('Tax number')}</span><input class="ui-input" bind:value={edit.seller.taxId} /></label>
        <label class="ui-field"><span class="label">{t('E-mail')}</span><input class="ui-input" type="email" bind:value={edit.seller.email} /></label>
      </div>
      <div class="row">
        <label class="ui-field"><span class="label">{t('Name of the tax')}</span><input class="ui-input" bind:value={edit.taxName} placeholder={t('VAT')} /></label>
        <label class="ui-field"><span class="label">{t('Tax (%)')}</span><input class="ui-input" inputmode="decimal" bind:value={edit.taxRate} /></label>
        <label class="ui-field"><span class="label">{t('Due after (days)')}</span><input class="ui-input" type="number" min="0" max="365" bind:value={edit.dueDays} /></label>
      </div>
      <div class="row">
        <label class="ui-field"><span class="label">{t('Invoice numbers begin with')}</span><input class="ui-input mono" bind:value={edit.series} maxlength="10" /></label>
        <label class="ui-field"><span class="label">{t('Credit note numbers begin with')}</span><input class="ui-input mono" bind:value={edit.creditSeries} maxlength="10" /></label>
      </div>
      <label class="ui-field"><span class="label">{t('At the bottom, like the bank account')}</span><textarea class="ui-input" rows="2" bind:value={edit.footer}></textarea></label>
      {#if editProblem}<p class="problem">{editProblem}</p>{/if}
      {#if formError}<div class="ui-error-box">{formError}</div>{/if}
    </form>
  {/if}
  {#snippet footer()}<button class="ui-btn ghost" onclick={() => (edit = null)}>{t('Cancel')}</button><button class="ui-btn primary" form="billing" disabled={busy || !!editProblem} title={editProblem}>{t('Save')}</button>{/snippet}
</Dialog>

<style>
  td.n,
  th.n {
    text-align: right;
    font-variant-numeric: tabular-nums;
    white-space: nowrap;
  }
  h3 {
    margin-top: 24px;
  }
</style>
