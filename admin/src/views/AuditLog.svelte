<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { formatDate, formatTime, humanError } from '../lib/format.js'
  import { createLatestGuard } from '../lib/latest.js'
  import Chevron from '../lib/Chevron.svelte'

  // Russian labels are the screen's local dictionary (spec 07 §7): select
  // options come from the server (/admin/api/audit/events) while the labels
  // come from here. A new event missing from the dictionary shows as its code, in monospace.
  const EVENT_LABELS = {
    subscription_created: 'Подписка создана',
    trial_created: 'Пробная подписка создана',
    trial_bound: 'Пробная подписка привязана',
    subscription_reanimated: 'Подписка восстановлена',
    subscription_renewed: 'Подписка продлена',
    plan_changed: 'Сменён тариф',
    subscription_expired: 'Подписка истекла',
    downgraded_to_free: 'Понижение до free',
    subscription_revoked: 'Доступ отозван',
    subscription_deleted: 'Подписка удалена',
    trial_deleted: 'Пробная подписка удалена',
    reminder_sent: 'Отправлено напоминание',
    traffic_notified: 'Отправлено трафик-уведомление',
    traffic_reset: 'Сброшен трафик подписки',
    order_created: 'Заказ создан',
    payment_confirmed: 'Оплата подтверждена',
    payment_refunded: 'Платёж возвращён',
    payment_auto_refunded: 'Платёж возвращён автоматически',
    order_expired: 'Заказ истёк',
    order_canceled: 'Заказ отменён',
    chargeback_received: 'Получен чарджбэк',
    payment_creation_uncertain: 'Неопределённый исход платежа',
    broadcast_started: 'Рассылка запущена',
    broadcast_completed: 'Рассылка завершена',
    broadcast_failed: 'Рассылка провалилась',
    broadcast_canceled: 'Рассылка отменена',
    broadcast_created: 'Рассылка создана',
    broadcast_updated: 'Рассылка изменена',
    broadcast_retried: 'Повтор рассылки',
    broadcast_deleted: 'Рассылка удалена',
    node_created: 'Узел добавлен',
    node_updated: 'Узел изменён',
    node_deleted: 'Узел удалён',
    plan_nodes_changed: 'Состав узлов тарифа изменён',
    plan_created: 'Тариф создан',
    plan_updated: 'Тариф изменён',
    plan_deleted: 'Тариф удалён',
    sync_run_degraded: 'Синк прошёл с отказами',
    orphaned_clients_revoked: 'Осиротевшие клиенты отозваны',
    product_created: 'Продукт создан',
    product_updated: 'Продукт изменён',
    product_deleted: 'Продукт удалён',
    invite_created: 'Инвайт создан',
    invite_deleted: 'Инвайт удалён'
  }

  const ENTITY_LABELS = {
    subscription: 'подписка',
    order: 'заказ',
    broadcast: 'рассылка',
    plan: 'план',
    node: 'нода',
    product: 'продукт',
    invite: 'инвайт',
    system: 'система'
  }

  const ACTOR_LABELS = {
    user: 'пользователь',
    admin: 'админ',
    worker: 'воркер',
    payment_provider: 'платёжный провайдер',
    system: 'система'
  }

  /** @type {import('../lib/types.js').AuditEntry[]} */
  let items = $state([])
  let total = $state(0)
  let loading = $state(true)
  let error = $state('')
  let updatedAt = $state(null)

  /** @type {string[]} */
  let events = $state([])
  /** @type {string[]} */
  let entityTypes = $state([])
  /** @type {string[]} */
  let actorTypes = $state([])

  let filterEvent = $state('')
  let filterEntityType = $state('')
  let filterActorType = $state('')
  let filterEntityId = $state('')
  let fromDate = $state('')
  let toDate = $state('')
  // Default order — newest first (spec 07 §7); changing filters does not reset
  // it, switching to asc is an explicit user action.
  let newestFirst = $state(true)
  let limit = $state(50)
  let offset = $state(0)

  // Expansion: a single row expands; the /admin/api/audit/{id} response is
  // cached for the lifetime of the list — re-expansion does not refetch.
  let expandedId = $state(null)
  let detailsCache = $state({})

  function eventLabel(value) {
    return EVENT_LABELS[value] || value
  }

  function entityLabel(value) {
    return ENTITY_LABELS[value] || value
  }

  function actorLabel(value) {
    return ACTOR_LABELS[value] || value
  }

  // null in old/new_state is interpreted by the semantics of migration 039.
  function stateMeaning(event) {
    if (event.endsWith('_deleted')) return 'Сущность удалена, полей не осталось'
    if (event.endsWith('_created')) return 'Сущность создана, полей до этого не было'
    return 'Поля не менялись'
  }

  function detailsText(details) {
    if (details === null || details === undefined) return ''
    if (typeof details === 'string') return details
    if (typeof details !== 'object') return String(details)
    const keys = Object.keys(details)
    if (keys.length === 0) return ''
    return JSON.stringify(details)
  }

  function stateText(value) {
    if (value === null || value === undefined) return null
    if (typeof value === 'string') {
      try {
        return JSON.stringify(JSON.parse(value), null, 2)
      } catch {
        return value
      }
    }
    return JSON.stringify(value, null, 2)
  }

  // ---- data --------------------------------------------------------------
  async function loadRegistry() {
    try {
      const data = await api.get('/admin/api/audit/events')
      events = data.events || []
      entityTypes = data.entity_types || []
      actorTypes = data.actor_types || []
    } catch (err) {
      // The registry is only needed for filters: the list keeps working even if it
      // fails, event codes simply stay visible as-is.
      console.warn('audit events registry failed', err)
    }
  }

  // Filter race: a response for the old filters must not overwrite the new rows.
  const latest = createLatestGuard()

  async function load() {
    const isCurrent = latest.begin()
    loading = true
    error = ''
    try {
      const query = new URLSearchParams()
      query.set('limit', String(limit))
      query.set('offset', String(offset))
      query.set('sort', 'created_at')
      query.set('order', newestFirst ? 'desc' : 'asc')
      if (filterEvent) query.set('event', filterEvent)
      if (filterEntityType) query.set('entity_type', filterEntityType)
      if (filterActorType) query.set('actor_type', filterActorType)
      const entityID = filterEntityId.trim()
      if (entityID) query.set('entity_id', entityID)
      if (fromDate) query.set('from', fromDate)
      if (toDate) query.set('to', toDate)

      const data = await api.get(`/admin/api/audit?${query.toString()}`)
      if (!isCurrent()) return
      items = data.items || []
      total = data.total || 0
      updatedAt = new Date().toISOString()
    } catch (err) {
      if (!isCurrent()) return
      items = []
      total = 0
      error = humanError(err)
    } finally {
      if (isCurrent()) loading = false
    }
  }

  // Changing filters or the page size returns to the first page and keeps the
  // selected order (desc by default, spec 07 §7).
  function applyFilters() {
    offset = 0
    load()
  }

  function resetFilters() {
    filterEvent = ''
    filterEntityType = ''
    filterActorType = ''
    filterEntityId = ''
    fromDate = ''
    toDate = ''
    newestFirst = true
    limit = 50
    offset = 0
    load()
  }

  async function toggleRow(row) {
    if (expandedId === row.id) {
      expandedId = null
      return
    }

    expandedId = row.id
    if (detailsCache[row.id]) return

    try {
      detailsCache = { ...detailsCache, [row.id]: await api.get(`/admin/api/audit/${row.id}`) }
    } catch (err) {
      // Expansion is read-only: an error does not take the list down.
      error = humanError(err)
    }
  }

  function expandedDetail(id) {
    return detailsCache[id] || null
  }

  async function copyState(id, key) {
    const detail = detailsCache[id]
    if (!detail) return
    const text = stateText(detail[key])
    if (text === null) return
    try {
      await navigator.clipboard.writeText(text)
    } catch {
      // Clipboard unavailable — silently ignored, the button is not critical.
    }
  }

  onMount(() => {
    // Order/subscription/invite cards put a preset here (a one-shot key): the
    // audit log opens already filtered to their entity.
    const search = sessionStorage.getItem('admin_search')
    if (search) {
      sessionStorage.removeItem('admin_search')
      try {
        const preset = JSON.parse(search)
        if (preset.screen === 'audit') {
          if (preset.entity_type) filterEntityType = preset.entity_type
          if (preset.entity_id) filterEntityId = String(preset.entity_id)
        }
      } catch {
        // garbage in storage — ignored
      }
    }
    loadRegistry()
    load()
  })
</script>

<div class="page-head">
  <div>
    <h1>Журнал аудита</h1>
    <p class="subtitle">Кто, когда и что менял. Экран только для чтения.</p>
  </div>
  <span class="badge-ro">только чтение</span>
</div>

{#if error}
  <div class="notice notice-error">
    {error}
    <button class="btn btn-ghost" onclick={load}>Повторить</button>
  </div>
{/if}

<div class="panel">
  <div class="toolbar">
    <select bind:value={filterEvent} onchange={applyFilters} aria-label="Тип события">
      <option value="">Все события</option>
      {#each events as ev (ev)}
        <option value={ev}>{eventLabel(ev)}</option>
      {/each}
    </select>
    <select bind:value={filterEntityType} onchange={applyFilters} aria-label="Сущность">
      <option value="">Все сущности</option>
      {#each entityTypes as et (et)}
        <option value={et}>{entityLabel(et)}</option>
      {/each}
    </select>
    <select bind:value={filterActorType} onchange={applyFilters} aria-label="Исполнитель">
      <option value="">Все исполнители</option>
      {#each actorTypes as at (at)}
        <option value={at}>{actorLabel(at)}</option>
      {/each}
    </select>
    <input
      type="text"
      placeholder="ID сущности"
      bind:value={filterEntityId}
      onkeydown={(e) => e.key === 'Enter' && applyFilters()}
      aria-label="ID сущности"
    />
    <input type="date" bind:value={fromDate} onchange={applyFilters} aria-label="С даты" />
    <input type="date" bind:value={toDate} onchange={applyFilters} aria-label="По дату" />
    <select bind:value={newestFirst} onchange={applyFilters} aria-label="Порядок">
      <option value={true}>Сначала новые</option>
      <option value={false}>Сначала старые</option>
    </select>
    {#if updatedAt}<span class="muted small">Обновлено в {formatTime(updatedAt)}</span>{/if}
    <button class="btn btn-primary" onclick={() => load()}>Обновить</button>
  </div>

  {#if loading}
    <div class="empty">Загрузка…</div>
  {:else if items.length === 0}
    <div class="empty">
      Записей не найдено
      <button class="btn btn-ghost" onclick={resetFilters}>Сбросить фильтры</button>
    </div>
  {:else}
    <table>
      <thead>
        <tr>
          <th>Время</th>
          <th>Событие</th>
          <th>Сущность</th>
          <th>ID сущности</th>
          <th>Исполнитель</th>
          <th>Детали</th>
        </tr>
      </thead>
      <tbody>
        {#each items as row (row.id)}
          <tr
            class="row"
            class:expanded={expandedId === row.id}
          >
            <td class="nowrap">
              <button
                type="button"
                class="row-toggle"
                aria-expanded={expandedId === row.id}
                onclick={() => toggleRow(row)}
              >
                <span>{formatDate(row.created_at)}</span>
                <span class="row-toggle-caret" aria-hidden="true">{expandedId === row.id ? ' ▾' : ' ▸'}</span>
              </button>
            </td>
            <td class="mono" title={row.event}>{eventLabel(row.event)}</td>
            <td>
              {entityLabel(row.entity_type)}{row.entity_id ? ` #${row.entity_id}` : ''}
            </td>
            <td class="mono">{row.entity_id ?? '—'}</td>
            <td><span class="actor-badge actor-{row.actor_type}">{actorLabel(row.actor_type)}</span></td>
            <td class="details-cell">
              {#if detailsText(row.details)}
                <span class="details-compact" title={detailsText(row.details)}>
                  {detailsText(row.details)}
                </span>
              {:else}{''}{/if}
            </td>
          </tr>
          {#if expandedId === row.id}
            {@const detail = expandedDetail(row.id)}
            <tr class="expand-row">
              <td colspan="6">
                {#if !detail}
                  <div class="empty">Загрузка записи…</div>
                {:else}
                  <div class="expand-grid">
                    <div>
                      <div class="expand-title">
                        Было
                        {#if stateText(detail.old_state) !== null}
                          <button class="btn btn-ghost" onclick={() => copyState(row.id, 'old_state')}>
                            Скопировать
                          </button>
                        {/if}
                      </div>
                      {#if stateText(detail.old_state) !== null}
                        <pre>{stateText(detail.old_state)}</pre>
                      {:else}
                        <p class="state-note">{stateMeaning(detail.event)}</p>
                      {/if}
                    </div>
                    <div>
                      <div class="expand-title">
                        Стало
                        {#if stateText(detail.new_state) !== null}
                          <button class="btn btn-ghost" onclick={() => copyState(row.id, 'new_state')}>
                            Скопировать
                          </button>
                        {/if}
                      </div>
                      {#if stateText(detail.new_state) !== null}
                        <pre>{stateText(detail.new_state)}</pre>
                      {:else}
                        <p class="state-note">{stateMeaning(detail.event)}</p>
                      {/if}
                    </div>
                    <div>
                      <div class="expand-title">
                        Детали
                        {#if detailsText(detail.details)}
                          <button class="btn btn-ghost" onclick={() => copyState(row.id, 'details')}>
                            Скопировать
                          </button>
                        {/if}
                      </div>
                      {#if detailsText(detail.details)}
                        <pre>{stateText(detail.details)}</pre>
                      {:else}
                        <p class="state-note">Нет</p>
                      {/if}
                    </div>
                  </div>
                  <p class="expand-meta">
                    Исполнитель: <span class="mono">{detail.actor_id ?? '—'}</span>,
                    Сущность: <span class="mono">{detail.entity_id ?? '—'}</span>
                  </p>
                {/if}
              </td>
            </tr>
          {/if}
        {/each}
      </tbody>
    </table>

    <div class="pager">
      <span class="muted">{offset + 1}-{offset + items.length} из {total}</span>
      <button
        class="btn btn-ghost"
        aria-label="Предыдущая страница"
        disabled={offset === 0 || loading}
        onclick={() => {
          offset = Math.max(0, offset - limit)
          load()
        }}
      >
        <Chevron dir="prev" />
      </button>
      <button
        class="btn btn-ghost"
        aria-label="Следующая страница"
        disabled={offset + items.length >= total || loading}
        onclick={() => {
          offset = offset + limit
          load()
        }}
      >
        <Chevron />
      </button>
      <select bind:value={limit} onchange={applyFilters} aria-label="Строк на странице">
        <option value={50}>50</option>
        <option value={100}>100</option>
        <option value={200}>200</option>
      </select>
    </div>
  {/if}
</div>

<style>
  .badge-ro {
    align-self: center;
    padding: 2px 12px;
    border: 1px solid var(--border);
    border-radius: 999px;
    font-size: 12px;
    color: var(--muted);
    white-space: nowrap;
  }

  .toolbar {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
  }

  .toolbar select,
  .toolbar input {
    max-width: 200px;
  }

  .row {
    cursor: default;
  }

  .row-toggle {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    border: 0;
    background: transparent;
    padding: 0;
    font: inherit;
    color: inherit;
    cursor: pointer;
  }

  .row-toggle:hover,
  .row-toggle:focus-visible {
    color: var(--text);
  }

  .row-toggle:focus-visible {
    outline: 2px solid color-mix(in srgb, var(--accent) 40%, transparent);
    outline-offset: 2px;
    border-radius: 4px;
  }

  .row.expanded {
    background: color-mix(in srgb, var(--border) 35%, transparent);
  }

  .nowrap {
    white-space: nowrap;
  }

  .mono {
    font-family: var(--mono, ui-monospace, monospace);
    font-size: 0.9em;
  }

  .actor-badge {
    display: inline-block;
    padding: 1px 8px;
    border-radius: 999px;
    font-size: 12px;
    border: 1px solid var(--border);
    white-space: nowrap;
  }

  /* Badge colors come from the theme: hard-coded dark shades were almost
     invisible on the dark background of the dark theme. */
  .actor-admin {
    border-color: color-mix(in srgb, var(--warn) 55%, transparent);
    color: var(--warn);
  }

  .actor-payment_provider {
    border-color: color-mix(in srgb, var(--accent) 55%, transparent);
    color: var(--accent);
  }

  .actor-system,
  .actor-worker {
    color: var(--muted);
  }

  .details-cell {
    max-width: 260px;
  }

  .details-compact {
    display: inline-block;
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    vertical-align: bottom;
    font-family: var(--mono, ui-monospace, monospace);
    font-size: 0.85em;
  }

  .expand-row > td {
    background: color-mix(in srgb, var(--border) 35%, transparent);
  }

  .expand-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    gap: 12px;
  }

  .expand-title {
    display: flex;
    justify-content: space-between;
    align-items: center;
    font-weight: 600;
    margin-bottom: 4px;
  }

  .expand-grid pre {
    max-height: 240px;
    overflow: auto;
    margin: 0;
    padding: 8px;
    border: 1px solid var(--border);
    border-radius: 6px;
    /* Background and color come from the theme: in the dark theme the block
       stays dark and the text readable. It used to be a hardcoded white
       background with the page color. */
    color: var(--text);
    font-size: 12px;
  }

  .state-note {
    color: var(--muted);
    font-style: italic;
    margin: 0;
  }

  .expand-meta {
    margin: 8px 0 0;
    color: var(--muted);
    font-size: 13px;
  }
</style>
