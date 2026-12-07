<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { formatDate, bytesToGib, humanError } from '../lib/format.js'

  // Local mirror of nodeLiveResult (admin/nodes.go). The canonical typedef
  // lives in lib/types.js (added separately); once it lands, replace the
  // annotation below with import('../lib/types.js').NodeLiveResponse.
  /** @typedef {{node_id: number, available: boolean, ping_latency_ms: number, ping_error?: string, clients: number, disabled: number, traffic_bytes: number, last_online: number}} NodeLiveResponse */

  let { id } = $props()

  /** @type {import('../lib/types.js').Node|null} */
  let node = $state(null)
  let loading = $state(true)
  let error = $state('')

  // Live data: a separate lazy request, the node card load is not blocked.
  // An error is silent: the node card keeps working.
  /** @type {NodeLiveResponse|null} */
  let live = $state(null)
  let liveFailed = $state(false)
  let livePending = $state(false)

  // The "Node" card reads the existing node list: there is no separate GET by id.
  async function load() {
    loading = true
    error = ''
    try {
      const data = await api.get('/admin/api/nodes')
      node = (data.items || []).find((item) => String(item.id) === String(id)) || null
      if (!node) error = 'Нода не найдена'
    } catch (err) {
      error = humanError(err)
    } finally {
      loading = false
    }
  }

  async function loadLive() {
    livePending = true
    liveFailed = false
    try {
      live = await api.get(`/admin/api/nodes/${id}/live`)
    } catch {
      // Silent degradation: show live data as "—".
      liveFailed = true
    } finally {
      livePending = false
    }
  }

  onMount(() => {
    load()
    loadLive()
  })
</script>

<a class="back" href="#/nodes">← К нодам</a>

{#if loading}
  <div class="empty">Загрузка…</div>
{:else if error}
  <div class="notice notice-error">
    {error}
    <button class="btn btn-ghost" onclick={load}>Повторить</button>
  </div>
{:else if node}
  <div class="page-head">
    <div>
      <h1>
        Нода #{node.id} {node.name}
        {#if node.is_active}
          <span class="badge badge-ok">активна</span>
        {:else}
          <span class="badge badge-muted">выключена</span>
        {/if}
      </h1>
      <p class="subtitle mono">{node.host || '—'}</p>
    </div>
  </div>

  <div class="cards">
    <section class="panel card">
      <h2>Нода</h2>
      <dl>
        <dt>Тип</dt>
        <dd><span class="badge badge-node-type">{node.type}</span></dd>
        <dt>Хост</dt>
        <dd class="mono">{node.host || '—'}</dd>
        <dt>Статус</dt>
        <dd>
          {#if node.is_active}
            <span class="badge badge-ok">активна</span>
          {:else}
            <span class="badge badge-muted">выключена</span>
          {/if}
        </dd>
        <dt>Inbound'ы</dt>
        <dd class="mono">{(node.inbound_ids || []).join(', ') || '—'}</dd>
        <dt>Привязано планов</dt>
        <dd>{node.plans_count}</dd>
      </dl>
    </section>

    <section class="panel card">
      <h2>
        Живые данные
        <button class="btn btn-ghost" onclick={loadLive} disabled={livePending}>
          {livePending ? 'Обновляем…' : 'Обновить'}
        </button>
      </h2>
      {#if liveFailed || (!live && !liveFailed)}
        <p class="muted">нет данных</p>
      {:else if !live.available}
        <p class="muted">Панель не ответила{live.ping_error ? `: ${live.ping_error}` : ''}</p>
      {:else}
        <dl>
          <dt>Пинг панели</dt>
          <dd>{live.ping_latency_ms} мс</dd>
          <dt>Клиенты</dt>
          <dd>{live.clients}</dd>
          <dt>Суммарный трафик</dt>
          <dd>{bytesToGib(live.traffic_bytes)} ГБ</dd>
          <dt>Отключено панелью</dt>
          <dd>{live.disabled}</dd>
          <dt>Последний онлайн</dt>
          <dd>{live.last_online ? formatDate(live.last_online) : '—'}</dd>
        </dl>
      {/if}
    </section>
  </div>
{/if}

<style>
  /* Cards: the same grid as on the subscription card. Without local styles
     the row of meta blocks falls apart. */
  .cards {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(320px, 1fr));
    gap: 16px;
    align-items: start;
    margin-bottom: 16px;
  }

  .card {
    padding: 16px 16px;
  }

  .card h2 {
    margin: 0 0 var(--space-sm);
    font-size: 13px;
    font-weight: var(--display-weight);
    color: var(--muted);
    letter-spacing: 0;
    text-transform: none;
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

  .back {
    display: inline-block;
    margin-bottom: 12px;
    color: var(--muted);
    text-decoration: none;
  }

  .back:hover {
    color: var(--accent);
  }

  h2 {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }
</style>
