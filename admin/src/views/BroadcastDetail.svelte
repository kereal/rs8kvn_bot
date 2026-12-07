<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { formatDate, humanError } from '../lib/format.js'
  import Modal from '../lib/Modal.svelte'

  // Status labels — a local view constant.
  const STATUS = {
    scheduled: { label: 'Запланирована', cls: 'badge-warn' },
    running: { label: 'Идёт', cls: 'badge-ok' },
    completed: { label: 'Завершена', cls: 'badge-muted' },
    failed: { label: 'Провалилась', cls: 'badge-fail' },
    canceled: { label: 'Отменена', cls: 'badge-cancel' }
  }

  let { id } = $props()

  /** @type {import('../lib/types.js').BroadcastDetail|null} */
  let row = $state(null)
  let loading = $state(true)
  let error = $state('')
  let notice = $state('')
  let warn = $state('')

  // Deactivation of blocked users: mandatory confirmation with exact
  // blocked/unreachable counts (§3, §7).
  let deactivateOpen = $state(false)
  let deactivating = $state(false)

  async function load() {
    loading = true
    error = ''
    try {
      row = await api.get(`/admin/api/broadcasts/${id}`)
    } catch (err) {
      error = humanError(err)
    } finally {
      loading = false
    }
  }

  onMount(load)

  function statusMeta() {
    return STATUS[row.status] || { label: row.status, cls: 'badge-muted' }
  }

  function progressPercent() {
    if (!row.recipients_total) return 0
    return Math.min(100, Math.round((row.sent_count / row.recipients_total) * 100))
  }

  function canCancel() {
    return row.status === 'scheduled' || row.status === 'running'
  }
  function canRetry() {
    return row.status === 'failed'
  }
  function canDeactivate() {
    return (row.status === 'completed' || row.status === 'failed') && row.blocked_count + row.unreachable_count > 0
  }
  // "Read-only" means no mutation is available. Completed with blocked
  // recipients is not read-only: deactivation stays available, so the banner
  // must not contradict the button next to it.
  function readOnly() {
    return !canCancel() && !canRetry() && !canDeactivate()
  }

  // A cancelled/scheduled run has no delivery report; the "all delivered" line
  // is only true for a run that actually finished without any failure records.
  function hasDeliveryIssues(row) {
    const report = /** @type {any} */ (row)
    return (
      (report.blocked?.length ?? 0) > 0 ||
      (report.unreachable?.length ?? 0) > 0 ||
      (report.errors?.length ?? 0) > 0 ||
      row.blocked_count > 0 ||
      row.unreachable_count > 0 ||
      row.failed_count > 0
    )
  }

  async function cancelBroadcast() {
    const ok = confirm(`Отменить рассылку #${row.id} «${row.name}»?`)
    if (!ok) return
    error = ''
    try {
      row = await api.post(`/admin/api/broadcasts/${row.id}/cancel`)
      notice = 'Рассылка отменена'
    } catch (err) {
      error = humanError(err)
    }
  }

  async function retryBroadcast() {
    const ok = confirm(`Повторить доставку ошибок рассылки #${row.id}?`)
    if (!ok) return
    error = ''
    try {
      row = await api.post(`/admin/api/broadcasts/${row.id}/retry`)
      notice = 'Повтор поставлен в очередь'
    } catch (err) {
      error = humanError(err)
    }
  }

  // Partial failure is a warning, not a success: the service returns
  // {targets, revoked, failed} and, on failures, an error field (§3).
  async function deactivateBlocked() {
    deactivateOpen = false
    deactivating = true
    error = ''
    warn = ''
    notice = ''
    try {
      const result = await api.post(`/admin/api/broadcasts/${row.id}/deactivate-blocked`)
      if (result.failed > 0 || result.error) {
        warn = `Выключено ${result.revoked} из ${result.targets}; ошибок: ${result.failed}${result.error ? ', ' + result.error : ''}`
      } else {
        notice = `Выключено подписок: ${result.revoked} (статус revoked, снятие VPN-доступа поставлено в очередь)`
      }
      await load()
    } catch (err) {
      error = humanError(err)
    } finally {
      deactivating = false
    }
  }
</script>

<a class="back" href="#/broadcasts">← К рассылкам</a>

{#if loading}
  <div class="empty">Загрузка…</div>
{:else if error}
  <div class="notice notice-error">
    {error}
    <button class="btn btn-ghost" onclick={load}>Повторить</button>
  </div>
{:else}
  {@const report = /** @type {any} */ (row)}
  <div class="page-head">
    <div>
      <h1>
        Рассылка #{row.id}
        <span class="badge {statusMeta().cls}" title={row.last_error || undefined}>{statusMeta().label}</span>
      </h1>
      <p class="subtitle">{row.name}</p>
    </div>
    <div class="actions-bar">
      {#if canCancel()}
        <button class="btn" onclick={cancelBroadcast}>Отменить</button>
      {/if}
      {#if canRetry()}
        <button class="btn" onclick={retryBroadcast}>Повторить ошибки</button>
      {/if}
      {#if canDeactivate()}
        <button class="btn btn-danger" onclick={() => (deactivateOpen = true)} disabled={deactivating}>
          Деактивировать заблокировавших
        </button>
      {/if}
    </div>
  </div>

  {#if readOnly()}
    <div class="notice notice-ok" style="margin-bottom:12px">
      {row.status === 'canceled' ? 'Рассылка отменена' : 'Рассылка завершена'} (только чтение)
    </div>
  {/if}
  {#if notice}
    <div class="notice notice-ok">{notice}</div>
  {/if}
  {#if warn}
    <div class="notice notice-error">{warn}</div>
  {/if}
  {#if error}
    <div class="notice notice-error">{error}</div>
  {/if}

  <div class="cards">
    <section class="panel card">
      <h2>Прогресс</h2>
      <div class="progress" title={`${row.sent_count} из ${row.recipients_total}`}>
        <div class="progress-bar" style={`transform:scaleX(${progressPercent() / 100})`}></div>
      </div>
      <p class="muted progress-label">{row.sent_count} / {row.recipients_total} доставлено</p>
      <dl>
        <dt>Доставлено</dt>
        <dd>{row.sent_count}</dd>
        <dt>Заблокировали бота</dt>
        <dd>{row.blocked_count}</dd>
        <dt>Недоступны</dt>
        <dd>{row.unreachable_count}</dd>
        <dt>Ошибок</dt>
        <dd>{row.failed_count}</dd>
      </dl>
      {#if row.last_error}
        <p class="last-error">Последняя ошибка: {row.last_error}</p>
      {/if}
    </section>

    <section class="panel card">
      <h2>Аудитория</h2>
      <dl>
        <dt>Фильтр</dt>
        <dd>{row.filters_text || '—'}</dd>
        <dt>Запланировано</dt>
        <dd>{row.planned_at ? formatDate(row.planned_at) : 'сразу'}</dd>
        <dt>Начало</dt>
        <dd>{formatDate(row.started_at)}</dd>
        <dt>Завершение</dt>
        <dd>{formatDate(row.finished_at)}</dd>
        <dt>Повторов</dt>
        <dd>{row.retry_count}</dd>
        <dt>Снапшот аудитории</dt>
        <dd>{row.snapshot_taken ? 'снят' : 'не снят'}</dd>
      </dl>
    </section>

    <section class="panel card card-text">
      <h2>Текст</h2>
      <pre class="mono">{row.message_text}</pre>
    </section>
  </div>

  <section class="panel errors">
    <h2>Не доставлено</h2>
    {#if hasDeliveryIssues(row)}
      <p class="muted undelivered-count">Доставлено: {report.delivered_count ?? row.sent_count}</p>
      {#if report.blocked?.length}
        <h3>Заблокировали бота ({report.blocked.length})</h3>
        <div class="id-list">
          {#each report.blocked as tid (tid)}
            <span class="mono id-chip">{tid}</span>
          {/each}
        </div>
      {/if}
      {#if report.unreachable?.length}
        <h3>Недоступны ({report.unreachable.length})</h3>
        <div class="id-list">
          {#each report.unreachable as tid (tid)}
            <span class="mono id-chip">{tid}</span>
          {/each}
        </div>
      {/if}
      {#if report.errors?.length}
        <h3>Ошибки ({report.errors.length})</h3>
        <table>
          <thead>
            <tr>
              <th>TELEGRAM ID</th>
              <th>ПРИЧИНА</th>
            </tr>
          </thead>
          <tbody>
            {#each report.errors as item (item.telegram_id)}
              <tr>
                <td class="mono">{item.telegram_id}</td>
                <td>{item.error}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      {/if}
    {:else if row.status === 'canceled'}
      <p class="muted">Рассылка отменена, отчёта о доставке нет</p>
    {:else if row.status === 'scheduled'}
      <p class="muted">Рассылка ещё не отправлялась, данных о доставке нет</p>
    {:else if row.status === 'running'}
      <p class="muted">Рассылка идёт, проблем с доставкой пока нет</p>
    {:else}
      <p class="muted">Все получатели доставлены, проблем нет</p>
    {/if}
  </section>
{/if}

<Modal bind:open={deactivateOpen} title="Деактивация заблокировавших">
  <p class="confirm-text">
    Выключить подписки пользователей, заблокировавших бота или недоступных
    (рассылка #{row?.id})?
  </p>
  <dl class="deactivate-counts">
    <dt>Заблокировали</dt>
    <dd>{row?.blocked_count ?? 0}</dd>
    <dt>Недоступны</dt>
    <dd>{row?.unreachable_count ?? 0}</dd>
  </dl>
  <p class="hint">
    Подписки переводятся в статус «revoked», VPN-доступ снимается, пользователи
    удаляются из рассылок. Действие необратимо.
  </p>
  {#snippet footer()}
    <button class="btn" onclick={() => (deactivateOpen = false)}>Отмена</button>
    <button class="btn btn-danger" onclick={deactivateBlocked} disabled={deactivating}>
      {deactivating ? 'Выключаем…' : 'Да, выключить'}
    </button>
  {/snippet}
</Modal>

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

  .actions-bar {
    display: flex;
    gap: 8px;
  }

  .cards {
    display: grid;
    /* Two meta cards and a full-width text card: auto-fit made four 281px
       tracks at 1440 and left the last one empty. */
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 16px;
  }

  @media (max-width: 760px) {
    .cards {
      grid-template-columns: 1fr;
    }
  }

  .card {
    padding: 16px 16px;
  }

  .card h2,
  .errors h2 {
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

  .progress {
    width: 100%;
    height: 8px;
    border-radius: 4px;
    background: var(--border-2);
    overflow: hidden;
  }

  .progress-bar {
    height: 100%;
    background: var(--accent);
    transform-origin: left;
    transition: transform var(--dur-short) var(--ease-out);
  }

  .progress-label {
    margin: 8px 0 8px;
    font-size: 12.5px;
  }

  .last-error {
    margin: 8px 0 0;
    color: var(--danger);
    font-size: 12.5px;
  }

  .card-text {
    grid-column: 1 / -1;
  }

  .card-text pre {
    margin: 0;
    white-space: pre-wrap;
    word-break: break-word;
    max-height: 320px;
    overflow: auto;
  }

  .errors {
    margin-top: 16px;
    padding: 16px 16px;
  }

  .undelivered-count {
    margin: 0 0 8px;
  }

  .errors h3 {
    margin: 12px 0 8px;
    font-size: 12.5px;
    color: var(--text);
  }

  .id-list {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
  }

  .id-chip {
    background: color-mix(in srgb, var(--border) 40%, transparent);
    border-radius: 4px;
    padding: 2px 8px;
  }

  .badge-fail,
  .badge-cancel {
    background: var(--danger-soft);
    color: var(--danger);
  }

  .confirm-text {
    margin: 0 0 8px;
  }

  .deactivate-counts {
    margin: 0 0 8px;
  }
</style>
