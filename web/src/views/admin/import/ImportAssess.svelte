<script>
  import { getContext, untrack } from 'svelte'
  import { treeMarker, joinsShow } from '../../../lib/app.svelte.js'
  import DupCompare from '../../../components/DupCompare.svelte'
  import SeasonChoice from '../../../components/SeasonChoice.svelte'
  const app = getContext('app')

  // Every staged show asks once where it would land; an edit that re-titles a show gives it a
  // new key, which asks again for the new title.
  $effect(() => {
    for (const g of app.assessGroups) untrack(() => app.loadAssessSeason(g))
  })
</script>

<!-- assessment of the staged files (configured folder or uploaded set) -->
{#if app.importOrigin === 'plex'}
  <p class="label is-small has-text-grey">Assessment of the Plex import</p>
{:else if app.importOrigin === 'jellyfin'}
  <p class="label is-small has-text-grey">Assessment of the Jellyfin import</p>
{:else if app.importOrigin === 'upload'}
  <p class="label is-small has-text-grey">Assessment of the uploaded files</p>
{:else}
  <p class="label is-small has-text-grey">Assessment of <code>{app.importFolder}</code></p>
{/if}
{#if app.assessError}<p class="has-text-danger">{app.assessError}</p>{/if}
{#if app.assessLoading}
  <p class="has-text-grey has-text-centered ff-loading">Scanning and looking up metadata...</p>
{:else}
  <table class="table is-fullwidth">
    <thead>
      <tr><th>Category</th><th>Media files</th><th>Title</th><th>Year</th><th>Poster</th><th>Subs</th><th title="Ticked when this media is already in the library">Dup</th><th></th></tr>
    </thead>
    <tbody>
      {#each app.assessGroups as group}
        <tr>
          <td>
            {#if app.editKey === group.key}
              <div class="select is-small">
                <select bind:value={app.editCategory}>
                  {#each app.categoryTree as c}
                    <option value={c.name}>{treeMarker(c._depth)}{c.alias}</option>
                  {/each}
                </select>
              </div>
            {:else}
              {app.categoryAlias(group.category)}
            {/if}
          </td>
          <td>{group.count}</td>
          <td>
            {#if app.editKey === group.key}
              <input class="input is-small ff-inline-input" bind:value={app.editTitle} onkeydown={(e) => e.key === 'Enter' && app.saveImportEdit()} />
            {:else}
              {group.title || '(unknown)'}
            {/if}
          </td>
          <td>
            {#if app.editKey === group.key}
              <input class="input is-small ff-year-input" type="text" bind:value={app.editYear} onkeydown={(e) => e.key === 'Enter' && app.saveImportEdit()} />
            {:else}
              {group.year || ''}
            {/if}
          </td>
          <td>{#if group.hasPoster}<span class="has-text-success has-text-weight-bold" title="Poster found">&#10003;</span>{/if}</td>
          <td>{#if group.subCount > 0}<span class="has-text-success has-text-weight-bold" title="Subtitle files found">{group.subCount}</span>{/if}</td>
          <td class="has-text-centered">
            {#if group.duplicate && !joinsShow(app.assessSeason[group.key] || {})}
              {@const rowId = group.ids[0]}
              <div class="ff-dup">
                <button
                  class="ff-dup-icon"
                  aria-label="Compare with the copy already in the library: {group.duplicate}"
                  onmouseenter={() => app.openDupCompare(group.key, `/api/admin/imports/${rowId}/duplicate`)}
                  onfocus={() => app.openDupCompare(group.key, `/api/admin/imports/${rowId}/duplicate`)}
                  onmouseleave={() => app.closeDupCompare(group.key)}
                  onblur={() => app.closeDupCompare(group.key)}>&#9888;</button>
                {#if app.dupKey === group.key}
                  <DupCompare data={app.dupCache[group.key]} loading={app.dupLoading} error={app.dupError} />
                {/if}
                <label class="checkbox ff-dup-replace" title="Replace the copy already in the library with this file. Its metadata, poster, tags and watch state are kept.">
                  <input
                    type="checkbox"
                    checked={group.replace}
                    onchange={(e) => app.toggleGroupReplace(group, e.currentTarget.checked)} />
                  replace
                </label>
              </div>
            {/if}
          </td>
          <td class="ff-row-actions">
            {#if app.editKey === group.key}
              <button class="button is-small is-primary" onclick={() => app.saveImportEdit()}>Save</button>
              <button class="button is-small is-ghost" onclick={() => (app.editKey = '')}>Cancel</button>
            {:else}
              <button class="button is-small" onclick={() => app.startEditImport(group)}>Edit</button>
              <button class="button is-small is-danger" title="Remove this media from the import" onclick={() => app.deleteImportRow(group)}>X</button>
            {/if}
          </td>
        </tr>
        {@const season = app.assessSeason[group.key]}
        {#if season?.seasonPlan && !group.replace}
          <tr class="ff-season-row">
            <td></td>
            <td colspan="7"><SeasonChoice item={season} /></td>
          </tr>
        {/if}
      {/each}
      {#if app.assessGroups.length === 0}
        <tr><td colspan="8" class="has-text-grey">No media files found.</td></tr>
      {/if}
    </tbody>
  </table>
  <label class="checkbox ff-delete-after">
    <input
      type="checkbox"
      bind:checked={app.deleteAfter}
      disabled={app.importOrigin === 'upload' || app.importOrigin === 'plex'} />
    {#if app.importOrigin === 'plex'}
      Plex originals are never touched
    {:else if app.importOrigin === 'upload'}
      Uploaded files are always removed after a successful import
    {:else}
      Delete originals from the import folder after a successful import
    {/if}
  </label>
  {#if app.assessDuplicates > 0}
    <p class="has-text-warning ff-dup-warning">
      {app.assessDuplicates} of these are already in the library - remove them with X, or tick replace to swap the
      library copy for this one, unless you mean to import them a second time.
    </p>
  {/if}
  <div>
    <button class="button is-primary" disabled={!app.assessReady} onclick={() => app.startImportBatch()}>Start import</button>
  </div>
{/if}
