<script>
  // The one confirmation every delete goes through: what it takes, in words, and a red button
  // that repeats the action. It is a pure view; AppState.confirmDelete holds what is being
  // asked and the action behind the button.
  let { ask = null, onconfirm, oncancel } = $props()

  function key(e) {
    if (ask && e.key === 'Escape') oncancel()
  }
</script>

<svelte:window onkeydown={key} />

{#if ask}
  <div class="modal is-active ff-confirm">
    <div class="modal-background" role="presentation" onclick={oncancel}></div>
    <div class="modal-card" role="alertdialog" aria-modal="true" aria-labelledby="ff-confirm-title">
      <header class="modal-card-head">
        <p class="modal-card-title" id="ff-confirm-title">{ask.title}</p>
        <button class="delete" aria-label="cancel" onclick={oncancel}></button>
      </header>
      <section class="modal-card-body">
        <p>This removes:</p>
        <dl class="ff-confirm-list">
          {#each ask.lines as [label, value]}
            <dt>{label}</dt>
            <dd>{value}</dd>
          {/each}
        </dl>
        <p class="has-text-danger has-text-weight-semibold">This cannot be undone.</p>
        {#if ask.error}<p class="notification is-danger is-light ff-confirm-error">{ask.error}</p>{/if}
      </section>
      <footer class="modal-card-foot ff-confirm-foot">
        <button class="button" onclick={oncancel} disabled={ask.busy}>Cancel</button>
        <button class="button is-danger" class:is-loading={ask.busy} disabled={ask.busy} onclick={onconfirm}>
          {ask.confirmLabel}
        </button>
      </footer>
    </div>
  </div>
{/if}
