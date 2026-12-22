<script>
  let query = $state('')
  let ambiguous = $state(null)

  const UUID_RE = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/

  /** Input parsing: a pure classifier with no side effects. */
  function parse(raw) {
    let value = raw.trim()
    // Explicit prefixes: order:42 / #order/42 — order by exact id,
    // sub:42 / #sub/42 — subscription card by exact id.
    let match = value.match(/^(?:order:|#order\/)(\d+)$/i)
    if (match) return { kind: 'orders', q: match[1], id: match[1] }
    match = value.match(/^(?:sub:|#sub\/)(\d+)$/i)
    if (match) return { kind: 'subscription-detail', q: match[1] }
    // The placeholder suggests "#id" — strip the hash, the rules are the same.
    if (/^#\d+$/.test(value)) value = value.slice(1)
    if (!value) return null
    if (/^\d{5,}$/.test(value)) return { kind: 'subscriptions', q: value }
    if (UUID_RE.test(value)) return { kind: 'orders', q: value }
    if (/^\d{1,6}$/.test(value)) return { kind: 'ambiguous', q: value }
    return { kind: 'subscriptions', q: value }
  }

  // Bridge to the lists: views keep filters in local state (not in the URL), so
  // the navigation target carries only the screen — the value goes into
  // sessionStorage and is read in the target view's onMount (key 'admin_search').
  // preset — optional extra preset fields (e.g. { id } for an exact id filter in orders).
  function navigateTo(screen, q, preset = {}) {
    sessionStorage.setItem('admin_search', JSON.stringify({ screen, q, ...preset }))
    // Navigating to the current screen does not change the hash — without an event
    // the view is not remounted and nobody reads the preset. App.svelte bumps the
    // nonce in the {#key} on the event and forces a remount.
    const sameHash = location.hash === `#/${screen}`
    location.hash = `#/${screen}`
    if (sameHash) window.dispatchEvent(new CustomEvent('admin-search'))
  }

  function submit(event) {
    event.preventDefault()
    const target = parse(query)
    if (!target) return
    if (target.kind === 'ambiguous') {
      ambiguous = target.q
      return
    }
    ambiguous = null
    // sub:42 — straight to the subscription card, there is no list by id.
    if (target.kind === 'subscription-detail') {
      location.hash = `#/subscriptions/${target.q}`
      return
    }
    navigateTo(target.kind, target.q, target.id ? { id: target.id } : {})
  }

  function choose(screen) {
    const q = ambiguous
    ambiguous = null
    query = ''
    navigateTo(screen, q)
  }

  // Click outside the input/menu (e.g. on the table below it) closes the mini-menu.
  $effect(() => {
    if (!ambiguous) return
    const onDown = (event) => {
      if (!event.target.closest?.('.global-search')) ambiguous = null
    }
    document.addEventListener('mousedown', onDown)
    return () => document.removeEventListener('mousedown', onDown)
  })
</script>

<div class="global-search toolbar">
  <form class="search-row" onsubmit={submit}>
    <input
      class="search"
      type="text"
      aria-label="Поиск: order:42, sub:42, telegram_id, UUID платежа"
      placeholder="Поиск: order:42, sub:42, telegram_id, UUID платежа…"
      bind:value={query}
      onkeydown={(event) => {
        if (event.key === 'Escape') ambiguous = null
      }}
    />
    {#if ambiguous}
      <div class="menu panel" role="menu">
        <button type="button" role="menuitem" onclick={() => choose('subscriptions')}>
          Подписка #{ambiguous}
        </button>
        <button type="button" role="menuitem" onclick={() => choose('orders')}>
          Заказ #{ambiguous}
        </button>
      </div>
    {/if}
  </form>
</div>

<style>
  .global-search {
    position: relative;
    padding: 12px 0 0;
    border-bottom: 0;
  }

  .search-row {
      /* .global-search carries the global .toolbar (display:flex): the form is a
         flex item and without flex:1 shrinks to the input width. */
    flex: 1;
    display: flex;
    gap: 8px;
    align-items: center;
  }

  /* Global search stretches to the full width of the content column: the global
     .search is capped at 320px for lists — overridden here. */
  .search-row .search {
    flex: 1;
    max-width: none;
  }

  .menu {
    position: absolute;
    top: 100%;
    left: 0;
    z-index: 5;
    display: flex;
    flex-direction: column;
    margin-top: var(--space-xs);
    padding: var(--space-2xs);
    background: var(--panel);
    border: var(--rule-hair) solid var(--border-2);
    border-radius: var(--radius-pill);
  }

  .menu button {
    padding: var(--space-xs) var(--space-sm);
    border: 0;
    border-radius: var(--radius-pill);
    background: transparent;
    font: inherit;
    color: inherit;
    text-align: left;
    cursor: pointer;
    transition: background-color var(--dur-micro) var(--ease-out);
  }

  .menu button:hover {
    background: color-mix(in srgb, var(--accent) 10%, transparent);
  }

  .menu button:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: -2px;
  }
</style>