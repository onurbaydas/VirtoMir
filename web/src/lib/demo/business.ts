// The demo's customers and invoices: small, but the sums are right and a month is billed once.
import type { BillingSettings, Customer, Draft, Invoice, PriceList, Spent } from '../business'
import * as w from './world'

const json = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v), type: 'application/json' })
const day = (d: Date) => d.toISOString().slice(0, 10)

let settings: BillingSettings = { seller: { name: 'Example Hosting', address: 'Harbour Street 1\n34000 Istanbul', taxId: '1234567890' }, series: 'INV', creditSeries: 'CN', taxName: 'VAT', taxRate: '20', dueDays: 14, priceList: 'std' }
const prices: PriceList[] = [{ id: 'std', name: 'Standard', currency: 'EUR', versions: [{ from: '2026-01-01', prices: { cpu: '0.01', memory: '0.004', disk: '0.08', backup: '0.03', trafficOut: '0.02', gpu: '0.9', address: '3', fee: '5' } }] }]
const customers: Customer[] = [{ id: 'c1', name: 'Blue Tent Ltd', address: 'Market Square 4\n35000 Izmir', projects: ['prod'], discount: '10', brand: { title: 'Blue Tent Cloud', accent: '#1d6fa5', domain: 'cloud.bluetent.example' } }]
let budgets: { project: string; amount: number; stopOrders: boolean }[] = [{ project: 'prod', amount: 40000, stopOrders: true }]
const invoices: Invoice[] = []
const units: Record<string, string> = { cpu: 'vCPU hour', memory: 'GiB hour', disk: 'GiB month', backup: 'GiB month', trafficOut: 'GiB', trafficIn: 'GiB', gpu: 'GPU hour', address: 'address month', fee: 'month' }

// Prices in millionths times whole quantities, rounded once per line.
const micro = (s = '0') => {
  const [a, b = ''] = s.split('.')
  return Number(a) * 1_000_000 + Number(b.padEnd(6, '0'))
}
const cents = (price: string | undefined, quantity: number) => Math.round((micro(price) * quantity) / 10_000)
const part = (v: number, rate: string) => Math.round((v * micro(rate)) / 100_000_000)

function draft(c: Customer, month: string): Draft {
  const l = prices.find((p) => p.id === (c.priceList || settings.priceList)) ?? prices[0]
  const p = l.versions[0].prices
  const [y, m] = month.split('-').map(Number)
  const now = new Date()
  const hours = Math.max(0, Math.floor((Math.min(now.getTime(), Date.UTC(y, m, 1)) - Date.UTC(y, m - 1, 1)) / 3600_000))
  const share = hours / ((Date.UTC(y, m, 1) - Date.UTC(y, m - 1, 1)) / 3600_000)
  const lines: Invoice['lines'] = []
  const put = (project: string, metric: string, q: number) => {
    if (q && micro(p[metric])) lines.push({ project, metric, unit: units[metric], quantity: q.toFixed(4), price: p[metric], amount: cents(p[metric], q) })
  }
  put('', 'fee', 1)
  for (const project of c.projects) {
    const on = w.machines.filter((x) => x.project === project && x.state === 'running')
    put(project, 'cpu', on.reduce((n, x) => n + x.vcpus, 0) * hours)
    put(project, 'memory', (on.reduce((n, x) => n + x.memoryMiB, 0) / 1024) * hours)
    put(project, 'disk', Math.round(on.length * 60 * share))
  }
  const subtotal = lines.reduce((n, x) => n + x.amount, 0)
  const discount = part(subtotal, c.discount)
  const net = subtotal - discount
  const taxRate = c.taxFree ? '0' : settings.taxRate
  const tax = part(net, taxRate)
  return { number: '', kind: 'invoice', issued: '', period: month, customerId: c.id, customer: { name: c.name, address: c.address, taxId: c.taxId }, currency: l.currency, digits: 2, lines, subtotal, discount, net, taxRate, tax, total: net + tax }
}
const left = (i: Invoice) => i.net + invoices.filter((x) => x.corrects === i.number).reduce((n, x) => n + x.net, 0)
const next = (series: string) => {
  const head = `${series}-${new Date().getUTCFullYear()}-`
  return head + String(invoices.filter((i) => i.number.startsWith(head)).length + 1).padStart(4, '0')
}
const billed = (c: string, month: string) => invoices.find((i) => i.kind === 'invoice' && i.customerId === c && i.period === month && left(i) !== 0)

function spending(): Spent[] {
  const month = new Date().toISOString().slice(0, 7)
  return budgets.map((b) => {
    const c = { ...(customers.find((x) => x.projects.includes(b.project)) ?? customers[0] ?? { id: '', name: '', brand: {} }), projects: [b.project], discount: '0' } as Customer
    const spent = draft(c, month).lines.filter((l) => l.project).reduce((n, l) => n + l.amount, 0)
    return { ...b, currency: 'EUR', digits: 2, spent, percent: Math.floor((spent * 100) / b.amount), stopped: b.stopOrders && spent >= b.amount }
  })
}

const esc = (s: string) => s.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]!)
const eur = (v: number) => (v / 100).toFixed(2)
function show(i: Invoice, format: string | null) {
  if (format === 'csv') return { status: 200, type: 'text/csv', body: ['number,item,project,quantity,price,amount', ...i.lines.map((l) => [i.number, l.metric, l.project, l.quantity, l.price, eur(l.amount)].join(',')), `${i.number},total,,,,${eur(i.total)}`].join('\n') }
  if (format !== 'html') return json(i)
  return { status: 200, type: 'text/html', body: `<!DOCTYPE html><title>${i.number}</title><body style="font:14px system-ui;max-width:760px;margin:32px auto"><h1>${i.number}</h1><p>${esc(settings.seller.name)} → ${esc(i.customer.name)}, ${i.period}</p><table cellpadding=6>${i.lines.map((l) => `<tr><td>${l.metric}<td>${esc(l.project ?? '')}<td>${l.quantity}<td>${l.price}<td align=right>${eur(l.amount)}`).join('')}<tr><td colspan=4>Net<td align=right>${eur(i.net)}<tr><td colspan=4>Tax<td align=right>${eur(i.tax)}<tr><td colspan=4><b>Total</b><td align=right><b>${eur(i.total)} ${i.currency}</b></table>` }
}

/** /api/v1/business/…: parts after "business". */
export function businessDemo(method: string, parts: string[], q: URLSearchParams, body: any) {
  const [what, id, sub] = parts
  if (!what) return json({ settings, customers, prices, metrics: Object.entries(units).map(([id, unit]) => ({ id, unit })), currencies: ['EUR', 'GBP', 'TRY', 'USD'], month: new Date().toISOString().slice(0, 7), budgets: spending() })
  if (what === 'settings') return json((settings = { ...body, priceList: body.priceList || settings.priceList }))
  if (what === 'customers') {
    const i = customers.findIndex((c) => c.id === (id ?? body?.id))
    if (sub) return json({ error: 'The demo keeps no pictures; a real host does.' }, 422)
    if (method === 'DELETE') {
      customers.splice(i, 1)
      return { status: 204 }
    }
    const taken = customers.find((c) => c.id !== body.id && c.projects.some((p) => body.projects.includes(p)))
    if (taken) return json({ error: `exists: a project belongs to ${taken.name}` }, 409)
    const c = { ...body, id: body.id || 'c' + Date.now() }
    if (i < 0) customers.push(c)
    else customers[i] = c
    return json(c)
  }
  if (what === 'prices') {
    const i = prices.findIndex((p) => p.id === (id ?? body?.id))
    if (method === 'DELETE') {
      if (settings.priceList === id || customers.some((c) => c.priceList === id)) return json({ error: 'exists: customers use this price list; give them another one first' }, 409)
      prices.splice(i, 1)
      return { status: 204 }
    }
    const l = { ...body, id: body.id || 'p' + Date.now() }
    if (i < 0) prices.push(l)
    else prices[i] = l
    return json(l)
  }
  if (what === 'budgets') {
    budgets = budgets.filter((b) => b.project !== body.project)
    if (body.amount > 0) budgets.push(body)
    return { status: 204 }
  }
  const month = q.get('month') || new Date().toISOString().slice(0, 7)
  if (what === 'drafts') return json({ month, over: month < new Date().toISOString().slice(0, 7), unwatched: 0, drafts: customers.map((c) => ({ ...draft(c, month), number: billed(c.id, month)?.number ?? '' })) })
  if (what === 'invoices') {
    if (method === 'GET' && !id) return json({ invoices: [...invoices].reverse() })
    if (method === 'POST' && !id) {
      const c = customers.find((x) => x.id === body.customer)
      if (!c) return json({ error: 'Choose the customer from the list.' }, 422)
      if (billed(c.id, body.month)) return json({ error: `exists: ${c.name} has an invoice for ${body.month}; correct it with a credit note` }, 409)
      const i = { ...draft(c, body.month), number: next(settings.series), issued: new Date().toISOString(), due: day(new Date(Date.now() + settings.dueDays * 86400_000)) }
      invoices.push(i)
      return json(i, 201)
    }
    const i = invoices.find((x) => x.number === id)
    if (!i) return json({ error: 'no such invoice' }, 404)
    if (!sub) return show(i, q.get('format'))
    const rest = left(i)
    const net = body.net || rest
    if (rest <= 0 || net > rest) return json({ error: `invalid: at most ${eur(rest)} ${i.currency} can be taken back` }, 422)
    const tax = net === rest ? i.tax + invoices.filter((x) => x.corrects === i.number).reduce((n, x) => n + x.tax, 0) : part(net, i.taxRate)
    const c: Invoice = { ...i, kind: 'credit', number: next(settings.creditSeries), issued: new Date().toISOString(), due: undefined, lines: [], subtotal: -net, discount: 0, net: -net, tax: -tax, total: -net - tax, corrects: i.number, reason: body.reason }
    invoices.push(c)
    return json(c, 201)
  }
  return json({ error: 'The demo cannot do this; it needs a real host.' }, 422)
}
