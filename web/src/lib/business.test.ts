vi.mock('./router.svelte', () => ({ router: {} }))
import { describe, expect, it, vi } from 'vitest'
import { lastMonth, money, months, toDecimal, toMinor } from './business'
import { businessDemo } from './demo/business'

describe('money', () => {
  it('writes whole minor units without a float', () => {
    expect([money(123450, 2, 'EUR'), money(-5, 2), money(7, 0, 'JPY'), money(1, 3), money(0, 2)]).toEqual(['1234.50 EUR', '-0.05', '7 JPY', '0.001', '0.00'])
  })
  it('reads what people type and refuses the rest', () => {
    expect([toMinor('12,5', 2), toMinor('0.07', 2), toMinor('1.005', 2), toMinor('-1', 2), toMinor('1e3', 2), toMinor('5', 0)]).toEqual([1250, 7, null, null, null, 5])
    expect([toDecimal('0,0125'), toDecimal('1.1234567'), toDecimal('x'), toDecimal('')]).toEqual(['0.0125', null, null, null])
  })
  it('knows the months', () => {
    expect(lastMonth(new Date('2026-01-31T23:00:00Z'))).toBe('2025-12')
    expect(months(3, new Date('2026-02-01T00:00:00Z'))).toEqual(['2026-02', '2026-01', '2025-12'])
  })
})

describe('demo', () => {
  const q = new URLSearchParams()
  const ans = (method: string, p: string[], body: unknown = null) => businessDemo(method, p, q, body) as { status: number; body: string }
  const get = (p: string[]) => JSON.parse(ans('GET', p).body)
  it('issues a month once, and again after it was taken back', () => {
    const c = get([]).customers[0]
    const ask = { customer: c.id, month: lastMonth() }
    const first = ans('POST', ['invoices'], ask)
    expect(first.status).toBe(201)
    const i = JSON.parse(first.body)
    expect(i.net + i.tax).toBe(i.total)
    expect(businessDemo('POST', ['invoices'], q, ask)!.status).toBe(409)
    expect(businessDemo('POST', ['invoices', i.number, 'credit'], q, { net: 0, reason: 'x' })!.status).toBe(201)
    expect(businessDemo('POST', ['invoices'], q, ask)!.status).toBe(201)
  })
})
