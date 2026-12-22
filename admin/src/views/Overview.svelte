<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { formatDate, formatMoney, formatTime, humanError } from '../lib/format.js'
  import { createLatestGuard } from '../lib/latest.js'
  import GlobalSearch from '../lib/GlobalSearch.svelte'

  /** @type {import('../lib/types.js').Overview|null} */
  let data = $state(null)
  let loading = $state(true)
  let error = $state('')
  let updatedAt = $state(null)

  /** @type {import('../lib/types.js').RevenueResponse|null} */
  let revenue = $state(null)
  let revenueDays = $state(30)
  // Currency of the revenue aggregate: '' — server auto choice (RUB when present,
  // otherwise the first available), otherwise a specific code from revenue.currencies.
  let revenueCurrency = $state('')
  const latest = createLatestGuard()
  const revenueLatest = createLatestGuard()
  // Revenue loads separately and silently: an aggregate failure must not take down the
  // whole "Состояние" screen — the card shows "—", the rest stays alive.
  let revenueError = $state(false)
  // Freshness of the aggregate is shown separately: revenue reloads itself
  // (period/currency), its time does not have to match the time of the main screen.
  let revenueUpdatedAt = $state(null)

  /** @type {import('../lib/types.js').PaymentConfig|null} */
  let payment = $state(null)

  // Last manual node health-check (in the panel process's memory).
  /** @type {import('../lib/types.js').NodeHealthCheck|null} */
  let nodeHealth = $state(null)

  // Providers are labels, not business logic; an unknown code is shown raw.
  const PROVIDER_LABEL = { telegram_stars: 'Telegram Stars', platega: 'Platega' }

  async function load() {
    const isCurrent = latest.begin()
    loading = true
    error = ''
    try {
      const next = await api.get('/admin/api/overview')
      if (!isCurrent()) return
      data = next
      updatedAt = new Date().toISOString()
    } catch (err) {
      if (!isCurrent()) return
      data = null
      error = humanError(err)
    } finally {
      if (isCurrent()) loading = false
    }
    loadRevenue()
    loadPayment()
    loadNodeHealth()
  }

  // Node health is a manual run, so the card shows its result, not a
  // live poll; without a result the screen still works.
  async function loadNodeHealth() {
    try {
      nodeHealth = await api.get('/admin/api/nodes/health')
    } catch {
      nodeHealth = null
    }
  }

  // The payment mode loads separately and silently: without it the screen works.
  async function loadPayment() {
    try {
      payment = await api.get('/admin/api/payment/config')
    } catch {
      payment = null
    }
  }

  async function loadRevenue() {
    const isCurrent = revenueLatest.begin()
    revenueError = false
    try {
      const currencyQuery = revenueCurrency ? `&currency=${encodeURIComponent(revenueCurrency)}` : ''
      const next = await api.get(`/admin/api/revenue?days=${revenueDays}${currencyQuery}`)
      if (!isCurrent()) return
      revenue = next
      revenueUpdatedAt = new Date().toISOString()
    } catch {
      if (!isCurrent()) return
      revenue = null
      revenueError = true
    }
  }

  // Period and currency reload the aggregate from scratch: the answer belongs
  // strictly to one currency, the server cannot and must not mix them.
  function reloadRevenue() {
    revenue = null
    loadRevenue()
  }

  // Bar height as a percentage of the maximum; zero days are a minimal bar.
  function revBarPct(cents) {
    const max = Math.max(...(revenue?.days || []).map((d) => d.revenue_cents), 1)
    return Math.max(2, Math.round((cents / max) * 100))
  }

  onMount(load)

  // Status dictionaries are local view constants: entity labels are not the job of
  // the shared format.js. An unknown key is shown as the raw value from the API.
  const SUB_STATUS = {
    active: { label: 'Активны', cls: 'badge-ok' },
    expired: { label: 'Истекли', cls: 'badge-muted' },
    paused: { label: 'Пауза', cls: 'badge-warn' },
    canceled: { label: 'Отменены', cls: 'badge-cancel' },
    revoked: { label: 'Отозваны', cls: 'badge-cancel' }
  }

  const BINDING_STATUS = {
    active: { label: 'Синхронизированы', cls: 'badge-ok' },
    pending_add: { label: 'Ожидают добавления', cls: 'badge-warn' },
    pending_update: { label: 'Ожидают изменения', cls: 'badge-warn' },
    pending_remove: { label: 'Ожидают удаления', cls: 'badge-cancel' }
  }

  const ORDER_STATUS = {
    pending: { label: 'Ожидает оплаты', cls: 'badge-warn' },
    paid: { label: 'Оплачен', cls: 'badge-ok' },
    expired: { label: 'Истёк', cls: 'badge-muted' },
    canceled: { label: 'Отменён', cls: 'badge-cancel' }
  }

  const BROADCAST_STATUS = {
    scheduled: { label: 'Запланирована', cls: 'badge-warn' },
    running: { label: 'Идёт', cls: 'badge-ok' },
    completed: { label: 'Завершена', cls: 'badge-muted' },
    failed: { label: 'Провалена', cls: 'badge-cancel' },
    canceled: { label: 'Отменена', cls: 'badge-cancel' }
  }

  function plural(n, forms) {
    const mod10 = n % 10
    const mod100 = n % 100
    if (mod10 === 1 && mod100 !== 11) return forms[0]
    if (mod10 >= 2 && mod10 <= 4 && (mod100 < 12 || mod100 > 14)) return forms[1]
    return forms[2]
  }

  // Uptime and queue age are computed by hand: a dependency for three lines is not needed.
  function formatUptime(seconds) {
    const s = Math.max(0, Math.floor(Number(seconds) || 0))
    if (s < 60) return 'меньше минуты'
    const days = Math.floor(s / 86400)
    const hours = Math.floor((s % 86400) / 3600)
    const minutes = Math.floor((s % 3600) / 60)
    const parts = []
    if (days) parts.push(`${days} д`)
    if (hours) parts.push(`${hours} ч`)
    if (minutes) parts.push(`${minutes} мин`)
    return parts.slice(0, 2).join(' ')
  }

  function formatAge(value) {
    if (!value) return '—'
    const diff = Date.now() - new Date(value).getTime()
    if (!(diff > 0)) return 'меньше минуты назад'
    const seconds = Math.floor(diff / 1000)
    if (seconds < 60) return 'меньше минуты назад'
    const days = Math.floor(seconds / 86400)
    const hours = Math.floor((seconds % 86400) / 3600)
    const minutes = Math.floor((seconds % 3600) / 60)
    const parts = []
    if (days) parts.push(`${days} ${plural(days, ['день', 'дня', 'дней'])}`)
    if (hours) parts.push(`${hours} ${plural(hours, ['час', 'часа', 'часов'])}`)
    if (minutes) parts.push(`${minutes} ${plural(minutes, ['минута', 'минуты', 'минут'])}`)
    return `${parts.slice(0, 2).join(' ')} назад`
  }

  function formatSize(bytes) {
    const b = Number(bytes) || 0
    if (b < 1024) return `${b} Б`
    if (b < 1024 ** 2) return `${(b / 1024).toFixed(1)} КиБ`
    return `${(b / 1024 ** 2).toFixed(1)} МиБ`
  }

  function shortCommit(commit) {
    const c = String(commit || '')
    return c ? c.slice(0, 7) : '—'
  }

  // Amount in the sample currency; minor units conversion lives in format.js.
  function money(cents) {
    return formatMoney(cents, revenue?.currency || 'RUB')
  }

  // Render only statuses with a non-zero counter: by_status brings only
  // keys that really exist, and even those should have no zeros.
  function badges(byStatus, dict) {
    return Object.entries(byStatus || {})
      .filter(([, count]) => count > 0)
      .map(([key, count]) => ({
        key,
        count,
        label: dict[key]?.label ?? key,
        cls: dict[key]?.cls ?? 'badge'
      }))
  }

  function goTo(hash) {
    location.hash = hash
  }

  // The expiring key is not yet declared in the Overview typedef (types.js is the
  // integrator's zone); read it via a local form until the type is extended.
  function expiringOf(d) {
    const raw = /** @type {any} */ (d)?.expiring
    return {
      total: raw?.total ?? 0,
      days: raw?.days || []
    }
  }

  let expiringView = $derived(expiringOf(data))

  // Bar height as a percentage of the maximum; zero days are a minimal bar.
  function expBarPct(count) {
    const max = Math.max(...expiringView.days.map((d) => d.count), 1)
    return Math.max(2, Math.round((count / max) * 100))
  }

  // Working list: preset a 30-day window in the "Подписок" select.
  function openExpiring() {
    sessionStorage.setItem('expiring_in', '720')
    goTo('#/subscriptions')
  }

  // Sparse axis labels under the revenue bars: one per ~7 days at most, so
  // narrow cards never run out of space. Empty for the rest of the strip.
  const MONTHS_SHORT = ['янв', 'фев', 'мар', 'апр', 'мая', 'июн', 'июл', 'авг', 'сен', 'окт', 'ноя', 'дек']

  function dayLabel(i, len, iso) {
    const step = len <= 7 ? 1 : len <= 31 ? 5 : 15
    if (i % step !== 0 && i !== len - 1) return ''
    const [, m, d] = iso.slice(0, 10).split('-').map(Number)
    return `${d} ${MONTHS_SHORT[m - 1]}`
  }

  // Manual reconciliation: orders with an uncertain outcome of payment creation.
  function openUncertainOrders() {
    sessionStorage.setItem(
      'admin_search',
      JSON.stringify({ screen: 'orders', uncertain: 'true' })
    )
    goTo('#/orders')
  }
</script>

<div class="page-head">
  <div>
    <h1>Состояние</h1>
    <p class="subtitle">Ключевые показатели и очереди</p>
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
{:else if !data}
  <div class="empty">Загружаем…</div>
{:else}
  <div class="kpis">
    <section class="panel kpi">
      <div class="kpi-head">
        <span class="kpi-label">Чистая выручка, {revenueDays} дней{revenue?.currency ? `, ${revenue.currency}` : ''}</span>
        <div class="periods">
          <select class="period" bind:value={revenueDays} onchange={reloadRevenue} aria-label="Период выручки">
            <option value={7}>7 дней</option>
            <option value={30}>30 дней</option>
            <option value={90}>90 дней</option>
          </select>
          <select class="period" bind:value={revenueCurrency} onchange={reloadRevenue} aria-label="Валюта выручки">
            <option value="">Авто</option>
            {#each revenue?.currencies ?? [] as cur (cur)}
              <option value={cur}>{cur}</option>
            {/each}
          </select>
        </div>
      </div>
      {#if revenueError}
        <span class="kpi-value"></span>
        <span class="kpi-sub">не удалось загрузить</span>
      {:else if !revenue}
        <span class="kpi-value"></span>
        <span class="kpi-sub">Загружаем…</span>
      {:else if revenue.totals.paid_orders === 0 && revenue.totals.refund_count === 0}
        <span class="kpi-value"></span>
        <span class="kpi-sub">Оплат за период нет</span>
      {:else}
        <!-- Net is the main number: gross minus the period's refunds. -->
        <span class="kpi-value">{money(revenue.totals.net_revenue_cents)}</span>
        <span class="kpi-sub">
          валовая {money(revenue.totals.gross_revenue_cents)}
          возвраты {money(revenue.totals.refunded_cents)}
        </span>
        <span class="kpi-sub">
          {revenue.totals.paid_orders} оплат
          ср. чек {money(revenue.totals.avg_check_cents)}
          {#if revenue.totals.chargeback_count > 0}
            чарджбэков {revenue.totals.chargeback_count}
          {/if}
        </span>
      {/if}
      {#if revenueUpdatedAt}<span class="kpi-hint">Выручка обновлена в {formatTime(revenueUpdatedAt)}</span>{/if}
    </section>

    <section class="panel kpi">
      <div class="kpi-head">
        <span class="kpi-label">Активные подписки</span>
      </div>
      <span class="kpi-value">{data.subscriptions.by_status?.active ?? 0}</span>
      <span class="kpi-sub">всего {data.subscriptions.total}</span>
    </section>

    <section class="panel kpi" class:alert={data.bindings.pending_total > 0}>
      <div class="kpi-head">
        <span class="kpi-label">Очередь узлов</span>
      </div>
      <span class="kpi-value">{data.bindings.pending_total}</span>
      <span class="kpi-sub">
        {#if data.bindings.pending_total > 0}
          старейшая — {formatAge(data.bindings.oldest_pending_at)}
        {:else}
          все привязки синхронизированы
        {/if}
      </span>
      <button class="btn btn-ghost queue-link" onclick={() => goTo('#/sync-queue')}>Очередь</button>
    </section>

    <section class="panel kpi">
      <div class="kpi-head">
        <span class="kpi-label">События аудита, 24 ч</span>
      </div>
      <span class="kpi-value">{data.audit.events_24h}</span>
      <span class="kpi-sub">последний /sub, {formatDate(data.last_sub_request)}</span>
      <span class="kpi-hint">Последний запрос к субсерверу, по нему видно, идёт ли трафик вообще.</span>
    </section>
  </div>

  {#if data.bindings.pending_total > 0}
    <!-- The text and the hint about "Пересинхронизировать" come from the former
         "Очередь узлов" card: the modal keeps the same shape. -->
    <div class="notice nav-warn queue-note">
      В очереди есть несинхронизированные привязки — самая старая: {formatAge(data.bindings.oldest_pending_at)}.
      Фоновый воркер повторяет попытки сам; кнопка «Пересинхронизировать» запускает прогон принудительно.
      <button class="btn btn-ghost" onclick={() => goTo('#/sync-queue')}>Открыть очередь</button>
    </div>
  {/if}

  <div class="columns">
    <div class="col-charts">

    <section class="panel card">
        <h2>Выручка по дням{revenue?.currency ? `, ${revenue.currency}` : ''}</h2>
        <span class="chart-sum">{revenue ? money(revenue.totals.revenue_cents) : '—'}</span>
        {#if revenueError}
          <div class="empty">не удалось загрузить</div>
        {:else if !revenue}
          <div class="empty">Загружаем…</div>
        {:else if revenue.totals.paid_orders === 0}
          <div class="chart tall" role="img" aria-label="Выручка по дням">
            {#each revenue.days as d (d.date)}
              <div class="bar zero" style="height:2%" title={`${d.date}: 0 зак. — 0`}></div>
            {/each}
          </div>
          <div class="chart-foot">
            <span>Оплат за период нет</span>
            <span>
              Возвраты {money(revenue.totals.refunded_cents)}, чистая {money(revenue.totals.net_revenue_cents)}
            </span>
          </div>
        {:else}
          <div class="chart tall" role="img" aria-label="Выручка по дням">
            {#each revenue.days as d (d.date)}
              <div
                class="bar"
                class:zero={d.revenue_cents === 0}
                style={`height:${revBarPct(d.revenue_cents)}%`}
                title={`${d.date}: ${d.orders} зак. — ${money(d.revenue_cents)}`}
              ></div>
            {/each}
          </div>
          <!-- Sparse axis labels: aria-hidden, the bar titles carry the data. -->
          <div class="chart-x" aria-hidden="true">
            {#each revenue.days as d, i (d.date)}
              <span class="day-label">{dayLabel(i, revenue.days.length, d.date)}</span>
            {/each}
          </div>
          <div class="chart-foot">
            <span>
              Оплачено {revenue.totals.paid_orders}
              ср. чек {money(revenue.totals.avg_check_cents)}
            </span>
            <span>
              Возвраты {money(revenue.totals.refunded_cents)}, чистая {money(revenue.totals.net_revenue_cents)}
            </span>
          </div>
          <div class="chart-foot">
            <span>Отменено / истекло {revenue.totals.canceled} / {revenue.totals.expired}</span>
          </div>
        {/if}
      </section>

    <section class="panel card">
        <h2>Истекают за 30 дней</h2>
        <span class="chart-sum">{expiringView.total}</span>
        <div class="chart mid" role="img" aria-label="Истечения по дням">
          {#each expiringView.days as d (d.date)}
            <div
              class="bar exp"
              class:zero={d.count === 0}
              style={`height:${expBarPct(d.count)}%`}
              title={`${d.date}: ${d.count}`}
            ></div>
          {/each}
        </div>
        <button class="btn btn-ghost" onclick={openExpiring}>Открыть подписки</button>
      </section>

      <!-- Payments belongs with the revenue charts: the mode and currencies are
           read against the money card above, not the status badges. -->
      <section class="panel card">
        <h2>Платежи</h2>
        {#if !payment}
          <div class="kv"><span>Режим</span><span class="muted">недоступен</span></div>
        {:else}
          <div class="kv"><span>Провайдер</span><span>{PROVIDER_LABEL[payment.provider] || payment.provider || '—'}</span></div>
          <div class="kv">
            <span>Приём оплат</span>
            <span class:strong={payment.enabled}>{payment.enabled ? 'включён' : 'выключен'}</span>
          </div>
          <div class="kv">
            <span>Валюты</span>
            <span class="mono">{payment.supported_currencies?.join(', ') || '—'}</span>
          </div>
        {/if}
      </section>
    </div>

    <div class="col-side">
      <section class="panel card">
        <h2>Подписки</h2>
        <div class="kv"><span>Всего</span><span class="strong">{data.subscriptions.total}</span></div>
        <div class="badges">
          {#each badges(data.subscriptions.by_status, SUB_STATUS) as b (b.key)}
            <span class="badge {b.cls}">{b.label}: {b.count}</span>
          {/each}
        </div>
        <button class="btn btn-ghost" onclick={() => goTo('#/subscriptions')}>Открыть подписки</button>
      </section>

    <section class="panel card">
      <h2>Заказы</h2>
      <div class="kv"><span>Всего</span><span class="strong">{data.orders.total}</span></div>
      <div class="badges">
        {#each badges(data.orders.by_status, ORDER_STATUS) as b (b.key)}
          <span class="badge {b.cls}">{b.label}: {b.count}</span>
        {/each}
      </div>
      {#if data.orders.uncertain > 0}
        <button class="btn btn-ghost reconcile" onclick={openUncertainOrders}>
          Требуют сверки: {data.orders.uncertain}
        </button>
      {/if}
      <button class="btn btn-ghost" onclick={() => goTo('#/orders')}>Открыть заказы</button>
    </section>

    <section class="panel card">
      <h2>Рассылки</h2>
      <div class="kv"><span>Всего</span><span class="strong">{data.broadcasts.total}</span></div>
      <div class="badges">
        {#each badges(data.broadcasts.by_status, BROADCAST_STATUS) as b (b.key)}
          <span class="badge {b.cls}">{b.label}: {b.count}</span>
        {/each}
      </div>
      <button class="btn btn-ghost" onclick={() => goTo('#/broadcasts')}>Открыть рассылки</button>
    </section>

    <section class="panel card">
      <h2>Ноды</h2>
      <div class="kv"><span>Всего</span><span class="strong">{data.nodes.total}</span></div>
      {#if !nodeHealth?.checked_at}
        <div class="muted">health ещё не запускался</div>
      {:else}
        <div class="kv">
          <span>Проверка</span>
          <span>{formatTime(nodeHealth.checked_at)}</span>
        </div>
        {#if nodeHealth.unavailable > 0}
          <div class="badge badge-warn">недоступны: {nodeHealth.unavailable}</div>
        {:else}
          <div class="badge badge-ok">поддерживаемые ноды отвечают</div>
        {/if}
      {/if}
      <button class="btn btn-ghost" onclick={() => goTo('#/nodes')}>Открыть ноды</button>
    </section>

    <section class="panel card">
      <h2>Привязки</h2>
      <div class="badges">
        {#each badges(data.bindings.by_status, BINDING_STATUS) as b (b.key)}
          <span class="badge {b.cls}">{b.label}: {b.count}</span>
        {/each}
      </div>
      <button class="btn btn-ghost" onclick={() => goTo('#/sync-queue')}>Очередь синхронизации</button>
    </section>

    <section class="panel card">
      <h2>Система</h2>
      <div class="kv"><span>Версия</span><span>{data.build.version || '—'} ({shortCommit(data.build.commit)})</span></div>
      <div class="kv"><span>Собрано</span><span>{formatDate(data.build.build_time)}</span></div>
      <div class="kv"><span>Аптайм</span><span>{formatUptime(data.build.uptime_seconds)}</span></div>
      <div class="kv"><span>База</span><span class="mono path">{data.database.path || '—'}, {formatSize(data.database.size_bytes)}</span></div>
    </section>
    </div>
  </div>
{/if}

<!-- Global search lives only on "Состояние" (owner's decision):
   it does not distort the other screens. -->
<GlobalSearch />

<style>
  /* Timestamp and refresh button travel together on the right edge; as three
     direct children of the space-between head the button used to float in the
     middle of the page. */
  .head-actions {
    display: flex;
    align-items: center;
    gap: var(--space-xs);
    flex-wrap: wrap;
  }

  /* Freshness next to the refresh button; the button is pinned right by page-head. */
  .refreshed {
    font-size: 12px;
  }

  .reconcile {
    color: var(--warn);
  }

  /* Layout: a KPI row, then two columns — charts on the left, statuses on
     the right. */
  .kpis {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 12px;
    margin-bottom: 16px;
  }

  .kpi {
    position: relative;
    display: flex;
    flex-direction: column;
    gap: 2px;
    padding: 16px 16px;
    min-width: 0;
  }

  .kpi-label {
    font-size: 12px;
    text-transform: none;
    letter-spacing: 0;
    font-weight: var(--display-weight);
    color: var(--muted);
  }

  .kpi-value {
    font-family: var(--font-outlier);
    font-size: 30px;
    font-weight: 400;
    line-height: 1.15;
    letter-spacing: -0.02em;
    font-variant-numeric: tabular-nums slashed-zero;
    min-height: 1.15em;
  }

  .kpi-sub {
    font-size: 12px;
    color: var(--muted);
  }

  .kpi.alert .kpi-value {
    color: var(--warn);
  }

  .kpi-hint {
    font-size: 11px;
    color: var(--muted);
    opacity: 0.85;
  }

  /* KPI head: the revenue label and the period/currency selects each take a
     whole line. A shared min-height keeps the big numbers on one baseline
     across the row no matter what fills the head. */
  .kpi-head {
    display: flex;
    flex-direction: column;
    align-items: stretch;
    gap: var(--space-2xs);
    min-height: 58px;
  }

  .periods {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-2xs);
  }

  .period {
    min-height: 32px;
    font-size: 12px;
    padding: 2px 24px 2px 8px;
    border-radius: 6px;
    background-color: var(--bg);
    color: inherit;
  }

  .queue-note {
    margin-bottom: 16px;
  }

  /* Queue button in the KPI tile: small, in the bottom right corner. */
  .queue-link {
    position: absolute;
    right: 10px;
    bottom: 8px;
    margin: 0;
    padding: 2px 8px;
    font-size: 12px;
  }

  .columns {
    display: grid;
    grid-template-columns: 3fr 2fr;
    gap: 16px;
    align-items: start;
  }

  .col-charts {
    display: grid;
    gap: 16px;
  }

  /* Two small cards per row: otherwise the charts column ends far above the
     right stack on a wide screen and leaves the lower-left third empty. */
  .col-side {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 16px;
    align-content: start;
  }

  .card {
    padding: 16px 16px;
  }

  .card h2 {
    margin: 0 0 var(--space-sm);
    font-size: 13px;
    font-weight: var(--display-weight);
    color: var(--muted);
    text-transform: none;
    letter-spacing: 0;
    display: flex;
    align-items: baseline;
    justify-content: space-between;
  }

  .chart-sum {
    display: block;
    font-family: var(--font-outlier);
    font-size: 24px;
    line-height: 1.2;
    font-weight: 400;
    letter-spacing: -0.02em;
    margin: 0;
    color: var(--text);
    font-variant-numeric: tabular-nums slashed-zero;
    overflow-wrap: break-word;
    min-width: 0;
  }

  /* Histograms: a shared bar style for revenue and expirations. */
  .chart {
    display: flex;
    align-items: flex-end;
    gap: 2px;
  }

  .chart.tall {
    height: 130px;
  }

  .chart.mid {
    height: 70px;
  }

  .bar {
    flex: 1 1 0;
    min-width: 3px;
    background: var(--cool);
    border-radius: 2px 2px 0 0;
    opacity: 0.85;
  }

  .bar.exp {
    background: var(--warn);
  }

  .bar.zero {
    background: var(--border);
    opacity: 1;
  }

  .chart-foot {
    display: flex;
    justify-content: space-between;
    margin-top: 8px;
    font-size: 12px;
    color: var(--muted);
  }

  /* Sparse axis labels under the revenue bars: a row of cells with the same
     flex rhythm as the bars, so a label lands under its own column. */
  .chart-x {
    display: flex;
    gap: 2px;
    margin-top: 6px;
  }

  .day-label {
    flex: 1 1 0;
    min-width: 3px;
    font-size: 10px;
    line-height: 1.3;
    color: var(--muted);
    white-space: nowrap;
    overflow: hidden;
  }

  .kv {
    display: flex;
    justify-content: space-between;
    gap: 12px;
    padding: 4px 0;
  }

  .kv > span:first-child {
    color: var(--muted);
  }

  .strong {
    font-weight: 600;
  }

  .path {
    word-break: break-all;
    text-align: right;
  }

  .badges {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    margin: 8px 0;
  }

  .card .btn {
    margin-top: 8px;
  }

  .nav-warn {
    border-color: color-mix(in srgb, var(--warn) 45%, var(--border));
    background: var(--warn-soft);
    color: var(--warn);
  }

  /* Dashboard card actions: ghost buttons read as buttons here, not as plain
     gray text — the cards are where the operator picks where to go next. */
  .kpi .btn-ghost,
  .columns .card .btn-ghost,
  .nav-warn .btn-ghost {
    border: var(--rule-hair) solid var(--border-2);
    background: transparent;
    color: var(--text);
  }

  .kpi .btn-ghost:hover:not(:disabled),
  .columns .card .btn-ghost:hover:not(:disabled),
  .nav-warn .btn-ghost:hover:not(:disabled) {
    background: color-mix(in srgb, var(--border-2) 30%, transparent);
    color: var(--accent);
  }

  @media (max-width: 1100px) {
    .kpis {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }

    /* The revenue head wraps taller on narrow cards; match it so the row
       numbers still sit on one baseline. */
    .kpi-head {
      min-height: 112px;
    }

    .columns {
      grid-template-columns: 1fr;
    }
  }

  @media (max-width: 700px) {
    .col-side {
      grid-template-columns: 1fr;
    }
  }
</style>
