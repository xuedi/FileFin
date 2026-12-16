# FileFin architecture

How FileFin is built, one subsystem per file. These documents describe the **general
architecture and how it works** - the flows, the data model, and how the pieces connect -
not the line-by-line code. Diagrams are [Mermaid](https://mermaid.js.org/); GitHub renders
them inline.

Start with [`agents.md`](agents.md) for the background-processing model, then read whichever
subsystem you are working in.

A native phone/TV client lives in its own repo: [FileFin-client](https://github.com/mpecan/FileFin-client)
(Flutter, in development, not yet released). These docs cover only the server in this repo.

| Document | Subsystem | What it covers |
|----------|-----------|----------------|
| [`progress.md`](progress.md) | Progress page | The Runs/Activity split, a queue's drain as a run, why a claimed task is not yet work |
| [`agents.md`](agents.md) | Agents overview | Every background agent, the shared task queue, the refill-vs-health split, discovery as the scheduler |
| [`agents/enricher.md`](agents/enricher.md) | Media enricher | Background OMDb re-enrichment queue, `meta.json` + ffprobe, additive merge |
| [`rematch.md`](rematch.md) | Metadata matching | The admin "Needs attention" page and its five problem classes; manual OMDb / TMDb search and replace-mode re-match |
| [`rename.md`](rename.md) | Folder rename | Names that contradict their item's metadata: the drift report, the prefix-swap rule, the id change a rename mints |
| [`metaedit.md`](metaedit.md) | Metadata editor | Admin detail-page "Edit metadata": edit every `meta.json` field by hand and upload a poster |
| [`agents/thumbnailer.md`](agents/thumbnailer.md) | Thumbnail agent | Sized WebP posters, frame-derived posters for home media, `?size=` |
| [`agents/optimizer.md`](agents/optimizer.md) | Pre-transcoder | Background `.optimized.mp4` copies, GPU worker + load-driven CPU pool |
| [`agents/probe.md`](agents/probe.md) | Format-probe agent | Backfills/refreshes the true container + codecs onto the cache and `meta.json` |
| [`sources.md`](sources.md) | Metadata sources & merge | Per-source snapshots in `meta.json`, field policies, conflicts, the merge view, library rules |
| [`agents/tmdb.md`](agents/tmdb.md) | TMDb matcher | TMDb snapshot by IMDb id or a year-strict title search, the second metadata source |
| [`agents/people.md`](agents/people.md) | People agent | Cast from TMDb by IMDb id, each person's photo stored once in `.people/`, the Cast card's merged list |
| [`agents/discovery.md`](agents/discovery.md) | Discovery agent | Timer-driven reconcile, queue refill, `media_health` checks and subtitle repair as a rolling sweep |
| [`import.md`](import.md) | Import | Source front stages, recognition (marker cut, season tags, entry grouping, confidence), adding a season to a library show, category prediction from markers, deleting from the import folder, the preCheck page, the import poller, the `imports` table |
| [`playback.md`](playback.md) | Video player | Direct-play (by probed format) vs HLS transcode, subtitles |
| [`mediaformat.md`](mediaformat.md) | Media format & categories | On-disk layout, the `config.json` discriminator, the category tree and its markers, probed-format truth |
| [`library.md`](library.md) | Library & cache | The media cache, rebuild, browsing, the admin library list and category page, deleting an item, naming formats |
| [`tags.md`](tags.md) | Tags | Hand-curated tags vs. API genres, the `meta.json` version fold, the sidebar accordion, tag search, the admin tag manager |
| [`playback-state.md`](playback-state.md) | Playback state | Per-user state in `meta.json`: resume pointer, watched flag, favorite, rating |
| [`mdl.md`](mdl.md) | MyDramaList import | Scrape a public MDL list, match to the library, import watched + 1-10 ratings |
| [`mal.md`](mal.md) | MyAnimeList import | Scrape a public MAL list (load.json), shared year-strict matcher, category scope |
| [`install.md`](install.md) | Install | Two-phase install: CLI bootstrap + setup token, token-gated web setup, self-disabling installer, packaging |
| [`runtime.md`](runtime.md) | Server runtime | Install mode, port rebind, auth/sessions, live settings, the background agents |
| [`frontend.md`](frontend.md) | Frontend | Svelte + Bulma: app state in context, component tree, routing, player effects |
