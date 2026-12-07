<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { formatDate, formatDays, formatMoney, humanError } from '../lib/format.js'
  import Modal from '../lib/Modal.svelte'

  const STATUS = {
    active: { label: 'Активна', cls: 'badge-ok' },
    expired: { label: 'Истекла', cls: 'badge-muted' },
    paused: { label: 'Пауза', cls: 'badge-warn' },
    canceled: { label: 'Отменена', cls: 'badge-cancel' },
    revoked: { label: 'Отозвана', cls: 'badge-cancel' }
  }

  // Node binding statuses: active is the only settled one (queue empty), the
  // remaining pending_* mean the reconciliation has not reached the panel yet.
  const NODE_STATUS = {
    active: { label: 'Активна', cls: 'badge-ok' },
    pending_add: { label: 'Добавляется', cls: 'badge-warn' },
    pending_update: { label: 'Обновляется', cls: 'badge-warn' },
    pending_remove: { label: 'Снимается', cls: 'badge-warn' }
  }

  let { id } = $props()
  /** @type {import('../lib/types.js').SubscriptionDetail|null} */
  let row = $state(null)
  let loading = $state(true)
  let error = $state('')
  let notice = $state('')
  // The message banner comes in two colors: success and "did not go everywhere".
  let noticeClass = $state('notice-ok')
  let opError = $state('')

  // Action panel.
  /** @type {import('../lib/types.js').Plan[]} */
  let plans = $state([])
  let planOpen = $state(false)
  let planChoice = $state('')
  let planDays = $state('')
  let planError = $state('')
  let planBusy = $state(false)

  // Revoke and delete are protected by entering the tail of subscription_id.
  let confirmOpen = $state(false)
  let confirmMode = $state('') // revoke | delete
  let confirmTail = $state('')
  let confirmError = $state('')
  let confirmBusy = $state(false)

  let resetBusy = $state(false)
  let syncBusy = $state(false)

  // Live traffic of the card: a separate lazy request, the main load() is not
  // blocked. An error is a silent "—": the card must not break because nodes are
  // unavailable.
  /** @type {import('../lib/types.js').TrafficResponse|null} */
  let traffic = $state(null)
  let trafficFailed = $state(false)

  // Bar color class: <80 % ok, 80–99 % warn, ≥100 % danger.
  function trafficClass() {
    const pct = traffic?.percentage ?? 0
    if (pct >= 100) return 'bar-danger'
    if (pct >= 80) return 'bar-warn'
    return 'bar-ok'
  }

  // Colored percentage badge: the same threshold as the bar.
  function pctClass() {
    const pct = traffic?.percentage ?? 0
    if (pct >= 100) return 'badge-cancel'
    if (pct >= 80) return 'badge-warn'
    return 'badge-ok'
  }

  async function loadTraffic() {
    trafficFailed = false
    try {
      traffic = await api.get(`/admin/api/subscriptions/${id}/traffic`)
    } catch {
      // Silent degradation: show "—", the card stays usable.
      trafficFailed = true
    }
  }

  // jsonCount counts elements of the stored JSON array (devices/ips).
  function jsonCount(raw) {
    if (!raw) return 0
    try {
      const parsed = JSON.parse(raw)
      return Array.isArray(parsed) ? parsed.length : 0
    } catch {
      return 0
    }
  }

  async function load() {
    loading = true
    error = ''
    try {
      row = await api.get(`/admin/api/subscriptions/${id}`)
    } catch (err) {
      error = humanError(err)
    } finally {
      loading = false
    }
  }

  // Audit of this subscription: the log opens filtered by entity_type/entity_id
  // (see AuditLog onMount). History only, no operations.
  function openAudit() {
    sessionStorage.setItem(
      'admin_search',
      JSON.stringify({ screen: 'audit', entity_type: 'subscription', entity_id: String(row.id) })
    )
    location.hash = '#/audit'
  }

  async function loadPlans() {
    try {
      const data = await api.get('/admin/api/plans')
      plans = data.items || []
    } catch {
      plans = []
    }
  }

  onMount(() => {
    loadPlans()
    load()
    loadTraffic()
  })

  function statusMeta() {
    return STATUS[row.status] || { label: row.status, cls: 'badge-muted' }
  }

  function activeNodes() {
    return row.nodes_active ?? 0
  }

  function nodeStatusMeta(node) {
    return NODE_STATUS[node.status] || { label: node.status, cls: 'badge-muted' }
  }

  // Everything in the queue has not settled yet: the panel has not confirmed the binding.
  function queuedNodes() {
    return (row.nodes || []).filter((node) => node.status !== 'active').length
  }

  // Reminder bitmasks: a set bit means "sent". The bit semantics are pinned in
  // internal/database/models.go and do not change here.
  const EXPIRY_REMINDERS = [
    { bit: 1 << 0, label: 'за 3 дня', offsetMs: 3 * 864e5 },
    { bit: 1 << 1, label: 'за 1 день', offsetMs: 1 * 864e5 },
    { bit: 1 << 2, label: 'за 3 часа', offsetMs: 3 * 36e5 }
  ]
  const TRAFFIC_REMINDERS = [
    { bit: 1 << 0, label: 'израсходовано 90 %' },
    { bit: 1 << 1, label: 'лимит превышен' },
    { bit: 1 << 2, label: 'сброс + включение' }
  ]

  function maskChips(mask, defs) {
    return defs.map((d) => ({ label: d.label, sent: (mask & d.bit) !== 0 }))
  }

  function expiryChips() {
    return maskChips(row.reminders_sent, EXPIRY_REMINDERS)
  }

  function trafficChips() {
    return maskChips(row.traffic_reminders_sent, TRAFFIC_REMINDERS)
  }

  // The "about traffic" group is meaningless on unlimited plans: the worker does not
  // count traffic with a limit of 0. Plans load asynchronously, so until they load
  // we treat the group as meaningful — the degradation is safe.
  function planHasTrafficLimit() {
    const plan = plans.find((p) => p.id === row.plan_id)
    return !plan || (plan.traffic_limit ?? 0) > 0
  }

  // What is coming: the nearest unsent expiry reminder whose moment
  // (expiry − threshold) is still in the future. For an active subscription with a date.
  function nextExpiryReminder() {
    if (row.status !== 'active' || !row.expires_at) return null
    const expires = new Date(row.expires_at).getTime()
    const now = Date.now()
    let best = null
    for (const r of EXPIRY_REMINDERS) {
      if (row.reminders_sent & r.bit) continue
      const due = expires - r.offsetMs
      if (due > now && (best === null || due < best.due)) best = { label: r.label, due }
    }
    return best
  }

  // Forced reconciliation: the same reconciler the background worker runs, only
  // per an operator's request. 200 with a warning means part of the panels did not
  // answer and the bindings stayed in the queue.
  async function resync() {
    syncBusy = true
    opError = ''
    try {
      const payload = await api.post(`/admin/api/subscriptions/${id}/sync`, {})
      row = payload.subscription
      notice = payload.warning || 'Сверка выполнена'
      noticeClass = payload.warning ? 'notice-warn' : 'notice-ok'
    } catch (err) {
      opError = humanError(err)
    } finally {
      syncBusy = false
    }
  }

  function openPlanModal() {
    planChoice = row.plan_id ? String(row.plan_id) : ''
    planDays = ''
    planError = ''
    planOpen = true
  }

  async function submitPlan() {
    if (!planChoice) {
      planError = 'Выберите план'
      return
    }
    planBusy = true
    planError = ''
    try {
      // Empty = 0: the service will keep the current term (or issue 30 days
      // to a subscription without a term).
      // bind:value on input[type=number] yields a number (or undefined on an
      // empty field), so we normalize the types before comparing.
      const rawDays = planDays === undefined || planDays === null ? '' : String(planDays).trim()
      const days = rawDays === '' ? 0 : Number(rawDays)
      await api.post(`/admin/api/subscriptions/${id}/plan`, { plan_id: Number(planChoice), days })
      planOpen = false
      notice = 'План обновлён'
      await load()
    } catch (err) {
      planError = humanError(err)
    } finally {
      planBusy = false
    }
  }

  // A traffic reset is also an operation with consequences: ask via the same
  // dialog as revoke, not via window.confirm (it cannot be styled and it
  // blocks automated tests).
  function askResetTraffic() {
    confirmMode = 'reset'
    confirmTail = ''
    confirmError = ''
    confirmOpen = true
  }

  async function resetTraffic() {
    resetBusy = true
    opError = ''
    try {
      const payload = await api.post(`/admin/api/subscriptions/${id}/reset-traffic`, {})
      notice = payload.warning
        ? `Счётчик сброшен на ${payload.reset_nodes} узлах. ${payload.warning}`
        : `Счётчик трафика сброшен на ${payload.reset_nodes} узлах`
      noticeClass = payload.warning ? 'notice-warn' : 'notice-ok'
      await load()
    } catch (err) {
      // in_use here means not "a record references it" but "no node answered"
      // (details.nodes=0): the generic text would only confuse.
      opError =
        err?.code === 'in_use' && err?.details?.nodes === 0
          ? 'Сброс не выполнен: ни один узел не ответил'
          : humanError(err)
    } finally {
      resetBusy = false
    }
  }

  function openConfirm(mode) {
    confirmMode = mode
    confirmTail = ''
    confirmError = ''
    confirmOpen = true
  }

  // The subscription_id tail must match: protection against an accidental click.
  function tailMatches() {
    const expected = (row.subscription_id || '').slice(-4)
    return expected.length >= 4 && confirmTail.trim() === expected
  }

  async function submitConfirm() {
    if (confirmMode === 'reset') {
      confirmOpen = false
      await resetTraffic()
      return
    }

    if (!tailMatches()) {
      confirmError = `Введите последние 4 символа subscription_id (${row.subscription_id.slice(-4)})`
      return
    }

    confirmBusy = true
    confirmError = ''
    try {
      if (confirmMode === 'revoke') {
        await api.post(`/admin/api/subscriptions/${id}/revoke`, {})
        notice = 'Подписка отозвана: доступ закрыт, VPN-клиенты удаляются'
      } else {
        await api.del(`/admin/api/subscriptions/${id}`)
        notice = ''
        confirmOpen = false
        location.hash = '#/subscriptions'
        return
      }
      confirmOpen = false
      await load()
    } catch (err) {
        // The revoke already happened, but the profiles on the nodes are still being
        // removed: the row stays, access is closed, deletion is retried after the background cleanup.
      confirmError =
        err?.details?.reason === 'deprovision_incomplete'
          ? 'Доступ закрыт, но снятие профилей с узлов ещё идёт, повторите удаление позже'
          : humanError(err)
    } finally {
      confirmBusy = false
    }
  }

  async function copySubURL() {
    try {
      await navigator.clipboard.writeText(row.sub_url)
      notice = 'Ссылка скопирована'
    } catch {
      notice = ''
    }
  }
</script>

<a class="back" href="#/subscriptions">← К подпискам</a>

{#if loading}
  <div class="empty">Загрузка…</div>
{:else if error}
  <div class="notice notice-error">
    {error}
    <button class="btn btn-ghost" onclick={load}>Повторить</button>
  </div>
{:else}
  <div class="page-head">
    <div>
      <h1>
        Подписка #{row.id}
        <span class="badge {statusMeta().cls}">{statusMeta().label}</span>
      </h1>
      <p class="subtitle mono">{row.subscription_id}</p>
    </div>
  </div>

  {#if notice}
    <div class="notice {noticeClass}">{notice}</div>
  {/if}
  {#if opError}
    <div class="notice notice-error">{opError}</div>
  {/if}

  <div class="cards">
    <section class="panel card">
      <h2>Пользователь</h2>
      <dl>
        <dt>telegram_id</dt>
        <dd class="mono">{row.telegram_id}</dd>
        <dt>username</dt>
        <dd>{row.username ? '@' + row.username : '—'}</dd>
        <dt>Пришёл по инвайту</dt>
        <dd>{row.referred_by ?? '—'}</dd>
        <dt>Инвайт-код</dt>
        <dd class="mono">{row.invite_code || '—'}</dd>
      </dl>
    </section>

    <section class="panel card">
      <h2>Подписка</h2>
      <dl>
        <dt>План</dt>
        <dd>{row.plan_name || '—'}</dd>
        <dt>Продукт</dt>
        <dd>{row.product_id ? '#' + row.product_id : '—'}</dd>
        <dt>Длительность</dt>
        <dd>{row.duration_days != null ? formatDays(row.duration_days) : '—'}</dd>
        <dt>Оплачено</dt>
        <dd>{formatMoney(row.price_paid_cents, row.currency)}</dd>
        <dt>Создана</dt>
        <dd>{formatDate(row.created_at)}</dd>
        <dt>Начата</dt>
        <dd>{formatDate(row.started_at)}</dd>
        <dt>Истекает</dt>
        <dd>{formatDate(row.expires_at)}</dd>
        <dt>История аудита</dt>
        <dd><button class="btn btn-ghost" onclick={openAudit}>Открыть</button></dd>
      </dl>
    </section>

    <section class="panel card">
      <h2>Состояние</h2>
      <dl>
        <dt>Статус</dt>
        <dd><span class="badge {statusMeta().cls}">{statusMeta().label}</span></dd>
        <dt>Устройства</dt>
        <dd class="mono small">{jsonCount(row.devices)} шт.</dd>
        <dt>IP</dt>
        <dd class="mono small">{jsonCount(row.ips)} шт.</dd>
        <dt>Последний запрос</dt>
        <dd>{formatDate(row.last_request)}</dd>
        <dt>Трафик</dt>
        <dd>
          {#if trafficFailed || (!traffic && !trafficFailed)}
            <span class="muted">нет</span>
          {:else if traffic.unlimited}
            <span class="muted">Без лимита</span>
            {#if traffic.reset_info}
              <div class="muted small">Сброс трафика: {traffic.reset_info}</div>
            {/if}
          {:else if !traffic.available}
            <span class="muted">Недоступен: нода не ответила</span>
            {#if traffic.reset_info}
              <div class="muted small">Сброс трафика: {traffic.reset_info}</div>
            {/if}
          {:else}
            <div class="traffic-bar {trafficClass()}">
              <div class="traffic-fill" style="width: {Math.min(traffic.percentage, 100)}%"></div>
            </div>
            <div class="traffic-caption">
              Использовано {traffic.used_gb} из {traffic.limit_gb} ГБ
              <span class="badge {pctClass()}">{traffic.percentage}%</span>
            </div>
            {#if traffic.reset_info}
              <div class="muted small">Сброс трафика: {traffic.reset_info}</div>
            {/if}
          {/if}
        </dd>
        <dt>Ссылка подписки</dt>
        <dd class="mono small">
          {row.sub_url}
          <button class="btn btn-ghost" onclick={copySubURL}>Скопировать</button>
        </dd>
      </dl>
    </section>
  </div>

  <!-- Reminders are a separate full-width section (like "Узлы"/"Действия"):
       chips were lost in the small card. -->
  <section class="panel reminders-panel">
    <h2>Напоминания</h2>
    <div class="rem-group">
      <span class="rem-title">об истечении</span>
      {#each expiryChips() as chip}
        <span
          class="rem-chip"
          class:on={chip.sent}
          title={chip.sent ? 'Отправлено воркером' : 'Ещё не отправлялось'}
        >{chip.label}</span>
      {/each}
    </div>
    <div class="rem-group">
      <span class="rem-title">о трафике</span>
      {#if planHasTrafficLimit()}
        {#each trafficChips() as chip}
          <span
            class="rem-chip"
            class:on={chip.sent}
            title={chip.sent ? 'Отправлено воркером' : 'Порог ещё не достигнут, воркер отправит сам'}
          >{chip.label}</span>
        {/each}
      {:else}
        <span class="rem-muted">план без лимита трафика</span>
      {/if}
    </div>
    {#if nextExpiryReminder()}
      <p class="rem-next">
        Предстоит: {nextExpiryReminder().label}, {formatDate(new Date(nextExpiryReminder().due).toISOString())}
      </p>
    {/if}
  </section>

  <section class="panel nodes-panel">
    <h2>
      Узлы
      {#if queuedNodes() > 0}
        <span class="badge badge-warn">в очереди: {queuedNodes()}</span>
      {/if}
    </h2>
    {#if row.nodes.length === 0}
      <div class="empty">Привязок к узлам нет</div>
    {:else}
      <table>
        <thead>
          <tr>
            <th>Узел</th>
            <th>Статус</th>
            <th>Ошибка</th>
          </tr>
        </thead>
        <tbody>
          {#each row.nodes as node (node.node_id)}
            <tr>
              <td class="mono">#{node.node_id} {node.node_name}</td>
              <td><span class="badge {nodeStatusMeta(node).cls}">{nodeStatusMeta(node).label}</span></td>
              <td class="mono muted">{node.last_error || '—'}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  </section>

  <section class="panel actions-panel">
    <h2>Действия</h2>
    <div class="action-row">
      <button class="btn" onclick={openPlanModal}>Продлить / сменить план</button>
      <button class="btn" onclick={askResetTraffic} disabled={resetBusy || activeNodes() === 0}>Сбросить трафик</button>
      <button class="btn" onclick={resync} disabled={syncBusy}>Пересинхронизировать</button>
      <button class="btn btn-danger" onclick={() => openConfirm('revoke')} disabled={row.status === 'revoked'}>Отозвать</button>
      <button class="btn btn-danger" onclick={() => openConfirm('delete')}>Удалить</button>
    </div>
    <p class="muted small">
      Продление и смена плана синхронизируют узлы автоматически. Отзыв закрывает
      доступ, но сохраняет строку. Удаление необратимо.
    </p>
  </section>

  <Modal bind:open={planOpen} title="Продлить / сменить план">
    <label class="field">
      План
      <select bind:value={planChoice}>
        {#each plans as plan (plan.id)}
          <option value={String(plan.id)}>{plan.name}</option>
        {/each}
      </select>
    </label>
    <label class="field">
      Дней
      <input type="number" min="0" bind:value={planDays} placeholder="пусто = сохранить срок" />
    </label>
    <p class="muted small">0 = сохранить срок, пусто = 30 дней для плана без срока.</p>
    {#if planError}
      <div class="notice notice-error" style="margin:0">{planError}</div>
    {/if}
    {#snippet footer()}
      <button class="btn btn-ghost" onclick={() => (planOpen = false)} disabled={planBusy}>Отмена</button>
      <button class="btn" onclick={submitPlan} disabled={planBusy}>Применить</button>
    {/snippet}
  </Modal>

  <Modal
    bind:open={confirmOpen}
    title={confirmMode === 'revoke'
      ? 'Отозвать подписку'
      : confirmMode === 'reset'
        ? 'Сбросить трафик'
        : 'Удалить подписку'}
  >
    {#if confirmMode === 'reset'}
      <p>
        Счётчик трафика обнулится на {activeNodes()} узлах. Отменить это нельзя: израсходованное
        не вернуть.
      </p>
    {:else if confirmMode === 'revoke'}
      <p>Доступ пользователя будет закрыт: субсервер начнёт отдавать 404, VPN-клиенты удалятся с узлов.</p>
    {:else}
      <p>
        Строка исчезнет безвозвратно: доступ закроется, профили на узлах снимутся, история
        останется в журнале аудита.
      </p>
    {/if}
    {#if confirmMode !== 'reset'}
      <label class="field">
        Последние 4 символа subscription_id ({row.subscription_id.slice(-4)})
        <input class="mono" bind:value={confirmTail} placeholder={row.subscription_id.slice(-4)} />
      </label>
    {/if}
    {#if confirmError}
      <div class="notice notice-error" style="margin:0">{confirmError}</div>
    {/if}
    {#snippet footer()}
      <button class="btn btn-ghost" onclick={() => (confirmOpen = false)} disabled={confirmBusy}>Отмена</button>
      <button class="btn btn-danger" onclick={submitConfirm} disabled={confirmBusy}>
        {confirmMode === 'revoke' ? 'Отозвать' : confirmMode === 'reset' ? 'Сбросить' : 'Удалить'}
      </button>
    {/snippet}
  </Modal>
{/if}

<style>
  .back {
    display: inline-block;
    margin-bottom: 12px;
    color: var(--muted);
    text-decoration: none;
  }

  .back:hover {
    color: var(--accent);
  }

  .cards {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(280px, 1fr));
    gap: 16px;
    margin-bottom: 16px;
  }

  .card {
    padding: 16px 16px;
  }

  .card h2,
  section > h2 {
    margin: 0 0 var(--space-xs);
    font-size: 13px;
    font-weight: var(--display-weight);
    letter-spacing: 0;
    text-transform: none;
    color: var(--muted);
  }

  dl {
    margin: 0;
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 8px 16px;
  }

  dt {
    color: var(--muted);
  }

  dd {
    margin: 0;
  }

  section.panel {
    margin-bottom: 16px;
  }

  /* Sections without a card: the heading and the content are indented from the edge.
     The node table stays full panel width — like on other screens, so the heading,
     not the section, gets the indent. */
  .nodes-panel > h2 {
    padding: 16px 16px 0;
  }

  .actions-panel {
    padding: 16px 16px;
  }

  /* Reminders are a full-width section with inner paddings, like "Действия". */
  .reminders-panel {
    padding: 16px 16px;
  }

  .reminders-panel > h2 {
    margin: 0 0 12px;
  }

  .action-row {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    margin-bottom: 8px;
  }

  .field {
    display: block;
    margin-bottom: 8px;
    color: var(--muted);
  }

  .field select,
  .field input {
    display: block;
    width: 100%;
    margin-top: 4px;
    color: inherit;
  }

  .small {
    font-size: 12px;
  }

  .rem-group {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 8px;
    margin-bottom: 8px;
  }

  .rem-title {
    font-size: 13px;
    color: var(--muted);
    min-width: 110px;
  }

  .rem-chip {
    display: inline-block;
    padding: 4px 12px;
    border-radius: 14px;
    font-size: 13px;
    border: 1px solid var(--border);
    color: var(--muted);
    white-space: nowrap;
  }

  .rem-chip.on {
    background: var(--ok-soft);
    border-color: transparent;
    color: var(--ok);
  }

  .rem-muted {
    font-size: 12px;
    color: var(--muted);
    font-style: italic;
  }

  .rem-next {
    font-size: 12px;
    color: var(--warn);
  }

  .badge-cancel {
    background: var(--danger-soft);
    color: var(--danger);
  }

  .btn-danger {
    color: var(--danger);
    border-color: color-mix(in srgb, var(--danger) 45%, var(--border));
  }
</style>
