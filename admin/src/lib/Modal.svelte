<script>
  let { open = $bindable(false), title = '', children, footer } = $props()

  let dialog = $state(null)
  // The visible title labels the dialog (aria-labelledby); the id is unique
  // per modal instance so two open modals never share a name reference.
  const titleId = `modal-title-${Math.random().toString(36).slice(2)}`

  $effect(() => {
    if (!dialog) return
    if (open && !dialog.open) dialog.showModal()
    if (!open && dialog.open) dialog.close()
  })

  function handleCancel(event) {
    event.preventDefault()
    open = false
  }

  function handleClick(event) {
    if (event.target === dialog) open = false
  }
</script>

<dialog bind:this={dialog} aria-labelledby={titleId} onclose={() => (open = false)} oncancel={handleCancel} onclick={handleClick}>
  <div class="dialog-head" id={titleId}>{title}</div>
  <div class="dialog-body">
    {@render children?.()}
  </div>
  {#if footer}
    <div class="dialog-foot">
      {@render footer()}
    </div>
  {/if}
</dialog>
