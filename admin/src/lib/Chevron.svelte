<script>
  // Direction of the chevron glyph. The pager buttons carry the glyph as a
  // pure icon with an aria-label; it is never glued to text (floor 63).
  /** @type {{ dir?: 'prev' | 'next' }} */
  let { dir = 'next' } = $props()
</script>

<svg
  class="chevron {dir}"
  viewBox="0 0 16 16"
  width="16"
  height="16"
  aria-hidden="true"
>
  <path
    d="M6 3.5 10.5 8 6 12.5"
    fill="none"
    stroke="currentColor"
    stroke-width="1.5"
    stroke-linecap="round"
    stroke-linejoin="round"
  />
</svg>

<style>
  .chevron {
    display: block;
    flex: 0 0 auto;
  }

  .prev {
    transform: rotate(180deg);
  }
</style>
