<script>
  import { onMount } from 'svelte'
  import { api } from '../lib/api.js'
  import { formatDate, formatTime, humanError } from '../lib/format.js'
  import { createLatestGuard } from '../lib/latest.js'
  import Modal from '../lib/Modal.svelte'
  import SortableTh from '../lib/SortableTh.svelte'

  // The bot only accepts codes ^[a-z0-9]{6,16}$: they are substituted into
  // t.me/{bot}?start=share_{code}. The server-side validation is mirrored on the client.
  const CODE_RE = /^[a-z0-9]{6,16}$/

  /** @type {import('../lib/types.js').Invite[]} */
  let items = $state([])
  let loading = $state(true)
  let error = $state('')
  let notice = $state('')
  let updatedAt = $state(null)

  // Single search field: a pure number is compared against Telegram ID, otherwise it is a code substring.
  let query = $state('')
  let sortKey = $state('created_at')
  let sortAsc = $state(false)

  let formOpen = $state(false)
  let saving = $state(false)
  let formError = $state('')
  let form = $state(emptyForm())
  let copiedCode = $state('')

  function emptyForm() {
    return { referrer_tg_id: '', code: '' }
  }

  const latest = createLatestGuard()

  async function load() {
    const isCurrent = latest.begin()
    loading = true
    error = ''
    try {
      const data = await api.get('/admin/api/invites')
      if (!isCurrent()) return
      items = data.items || []
      updatedAt = new Date().toISOString()
    } catch (err) {
      if (!isCurrent()) return
      items = []
      error = humanError(err)
    } finally {
      if (isCurrent()) loading = false
    }
  }

  // Audit history of a specific invite: the invite's entity_id is its code.
  function openAudit(invite) {
    sessionStorage.setItem(
      'admin_search',
      JSON.stringify({ screen: 'audit', entity_type: 'invite', entity_id: invite.code })
    )
    location.hash = '#/audit'
  }

  onMount(load)

  let rows = $derived.by(() => {
    const needle = query.trim()
    const asNumber = /^\d+$/.test(needle)
    const filtered = needle
      ? items.filter((invite) =>
          asNumber ? String(invite.referrer_tg_id).includes(needle) : invite.code.toLowerCase().includes(needle.toLowerCase())
        )
      : items

    return [...filtered].sort((a, b) => {
      if (sortKey === 'created_at') {
        const cmp = new Date(a.created_at).getTime() - new Date(b.created_at).getTime()
        return sortAsc ? cmp : -cmp
      }
      const cmp = String(a.code).localeCompare(String(b.code), 'ru')
      return sortAsc ? cmp : -cmp
    })
  })

  function sortBy(key) {
    if (sortKey === key) sortAsc = !sortAsc
    else {
      sortKey = key
      sortAsc = key !== 'created_at'
    }
  }

  function openCreate() {
    form = emptyForm()
    formError = ''
    formOpen = true
  }

  async function copyCode(code) {
    try {
      await navigator.clipboard.writeText(code)
      copiedCode = code
      setTimeout(() => {
        if (copiedCode === code) copiedCode = ''
      }, 2000)
    } catch {
      notice = 'Не удалось скопировать — скопируйте вручную'
    }
  }

  function save() {
    const tgID = String(form.referrer_tg_id).trim()
    const code = form.code.trim()

    if (!/^\d+$/.test(tgID) || Number(tgID) <= 0) {
      formError = 'Telegram ID обязателен: положительное число'
      return
    }
    if (code && !CODE_RE.test(code)) {
      formError = 'Код: 6–16 символов, строчные латинские буквы и цифры'
      return
    }

    const payload = { referrer_tg_id: Number(tgID) }
    if (code) payload.code = code

    saving = true
    formError = ''
    api
      .post('/admin/api/invites', payload)
      .then(async (item) => {
        formOpen = false
        notice = `Инвайт ${item.code} создан`
        await load()
      })
      .catch((err) => {
        formError = humanError(err)
      })
      .finally(() => {
        saving = false
      })
  }

  function deleteTitle(invite) {
    return invite.subscriptions_count > 0 ? 'Код уже использован' : 'Удалить инвайт'
  }

  async function remove(invite) {
    const ok = confirm(`Удалить инвайт ${invite.code}? Действие необратимо.`)
    if (!ok) return

    error = ''
    try {
      await api.del(`/admin/api/invites/${encodeURIComponent(invite.code)}`)
      notice = `Инвайт ${invite.code} удалён`
      await load()
    } catch (err) {
      // Guard in_use: the subscription count arrives in the contract's details.
      if (err.code === 'in_use') {
        const count = err.details?.subscriptions || 0
        error = count > 0 ? `Нельзя удалить: ${count} подписок по этому коду` : humanError(err)
      } else {
        error = humanError(err)
      }
    }
  }
</script>

<div class="page-head">
  <div>
    <h1>Инвайты</h1>
    <p class="subtitle">
      Реферальные коды. У одного пользователя максимум один код; использованный код удалить нельзя.
    </p>
  </div>
  <div class="head-actions">
    {#if updatedAt}<span class="muted refreshed">Обновлено в {formatTime(updatedAt)}</span>{/if}
    <button class="btn btn-primary" onclick={openCreate}>Новый инвайт</button>
  </div>
</div>

{#if notice}
  <div class="notice notice-ok">{notice}</div>
{/if}
{#if error}
  <div class="notice notice-error">
    {error}
    <button class="btn btn-ghost retry" onclick={load}>Повторить</button>
  </div>
{/if}

<div class="panel">
  <div class="toolbar">
    <input class="search" type="search" aria-label="Поиск по коду или Telegram ID" placeholder="Поиск по коду или Telegram ID" bind:value={query} />
    <span class="muted">{rows.length} из {items.length}</span>
  </div>

  {#if loading}
    <div class="empty">Загрузка…</div>
  {:else if rows.length === 0 && items.length === 0}
    <div class="empty">
      Пока нет инвайтов
      <button class="btn btn-primary" onclick={openCreate}>Создать инвайт</button>
    </div>
  {:else if rows.length === 0}
    <div class="empty">Ничего не найдено</div>
  {:else}
    <table>
      <thead>
        <tr>
          <SortableTh key="code" label="Код" current={sortKey} asc={sortAsc} onsort={sortBy} />
          <th>Telegram ID</th>
          <SortableTh key="created_at" label="Создан" current={sortKey} asc={sortAsc} onsort={sortBy} />
          <th class="num">Приглашено</th>
          <th class="num">Подписок</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        {#each rows as invite (invite.code)}
          <tr>
            <td>
              <span class="mono">{invite.code}</span>
              <button class="btn btn-ghost copy" title="Скопировать код" onclick={() => copyCode(invite.code)}>
                {copiedCode === invite.code ? '✓' : '⧉'}
              </button>
              {#if invite.subscriptions_count > 0}
                <span class="badge badge-warn" style="margin-left:8px">использован</span>
              {/if}
            </td>
            <td class="mono">{invite.referrer_tg_id}</td>
            <td>{formatDate(invite.created_at)}</td>
            <td class="num" class:zero={invite.referred_count === 0}>{invite.referred_count}</td>
            <td class="num" class:zero={invite.subscriptions_count === 0}>{invite.subscriptions_count}</td>
            <td class="actions">
              <button
                class="btn btn-ghost"
                title="История аудита инвайта"
                onclick={() => openAudit(invite)}
              >
                Аудит
              </button>
              <button
                class="btn btn-ghost btn-danger"
                disabled={invite.subscriptions_count > 0}
                title={deleteTitle(invite)}
                onclick={() => remove(invite)}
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

<Modal bind:open={formOpen} title="Новый инвайт">
  <div class="field">
    <label for="invite-tgid">Telegram ID</label>
    <input id="invite-tgid" type="number" min="1" step="1" required bind:value={form.referrer_tg_id} />
  </div>
  <div class="field">
    <label for="invite-code">Код (необязательно)</label>
    <input id="invite-code" type="text" maxlength="16" bind:value={form.code} placeholder="сгенерируется автоматически — 8 символов" />
  </div>
  {#if formError}
    <div class="notice notice-error" style="margin:0">{formError}</div>
  {/if}

  {#snippet footer()}
    <button class="btn" onclick={() => (formOpen = false)} disabled={saving}>Отмена</button>
    <button class="btn btn-primary" onclick={save} disabled={saving}>
      {saving ? 'Создаём…' : 'Создать'}
    </button>
  {/snippet}
</Modal>

<style>
  .head-actions {
    display: flex;
    align-items: center;
    gap: 10px;
  }

  .refreshed {
    font-size: 12px;
  }

  .copy {
    padding: 0 6px;
    margin-left: 6px;
  }

  td,
  th {
    white-space: nowrap;
  }

  .retry {
    margin-left: 12px;
  }
</style>
