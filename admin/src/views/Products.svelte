<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { KNOWN_CURRENCIES, formatDays, formatMoney, formatTime, fromMinorUnits, humanError, toMinorUnits } from '../lib/format.js'
  import { createLatestGuard } from '../lib/latest.js'
  import Modal from '../lib/Modal.svelte'

  /** @type {import('../lib/types.js').Product[]} */
  let items = $state([])
  /** @type {import('../lib/types.js').Plan[]} */
  let plans = $state([])
  let loading = $state(true)
  let error = $state('')
  let updatedAt = $state(null)
  let notice = $state('')

  /** @type {import('../lib/types.js').PaymentConfig|null} */
  let payment = $state(null)

  const PROVIDER_LABEL = { telegram_stars: 'Telegram Stars', platega: 'Platega' }

  let query = $state('')
  let planFilter = $state('all')
  let onlyActive = $state(false)

  let formOpen = $state(false)
  let saving = $state(false)
  let formError = $state('')
  let form = $state(emptyForm())
  // XTR: the minor unit is a whole Star, the numeric input unit and the labels change.
  let starsCurrency = $derived(String(form.currency || 'RUB').trim().toUpperCase() === 'XTR')

  function emptyForm() {
    return {
      id: 0,
      plan_id: 0,
      name: '',
      duration_days: 30,
      // The value is in the units of the chosen currency: rubles for RUB, Stars for XTR.
      price: 0,
      currency: 'RUB',
      is_active: true
    }
  }

  const latest = createLatestGuard()

  async function load() {
    const isCurrent = latest.begin()
    loading = true
    error = ''
    try {
      const [products, planList] = await Promise.all([
        api.get('/admin/api/products'),
        api.get('/admin/api/plans')
      ])
      if (!isCurrent()) return
      items = products.items || []
      plans = planList.items || []
      updatedAt = new Date().toISOString()
    } catch (err) {
      if (!isCurrent()) return
      items = []
      plans = []
      error = humanError(err)
    } finally {
      if (isCurrent()) loading = false
    }
  }

  // The payment mode is shown separately and silently: without it the catalog still reads.
  async function loadPayment() {
    try {
      payment = await api.get('/admin/api/payment/config')
    } catch {
      payment = null
    }
  }

  onMount(() => {
    load()
    loadPayment()
  })

  // The product's currency against the active provider's capability. No data or
  // payments disabled — no warning: the hint must not lie.
  function currencySupported(currency) {
    if (!payment?.enabled || !payment.supported_currencies?.length) return true
    return payment.supported_currencies.includes(String(currency || '').toUpperCase())
  }

  let unsupportedCurrencies = $derived.by(() => {
    const bad = new Set()
    for (const item of items) {
      const currency = String(item.currency || '').toUpperCase()
      if (currency && !currencySupported(currency)) bad.add(currency)
    }
    return [...bad]
  })

  let rows = $derived.by(() => {
    const needle = query.trim().toLowerCase()
    return items.filter((item) => {
      if (planFilter !== 'all' && String(item.plan_id) !== planFilter) return false
      if (onlyActive && !item.is_active) return false
      if (needle) {
        const name = displayName(item).toLowerCase()
        if (!name.includes(needle)) return false
      }
      return true
    })
  })

  // An empty name is not an empty cell: show the duration ("30 дней").
  function displayName(item) {
    return item.name || formatDays(item.duration_days)
  }

  function priceLabel(item) {
    if (!item.price_cents) return 'бесплатно'
    return formatMoney(item.price_cents, item.currency)
  }

  // Russian plural forms: 1 подписка, 2 подписки, 5 подписок.
  function plural(count, one, few, many) {
    const mod10 = count % 10
    const mod100 = count % 100
    if (mod10 === 1 && mod100 !== 11) return `${count} ${one}`
    if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return `${count} ${few}`
    return `${count} ${many}`
  }

  // Counters arrive in the contract's details (in_use code), not as error text.
  function inUseText(err) {
    const details = err?.details || {}
    const parts = []
    if (details.subscriptions > 0) {
      parts.push(plural(details.subscriptions, 'подписка', 'подписки', 'подписок'))
    }
    if (details.orders > 0) {
      parts.push(plural(details.orders, 'заказ', 'заказа', 'заказов'))
    }
    if (parts.length === 0) return humanError(err)
    return `нельзя удалить: ${parts.join(', ')}`
  }

  function openCreate() {
    form = emptyForm()
    if (planFilter !== 'all') {
      form.plan_id = Number(planFilter)
    } else if (plans.length === 1) {
      form.plan_id = plans[0].id
    }
    formError = ''
    formOpen = true
  }

  function openEdit(item) {
    form = {
      id: item.id,
      plan_id: item.plan_id,
      name: item.name,
      duration_days: item.duration_days,
      // XTR: minor units are the Stars themselves, no inverse division by 100.
      price: fromMinorUnits(item.price_cents, item.currency),
      currency: String(item.currency || 'RUB').toUpperCase(),
      is_active: item.is_active
    }
    formError = ''
    formOpen = true
  }

  async function save() {
    if (!form.plan_id) {
      formError = 'Выберите план'
      return
    }

    const currency = String(form.currency || 'RUB').trim().toUpperCase()
    const isStars = currency === 'XTR'
    const price = Number(form.price)

    if (!Number.isFinite(price) || price < 0) {
      formError = isStars ? 'Цена в Stars — неотрицательное целое число' : 'Цена должна быть неотрицательной'
      return
    }

    if (isStars && (!Number.isInteger(price) || price <= 0)) {
      formError = 'Цена в Stars — целое положительное число'
      return
    }

    const payload = {
      plan_id: form.plan_id,
      name: form.name.trim(),
      duration_days: Number(form.duration_days) || 0,
      // Unit conversion lives only in format.js.
      price_cents: toMinorUnits(price, currency),
      currency,
      is_active: form.is_active
    }

    saving = true
    formError = ''
    try {
      if (form.id) {
        await api.put(`/admin/api/products/${form.id}`, payload)
        notice = `Продукт «${payload.name || formatDays(payload.duration_days)}» сохранён`
      } else {
        await api.post('/admin/api/products', payload)
        notice = `Продукт «${payload.name || formatDays(payload.duration_days)}» создан`
      }
      formOpen = false
      await load()
    } catch (err) {
      // The refusal after the first order is explained more concretely than a generic "cannot edit".
      formError =
        err?.details?.reason === 'immutable_after_order'
          ? 'После первого заказа менять название, срок и цену нельзя — только «в продаже»'
          : humanError(err)
    } finally {
      saving = false
    }
  }

  async function remove(item) {
    const ok = confirm(`Удалить продукт «${displayName(item)}»? Действие необратимо.`)
    if (!ok) return

    error = ''
    try {
      await api.del(`/admin/api/products/${item.id}`)
      notice = `Продукт «${displayName(item)}» удалён`
      await load()
    } catch (err) {
      error = inUseText(err)
    }
  }
</script>

<div class="page-head">
  <div>
    <h1>Продукты</h1>
    <p class="subtitle">
      Каталог продажи: план × срок × цена. Покупка создаёт заказ и привязывает подписку к плану;
      существующие подписки читают цену из заказа. После первого заказа продукт замораживается —
      менять можно только признак «в продаже».
    </p>
  </div>
  <div class="head-actions">
    {#if updatedAt}<span class="muted small">Обновлено в {formatTime(updatedAt)}</span>{/if}
    <button class="btn btn-primary" onclick={openCreate}>Новый продукт</button>
  </div>
</div>

{#if notice}
  <div class="notice notice-ok">{notice}</div>
{/if}
{#if unsupportedCurrencies.length > 0}
  <!-- A warning, not a block: the currency stays the catalog's business. -->
  <div class="notice nav-warn">
    Активный провайдер {PROVIDER_LABEL[payment.provider] || payment.provider} не принимает валюты:
    {unsupportedCurrencies.join(', ')}. Такие продукты не смогут продаваться, пока провайдер не сменится.
  </div>
{/if}
{#if error}
  <div class="notice notice-error">
    {error}
    <button class="btn btn-ghost" onclick={load}>Повторить</button>
  </div>
{/if}

<div class="panel">
  <div class="toolbar">
    <input class="search" type="search" aria-label="Поиск по названию" placeholder="Поиск по названию" bind:value={query} />
    <select bind:value={planFilter}>
      <option value="all">Все планы</option>
      {#each plans as plan (plan.id)}
        <option value={String(plan.id)}>{plan.name}</option>
      {/each}
    </select>
    <label class="checkbox">
      <input type="checkbox" bind:checked={onlyActive} />
      только активные
    </label>
    <span class="muted">{rows.length} из {items.length}</span>
  </div>

  {#if loading}
    <div class="empty">Загрузка…</div>
  {:else if rows.length === 0}
    <div class="empty">
      {items.length === 0 ? 'Пока нет продуктов' : 'Ничего не найдено'}
      {#if items.length === 0}
        <div style="margin-top:12px">
          <button class="btn btn-primary" onclick={openCreate}>Создать продукт</button>
        </div>
      {/if}
    </div>
  {:else}
    <table>
      <thead>
        <tr>
          <th>ID</th>
          <th>Название</th>
          <th>План</th>
          <th>Срок</th>
          <th class="num">Цена</th>
          <th>Статус</th>
          <th class="num">Подписки</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        {#each rows as item (item.id)}
          <tr>
            <td class="mono muted">{item.id}</td>
            <td>{displayName(item)}</td>
            <td>{item.plan_name}</td>
            <td>{formatDays(item.duration_days)}</td>
            <td class="num">
              {priceLabel(item)}
              {#if !currencySupported(item.currency)}
                <div class="badge badge-warn">валюта не поддерживается</div>
              {/if}
            </td>
            <td>
              {#if item.is_active}
                <span class="badge badge-ok">в продаже</span>
              {:else}
                <span class="badge badge-muted">скрыт</span>
              {/if}
            </td>
            <td class="num">
              {#if item.subscriptions_count > 0}
                {item.subscriptions_count}
              {:else}
                <span class="muted">0</span>
              {/if}
            </td>
            <td class="actions">
              <button class="btn btn-ghost" onclick={() => openEdit(item)}>Изменить</button>
              <button
                class="btn btn-ghost btn-danger"
                title={item.subscriptions_count > 0 || item.orders_count > 0
                  ? 'Продукт используется подписками или заказами'
                  : 'Удалить продукт'}
                onclick={() => remove(item)}
              >
                Удалить
              </button>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</div>

<Modal bind:open={formOpen} title={form.id ? 'Изменить продукт' : 'Новый продукт'}>
  <div class="field">
    <label for="product-plan">План</label>
    <select id="product-plan" bind:value={form.plan_id} disabled={form.id > 0}>
      <option value={0}>— выберите план —</option>
      {#each plans as plan (plan.id)}
        <option value={plan.id}>{plan.name}</option>
      {/each}
    </select>
    {#if form.id > 0}
      <span class="hint">План изменить нельзя: удалите продукт и создайте заново.</span>
    {/if}
  </div>
  <div class="field">
    <label for="product-name">Название</label>
    <input id="product-name" type="text" maxlength="100" placeholder="Например, 30 дней" bind:value={form.name} />
  </div>
  <div class="field">
    <label for="product-duration">Срок (дней)</label>
    <input id="product-duration" type="number" min="1" max="3650" bind:value={form.duration_days} />
  </div>
  <div class="field">
    <label for="product-price">{starsCurrency ? 'Цена (Stars)' : 'Цена (₽)'}</label>
    <input
      id="product-price"
      type="number"
      min={starsCurrency ? 1 : 0}
      step={starsCurrency ? 1 : '0.01'}
      bind:value={form.price}
    />
    {#if starsCurrency}
      <span class="hint">Stars — целое число, 1 Star = 1 minor unit в API.</span>
    {/if}
    {#if payment?.enabled && !currencySupported(form.currency)}
      <span class="hint warn-hint">
        Активный провайдер ({PROVIDER_LABEL[payment.provider] || payment.provider}) не принимает
        {String(form.currency || '').toUpperCase() || '—'}. Продукт сохранится, но продать его нельзя.
      </span>
    {/if}
  </div>
  <div class="field">
    <label for="product-currency">Валюта</label>
    <!-- A registry of currencies, not free text: an unknown code is rejected by the
         server, and without it the panel cannot render amounts (Intl.NumberFormat). -->
    <select id="product-currency" bind:value={form.currency}>
      {#each KNOWN_CURRENCIES as code}
        <option value={code}>{code}</option>
      {/each}
    </select>
  </div>
  <label class="checkbox">
    <input type="checkbox" bind:checked={form.is_active} />
    в продаже
  </label>
  {#if formError}
    <div class="notice notice-error" style="margin:0">{formError}</div>
  {/if}

  {#snippet footer()}
    <button class="btn" onclick={() => (formOpen = false)} disabled={saving}>Отмена</button>
    <button class="btn btn-primary" onclick={save} disabled={saving}>
      {saving ? 'Сохраняем…' : 'Сохранить'}
    </button>
  {/snippet}
</Modal>

<style>
  .head-actions {
    display: flex;
    align-items: center;
    gap: 10px;
  }

  .toolbar select {
    width: auto;
  }

  .warn-hint {
    color: var(--warn);
  }
</style>
