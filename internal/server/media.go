package server

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"filefin/internal/db"
	"filefin/internal/ffprobe"
	"filefin/internal/importer"
	"filefin/internal/logging"
	"filefin/internal/people"
	"filefin/internal/sources"
	"filefin/internal/state"
	"filefin/internal/subtitle"
	"filefin/internal/thumbnail"
)

// userFrom returns the authenticated username stashed by the auth middleware.
func userFrom(r *http.Request) string {
	u, _ := r.Context().Value(userKey{}).(string)
	return u
}

// API DTOs. JSON tags define the wire shape consumed by the frontend.

type subtitleInfo struct {
	Index int    `json:"index"`
	Lang  string `json:"lang"`
	Label string `json:"label"`
	// File, Size, Format and Flags describe the sidecar on the detail page's subtitle block;
	// Format is sniffed from content, so an ASS script under an .srt name reads "ASS".
	File   string   `json:"file"`
	Size   int64    `json:"size"`
	Format string   `json:"format"`
	Flags  []string `json:"flags"`
}

type fileInfo struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	// Path is where the file sits, relative to the data dir, and Size how much it takes:
	// the detail page names the file its technical block describes.
	Path      string         `json:"path"`
	Size      int64          `json:"size"`
	Season    int            `json:"season"`
	Episode   int            `json:"episode"`
	Ext       string         `json:"ext"`
	Transcode bool           `json:"transcode"` // true if the browser cannot direct-play it
	Watched   bool           `json:"watched"`
	Subtitles []subtitleInfo `json:"subtitles"`
}

type pair struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type mediaDetail struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Year            int        `json:"year"`
	Description     string     `json:"description"`
	Plot            string     `json:"plot"`
	HasPoster       bool       `json:"hasPoster"`
	CategoryID      int64      `json:"categoryId"`
	Folder          string     `json:"folder"` // relative to the data dir, like each file's path
	Files           []fileInfo `json:"files"`
	Metadata        []pair     `json:"metadata"`
	Ratings         []pair     `json:"ratings"`
	Technical       []pair     `json:"technical"`
	Actors          []string   `json:"actors"`
	People          []castCard `json:"people"`
	CastFromTMDb    bool       `json:"castFromTMDb"`
	Sources         int        `json:"sources"` // how many metadata sources have a record of it
	Genres          []string   `json:"genres"`
	Tags            []string   `json:"tags"`
	Watched         bool       `json:"watched"`
	Favorite        bool       `json:"favorite"`
	Rating          int        `json:"rating"`
	Subtitle        string     `json:"subtitle"`
	ContinueIndex   int        `json:"continueIndex"`
	ContinueSeconds int        `json:"continueSeconds"`
}

// castCard is one person on the detail page's Cast card. Photo is the same-origin photo URL,
// empty when the people store holds none.
type castCard struct {
	ID        int    `json:"id,omitempty"`
	Name      string `json:"name"`
	Character string `json:"character,omitempty"`
	Photo     string `json:"photo,omitempty"`
}

// castCards lists the Cast card: the TMDb cast in billing order, then every actor another
// source named that the cast does not already cover under another spelling. An item with no
// current TMDb cast shows its actors alone, as before. fromTMDb says whether the TMDb credit
// belongs under the card.
func castCards(meta importer.Meta, store people.Store) ([]castCard, bool) {
	out := []castCard{}
	seen := map[string]bool{}
	for _, c := range meta.CurrentCast() {
		card := castCard{ID: c.ID, Name: c.Name, Character: c.Character}
		if store.PhotoPath(c.ID) != "" {
			card.Photo = "/api/people/" + strconv.Itoa(c.ID) + "/photo"
		}
		out = append(out, card)
		seen[people.NameKey(c.Name)] = true
	}
	fromTMDb := len(out) > 0
	for _, a := range meta.Actors {
		k := people.NameKey(a)
		if a == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, castCard{Name: a})
	}
	return out, fromTMDb
}

// metaOrder fixes the display order of the camelCase meta.json keys (the order the
// importer writes them) and maps each to a human label. Keys not listed fall through in
// sorted order with their raw name.
var metadataLabels = []struct{ key, label string }{
	{"release", "Released"},
	{"runtime", "Runtime"},
	{"language", "Language"},
	{"origin", "Country"},
	{"directedBy", "Directed by"},
	{"writtenBy", "Written by"},
	{"contentRating", "Rated"},
	{"awards", "Awards"},
	{"boxOffice", "Box office"},
	{"imdbID", "IMDb ID"},
	{"originalTitle", "Original title"},
	{"tagline", "Tagline"},
	{"tmdbID", "TMDb ID"},
}

var ratingLabels = []struct{ key, label string }{
	{"imdb", "IMDb"},
	{"rottenTomatoes", "Rotten Tomatoes"},
	{"metacritic", "Metacritic"},
	{"tmdb", "TMDb"},
}

// orderedPairs renders a meta map as ordered key/value pairs: the known keys first (in
// the given order, with their labels), then any leftover keys sorted alphabetically.
func orderedPairs(m map[string]string, order []struct{ key, label string }) []pair {
	out := []pair{}
	seen := map[string]bool{}
	for _, o := range order {
		if v, ok := m[o.key]; ok && v != "" {
			out = append(out, pair{Key: o.label, Value: v})
			seen[o.key] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		if m[k] != "" {
			out = append(out, pair{Key: k, Value: m[k]})
		}
	}
	return out
}

// technicalPairs renders the ffprobe technical block as ordered display pairs.
func technicalPairs(t *ffprobe.Technical) []pair {
	out := []pair{}
	if t == nil {
		return out
	}
	if t.Width > 0 && t.Height > 0 {
		out = append(out, pair{Key: "Resolution", Value: strconv.Itoa(t.Width) + "x" + strconv.Itoa(t.Height)})
	}
	if t.VideoCodec != "" {
		out = append(out, pair{Key: "Video", Value: t.VideoCodec})
	}
	if t.AudioCodec != "" {
		out = append(out, pair{Key: "Audio", Value: t.AudioCodec})
	}
	if t.Container != "" {
		out = append(out, pair{Key: "Container", Value: t.Container})
	}
	if t.Duration > 0 {
		out = append(out, pair{Key: "Duration", Value: clockHMS(t.Duration)})
	}
	return out
}

// clockHMS formats whole seconds as H:MM:SS or M:SS.
func clockHMS(sec int) string {
	h, m, s := sec/3600, (sec%3600)/60, sec%60
	if h > 0 {
		return strconv.Itoa(h) + ":" + pad2(m) + ":" + pad2(s)
	}
	return strconv.Itoa(m) + ":" + pad2(s)
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// writeState applies a per-user playback-state change to meta.json (the source of truth) and
// mirrors the result into the user_state cache, so home and the watched overlays can be served
// by query rather than a per-folder read. The mirror is best-effort: meta.json wins, and a
// failed upsert is re-derived by the next discovery reconcile or a rebuild.
func (s *Server) writeState(folder, mediaID, user string, fn func(state.UserState) state.UserState) error {
	us, err := s.metaMgr.UpdateStateGet(folder, user, fn)
	if err != nil {
		return err
	}
	s.mu.RLock()
	pool := s.db
	s.mu.RUnlock()
	if pool != nil {
		s.bestEffort(db.UpsertUserState(context.Background(), pool, user, mediaID, userStateRow(us)), "mirror user state")
	}
	return nil
}

// userStateRow projects the authoritative per-user state onto its cache mirror row.
func userStateRow(us state.UserState) db.UserStateRow {
	return db.UserStateRow{
		Watched: us.Watched, Favorite: us.Favorite, Rating: us.Rating,
		HasProgress: us.Progress != nil, Updated: us.Updated,
	}
}

// userPool returns the cache pool for an end-user request, building it on the fly. A
// 503 is written and false returned when the cache is unavailable.
func (s *Server) userPool(w http.ResponseWriter, r *http.Request) (*sql.DB, bool) {
	pool, err := s.ensureDB(r.Context())
	if err != nil {
		http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
		return nil, false
	}
	return pool, true
}

// handleCategoryMedia lists a category's media with the user's per-folder watched flag.
func (s *Server) handleCategoryMedia(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad category id", http.StatusBadRequest)
		return
	}
	pool, ok := s.userPool(w, r)
	if !ok {
		return
	}
	media, err := db.ListMediaByCategory(r.Context(), pool, id)
	if err != nil {
		http.Error(w, "could not list media", http.StatusInternalServerError)
		return
	}
	if err := s.overlayWatched(r.Context(), pool, userFrom(r), media); err != nil {
		http.Error(w, "could not list media", http.StatusInternalServerError)
		return
	}
	writeJSON(w, media)
}

// homeSectionLimit caps how many items a home row carries. A row renders one line of tiles
// and its trailing tile leads into the search, so the page never needs the whole list - and
// "unwatched" would otherwise be most of the library.
const homeSectionLimit = 24

// homeSection is one home row: the capped items, how many the row actually has (so the "more"
// tile can say how many are hidden), and the search query string that reproduces the row in
// full. Sending the search along means the row and the list its "more" tile opens are defined
// once, here, instead of once per side of the wire.
type homeSection struct {
	Items  []db.MediaSummary `json:"items"`
	Total  int               `json:"total"`
	Search string            `json:"search"`
}

// homeRow names one home row and the listing it is.
type homeRow struct {
	key  string
	opts db.ListOpts
}

// homeRows defines the home page's rows in one place. The first three are the user's own
// shelves, ordered by when they last touched the item; the last two are discovery rows over
// the whole library. "unwatched" means never started and never finished, which keeps it
// disjoint from "continue".
func homeRows(user string) []homeRow {
	return []homeRow{
		{"continue", db.ListOpts{User: user, Status: db.StatusProgress, Sort: db.SortUpdated, Desc: true}},
		{"favorites", db.ListOpts{User: user, FavoritesOnly: true, Sort: db.SortUpdated, Desc: true}},
		{"completed", db.ListOpts{User: user, Status: db.StatusWatched, Sort: db.SortUpdated, Desc: true}},
		{"unwatched", db.ListOpts{User: user, Status: db.StatusUnwatched, Sort: db.SortYear, Desc: true}},
		{"recent", db.ListOpts{User: user, Sort: db.SortAdded, Desc: true}},
	}
}

// handleHome returns the user's home rows in one call, each served from the media cache
// joined to the user_state mirror (one indexed query per row) rather than a per-folder
// meta.json scan.
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	pool, ok := s.userPool(w, r)
	if !ok {
		return
	}
	out := map[string]homeSection{}
	for _, row := range homeRows(userFrom(r)) {
		opts := row.opts
		opts.Limit = homeSectionLimit
		items, total, err := db.ListMedia(r.Context(), pool, opts)
		if err != nil {
			http.Error(w, "could not load home", http.StatusInternalServerError)
			return
		}
		out[row.key] = homeSection{Items: items, Total: total, Search: searchQueryString(row.opts)}
	}
	writeJSON(w, out)
}

// fileKeys builds the ordered state file keys for a media item's files.
func fileKeys(files []db.MediaFile) []state.FileKey {
	keys := make([]state.FileKey, len(files))
	for i, f := range files {
		keys[i] = state.FileKey{Season: f.Season, Episode: f.Episode}
	}
	return keys
}

// handleMediaDetail returns the cache row, ordered files (with transcode + sidecar
// subtitle info), the rich meta.json fields, and the folded per-user watch-state.
func (s *Server) handleMediaDetail(w http.ResponseWriter, r *http.Request) {
	pool, ok := s.userPool(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	ctx := r.Context()
	m, err := db.GetMedia(ctx, pool, id)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	files, err := db.MediaFiles(ctx, pool, id)
	if err != nil {
		http.Error(w, "could not load files", http.StatusInternalServerError)
		return
	}

	d := mediaDetail{
		ID: m.ID, Title: m.Title, Year: m.Year,
		Description: m.Description, Plot: m.Plot, HasPoster: m.Poster != "",
		CategoryID: m.CategoryID, Folder: relTo(s.dataDir(), m.Path),
		Files: []fileInfo{}, Metadata: []pair{}, Ratings: []pair{}, Technical: []pair{},
		Actors: []string{}, Genres: []string{}, Tags: []string{},
	}

	// One meta.json read yields both the rich fields and the per-user state. The cache
	// row already covers the basics, so a missing meta.json is non-fatal.
	meta, _ := importer.ReadMeta(m.Path)
	d.Metadata = orderedPairs(meta.Metadata, metadataLabels)
	d.Ratings = orderedPairs(meta.Ratings, ratingLabels)
	d.Technical = technicalPairs(meta.Technical)
	if meta.Actors != nil {
		d.Actors = meta.Actors
	}
	d.People, d.CastFromTMDb = castCards(meta, s.peopleStore())
	d.Sources = len(sources.Present(meta))
	if meta.Genres != nil {
		d.Genres = meta.Genres
	}
	if meta.Tags != nil {
		d.Tags = meta.Tags
	}

	// Sidecar subtitles in the media folder: those the importer placed alongside the
	// source, plus any an admin later drops in beside the media.
	folderEntries, _ := folderFileNames(m.Path)
	dataDir := s.dataDir()
	for _, f := range files {
		_, needsTranscode := playbackTarget(f)
		fi := fileInfo{
			Index: f.Idx, Name: f.Name, Path: relTo(dataDir, f.Path), Size: fileSize(f.Path),
			Season: f.Season, Episode: f.Episode,
			Ext: f.Ext, Transcode: needsTranscode, Subtitles: []subtitleInfo{},
		}
		base := strings.TrimSuffix(f.Name, filepath.Ext(f.Name))
		for k, sc := range subtitle.Sidecars(folderEntries, base) {
			p := filepath.Join(m.Path, sc.Name)
			fi.Subtitles = append(fi.Subtitles, subtitleInfo{
				Index: k, Lang: sc.Lang, Label: sc.Label,
				File: sc.Name, Size: fileSize(p), Format: subtitle.Format(p), Flags: append([]string{}, subtitle.Qualifiers(sc.Name)...),
			})
		}
		d.Files = append(d.Files, fi)
	}

	// Fold the live per-user watch-state (from the same meta read) over the file refs.
	user := userFrom(r)
	us := meta.State[user]
	refs := state.Refs(fileKeys(files))
	v := state.View(us, refs)
	d.Watched = v.Watched
	d.Favorite = us.Favorite
	d.Rating = us.Rating
	d.Subtitle = us.Subtitle
	d.ContinueIndex = v.ContinueIndex
	d.ContinueSeconds = v.ContinueSeconds
	for i := range d.Files {
		if i < len(v.PerFile) {
			d.Files[i].Watched = v.PerFile[i]
		}
	}
	writeJSON(w, d)
}

// folderFileNames returns the (non-directory) entry names in a media folder, sorted.
func folderFileNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// handlePoster serves a media item's poster. ?size=detail|tile serves the pre-built
// sized WebP variant when present, falling back to the base poster.* while the thumbnail
// agent has not produced it yet; no size param serves the base poster.
func (s *Server) handlePoster(w http.ResponseWriter, r *http.Request) {
	pool, ok := s.userPool(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	id := r.PathValue("id")
	switch r.URL.Query().Get("size") {
	case "detail", "tile":
		name := thumbnail.DetailName()
		if r.URL.Query().Get("size") == "tile" {
			name = thumbnail.TileName()
		}
		if folder, err := db.FolderPath(ctx, pool, id); err == nil && folder != "" {
			variant := filepath.Join(folder, name)
			if _, err := os.Stat(variant); err == nil {
				http.ServeFile(w, r, variant)
				return
			}
		}
	}
	p, err := db.PosterPath(ctx, pool, id)
	if err != nil || p == "" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, p)
}

// folderFor resolves a media id to its on-disk folder, writing 404 when unknown.
func (s *Server) folderFor(w http.ResponseWriter, r *http.Request) (string, bool) {
	pool, ok := s.userPool(w, r)
	if !ok {
		return "", false
	}
	folder, err := db.FolderPath(r.Context(), pool, r.PathValue("id"))
	if err != nil || folder == "" {
		http.NotFound(w, r)
		return "", false
	}
	return folder, true
}

func (s *Server) handleFavorite(w http.ResponseWriter, r *http.Request) {
	req, err := decodeJSON[struct {
		Favorite bool `json:"favorite"`
	}](w, r)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	folder, ok := s.folderFor(w, r)
	if !ok {
		return
	}
	if err := s.writeState(folder, r.PathValue("id"), userFrom(r), func(us state.UserState) state.UserState {
		us.Favorite = req.Favorite
		return us
	}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRating sets (1-10) or clears (0) the user's rating for an item.
func (s *Server) handleRating(w http.ResponseWriter, r *http.Request) {
	req, err := decodeJSON[struct {
		Rating int `json:"rating"`
	}](w, r)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if req.Rating < 0 || req.Rating > 10 {
		http.Error(w, "rating out of range", http.StatusBadRequest)
		return
	}
	folder, ok := s.folderFor(w, r)
	if !ok {
		return
	}
	if err := s.writeState(folder, r.PathValue("id"), userFrom(r), func(us state.UserState) state.UserState {
		us.Rating = req.Rating
		return us
	}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSubtitlePref records the subtitle language the user switched on for an item ("" =
// off). A sidecar without a language infix is tagged "und" by the player.
func (s *Server) handleSubtitlePref(w http.ResponseWriter, r *http.Request) {
	req, err := decodeJSON[struct {
		Subtitle string `json:"subtitle"`
	}](w, r)
	if err != nil || !validSubtitlePref(req.Subtitle) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	folder, ok := s.folderFor(w, r)
	if !ok {
		return
	}
	if err := s.writeState(folder, r.PathValue("id"), userFrom(r), func(us state.UserState) state.UserState {
		us.Subtitle = req.Subtitle
		return us
	}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validSubtitlePref(lang string) bool {
	if len(lang) > 8 {
		return false
	}
	for _, c := range lang {
		if !unicode.IsLetter(c) {
			return false
		}
	}
	return true
}

func (s *Server) handleClearProgress(w http.ResponseWriter, r *http.Request) {
	folder, ok := s.folderFor(w, r)
	if !ok {
		return
	}
	if err := s.writeState(folder, r.PathValue("id"), userFrom(r), func(us state.UserState) state.UserState {
		us.Progress = nil
		return us
	}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSetWatched sets or clears the folder's watched flag from the grid's tile toggle. It
// deliberately leaves the resume pointer alone: the home "continue" bucket already excludes a
// watched item, so un-watching one returns it to continue exactly where it was left. (The
// separate DELETE below is the home page's "remove from completed", which drops the pointer
// too so the item leaves every list.)
func (s *Server) handleSetWatched(w http.ResponseWriter, r *http.Request) {
	req, err := decodeJSON[struct {
		Watched bool `json:"watched"`
	}](w, r)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	folder, ok := s.folderFor(w, r)
	if !ok {
		return
	}
	if err := s.writeState(folder, r.PathValue("id"), userFrom(r), func(us state.UserState) state.UserState {
		us.Watched = req.Watched
		return us
	}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleClearWatched(w http.ResponseWriter, r *http.Request) {
	folder, ok := s.folderFor(w, r)
	if !ok {
		return
	}
	if err := s.writeState(folder, r.PathValue("id"), userFrom(r), func(us state.UserState) state.UserState {
		us.Watched = false
		us.Progress = nil // a leftover pointer would bounce the item into "continue"
		return us
	}); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleProgress folds a playback report into the user's state in meta.json, logging a
// watched event on the first crossing.
func (s *Server) handleProgress(w http.ResponseWriter, r *http.Request) {
	req, err := decodeJSON[struct {
		File     int     `json:"file"`
		Position float64 `json:"position"`
		Duration float64 `json:"duration"`
		Event    string  `json:"event"`
	}](w, r)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	pool, ok := s.userPool(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	ctx := r.Context()
	m, err := db.GetMedia(ctx, pool, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	files, err := db.MediaFiles(ctx, pool, id)
	if err != nil {
		http.Error(w, "could not load files", http.StatusInternalServerError)
		return
	}
	refs := state.Refs(fileKeys(files))
	if req.File < 0 || req.File >= len(refs) {
		http.Error(w, "bad file index", http.StatusBadRequest)
		return
	}
	user := userFrom(r)
	var becameWatched bool
	if err := s.writeState(m.Path, m.ID, user, func(us state.UserState) state.UserState {
		before := us.Watched
		out := state.Apply(us, refs, req.File, req.Position, req.Duration)
		becameWatched = !before && out.Watched
		return out
	}); err != nil {
		s.logger().For(logging.Frontend).Error("could not record progress for "+m.Title,
			logging.Fields{"path": m.Path, "error": err.Error()})
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if becameWatched {
		s.logger().For(logging.Frontend).Info(user+" watched "+m.Title, logging.Fields{"id": m.ID})
	}
	w.WriteHeader(http.StatusNoContent)
}
