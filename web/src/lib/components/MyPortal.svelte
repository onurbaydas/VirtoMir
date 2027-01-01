<script lang="ts">
  // The look of a customer's portal and, for its admins, their invoices. On the sign-in page
  // (signin) it knows the customer by the domain only.
  import { business, money, openFile, type Invoice, type Portal } from '../business'
  import { errorText } from '../api'
  import { lang, t } from '../i18n.svelte'
  import { theme } from '../theme.svelte'
  import { toasts } from '../toast.svelte'

  let { signin = false }: { signin?: boolean } = $props()
  let portal = $state<Portal | null>(null)
  let invoices = $state<Invoice[]>([])
  $effect(() => {
    const ask = signin ? business.signInPortal() : business.myPortal()
    ask.then((r) => {
      portal = r.portal
      invoices = ('invoices' in r && Array.isArray(r.invoices) ? r.invoices : []) as Invoice[]
    }).catch(() => {})
  })
  $effect(() => {
    const c = portal?.accent?.[theme.resolved]
    if (!c) return
    const s = document.documentElement.style
    s.setProperty('--accent', c)
    s.setProperty('--accent-strong', c)
    s.setProperty('--accent-contrast', '#fff')
    return () => ['--accent', '--accent-strong', '--accent-contrast'].forEach((k) => s.removeProperty(k))
  })
</script>

{#if portal}
  <div class="brand">
    {#if portal.logo}<img src="/api/v1/{signin ? 'auth' : 'account'}/portal/logo?{portal.logo}" alt="" />{/if}
    <strong>{portal.title}</strong>
  </div>
{/if}
{#if invoices.length}
  <section class="ui-panel">
    <h2>{t('Invoices')}</h2>
    {#each invoices as i (i.number)}
      <p><button class="ui-btn sm" onclick={() => openFile(`/api/v1/account/invoices/${encodeURIComponent(i.number)}?format=html&lang=${lang}`).catch((e) => toasts.push({ kind: 'error', title: t('Not opened'), detail: errorText(e) }))}>{i.number}</button> {i.period} · {money(i.total, i.digits, i.currency)}</p>
    {/each}
  </section>
{/if}

<style>
  .brand {
    display: flex;
    align-items: center;
    gap: 10px;
    margin-bottom: 12px;
    font-size: 18px;
  }
  img {
    max-height: 40px;
    max-width: 160px;
  }
  section {
    padding: 12px 16px;
    margin-top: 16px;
  }
  h2 {
    margin: 0 0 8px;
    font-size: 15px;
  }
</style>
