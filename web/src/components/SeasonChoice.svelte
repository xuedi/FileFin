<script>
  import { getContext } from 'svelte'
  import { joinsShow, placesSeason } from '../lib/app.svelte.js'
  const app = getContext('app')

  // item is a show row of either import page: an import folder row, or the season state of a
  // staged show on the preCheck page. Both carry the same season fields.
  let { item } = $props()
</script>

<!-- Where a show's files land: a further season of a library show, or a show new to the library. -->
<div class="ff-season">
  {#if item.seasonMatchId}
    <label class="checkbox" title="Add these files to the library show as a further season instead of importing them as a show of their own">
      <input type="checkbox" checked={item.addSeason} onchange={(e) => app.setSeasonAdd(item, e.currentTarget.checked)} />
      Another season of
    </label>
    {#if item.addSeason}
      <div class="select is-small">
        <select value={item.seasonTarget} onchange={(e) => app.setSeasonTarget(item, e.currentTarget.value)}>
          {#each app.importShows as sh (sh.id)}
            <option value={sh.id}>{sh.label}</option>
          {/each}
        </select>
      </div>
    {:else}
      <strong>{item.seasonMatchLabel}</strong>?
    {/if}
  {:else}
    <span>Lands as</span>
    <div class="select is-small">
      <select value={item.addSeason ? item.seasonTarget : ''} onchange={(e) => app.setSeasonTarget(item, e.currentTarget.value)}>
        <option value="">a new show</option>
        {#each app.importShows as sh (sh.id)}
          <option value={sh.id}>another season of {sh.label}</option>
        {/each}
      </select>
    </div>
  {/if}
  {#if placesSeason(item)}
    <label class="ff-season-start" title="The season the first of these files becomes; later seasons in the same entry follow in order">
      season
      <input class="input is-small" type="number" min="1" max="99" value={item.seasonStart}
        onchange={(e) => app.setSeasonStart(item, e.currentTarget.value)} />
    </label>
    <label class="checkbox" title="For releases that count on from the season before, such as - 25 for the first episode of season 2">
      <input type="checkbox" checked={item.seasonRenumber} onchange={(e) => app.setSeasonRenumber(item, e.currentTarget.checked)} />
      number episodes from 1
    </label>
    {#if item.seasonPlan.preview}<span class="ff-season-preview">{item.seasonPlan.preview}</span>{/if}
    {#if joinsShow(item) && item.seasonPlan.library}
      <span class="has-text-grey" title="What the library show already holds">library: {item.seasonPlan.library}</span>
    {/if}
    {#if item.seasonPlan.clash}
      <span class="has-text-danger">{item.seasonPlan.clash} - pick another season</span>
    {/if}
  {/if}
  {#if item.seasonError}<span class="has-text-danger">{item.seasonError}</span>{/if}
</div>
