// Customers, metering, price lists, invoices and budgets. Mirrors internal/billing and
// internal/api/business.go. Amounts are whole numbers of the smallest unit (cents) and prices
// are decimal strings: nothing about money is calculated with floating-point numbers here.
import { api } from './api'
import { list } from './reply'

const enc = encodeURIComponent

export interface Party { name: string; address?: string; taxId?: string; email?: string }
export interface Customer extends Party {
  id: string
  projects: string[]
  priceList?: string
  discount: string
  taxFree?: boolean
  taxNote?: string
  brand: { title?: string; accent?: string; domain?: string; logo?: string }
}
export interface PriceVersion { from: string; prices: Record<string, string> }
export interface PriceList { id: string; name: string; currency: string; versions: PriceVersion[] }
export interface BillingSettings {
  seller: Party
  series: string
  creditSeries: string
  taxName: string
  taxRate: string
  dueDays: number
  footer?: string
  priceList?: string
}
export interface Spent { project: string; amount: number; stopOrders: boolean; currency: string; digits: number; spent: number; percent: number; stopped: boolean; error?: string }
export interface Business {
  settings: BillingSettings
  customers: Customer[]
  prices: PriceList[]
  metrics: { id: string; unit: string }[]
  currencies: string[]
  month: string
  budgets: Spent[]
  /** A member of the cluster that did not answer. */
  warning?: string
  /** An issued document was changed or is missing. */
  damaged?: string
}
export interface InvoiceLine { project?: string; metric: string; unit: string; from?: string; quantity: string; price: string; amount: number }
export interface Invoice {
  number: string
  kind: 'invoice' | 'credit'
  issued: string
  due?: string
  period: string
  customerId: string
  customer: Party
  currency: string
  digits: number
  lines: InvoiceLine[]
  subtotal: number
  discount: number
  net: number
  taxRate: string
  tax: number
  total: number
  corrects?: string
  reason?: string
}
export interface Draft extends Invoice { error?: string }
export interface Portal { title?: string; accent?: { light: string; dark: string }; logo?: string }

export const business = {
  overview: async (): Promise<Business> => {
    const b = await api.get<Business>('/api/v1/business')
    return { ...b, customers: list(b.customers), prices: list(b.prices), metrics: list(b.metrics), currencies: list(b.currencies), budgets: list(b.budgets) }
  },
  saveSettings: (s: BillingSettings) => api.put<BillingSettings>('/api/v1/business/settings', s),
  saveCustomer: (c: Customer) => api.put<Customer>('/api/v1/business/customers', c),
  removeCustomer: (id: string) => api.delete('/api/v1/business/customers/' + enc(id)),
  async saveLogo(id: string, png: Blob) {
    const r = await fetch(`/api/v1/business/customers/${enc(id)}/logo`, { method: 'PUT', headers: { 'Content-Type': 'image/png' }, body: png })
    if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error ?? r.statusText)
  },
  removeLogo: (id: string) => api.delete(`/api/v1/business/customers/${enc(id)}/logo`),
  savePrices: (l: PriceList) => api.put<PriceList>('/api/v1/business/prices', l),
  removePrices: (id: string) => api.delete('/api/v1/business/prices/' + enc(id)),
  saveBudget: (project: string, amount: number, stopOrders: boolean) => api.put('/api/v1/business/budgets', { project, amount, stopOrders }),
  drafts: async (month: string) => {
    const d = await api.get<{ month: string; over: boolean; drafts: Draft[]; unwatched: number; warning?: string }>('/api/v1/business/drafts?month=' + enc(month))
    return { ...d, drafts: list(d.drafts) }
  },
  invoices: async () => list((await api.get<{ invoices: Invoice[] }>('/api/v1/business/invoices')).invoices),
  issue: (customer: string, month: string) => api.post<Invoice>('/api/v1/business/invoices', { customer, month }),
  credit: (number: string, net: number, reason: string) => api.post<Invoice>(`/api/v1/business/invoices/${enc(number)}/credit`, { net, reason }),
  myPortal: () => api.get<{ portal: Portal | null; customer?: string; invoices?: Invoice[] }>('/api/v1/account/portal'),
  signInPortal: () => api.get<{ portal: Portal | null }>('/api/v1/auth/portal'),
}

/** Opens a document (html) in a new tab or saves it (csv, json). */
export async function openFile(url: string, name?: string) {
  const r = await fetch(url)
  if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error ?? r.statusText)
  const u = URL.createObjectURL(await r.blob())
  const a = document.createElement('a')
  a.href = u
  if (name) a.download = name
  else a.target = '_blank'
  a.click()
  setTimeout(() => URL.revokeObjectURL(u), 60_000)
}

/** 123450 with 2 digits is "1234.50 EUR". */
export function money(v: number, digits: number, currency = ''): string {
  const s = String(Math.abs(v)).padStart(digits + 1, '0')
  return (v < 0 ? '-' : '') + (digits ? s.slice(0, -digits) + '.' + s.slice(-digits) : s) + (currency ? ' ' + currency : '')
}

/** What somebody typed ("12,5") in the smallest unit; null when it is no amount. */
export function toMinor(text: string, digits: number): number | null {
  const m = /^(\d{1,12})(?:[.,](\d+))?$/.exec(text.trim())
  if (!m || (m[2]?.length ?? 0) > digits) return null
  const v = Number(m[1] + (m[2] ?? '').padEnd(digits, '0'))
  return Number.isSafeInteger(v) ? v : null
}

/** A price or percentage as the daemon takes it; null when it is none. */
export function toDecimal(text: string): string | null {
  const s = text.trim().replace(',', '.')
  return /^\d{1,12}(\.\d{1,6})?$/.test(s) ? s : null
}

/** The month before the one this is, "2026-11". */
export function lastMonth(now = new Date()): string {
  return new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - 1, 1)).toISOString().slice(0, 7)
}

/** The last n months, newest first. */
export function months(n: number, now = new Date()): string[] {
  return Array.from({ length: n }, (_, i) => new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - i, 1)).toISOString().slice(0, 7))
}

/** Any picture the browser can read as a PNG of at most 512 pixels: the daemon takes nothing else. */
export async function asPNG(file: Blob): Promise<Blob> {
  const img = await createImageBitmap(file)
  const f = Math.min(1, 512 / Math.max(img.width, img.height))
  const c = document.createElement('canvas')
  c.width = Math.max(16, Math.round(img.width * f))
  c.height = Math.max(16, Math.round(img.height * f))
  c.getContext('2d')!.drawImage(img, 0, 0, c.width, c.height)
  return new Promise((ok, no) => c.toBlob((b) => (b ? ok(b) : no(new Error('no picture'))), 'image/png'))
}
