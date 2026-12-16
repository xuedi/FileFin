# Library & cache

How FileFin models everything it owns - categories, media folders, and their files - and why
the database is never the source of truth. The **filesystem is authoritative**; the SQLite
database is a disposable cache that can be deleted and fully rebuilt from disk at any time
with no data loss.

## Filesystem is the source of truth

The on-disk shape - the `dataDir / <category tree> / <media-folder> / {videos, meta.json,
poster.*, poster_<W>.webp}` layout, the `config.json`-present discriminator that tells a
category from a media item, arbitrarily nested categories with relpath names, the
`otherMedia` flag and its root-down propagation, the global leaf-name uniqueness rule, and
category CRUD - is documented in **`mediaformat.md`**. The database is a disposable cache
built from those files; this file covers that cache, its rebuild, and browsing.

## The cache mirrors disk

The database is local, per-user SQLite (pure-Go driver, WAL, single write connection). It is
built entirely from a filesystem scan and exists only to make listing and lookups fast.

| table             | holds                                                                                                                          | written by                                   |
|-------------------|--------------------------------------------------------------------------------------------------------------------------------|----------------------------------------------|
| `categories`      | id / name (relpath) / parent_id / alias / effective other_media / position                                                     | rebuild, category admin                      |
| `media`           | one row per media folder (title, year, description, poster, enriched, + denormalized facets: language/country/director/writer) | importer, rebuild, enricher, thumbnail agent |
| `media_files`     | one row per video file (index, season/episode, ext, path)                                                                      | importer, rebuild                            |
| `media_facets`    | the multivalued search facets (one row per actor/genre/tag, tagged by kind; actors include TMDb cast names, see `agents/people.md`) | importer, rebuild, reconcile, enricher, people agent |
| `user_state`      | per-user playback-state mirror (watched/favorite/rating/has_progress/updated) for cache-served home + watched overlays         | playback-state writers, rebuild, reconcile   |
| `imports`         | the transient import interface                                                                                                 | producers + importer (see `import.md`)       |
| `optimize_tasks`  | transient pre-transcode queue (see `agents/optimizer.md`)                                                                      | optimizer                                    |
| `enrich_tasks`    | transient enrichment queue (see `agents/enricher.md`)                                                                          | enricher                                     |
| `thumbnail_tasks` | transient sized-poster queue (see `agents/thumbnailer.md`)                                                                     | thumbnail agent                              |
| `media_health`    | per-item integrity check + fingerprint (see `agents/discovery.md`)                                                             | discovery agent                              |

The `media_facets` and `user_state` rows are **denormalized mirrors** of what each folder's
`meta.json` already holds (the searchable facets and the per-user state). They exist only to
turn search and the home page into indexed queries instead of a per-folder scan; `meta.json`
stays the source of truth, and both are fully re-derived by a rebuild or the rolling reconcile,
so nothing in the cache is authoritative. An in-place schema upgrade backfills them once from
`meta.json` on the next cache open (a `user_version`-gated pass), equivalent to a manual rebuild.

A media id is derived from its data-dir-relative path (see `mediaformat.md`), so the same
folder always maps to the same row across rebuilds. The cache is opened lazily - the first
admin page entered builds it on the fly - and the app keeps working (reading the filesystem)
if the cache is ever unavailable.

## Rebuild from disk

"Rebuild database" flushes the cache and re-derives it from the data folder, realizing the
"cache is fully rebuildable" promise:

```mermaid
flowchart TD
    R[POST /api/admin/rebuild] --> CAT[recursively read categories from config.json files]
    CAT --> RC[replace categories table: parent ids + effective other_media]
    RC --> CLR[clear media, media_files, imports, optimize_tasks, enrich_tasks, thumbnail_tasks, media_health]
    CLR --> SCAN[for each category, scan its direct child folders]
    SCAN --> ROW[skip sub-categories config.json; per media folder: meta.json or folder-name fallback + videos + poster]
    ROW --> INS[insert media + media_files rows]
```

Categories come first (the on-disk truth, walked recursively so the cache mirrors the nested
tree with parent links and the propagated other-media flag - see `mediaformat.md`), then for
each category its **direct** child media folders - skipping any child that has its own
`config.json` (that is a sub-category, scanned in its own right). Each media folder is read
from `meta.json` for the title/year/description (falling back to parsing the folder name),
collecting the video files and `poster.*` (the exact `poster.<ext>` basename, never a
`poster_<digits>.webp` sized variant), and skipping optimizer artifacts
(`.optimized.mp4`/`.tmp`) so a derived copy is never mistaken for media. The transient queues
and `media_health` are simply dropped: imports cannot be reconstructed, and
optimize/enrich/thumbnail work and health are re-derivable by a scan.

A folder's files are indexed by **(season, episode)**, an embedded-number-aware order breaking
ties (so E4 precedes E37, not a lexical sort placing E37 before E4). This is the same order the
detail view shows, and it is the progression the resume engine walks - marking every file
before the pointer watched - so the two must agree (see `playback-state.md`).

The **discovery agent** (see `agents/discovery.md`) reaches the same end state *incrementally*: it
diffs the on-disk media-folder set against the cache and re-reads only changed folders,
sharing rebuild's per-folder read and rules rather than reimplementing them. Rebuild is the
flush-everything path; reconcile is its rolling, in-place sibling.

## Browsing the library

End users read the library through the cache: a category lists its media **ordered by year
then title** (chronological browse order), and a media detail folds the cache row, the rich
`meta.json` fields, per-file transcode-eligibility and sidecar subtitles, and the live per-user
watch state into one response. Each file also carries **where it sits and how big it is** - the
path relative to the data dir, and the size read from disk - so the detail page's **Technical**
block names the file it describes and, for a multi-file item, what the whole item weighs. The
line follows the selected episode, since the size is per file. The **home** view is served from the `user_state` mirror: three
indexed queries bucket the user's rows into continue / favorites / completed, ordered by the
per-user updated time (newest first). The per-item watched flag on a category listing comes from
the same mirror in one set lookup, rather than a read per folder.
(The separate `browse` endpoints that walk the raw server filesystem are for the installer and
the import source picker, not library browsing.)

Categories themselves render with each sibling group (the children of one parent) in its stored
**position** order, leaf name breaking ties. An admin reorders a group from the library page by
dragging a category's handle onto another category **at the same level**; a drop across levels
is rejected. The reorder request carries the parent and the full new order of that parent's
children, so the change is confined to one sibling group and a category can never move to a
different parent this way. The server renumbers each child's `config.json` and re-mirrors the
cache (see `mediaformat.md` for what `config.json` stores).

```mermaid
flowchart LR
    DRAG[admin drags a category onto a sibling] --> REQ[POST /api/admin/categories/reorder<br/>parentId + ordered child ids]
    REQ --> VAL{ids = exactly that parent's children?}
    VAL -->|no| REJECT[400: reject]
    VAL -->|yes| RENUM[renumber each child's config.json position]
    RENUM --> MIRROR[re-mirror categories cache]
```

## Search

Browsing is category-first; **search** is the cross-library way to find a title or pivot on a
facet. The searchable facets - actors, genres, curated tags, language, country, director,
writer - are **denormalized** out of each folder's `meta.json` into the cache (scalar columns on `media`
plus the `media_facets` child table) by the scanner that already reads `meta.json` on import,
rebuild, reconcile, and enrich. So a query is **one indexed SQL statement** (`LIKE` on the text
columns, an `EXISTS` on `media_facets` for the multivalued facets), returning the same
`MediaSummary` rows the category and home lists use - the existing tiles render results with no
new plumbing. Results keep the library's year-then-title order; the per-user watched flag is
folded on from the `user_state` mirror.

Search is **submit-driven** (Enter or the button) for the text, never per-keystroke; the
filter and sort controls beside it apply on change, because picking one is already a complete
request. A search that asks for **nothing at all** - no text, no filter, no named order -
returns nothing rather than the whole library, so a bare Enter cannot replace the home page by
accident.

A query is one text value `q` plus a `field` scope (default `all`):

- `all` - case-insensitive substring across title, description, plot, actors, genres, tags,
  language, country, director, and writer.
- a single text field (`title`, `description`, `cast`, `genre`, `tag`, `language`, `director`,
  `writer`) - the same substring match within just that facet. `genre` matches what the
  metadata source supplied; `tag` matches the hand-curated ones (see [`tags.md`](tags.md)).
- `year` - exact match against the item's year; `decade` - `1990` or `1990s` matches 1990-1999.

LIKE wildcards in `q` (`%`, `_`) are escaped, so they match literally. Because the facets are a
denormalized mirror, search is only as complete as the last scan: a folder enriched after its
last reconcile shows its new facets once the enricher updates the cache (which it does inline).

Alongside the text scope sit the controls that make a search a **listing** rather than a
lookup, all on the one line the query field is on:

- `status` - the requesting user's playback state, three exclusive values (a scope, not
  toggles): `unwatched` (never started **and** never finished), `progress` (a resume pointer,
  not finished - the "continue watching" shelf) and `watched`.
- `fav=1` - favorites only, independent of status because a favorite can be in any of them.
- `sort` - `year` (the browse order and the default), `title`, `added` (when the item entered
  the library, see [`mediaformat.md`](mediaformat.md)) or `updated` (when this user last
  touched it, which is what orders the personal home rows). `dir=desc` reverses it.

The state filters, the ordering and the per-user watched flag all read one `LEFT JOIN` onto the
`user_state` mirror, so a filtered, sorted search is still a single statement.

```mermaid
flowchart LR
    Q["GET /api/search?q=&field=&status=&fav=&sort=&dir="] --> E{asks for anything?}
    E -->|no| NONE[return no results]
    E -->|yes| SQL["SQL: LIKE on media columns + EXISTS on media_facets<br/>+ state predicate, LEFT JOIN user_state"]
    SQL --> ROWS[matching rows in the requested order]
    ROWS --> OUT["MediaSummary results (watched flag joined in)"]
```

## The home page

The home page is a stack of one-line **rows**, each a listing of the same kind search runs:

| row                | what it lists                                    | order            |
|--------------------|--------------------------------------------------|------------------|
| Continue watching  | a resume pointer, not finished                   | recent activity  |
| Favorites          | favorited, whatever their status                 | recent activity  |
| Completed          | marked watched                                   | recent activity  |
| Unwatched          | never started and never finished                 | year, newest first |
| Recently added     | the whole library                                | added, newest first |

"Unwatched" deliberately excludes what is in progress, so it and "Continue watching" never show
the same item.

Each row carries at most a page's worth of items plus the **unclipped total**, and its trailing
**"+N more"** tile does not expand the row: it navigates into the search view with the filters
and sorting that produce that row in full. The server builds both the row and that search
query string from **one** set of options, so the list the tile opens is the row, in the same
order, by construction. Clearing the search returns to the rows.

```mermaid
flowchart LR
    DEF["one row definition<br/>(filter + sort)"] --> ROW["GET /api/home: capped items + total"]
    DEF --> QS["the row's search query string"]
    ROW --> TILE["the row, with a +N tile"]
    QS --> TILE
    TILE -->|click +N| SEARCH["/search?... - the same list, uncapped"]
```

The same facets are clickable on a media detail page (cast, genre, tag, director, language,
year), each navigating to `field=<scope>&q=<value>` - the detail page's facets become entry
points into a scoped search. The library sidebar's Tags accordion pivots the same way. Matching is plain substring (`LIKE`); ranked/tokenized search (FTS5) was
considered and deliberately not adopted, to keep the exact substring semantics with no
driver-feature dependency.

## The admin Library page and the category page

Editing a category is split in two, because a table row and a form are good at different
things:

- **`/admin/library`** is a **fixed list**. It shows every category with its folder, alias,
  media and file tally, other-media state, and a markers summary (the kind it takes and how
  many learned markers it carries). Nothing in it is editable except the **order**: a row is
  dragged to reorder it **within its sibling group**, exactly as before. Each row has one
  **Edit** button opening the category's own page, and the **add** row at the bottom creates a
  new category.
- **`/admin/library/<name>`** is the **category page**, the single place a category is
  written. It is sectioned, and every field says what it *does* rather than what it is called:
  **Identity** (folder read-only, alias, other-media - a sub-category shows what it inherits),
  **What belongs here** (kind, languages, countries, keywords - see `mediaformat.md`),
  **Learned from imports** (each marker with its count, the other categories that have seen
  it, and a Remove button), **What this category holds** (media and file counts), and
  **Delete**, which stays disabled with the reason spelled out while the category still holds
  media or sub-categories.

Both halves of the markers go out in **one `PUT`**: alias, other-media flag, and the markers
section together. A request that carries no markers section leaves the stored markers alone,
so a rename can never wipe what past imports taught; a request that carries a `learned` map
replaces it, which is how a single wrong marker is pruned.

## Deleting a library item

The detail page's **Admin** box ends in a red **Delete**. It is the one place FileFin removes a
media folder from the data dir: everything else there is written only by named writers (the
importer, the enricher and the other agents, the playback-state handlers, the rename engine),
and none of them deletes a folder.

The button opens a **confirmation dialog** (shared with the import page's delete, see
`import.md`) that names the item, its folder, how many video files it holds and what they weigh,
and says that every user's watch state goes with it and that the delete cannot be undone. The
red button repeats the action ("Delete 24 video files"). On success the item is dropped from
the page's home rows, category grid and search results, and the browser lands on the item's
category page. A refusal keeps the dialog open with the server's reason.

```mermaid
flowchart TD
    A["DELETE /api/admin/media/{id}"] --> R["resolve the item from the cache by id<br/>(the browser never sends a path)"]
    R --> P{"folder is a direct child of its category,<br/>its id matches, no config.json?"}
    P -->|no| X1["409: not deleted, with the reason"]
    P -->|yes| B{"busy?<br/>an import copying into it, replacing it or adding a season,<br/>or the optimizer encoding one of its files"}
    B -->|yes| X2["409: which work, try again later"]
    B -->|no| L["take the folder's meta.json lock"]
    L --> D["remove the folder recursively"]
    D -->|fails part way| X3["error in words (a permission error names the path);<br/>cache untouched, discovery reconciles what went"]
    D -->|done| C["drop every cache row keyed on the id:<br/>media, files, facets, user state, health, every agent queue"]
    C --> OK["answer files, bytes and the category id; one log line"]
```

- **The path is checked, not trusted.** The cached path must be exactly the media folder its id
  names - inside its category's folder, one level down - and must not hold a `config.json`, so
  neither the data dir, a category, nor a folder outside the library can be removed through it.
- **The meta lock is held across the removal.** A `meta.json` writer that arrives meanwhile (the
  enricher, a playback-state event) waits, then finds the folder gone and fails, instead of
  re-creating the folder with a fresh `meta.json`.
- **No guard for playback.** A running HLS session keeps reading the file it already opened and
  is reaped once idle, so a stream in progress is no reason to refuse.
- **What stays.** Cast photos in `.people/` are shared across items and are left alone.

## Naming formats

The media-folder naming style is chosen once in Settings (the `mediafmt` set of valid formats)
and is permanent. The on-disk layout is always the category/media-folder structure above; the
format dictates how media folders and their files are named.

The importer applies it when an item lands. Because a later metadata edit or re-match can change
the title or year the name was built from, the format is also applied **after the fact**: names
that no longer agree with their item's metadata are reported, and renamed on request, by the
rename engine (see [`rename.md`](rename.md)).

## Endpoints

| method + path                           | purpose                                                                              |
|-----------------------------------------|--------------------------------------------------------------------------------------|
| `GET /api/categories`                   | list categories (id, name, leaf, alias, parentId)                                    |
| `GET /api/category/{id}/media`          | list a category's media (+ user watched flag)                                        |
| `GET /api/media/{id}`                   | full media detail (including its folder and category id)                             |
| `GET /api/media/{id}/poster`            | base poster image (`?size=detail\|tile` for sized WebP, see `agents/thumbnailer.md`) |
| `GET /api/home`                         | the home rows, each capped items + total + the search that reproduces it             |
| `GET /api/search`                       | library-wide listing (`q`, `field`, `status`, `fav`, `sort`, `dir`)                  |
| `GET /api/tags`                         | the curated tag vocabulary with counts (see `tags.md`)                              |
| `POST/DELETE /api/admin/categories`     | create / delete (empty only)                                                         |
| `GET /api/admin/categories/{name}`      | one category's page: identity, markers, learned markers with their other homes       |
| `PUT /api/admin/categories/{name}`      | the single write path: alias, other-media flag, markers                              |
| `POST /api/admin/categories/reorder`    | renumber one parent's children (siblings only)                                       |
| `DELETE /api/admin/media/{id}`          | delete the item's folder from disk and its rows from the cache (409 while busy)      |
| `POST /api/admin/rebuild`               | flush and rebuild the cache from disk                                                |
