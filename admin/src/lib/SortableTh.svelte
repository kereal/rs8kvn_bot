<script>
  // Keyboard-accessible sortable table header. The button carries the sort
  // action and the th exposes aria-sort, so the order is announced and the
  // control is reachable by Tab + Enter/Space — a plain th onclick was not.
  let { key, label, current = null, asc = true, num = false, onsort } = $props()
</script>

<th class="sortable" class:num aria-sort={current === key ? (asc ? 'ascending' : 'descending') : 'none'}>
  <button type="button" class="th-sort" onclick={() => onsort(key)}>
    {label}
    {#if current === key}
      <span class="th-sort-arrow" aria-hidden="true">{asc ? ' ↑' : ' ↓'}</span>
    {/if}
  </button>
</th>
