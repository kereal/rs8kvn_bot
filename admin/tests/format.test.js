import assert from 'node:assert/strict'
import test from 'node:test'

import { createLatestGuard } from '../src/lib/latest.js'
import { formatMoney, humanError } from '../src/lib/format.js'

test('formatMoney never throws on an unknown currency', () => {
  assert.doesNotThrow(() => formatMoney(10000, 'ABC'))
  assert.equal(formatMoney(10000, 'ABC'), '100 ABC')
})

test('formatMoney falls back for empty or malformed codes', () => {
  // Intl inserts a non-breaking space before the symbol for fiat currencies.
  assert.equal(formatMoney(10000, '').replace(/\u00a0/g, ' '), '100 ₽')
  assert.equal(formatMoney(10000, 'r u'), '100 R U')
  assert.equal(formatMoney(null, 'ABC'), '—')
})

test('formatMoney keeps XTR as whole Stars', () => {
  assert.equal(formatMoney(199, 'XTR'), '199 Stars')
})

test('formatMoney formats known fiat currencies', () => {
  assert.match(formatMoney(150050, 'RUB').replace(/\u00a0/g, ' '), /1 500,5/)
  // USD has no "$1" prefix in ru-RU: the symbol follows the number.
  assert.match(formatMoney(1000, 'USD').replace(/\u00a0/g, ' '), /10 \$/)
})

test('humanError never leaks the raw technical message', () => {
  assert.equal(humanError({ code: 'validation', message: 'invalid product' }), 'Проверьте поля формы — сервер отклонил значения')
  assert.equal(humanError({ code: 'rate_limited', message: 'too many' }), 'Слишком много попыток — подождите минуту')
  assert.equal(humanError({ code: 'conflict', message: 'x' }), 'Конфликт состояния — обновите список')
  assert.equal(humanError({ code: 'unknown', message: 'boom' }), 'Неизвестная ошибка')
})

test('a stale list response cannot overwrite a newer one', async () => {
  const guard = createLatestGuard()
  let items = []

  const slow = (async () => {
    const isCurrent = guard.begin()
    await new Promise((resolve) => setTimeout(resolve, 20))
    if (!isCurrent()) return
    items = ['filter-A']
  })()

  const fast = (async () => {
    const isCurrent = guard.begin()
    await new Promise((resolve) => setTimeout(resolve, 1))
    if (!isCurrent()) return
    items = ['filter-B']
  })()

  await Promise.all([slow, fast])

  assert.deepEqual(items, ['filter-B'])
})

test('cancel invalidates in-flight requests', async () => {
  const guard = createLatestGuard()
  let applied = false

  const isCurrent = guard.begin()
  guard.cancel()

  await Promise.resolve()

  if (isCurrent()) applied = true

  assert.equal(applied, false)
})
