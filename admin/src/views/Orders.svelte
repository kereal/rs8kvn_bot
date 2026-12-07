<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { formatDate, formatMoney, formatTime, humanError } from '../lib/format.js'
  import { createLatestGuard } from '../lib/latest.js'
  import SortableTh from '../lib/SortableTh.svelte'
  import Chevron from '../lib/Chevron.svelte'

  // Status labels — a local view constant: entity formatting is not the job of
  // the shared format.js (see spec 07 §7).
  const STATUS = {
    pending: { label: 'Ожидает оплаты', cls: 'badge-warn' },
    paid: { label: 'Оплачен', cls: 'badge-ok' },
    expired: { label: 'Истёк', cls: 'badge-muted' },
    canceled: { label: 'Отменён', cls: 'badge-cancel' }
  }

  /** @type {import('../lib/types.js').Order[]} */
  let items = $state([])
  let total = $state(0)
  let loading = $state(true)
  let error = $state('')

  let status = $state('')
  let qInput = $state('')
  let qApplied = $state('')
  // Exact id from global search (order:42): a separate read-only filter that
  // lives until a manual reset — so it is visible the list is narrowed exactly by id.
  let idFilter = $state('')
  // Manual reconciliation: '' = all, 'true' — only uncertain payments.
  let uncertain = $state('')
  let from = $state('')
  let to = $state('')
  let sort = $state('created_at')
  let order = $state('desc')
  let limit = $state(50)
  let offset = $state(0)

  let debounceTimer
  let updatedAt = $state(null)
  // Filter race: a slow response for an old filter must not overwrite the new one.
  const latest = createLatestGuard()

  async function load() {
    const isCurrent = latest.begin()
    loading = true
    error = ''
    const params = new URLSearchParams()
    params.set('limit', String(limit))
    params.set('offset', String(offset))
    if (idFilter) params.set('id', idFilter)
    if (status) params.set('status', status)
    if (uncertain) params.set('uncertain', uncertain)
    if (qApplied) params.set('q', qApplied)
    if (from) params.set('from', from)
    if (to) params.set('to', to)
    params.set('sort', sort)
    params.set('order', order)

    try {
      const data = await api.get(`/admin/api/orders?${params}`)
      if (!isCurrent()) return
      items = data.items || []
      total = data.total || 0
      updatedAt = new Date().toISOString()
    } catch (err) {
      if (!isCurrent()) return
      // Do not show the previous filter's rows as the result of a new one.
      items = []
      total = 0
      error = humanError(err)
    } finally {
      if (isCurrent()) loading = false
    }
  }

  onMount(() => {
    // Global search puts a preset here; the key is one-shot.
    const search = sessionStorage.getItem('admin_search')
    if (search) {
      sessionStorage.removeItem('admin_search')
      try {
        const preset = JSON.parse(search)
        if (preset.screen === 'orders' && preset.q) {
          // order:42 carries the exact id: filter by it only — q ("42") together with id
          // would give an intersection of "exact id AND looks like 42" and an empty list.
          if (preset.id) {
            idFilter = preset.id
            qInput = preset.q
          } else {
            qInput = preset.q
            qApplied = preset.q
          }
        }
        // Transition from the Overview to uncertain payments.
        if (preset.screen === 'orders' && preset.uncertain) uncertain = preset.uncertain
      } catch {
        // garbage in storage — ignored
      }
    }
    load()
  })

  function resetAndLoad() {
    offset = 0
    load()
  }

  function resetFilters() {
    status = ''
    qInput = ''
    qApplied = ''
    idFilter = ''
    uncertain = ''
    from = ''
    to = ''
    sort = 'created_at'
    order = 'desc'
    resetAndLoad()
  }

  // Search is server-side, with a 300 ms debounce.
  function scheduleSearch() {
    clearTimeout(debounceTimer)
    debounceTimer = setTimeout(() => {
      const value = qInput.trim()
      if (value === qApplied) return
      qApplied = value
      resetAndLoad()
    }, 300)
  }

  function sortBy(column) {
    if (sort === column) {
      order = order === 'desc' ? 'asc' : 'desc'
    } else {
      sort = column
      order = 'desc'
    }
    resetAndLoad()
  }

  function pageFirst() {
    return total === 0 ? 0 : offset + 1
  }

  function pageLast() {
    return Math.min(offset + limit, total)
  }

  function hasPrev() {
    return offset > 0
  }

  function hasNext() {
    return offset + limit < total
  }

  function prevPage() {
    offset -= limit
    load()
  }

  function nextPage() {
    offset += limit
    load()
  }

  // Charged differs from the amount — the provider kept a fee: highlight.
  function feeDiffers(row) {
    return row.callback_amount_cents !== null && row.callback_amount_cents !== row.amount_cents
  }

  function statusMeta(row) {
    return STATUS[row.status] || { label: row.status, cls: 'badge-muted' }
  }
</script>

<div class="page-head">
  <div>
    <h1>
      Заказы
      <span class="badge badge-muted">только чтение</span>
      {#if idFilter}<span class="badge badge-warn">id: {idFilter}</span>{/if}
    </h1>
    <p class="subtitle">
      Разбор платежей. Статусы меняются только платёжными транзакциями бота: вручную их
      править нельзя, чтобы не разойтись с провайдером.
    </p>
  </div>
  <div class="head-actions">
    {#if updatedAt}<span class="muted refreshed">Обновлено в {formatTime(updatedAt)}</span>{/if}
    <button class="btn" onclick={load} disabled={loading}>Обновить</button>
  </div>
</div>

{#if error}
  <div class="notice notice-error">
    {error}
    <button class="btn btn-ghost" onclick={load}>Повторить</button>
  </div>
{/if}

<div class="panel">
  <div class="toolbar">
    <input
      class="search"
      type="search"
      aria-label="Поиск по telegram_id или ID платежа"
      placeholder="telegram_id или ID платежа"
      bind:value={qInput}
      oninput={scheduleSearch}
    />
    <select bind:value={status} onchange={resetAndLoad}>
      <option value="">Все статусы</option>
      {#each Object.entries(STATUS) as [value, meta] (value)}
        <option {value}>{meta.label}</option>
      {/each}
    </select>
    <select bind:value={uncertain} onchange={resetAndLoad} aria-label="Ручная сверка">
      <option value="">Все платежи</option>
      <option value="true">Требуют сверки</option>
      <option value="false">Без неопределённых</option>
    </select>
    <input class="date" type="date" aria-label="Создан с" bind:value={from} onchange={resetAndLoad} />
    <input class="date" type="date" aria-label="Создан по" bind:value={to} onchange={resetAndLoad} />
    <span class="muted">найдено {total}</span>
  </div>

  {#if loading}
    <div class="empty">Загрузка…</div>
  {:else if items.length === 0}
    <div class="empty">
      Заказы не найдены
      <button class="btn btn-ghost" onclick={resetFilters}>Сбросить фильтры</button>
    </div>
  {:else}
    <table>
      <thead>
        <tr>
          <SortableTh key="id" label="ID" current={sort} asc={order === 'asc'} onsort={sortBy} />
          <th>Пользователь</th>
          <th>Продукт</th>
          <th>План</th>
          <th>Статус</th>
          <SortableTh key="amount_cents" label="Сумма" num current={sort} asc={order === 'asc'} onsort={sortBy} />
          <th class="num">Списано</th>
          <th>Провайдер</th>
          <SortableTh key="created_at" label="Создан" current={sort} asc={order === 'asc'} onsort={sortBy} />
          <SortableTh key="paid_at" label="Оплачен" current={sort} asc={order === 'asc'} onsort={sortBy} />
        </tr>
      </thead>
      <tbody>
        {#each items as row (row.id)}
          <tr>
            <td class="mono muted">
              <a class="row-link" href="#/orders/{row.id}">{row.id}</a>
            </td>
            <td><a class="row-link mono" href="#/subscriptions/{row.subscription_id}">@{row.telegram_id}</a></td>
            <td>{row.product_name}</td>
            <td>{row.plan_name}</td>
            <td>
              <span class="badge {statusMeta(row).cls}">{statusMeta(row).label}</span>
              {#if row.payment_creation_uncertain}<span class="badge badge-warn">Требует сверки</span>{/if}
            </td>
            <td class="num">{formatMoney(row.amount_cents, row.currency)}</td>
            <td class="num">
              <span class:fee-diff={feeDiffers(row)}>
                {formatMoney(row.callback_amount_cents, row.currency)}
              </span>
            </td>
            <td class="muted">{row.payment_provider || '—'}</td>
            <td>{formatDate(row.created_at)}</td>
            <td>{formatDate(row.paid_at)}</td>
          </tr>
        {/each}
      </tbody>
    </table>
    <div class="pager">
      <span class="muted">{pageFirst()}-{pageLast()} из {total}</span>
      <button class="btn btn-ghost" aria-label="Предыдущая страница" onclick={prevPage} disabled={!hasPrev() || loading}><Chevron dir="prev" /></button>
      <button class="btn btn-ghost" aria-label="Следующая страница" onclick={nextPage} disabled={!hasNext() || loading}><Chevron /></button>
      <select bind:value={limit} onchange={resetAndLoad}>
        <option value={50}>50</option>
        <option value={100}>100</option>
        <option value={200}>200</option>
      </select>
    </div>
  {/if}
</div>

<style>
  .head-actions {
    display: flex;
    align-items: center;
    gap: 8px;
  }

  .refreshed {
    font-size: 12px;
  }

  .date {
    padding: 8px 12px;
    border: 1px solid var(--border);
    border-radius: 8px;
    background: var(--bg);
  }

  .badge-cancel {
    background: var(--danger-soft);
    color: var(--danger);
  }

  .fee-diff {
    color: var(--warn);
    font-weight: 600;
  }

  .row-link {
    color: inherit;
    text-decoration: none;
    white-space: nowrap;
  }

  .row-link:hover {
    color: var(--accent);
    text-decoration: underline;
  }
</style>
