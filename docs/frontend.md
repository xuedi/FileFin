# Frontend (Svelte 5 + Bulma)

The web UI is a single-page Svelte 5 app built by Vite and embedded into the binary
(`//go:embed all:dist`). It is plain Svelte (no SvelteKit). Styling is Bulma 1.0, loaded as
prebuilt CSS and forced into dark mode; only a thin theme + a handful of layout/player rules are
custom.

## Styling: Bulma, dark, prebuilt

- `web/index.html` carries `data-theme="dark"` on `<html>`, forcing Bulma's native dark mode
  regardless of OS preference.
- `web/src/main.js` imports `bulma/css/bulma.min.css` first, then `web/src/app.css`, so the custom
  rules always win.
- `app.css` does two things only: retint Bulma's accent (the former `#4f8cff` expressed as
  `--bulma-primary-*` / `--bulma-link-*` HSL variables) and style what Bulma has no component for -
  the app shell layout, the poster grid and tiles, the media-detail page, and the fullscreen
  TokTok player. Custom classes are namespaced (`ff-*`, `poster-*`, `tok-*`) to avoid colliding
  with Bulma's own `.grid` / `.card` / `.tile` / `.title`.
- No CDN: Bulma is vendored via npm and bundled, so the app works fully offline.

## State: one AppState in context

All frontend state and the logic that mutates it live in a single class, `AppState`
(`web/src/lib/app.svelte.js`), built on runes (`$state` / `$derived` fields). `App.svelte` creates
one instance, puts it in context under the key `app`, and every view reads it with
`getContext('app')`. This keeps the reactivity graph in one place (as it was when the UI was one
file) while letting the markup split into focused components. The fetch wrapper lives separately in
`web/src/lib/api.js`.

The two `<video>` players are the only pieces of logic that do not live in `AppState`: their
wiring is a Svelte `$effect` (direct-play vs HLS decision, subtitle tracks, progress reporting,
cleanup), which must run inside the component that owns the element, so it lives in `Player.svelte`
and `TokPlayer.svelte`. `pendingSeek` and `tokHls` stay on `AppState` because they are shared
across the effect and other methods; the detail player's `hls` is private to `Player.svelte`.

Neither player uses the browser's own control bar. Browsers can only show or hide that bar as a
whole (Firefox ignores the attribute that hides single buttons), and its fullscreen button takes
the bare video, leaving everything drawn around it behind. Instead both share one control bar,
`PlayerControls`, along the bottom of the video: a seek bar (played and buffered, a time tooltip,
seeking on release so a transcoded stream is not asked for a segment at every pointer move) above
play/pause, 10-second jumps, the player's own jumps (previous/next episode on a multi-file item,
previous/next video in TokTok), the time, volume, a subtitle menu and fullscreen. A buffering
spinner stands in for the one the native bar showed. TokTok keeps a slim top bar for the title
and Close.

Fullscreen always takes the player's frame, never the bare video, so the bar comes along, and
the bar's button is the only way in. The bar decides when the player's chrome shows:

```mermaid
flowchart TD
  E[pointer moves over the frame, a tap,<br/>keyboard focus, a seek or volume change] --> W[chrome shown]
  W -->|mouse rests 3 s| H[chrome and cursor hidden]
  W -->|pointer leaves the frame,<br/>also for another monitor| H
  P[paused, subtitle menu open,<br/>seek bar being dragged] -->|always| W
```

A click on the video pauses or resumes and a double-click toggles fullscreen; on touch, a tap on
hidden chrome only reveals it. Subtitles render at the bottom of the video, so while the bar shows
the showing track's cues are lifted above it and drop back when it hides. One window-level key
handler drives whichever player is up: space pauses and resumes, `f` toggles fullscreen, up/down
step the volume, and left/right jump 10 seconds on the detail player while TokTok keeps them for
the previous/next video.

```mermaid
flowchart TD
  App["App.svelte<br/>(boot, auth gate, navbar, sidebar, router)"] -->|context: app| State["AppState<br/>(lib/app.svelte.js)"]
  App --> Install
  App --> Login
  App --> Lib["library/LibraryView"]
  App --> Tok["library/TokPlayer"]
  App --> AdminLib["admin/AdminLibrary"]
  App --> AdminTags["admin/AdminTags"]
  App --> AdminCat["admin/AdminCategory"]
  App --> AdminImp["admin/AdminImport"]
  App --> ImportWork["admin/import/ImportWork"]
  App --> Settings["admin/AdminSettings + FormatGate"]
  App --> Users["admin/AdminUsers"]
  App --> Progress["admin/AdminProgress"]
  App --> Dash["admin/AdminDashboard"]
  App --> Stats["admin/AdminStats"]
  App --> Attention["admin/NeedsAttention"]
  App --> UserSet["settings/UserSettings"]
  App --> ToastC["components/Toast"]

  Lib --> Home["library/Home"]
  Lib --> Cat["library/CategoryGrid"]
  Lib --> Detail["library/MediaDetail"]
  Lib --> Edit["library/MediaEdit"]
  Detail --> Player["library/Player"]
  Detail --> Info["library/MediaInfo"]
  Home --> Search["library/SearchBar"]
  Home --> Row["library/HomeRow"]
  Row --> Tile["components/MediaTile"]
  Home --> Tile
  Cat --> Tile

  ImportWork --> IPlex["import/ImportPlex"]
  ImportWork --> IJelly["import/ImportJellyfin"]
  ImportWork --> IUp["import/ImportUpload"]
  ImportWork --> IAssess["import/ImportAssess"]

  Install --> FB["components/FolderBrowser"]
  Settings --> FB
  IPlex --> FB
  IJelly --> FB
  Progress --> PB["components/ProgressBar"]
```

## Routing

Client routing uses the History API and lives entirely on `AppState`: `go(path)` pushes then
applies a URL, `route()` applies the current URL without pushing, and `applyAdmin()` selects the
admin sub-view and coordinates its pollers. `App.svelte` wires `popstate` and the page-teardown
progress flush in `onMount`. The view router in `App.svelte` is a single `{#if}` chain over
`view` / `adminView` / `importPage` that mounts the matching view component. The top-level `view`
is `library`, `admin`, or `settings`; `/settings` is available to every authenticated user, while
`/admin/*` falls back to the library for non-admins.

An admin sub-view may carry a third path segment, which `applyAdmin()` passes along: it is the
settings tab, the media id on the Needs attention page, and on the Library page the **category** whose
own page is open (`/admin/library/<name>`). A category name is a relpath, so it is
percent-encoded into that single segment and decoded again on the way in; an empty segment is
the read-only list (see [`library.md`](library.md)).

The `category` grid offers the fullscreen **TokTok** swipe player, but only for an other-media
category (its own flag or an inherited one from a top-level parent - see
[`mediaformat.md`](mediaformat.md)); ordinary movie/series categories show no TokTok button.

The library has a fourth `libMode`, `search`, alongside `home` / `category` / `detail`. Library
search renders **on the home page**: `library/Home.svelte` always shows the `SearchBar` at the
top, and `route()` reads the whole control set - `q`, `field`, `status`, `fav`, `sort`, `dir` -
from the `/search?...` query string into `AppState`. The bar is one line: the field-scope
dropdown, the text input, the status and sort dropdowns, an ascending/descending toggle and a
favorites toggle, then Search and (in search mode) Clear. The text submits on Enter or the
button; the dropdowns and toggles re-run the search as they change, because each is a complete
request on its own.

In default mode Home shows the five `HomeRow`s (continue / favorites / completed / unwatched /
recently added); once a search is active those rows give way to a single results grid, headed
by the query or - when a row jump brought the user here with no text - by the filter's name.
`LibraryView` reuses `Home` for both modes, so the search section is shared.

`searchParams()` renders the active controls into the query string that both the `/search` URL
and the API call use, and `searchAsks` is the guard that keeps a bare Enter from listing the
whole library. A `HomeRow`'s "+N more" tile is a jump, not an expansion: it navigates to the
search query string the **server** sent with that row, so the frontend never has to restate
what a row means. The [media detail page](library.md#search) turns its facets - cast, genre,
tag, director, language, year - into pivot links that navigate into a scoped search.

The library sidebar is **Home** plus two accordions: **Categories** (the indented category tree)
and **Tags** (the whole curated vocabulary with per-tag counts, from `GET /api/tags`). Which are
open lives on `AppState.sidebarOpen` and is persisted to `localStorage`, so the choice survives a
reload. A tag is not its own route: selecting one pushes a `field=tag` search URL, so the existing
results grid renders it and the sidebar entry marks itself active off the live query (see
[`tags.md`](tags.md)). The detail page renders genres and tags as two chip rows, the tag row
carrying an admin-only inline editor (type-ahead `<datalist>` over the vocabulary, `x` per chip).

The top bar is a Bulma `navbar`: the **FileFin** brand on the left, which is a link back to the
library home, and a right-aligned `navbar-end` holding an admin-only **+** shortcut straight to
the import page (importing is a repeated errand, and it is the only shortcut in the bar; a
non-admin is never shown a door they cannot open) and a username dropdown. The dropdown's trigger
is the current user's display name; its items are **Settings** (routes to `/settings`), **Admin**
(admin-only, routes to the admin area), and **Sign out**, with `is-active` marking the current
view. It is a click-toggle backed by `AppState.userMenuOpen` and closes on an outside click (a
window listener) or on item select. The per-user settings page (`settings/UserSettings.svelte`) is
distinct from the admin Settings page; it holds the account view and the
[MyDramaList import](mdl.md) section (save a username, preview the scraped matches, confirm to
import watched + 1-10 ratings). The detail page carries a matching 1-10 rating control beside the
favourite/watched actions, all sharing one height.

The admin **Needs attention** page (`admin/NeedsAttention.svelte`) hosts the match view (with an
OMDb / TMDb source switch) and, at `/admin/attention/merge/{id}`, `admin/MergeView.svelte`: one
column per metadata source, a radio per field value, "Take all" buttons, a per-row rule box, a
poster row, and a footer that counts the changes (see `sources.md`).

The detail page splits into two parts. The top holds only what a viewer acts on: the title bar
(rating, favourite, play), the player, description, genre and tag chips, and the episode picker.
Under the episodes, `library/MediaInfo.svelte` renders a **Details** section beside the poster: a
wide column (About - external scores, facts, plot; Cast - a grid of portraits with each actor's
character, an initials avatar where no photo is stored, the first twelve with a "Show all" toggle and
a TMDb credit when the cast came from there, see `agents/people.md`) and a narrow one (File - the current file's
technical data and whether it direct-plays or transcodes; Subtitles - every sidecar of the current
file with its language, qualifiers, sniffed format and size, the track the remembered language turns
on, and per-language coverage across a series' files; Admin). The columns stack when the main
column is narrow. The admin-only **Admin** card holds the maintenance actions - "Edit metadata"
opens the metadata editor, "Rebuild subtitles" extracts embedded tracks - so they stay out of the
viewer's controls.

## Shared components

- `components/MediaTile.svelte` - one poster tile; props `m`, `onRemove`, `showWatched`.
- `components/FolderBrowser.svelte` - the directory/file picker reused by install, the settings
  import-folder edit, and the Plex/Jellyfin source pickers; rendered as a centered Bulma modal over
  a dimmed backdrop, closable by the header `x`, Cancel, backdrop click, or Escape. The caller
  supplies the listing and the navigate/select/close callbacks, so the same widget drives
  directory-only and file-picking flows.
- `components/PlayerControls.svelte` - the control bar both video players share, and the logic
  that shows and hides the player's chrome; props `video`, `seekKeys`, and an `extra` snippet for
  the player's own buttons.
- `components/ProgressBar.svelte` - a Bulma progress bar with an inline percent label.
- `components/Toast.svelte` - the global success/error notice stack (bottom-right), rendered once
  at the app root and fed from `AppState.toasts` (each setting save, scan, and rebuild pushes one);
  auto-dismisses, or closes on the `x`.

The admin **Import** page (`admin/AdminImport.svelte`, sidebar entry under Library) is the whole
import folder in one table: one row per recognised media, each with an editable title and year, its
own category dropdown, poster/subtitle/duplicate markers, and an **X** that leaves it behind. A
single **Import** button queues every remaining row, and dropped rows wait in a **Not importing**
list under it with a **+** to take them back. The upload, Plex, and Jellyfin sources keep their own
working view (`/admin/import/work`, `admin/import/ImportWork.svelte`), opened from the three header
buttons. The admin Library page is therefore only the category tree. See
[`import.md`](import.md) for what happens behind both.

The admin **Settings** page is a tabbed view (System / Library / Playback / Automation / Logging /
Maintenance). The active tab is part of the URL (`/admin/settings/<tab>`), so it is deep-linkable and
survives a reload; switching tabs keeps the working copies (a reload only happens on a fresh entry).
Editable tabs bind to working fields on `AppState` and compare them against a saved `settingsBaseline`
to drive per-tab dirty getters; each tab's Save posts only the changed sub-groups and then re-syncs the
baseline from the response. The read-only System tab is two boxes: a **Dashboard** of install facts plus a live discovery status
("Off", or a "next run in ..." countdown with a "force now" link, driven by a clock that ticks only
while Settings is open), and a **Tasks** box showing the per-type background backlog (queued + running)
from `GET /api/admin/tasks`, refreshed by the same clock every few seconds.
`FormatGate` still gates the page on first run, before a media format is chosen.

## Dashboard and Statistics

The admin **Dashboard** (`admin/AdminDashboard.svelte`) is a row of summary cards plus the health-issue
table, all from one `GET /api/admin/summary` call. One card is **optimize coverage**: the percentage of
files that need a direct-play copy and already have a fresh one. "Needs a copy" is judged the same way the
optimizer decides candidacy, so direct-playable and remux-eligible files (which never get a copy) are
excluded from the ratio (see `agents/optimizer.md`).

The **Statistics** page (`admin/AdminStats.svelte`) is a deeper view over the same media-format data from
`GET /api/admin/stats`: the library broken down by container, video codec, and audio codec, a
playability breakdown (direct play / remux / optimized / needs optimize / unprobed), and the head of the
tag distribution. Each dimension is shown as a chart beside an exact-count table. Charts use Chart.js,
vendored via npm and **lazy-imported** in this component only (a separate bundle chunk, like hls.js), so
it stays out of the main bundle and the app remains fully offline.

The **Tags** page (`admin/AdminTags.svelte`, sidebar entry under Library) is the tag manager: the whole
vocabulary by name with its item counts, an in-place **rename** (which merges when the target already
exists) and a confirm-then-**delete** that strips the tag library-wide. Both report how many items
changed and refresh the sidebar vocabulary (see [`tags.md`](tags.md)).

The **Needs attention** page (`admin/NeedsAttention.svelte`) is one component with two modes off the
route sub-segment. Without one it merges four reports into a single table, one row per problem,
each row carrying exactly one action button; the chosen filter chip rides in the query string
(`?problem=name`) rather than in the path, since it is view state. With a media id
(`/admin/attention/<mediaId>`) it is the OMDb match view: the file facts and current match, a
search from an editable title/year/IMDb-id form, and applying a chosen candidate. Its data and
actions live on `AppState.attention`, whose `attentionRows` getter applies the filter. The route
`/admin/unhealthy`, the page's first name, is still accepted and resolves here.

The metadata editor (`library/MediaEdit.svelte`, at `/media/{id}/edit`, on `AppState.edit`) reaches
the match view through its "Match with the API" button, and offers "Rename to match" whenever the
item's names contradict its metadata (see [`rename.md`](rename.md)); the editor itself is opened
from the library detail page's admin-only "Edit metadata" button and lets an admin change every `meta.json`
field and upload a poster (see [`metaedit.md`](metaedit.md)). Applying an OMDb candidate redirects
to the item's detail page (see [`rematch.md`](rematch.md)).

## Build

`just build` runs `npm install && npm run build` in `web/`, then `go build`. Bulma adds ~200 KB
(gzipped ~68 KB) of CSS to the embedded bundle; hls.js and Chart.js are each lazily-imported separate
chunks.
