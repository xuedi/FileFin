package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"filefin/internal/db"
	"filefin/internal/logging"
	"filefin/internal/recognize"
	"filefin/internal/state"
	"filefin/internal/watchlist"
)

// epKey is one file's place in a show: its season and episode.
type epKey [2]int

// libShow is a library item that holds episodes, with what each of its seasons already holds:
// the import page needs it to suggest the next season and to refuse one that would clash.
type libShow struct {
	id, label, title string
	year             int
	have             map[epKey]bool
	seasons          map[int]int // season -> episodes held, specials (season 0) included
	maxSeason        int
	maxSpecial       int
}

// libraryShows reads every library item that counts as a show - any of its files carries a
// season or an episode - ordered by label for the picker.
func (s *Server) libraryShows(ctx context.Context, pool *sql.DB) ([]*libShow, error) {
	media, err := db.AllMedia(ctx, pool)
	if err != nil {
		return nil, err
	}
	files, err := db.AllFiles(ctx, pool)
	if err != nil {
		return nil, err
	}
	byID := map[string]*libShow{}
	for _, f := range files {
		if f.Season == 0 && f.Episode == 0 {
			continue
		}
		sh, ok := byID[f.MediaID]
		if !ok {
			sh = &libShow{id: f.MediaID, have: map[epKey]bool{}, seasons: map[int]int{}}
			byID[f.MediaID] = sh
		}
		sh.have[epKey{f.Season, f.Episode}] = true
		sh.seasons[f.Season]++
		sh.maxSeason = max(sh.maxSeason, f.Season)
		if f.Season == 0 {
			sh.maxSpecial = max(sh.maxSpecial, f.Episode)
		}
	}
	dataDir := s.dataDir()
	out := make([]*libShow, 0, len(byID))
	for _, m := range media {
		sh, ok := byID[m.ID]
		if !ok {
			continue
		}
		sh.title, sh.year, sh.label = m.Title, m.Year, libraryLabel(m, dataDir)
		out = append(out, sh)
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].label) < strings.ToLower(out[j].label) })
	return out, nil
}

// matchShow finds the library show a row may be a further season of. Only the title counts:
// a later season premieres in a later year, so the year must not keep the two apart. When
// several shows share the title, the year picks the closest one not after the row (a season
// cannot come before its show), else the closest overall; a row without a year takes the most
// recent show.
func matchShow(title string, year int, shows []*libShow) *libShow {
	key := watchlist.Normalize(title)
	if key == "" {
		return nil
	}
	var cands []*libShow
	for _, sh := range shows {
		if watchlist.Normalize(sh.title) == key {
			cands = append(cands, sh)
		}
	}
	if len(cands) <= 1 {
		if len(cands) == 1 {
			return cands[0]
		}
		return nil
	}
	var pick *libShow
	better := func(c *libShow) bool {
		switch {
		case pick == nil:
			return true
		case year == 0:
			return c.year > pick.year
		case (c.year <= year) != (pick.year <= year):
			return c.year <= year
		default:
			return abs(c.year-year) < abs(pick.year-year)
		}
	}
	for _, c := range cands {
		if better(c) {
			pick = c
		}
	}
	return pick
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// lowestSeason is the first real season a row's files name, 1 when they name none.
func lowestSeason(pairs []epKey) int {
	low := 0
	for _, p := range pairs {
		if p[0] > 0 && (low == 0 || p[0] < low) {
			low = p[0]
		}
	}
	if low == 0 {
		return 1
	}
	return low
}

// placeEpisodes moves a row's files to where they land in a show: the row's lowest season
// becomes start and the others keep their distance from it, so a pack of several seasons
// stays in order. renumber rebases each season's episodes to start at 1, for releases that
// count on from the season before ("- 25" as the first episode of season 2). Specials follow
// the ones the show already holds, so they can never clash.
func placeEpisodes(pairs []epKey, start int, renumber bool, specialBase int) []epKey {
	low := lowestSeason(pairs)
	first := map[int]int{}
	for _, p := range pairs {
		if p[0] > 0 && p[1] > 0 && (first[p[0]] == 0 || p[1] < first[p[0]]) {
			first[p[0]] = p[1]
		}
	}
	out := make([]epKey, len(pairs))
	for i, p := range pairs {
		switch {
		case p[0] == 0 && p[1] > 0:
			out[i] = epKey{0, specialBase + p[1]}
		case p[0] == 0:
			out[i] = p
		default:
			ep := p[1]
			if renumber && ep > 0 {
				ep = ep - first[p[0]] + 1
			}
			out[i] = epKey{start + p[0] - low, ep}
		}
	}
	return out
}

// clashes counts the placed files whose season and episode are already taken, and names the
// seasons that hold them.
func clashes(placed []epKey, taken ...map[epKey]bool) (int, []int) {
	n := 0
	seen := map[int]bool{}
	var seasons []int
	for _, p := range placed {
		if p[1] == 0 {
			continue
		}
		for _, t := range taken {
			if t[p] {
				n++
				if !seen[p[0]] {
					seen[p[0]] = true
					seasons = append(seasons, p[0])
				}
				break
			}
		}
	}
	sort.Ints(seasons)
	return n, seasons
}

// defaultRenumber is whether "number episodes from 1" starts ticked: the row lands in a season
// the show does not hold yet, and its first episode is not 1. Adding to a season that exists
// (the second cour of season 1) keeps the numbers, and so does a new show.
func defaultRenumber(pairs []epKey, start int, show *libShow) bool {
	if show == nil || show.seasons[start] > 0 {
		return false
	}
	low := lowestSeason(pairs)
	first := 0
	for _, p := range pairs {
		if p[0] == low && p[1] > 0 && (first == 0 || p[1] < first) {
			first = p[1]
		}
	}
	return first > 1
}

// suggestStart picks the season a row most likely is. A new show starts at 1. For a library
// show, a season the files state themselves wins when it is free; otherwise the first season
// the show is missing (seasons can arrive out of order), then the one after its last.
func suggestStart(pairs []epKey, stated bool, show *libShow) int {
	if show == nil {
		return 1
	}
	fits := func(start int) bool {
		placed := placeEpisodes(pairs, start, defaultRenumber(pairs, start, show), show.maxSpecial)
		n, _ := clashes(placed, show.have)
		return n == 0
	}
	if low := lowestSeason(pairs); stated && fits(low) {
		return low
	}
	for s := 1; s <= show.maxSeason; s++ {
		if show.seasons[s] == 0 && fits(s) {
			return s
		}
	}
	return show.maxSeason + 1
}

// seasonPlan is where a show row's files would land, as the import page shows it: the target
// (a library show, or a new show when MediaID is empty), the first season, whether episodes
// are renumbered, the resulting range and any clash with what the show already holds.
type seasonPlan struct {
	MediaID   string `json:"mediaId"`
	Label     string `json:"label"`
	Add       bool   `json:"add"` // the page preselects "another season of" this show
	Start     int    `json:"start"`
	Renumber  bool   `json:"renumber"`
	Preview   string `json:"preview"`
	Clash     string `json:"clash"`
	Library   string `json:"library"`   // what the show already holds, in words
	MaxSeason int    `json:"maxSeason"` // the show's last season, for the picker's range
}

// buildPlan resolves a row against a target show. start 0 asks for the suggestion and a nil
// renumber for the default tick; taken adds episodes other rows already claim in the show.
func buildPlan(pairs []epKey, stated bool, show *libShow, start int, renumber *bool, taken map[epKey]bool) seasonPlan {
	if start <= 0 {
		start = suggestStart(pairs, stated, show)
	}
	rn := defaultRenumber(pairs, start, show)
	if renumber != nil {
		rn = *renumber
	}
	plan := seasonPlan{Start: start, Renumber: rn}
	specialBase := 0
	if show != nil {
		plan.MediaID, plan.Label, plan.MaxSeason = show.id, show.label, show.maxSeason
		plan.Library = showSummary(show)
		specialBase = show.maxSpecial
	}
	placed := placeEpisodes(pairs, start, rn, specialBase)
	plan.Preview = placementPreview(placed)
	if show != nil {
		if n, seasons := clashes(placed, show.have, taken); n > 0 {
			plan.Clash = clashText(n, seasons)
		}
	}
	return plan
}

// overlapAsIs counts the files a show already holds under their own season and episode: a
// row that is all overlap is a re-import, and one with some overlap fills gaps, so neither is
// offered as a new season by default.
func overlapAsIs(pairs []epKey, show *libShow) int {
	n, _ := clashes(pairs, show.have)
	return n
}

func placementPreview(placed []epKey) string {
	var eps []epKey
	specials := 0
	for _, p := range placed {
		if p[0] == 0 {
			specials++
			continue
		}
		eps = append(eps, p)
	}
	sort.Slice(eps, func(i, j int) bool {
		if eps[i][0] != eps[j][0] {
			return eps[i][0] < eps[j][0]
		}
		return eps[i][1] < eps[j][1]
	})
	var parts []string
	if len(eps) > 0 {
		lo, hi := epLabel(eps[0]), epLabel(eps[len(eps)-1])
		if lo == hi {
			parts = append(parts, lo)
		} else {
			parts = append(parts, lo+"-"+hi)
		}
	}
	if specials > 0 {
		parts = append(parts, plural(specials, "special"))
	}
	return strings.Join(parts, ", ")
}

func epLabel(p epKey) string { return fmt.Sprintf("S%02dE%02d", p[0], p[1]) }

func clashText(n int, seasons []int) string {
	names := make([]string, len(seasons))
	for i, s := range seasons {
		names[i] = seasonName(s)
	}
	verb := "holds"
	if len(seasons) > 1 {
		verb = "hold"
	}
	return fmt.Sprintf("%s already %s %s", joinAnd(names), verb, plural(n, "of these episodes"))
}

func showSummary(sh *libShow) string {
	var seasons []int
	for s := range sh.seasons {
		seasons = append(seasons, s)
	}
	sort.Ints(seasons)
	var parts []string
	specials := 0
	for _, s := range seasons {
		if s == 0 {
			specials = sh.seasons[0]
			continue
		}
		parts = append(parts, seasonName(s)+": "+plural(sh.seasons[s], "episode"))
	}
	if specials > 0 {
		parts = append(parts, plural(specials, "special"))
	}
	return strings.Join(parts, ", ")
}

func seasonName(s int) string {
	if s == 0 {
		return "specials"
	}
	return "season " + strconv.Itoa(s)
}

// plural renders a count with its noun; "of these episodes" keeps its own wording.
func plural(n int, noun string) string {
	if strings.HasPrefix(noun, "of ") {
		return strconv.Itoa(n) + " " + noun
	}
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

func joinAnd(names []string) string {
	if len(names) <= 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// itemPairs is every file of a scanned row as season/episode.
func itemPairs(it importItem) []epKey {
	out := make([]epKey, len(it.probes))
	for i, p := range it.probes {
		out[i] = epKey{p.Season, p.Episode}
	}
	return out
}

// markSeasonItems tells each show row which library show it may extend and where its files
// would land. A row the library holds already, wholly or in part, is not preselected as a new
// season: that is a re-import or a gap being filled, which import as before.
func (s *Server) markSeasonItems(ctx context.Context, pool *sql.DB, items []importItem) {
	shows, err := s.libraryShows(ctx, pool)
	if err != nil {
		shows = nil
	}
	for i := range items {
		it := &items[i]
		if !it.IsShow {
			continue
		}
		pairs := itemPairs(*it)
		it.Episodes = pairs
		show := matchShow(it.Title, it.Year, shows)
		plan := buildPlan(pairs, it.SeasonStated, show, 0, nil, nil)
		if show != nil {
			plan.Add = it.Duplicate == "" && overlapAsIs(pairs, show) == 0
		}
		it.Season = &plan
	}
}

// claimedEpisodes collects, per library show, the episodes that rows still waiting to import
// will add to it - so two rows, or two batches, can never place files on the same episode.
func claimedEpisodes(ctx context.Context, pool *sql.DB, exclude map[int64]bool) map[string]map[epKey]bool {
	out := map[string]map[epKey]bool{}
	rows, err := db.ListImports(ctx, pool, "")
	if err != nil {
		return out
	}
	for _, r := range rows {
		if r.AddToMediaID == "" || exclude[r.ID] {
			continue
		}
		switch r.Status {
		case db.StatusPreCheck, db.StatusImport, db.StatusImporting:
		default:
			continue
		}
		claim(out, r.AddToMediaID, []epKey{{r.Season, r.Episode}})
	}
	return out
}

func claim(claimed map[string]map[epKey]bool, mediaID string, placed []epKey) {
	if claimed[mediaID] == nil {
		claimed[mediaID] = map[epKey]bool{}
	}
	for _, p := range placed {
		if p[1] > 0 {
			claimed[mediaID][p] = true
		}
	}
}

// showsByID indexes the library shows for the start and apply handlers.
func showsByID(shows []*libShow) map[string]*libShow {
	out := make(map[string]*libShow, len(shows))
	for _, sh := range shows {
		out[sh.id] = sh
	}
	return out
}

// handleImportShows lists the library shows a row can be added to, for the picker that
// covers a show whose library title differs from the release name.
func (s *Server) handleImportShows(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ensureDB(r.Context())
	if err != nil {
		http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
		return
	}
	shows, err := s.libraryShows(r.Context(), pool)
	if err != nil {
		http.Error(w, "could not read the library", http.StatusInternalServerError)
		return
	}
	type entry struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	out := make([]entry, len(shows))
	for i, sh := range shows {
		out[i] = entry{sh.id, sh.label}
	}
	writeJSON(w, out)
}

// handleSeasonPlan answers what a choice on the import page would do: the page sends the
// row's episodes (or the ids of its staged rows) and the target, start and renumber it shows,
// and draws the preview and any clash from the answer. A nil mediaId asks for the automatic
// match by title, an empty one for a new show.
func (s *Server) handleSeasonPlan(w http.ResponseWriter, r *http.Request) {
	req, err := decodeJSON[struct {
		Title    string  `json:"title"`
		Year     int     `json:"year"`
		Episodes []epKey `json:"episodes"`
		Stated   bool    `json:"stated"`
		IDs      []int64 `json:"ids"`
		MediaID  *string `json:"mediaId"`
		Start    int     `json:"start"`
		Renumber *bool   `json:"renumber"`
	}](w, r)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	pool, err := s.ensureDB(r.Context())
	if err != nil {
		http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx := r.Context()
	pairs, stated, exclude := req.Episodes, req.Stated, map[int64]bool{}
	if len(req.IDs) > 0 {
		rows, err := stagedRows(ctx, pool, req.IDs)
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		pairs, stated = rowPairs(rows)
		if req.Title == "" {
			req.Title, req.Year = rows[0].Title, rows[0].Year
		}
		for _, id := range req.IDs {
			exclude[id] = true
		}
	}
	shows, err := s.libraryShows(ctx, pool)
	if err != nil {
		http.Error(w, "could not read the library", http.StatusInternalServerError)
		return
	}
	var show *libShow
	auto := req.MediaID == nil
	switch {
	case auto:
		show = matchShow(req.Title, req.Year, shows)
	case *req.MediaID != "":
		if show = showsByID(shows)[*req.MediaID]; show == nil {
			http.Error(w, "that show is no longer in the library", http.StatusNotFound)
			return
		}
	}
	var taken map[epKey]bool
	if show != nil {
		taken = claimedEpisodes(ctx, pool, exclude)[show.id]
	}
	plan := buildPlan(pairs, stated, show, req.Start, req.Renumber, taken)
	plan.Add = show != nil && (!auto || overlapAsIs(pairs, show) == 0)
	writeJSON(w, plan)
}

// stagedRows loads the preCheck rows a request names; every one must still be staged.
func stagedRows(ctx context.Context, pool *sql.DB, ids []int64) ([]db.Import, error) {
	out := make([]db.Import, 0, len(ids))
	for _, id := range ids {
		row, err := db.GetImport(ctx, pool, id)
		if err != nil {
			return nil, err
		}
		if row.Status != db.StatusPreCheck {
			return nil, sql.ErrNoRows
		}
		out = append(out, row)
	}
	if len(out) == 0 {
		return nil, sql.ErrNoRows
	}
	return out, nil
}

// rowPairs reads staged rows as season/episode, and whether every episode's season was
// stated by its file name.
func rowPairs(rows []db.Import) ([]epKey, bool) {
	pairs := make([]epKey, len(rows))
	stated := false
	for i, r := range rows {
		pairs[i] = epKey{r.Season, r.Episode}
	}
	for _, r := range rows {
		if r.Season == 0 {
			continue
		}
		if !recognize.HasExplicitSeason(r.Filename) {
			return pairs, false
		}
		stated = true
	}
	return pairs, stated
}

// handleApplySeason places a staged show (the upload / preCheck flow) as a season of a library
// show, or back as a show of its own, by rewriting its rows' season, episode and category. A
// placement that would land on an episode the show holds, or that another staged row claims,
// is refused.
func (s *Server) handleApplySeason(w http.ResponseWriter, r *http.Request) {
	req, err := decodeJSON[struct {
		IDs      []int64 `json:"ids"`
		MediaID  string  `json:"mediaId"`
		Start    int     `json:"start"`
		Renumber bool    `json:"renumber"`
	}](w, r)
	if err != nil || len(req.IDs) == 0 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	pool, err := s.ensureDB(r.Context())
	if err != nil {
		http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx := r.Context()
	rows, err := stagedRows(ctx, pool, req.IDs)
	if err != nil {
		http.Error(w, "these files are no longer staged", http.StatusNotFound)
		return
	}
	pairs, _ := rowPairs(rows)
	start := max(1, req.Start)
	var placed []epKey
	var categoryID int64
	if req.MediaID != "" {
		shows, err := s.libraryShows(ctx, pool)
		if err != nil {
			http.Error(w, "could not read the library", http.StatusInternalServerError)
			return
		}
		show := showsByID(shows)[req.MediaID]
		m, merr := db.GetMedia(ctx, pool, req.MediaID)
		if show == nil || merr != nil {
			http.Error(w, "that show is no longer in the library", http.StatusNotFound)
			return
		}
		exclude := map[int64]bool{}
		for _, id := range req.IDs {
			exclude[id] = true
		}
		placed = placeEpisodes(pairs, start, req.Renumber, show.maxSpecial)
		if n, seasons := clashes(placed, show.have, claimedEpisodes(ctx, pool, exclude)[show.id]); n > 0 {
			http.Error(w, clashText(n, seasons), http.StatusConflict)
			return
		}
		categoryID = m.CategoryID
	} else {
		placed = placeEpisodes(pairs, start, req.Renumber, 0)
	}
	out := make([]db.Import, 0, len(rows))
	for i, row := range rows {
		cat := row.CategoryID
		if categoryID > 0 {
			cat = categoryID
			if row.ReplaceMediaID != "" { // adding a season and replacing exclude each other
				s.bestEffort(db.UpdateImportReplace(ctx, pool, row.ID, ""), "drop a replace for an added season")
			}
		}
		if err := db.UpdateImportSeason(ctx, pool, row.ID, placed[i][0], placed[i][1], cat, req.MediaID); err != nil {
			http.Error(w, "could not update the import", http.StatusInternalServerError)
			return
		}
		if fresh, err := db.GetImport(ctx, pool, row.ID); err == nil {
			out = append(out, fresh)
		}
	}
	s.markDuplicates(ctx, pool, out)
	writeJSON(w, out)
}

// resolveAddTo loads the library show an import row adds a season to. ok is false for an
// ordinary row, and for a show that has since left the library - the file is still wanted, so
// it then imports as a show of its own.
func (s *Server) resolveAddTo(ctx context.Context, pool *sql.DB, row db.Import) (db.Media, bool) {
	if row.AddToMediaID == "" {
		return db.Media{}, false
	}
	m, err := db.GetMedia(ctx, pool, row.AddToMediaID)
	if err != nil || m.Path == "" {
		s.logger().For(logging.Import).Error("the show to add a season to is gone, importing "+row.Filename+" as new",
			logging.Fields{"mediaId": row.AddToMediaID, "title": row.Title})
		return db.Media{}, false
	}
	return m, true
}

// firstNewEpisode is the earliest episode this row's batch adds to its show - the row itself
// and those still waiting behind it - which is where a user who had finished the show picks
// it up again. Empty when the batch adds only specials.
func firstNewEpisode(ctx context.Context, pool *sql.DB, row db.Import) string {
	best := epKey{row.Season, row.Episode}
	if best[0] == 0 || best[1] == 0 {
		best = epKey{}
	}
	if rows, err := db.ListImports(ctx, pool, db.StatusImport); err == nil {
		for _, r := range rows {
			if r.AddToMediaID != row.AddToMediaID || r.Season == 0 || r.Episode == 0 {
				continue
			}
			k := epKey{r.Season, r.Episode}
			if best == (epKey{}) || k[0] < best[0] || (k[0] == best[0] && k[1] < best[1]) {
				best = k
			}
		}
	}
	if best == (epKey{}) {
		return ""
	}
	return state.EpisodeRef(best[0], best[1])
}

// continueWithNew re-opens a finished show for everyone who had watched it: the new season
// would otherwise inherit the permanent watched flag and show as seen. Each such user gets a
// resume pointer at the first new episode instead, so the show moves into their Continue row
// with the earlier seasons still counted as watched.
func continueWithNew(states map[string]state.UserState, ref string) map[string]state.UserState {
	if ref == "" {
		return states
	}
	for u, st := range states {
		if !st.Watched {
			continue
		}
		st.Watched = false
		st.Progress = &state.Pointer{File: ref}
		st.Updated = time.Now().Unix()
		states[u] = st
	}
	return states
}
