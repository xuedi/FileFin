package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"filefin/internal/db"
	"filefin/internal/importer"
	"filefin/internal/state"
)

func TestPlaceEpisodes(t *testing.T) {
	cases := []struct {
		name        string
		pairs       []epKey
		start       int
		renumber    bool
		specialBase int
		want        []epKey
	}{
		{
			name:  "continuous numbering rebased to a new season",
			pairs: []epKey{{1, 25}, {1, 26}, {1, 48}}, start: 2, renumber: true,
			want: []epKey{{2, 1}, {2, 2}, {2, 24}},
		},
		{
			name:  "the second cour keeps its numbers",
			pairs: []epKey{{1, 13}, {1, 14}}, start: 1,
			want: []epKey{{1, 13}, {1, 14}},
		},
		{
			name:  "a stated season moves as a whole",
			pairs: []epKey{{2, 1}, {2, 2}}, start: 3,
			want: []epKey{{3, 1}, {3, 2}},
		},
		{
			name:  "a pack of several seasons keeps its order, each season rebased on its own",
			pairs: []epKey{{1, 13}, {1, 14}, {2, 25}, {2, 26}}, start: 4, renumber: true,
			want: []epKey{{4, 1}, {4, 2}, {5, 1}, {5, 2}},
		},
		{
			name:  "specials follow the ones the show already holds",
			pairs: []epKey{{1, 1}, {0, 1}, {0, 2}}, start: 2, specialBase: 3,
			want: []epKey{{2, 1}, {0, 4}, {0, 5}},
		},
		{
			name:  "a new show starts at season 1 whatever the names state",
			pairs: []epKey{{2, 5}, {2, 6}}, start: 1,
			want: []epKey{{1, 5}, {1, 6}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := placeEpisodes(tc.pairs, tc.start, tc.renumber, tc.specialBase)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("placed %v, want %v", got, tc.want)
			}
		})
	}
}

// testShow builds a library show holding the given episodes.
func testShow(id, title string, year int, eps ...epKey) *libShow {
	sh := &libShow{id: id, title: title, label: title, year: year, have: map[epKey]bool{}, seasons: map[int]int{}}
	for _, e := range eps {
		sh.have[e] = true
		sh.seasons[e[0]]++
		sh.maxSeason = max(sh.maxSeason, e[0])
		if e[0] == 0 {
			sh.maxSpecial = max(sh.maxSpecial, e[1])
		}
	}
	return sh
}

func seasonOf(season, from, to int) []epKey {
	var out []epKey
	for e := from; e <= to; e++ {
		out = append(out, epKey{season, e})
	}
	return out
}

func TestSuggestStart(t *testing.T) {
	s1 := testShow("a", "Show", 2023, seasonOf(1, 1, 24)...)
	s1and3 := testShow("b", "Show", 2023, append(seasonOf(1, 1, 12), seasonOf(3, 1, 12)...)...)
	cases := []struct {
		name         string
		pairs        []epKey
		stated       bool
		show         *libShow
		wantStart    int
		wantRenumber bool
	}{
		{"continuous numbering is the next season, renumbered", seasonOf(1, 25, 48), false, s1, 2, true},
		{"episodes from 1 are the next season as they are", seasonOf(1, 1, 12), false, s1, 2, false},
		{"a stated season wins when it is free", seasonOf(3, 1, 12), true, s1, 3, false},
		{"a stated season that is taken falls back to the next", seasonOf(1, 1, 12), true, s1, 2, false},
		{"a missing season is filled first", seasonOf(1, 1, 12), false, s1and3, 2, false},
		{"a new show starts at 1 and keeps its numbers", seasonOf(1, 25, 48), false, nil, 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := buildPlan(tc.pairs, tc.stated, tc.show, 0, nil, nil)
			if plan.Start != tc.wantStart || plan.Renumber != tc.wantRenumber || plan.Clash != "" {
				t.Fatalf("plan = %+v, want start %d renumber %v and no clash", plan, tc.wantStart, tc.wantRenumber)
			}
		})
	}
	// Adding to a season that exists keeps the numbers, and says so when they clash.
	plan := buildPlan(seasonOf(1, 1, 24), false, s1, 1, nil, nil)
	if plan.Renumber || plan.Clash != "season 1 already holds 24 of these episodes" {
		t.Fatalf("clash plan = %+v", plan)
	}
	if plan := buildPlan(seasonOf(1, 25, 48), false, s1, 0, nil, nil); plan.Preview != "S02E01-S02E24" ||
		plan.Library != "season 1: 24 episodes" {
		t.Fatalf("preview plan = %+v", plan)
	}
}

func TestMatchShowByTitleOnly(t *testing.T) {
	old := testShow("old", "Kingdom", 2012, epKey{1, 1})
	recent := testShow("new", "Kingdom", 2019, epKey{1, 1})
	other := testShow("x", "Kusuriya no Hitorigoto", 2023, epKey{1, 1})
	shows := []*libShow{old, recent, other}
	cases := []struct {
		title string
		year  int
		want  *libShow
	}{
		{"Kusuriya no Hitorigoto", 2025, other}, // a later year does not keep a season apart
		{"kusuriya no hitorigoto", 0, other},
		{"Kingdom", 2021, recent},  // the closest show not after the row
		{"Kingdom", 2015, old},     // a season cannot come before its show
		{"Kingdom", 2010, old},     // nothing before it: the closest overall
		{"Kingdom", 0, recent},     // no year: the most recent show
		{"Something Else", 0, nil}, // no title match, no guess
	}
	for _, tc := range cases {
		if got := matchShow(tc.title, tc.year, shows); got != tc.want {
			t.Errorf("matchShow(%q, %d) = %v, want %v", tc.title, tc.year, got, tc.want)
		}
	}
}

// seasonScanItem is a scanned row with its season placement.
type seasonScanItem struct {
	ID       string      `json:"id"`
	Title    string      `json:"title"`
	Year     int         `json:"year"`
	Season   *seasonPlan `json:"season"`
	Episodes []epKey     `json:"episodes"`
}

func scanSeasons(t *testing.T, h http.Handler, admin *http.Cookie) []seasonScanItem {
	t.Helper()
	rr := do(t, h, "GET", "/api/admin/import/folder", "", admin)
	if rr.Code != 200 {
		t.Fatalf("import folder: %d %s", rr.Code, rr.Body.String())
	}
	var got struct {
		Items []seasonScanItem `json:"items"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.Items
}

// startSeasonImport presses Import with the row placed as the given season of mediaID.
func startSeasonImport(t *testing.T, h http.Handler, admin *http.Cookie, catID int64, it seasonScanItem, mediaID string, start int, renumber bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{
		"deleteAfter": true,
		"items": []map[string]any{{
			"id": it.ID, "title": it.Title, "year": it.Year, "categoryId": catID,
			"season": map[string]any{"mediaId": mediaID, "start": start, "renumber": renumber},
		}},
	}
	b, _ := json.Marshal(body)
	return do(t, h, "POST", "/api/admin/import/folder/start", string(b), admin)
}

// drainImports runs every queued row through the worker, in the poller's order.
func drainImports(t *testing.T, s *Server) {
	t.Helper()
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	rows, err := db.ListImports(ctx, pool, db.StatusImport)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		s.importOne(ctx, pool, r)
	}
}

func writeEpisodes(t *testing.T, dir, pattern string, from, to int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for e := from; e <= to; e++ {
		name := strings.ReplaceAll(pattern, "NN", twoDigits(e))
		if err := os.WriteFile(filepath.Join(dir, name), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

// TestAddSeasonToLibraryShow walks the whole flow: a season 1 in the library, a continuous
// "- 04..06" release that becomes season 2, and a stated "S2" release that would clash with it.
func TestAddSeasonToLibraryShow(t *testing.T) {
	imp := t.TempDir()
	s, h, admin, catID := importServer(t, imp)
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)

	writeEpisodes(t, filepath.Join(imp, "(2023) Kusuriya no Hitorigoto"), "[SubsPlease] Kusuriya no Hitorigoto - NN (1080p) [AAAAAAAA].mkv", 1, 3)
	importFolder(t, h, admin, catID, true)
	drainImports(t, s)
	var showID string
	if err := pool.QueryRowContext(ctx, `SELECT id FROM media`).Scan(&showID); err != nil {
		t.Fatal(err)
	}
	showDir := filepath.Join(s.cfg.DataDir, "Movies", "(2023) Kusuriya no Hitorigoto")
	meta, err := importer.ReadMeta(showDir)
	if err != nil {
		t.Fatal(err)
	}
	meta.State = map[string]state.UserState{"someone": {Watched: true, Rating: 8}, "other": {}}
	if err := importer.WriteMeta(showDir, meta); err != nil {
		t.Fatal(err)
	}

	writeEpisodes(t, filepath.Join(imp, "[SubsPlease] Kusuriya no Hitorigoto (04-06) (1080p) [Batch]"),
		"[SubsPlease] Kusuriya no Hitorigoto - NNv2 (1080p) [BBBBBBBB].mkv", 4, 6)
	items := scanSeasons(t, h, admin)
	if len(items) != 1 || items[0].Season == nil {
		t.Fatalf("scan = %+v, want one show row with a season plan", items)
	}
	plan := items[0].Season
	if plan.MediaID != showID || !plan.Add || plan.Start != 2 || !plan.Renumber || plan.Preview != "S02E01-S02E03" {
		t.Fatalf("plan = %+v, want season 2 of %s renumbered", plan, showID)
	}
	if rr := startSeasonImport(t, h, admin, catID, items[0], showID, plan.Start, plan.Renumber); rr.Code != 200 {
		t.Fatalf("start: %d %s", rr.Code, rr.Body.String())
	}
	drainImports(t, s)

	for e := 1; e <= 3; e++ {
		name := "(2023) Kusuriya no Hitorigoto - 2x" + string(rune('0'+e)) + ".mkv"
		if _, err := os.Stat(filepath.Join(showDir, name)); err != nil {
			t.Fatalf("season 2 episode %d not in the show folder: %v", e, err)
		}
	}
	var media int
	_ = pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM media`).Scan(&media)
	if media != 1 {
		t.Fatalf("media rows = %d, want the one show", media)
	}
	files, _ := db.MediaFiles(ctx, pool, showID)
	var order []string
	for _, f := range files {
		order = append(order, state.EpisodeRef(f.Season, f.Episode))
	}
	if strings.Join(order, ",") != "1x1,1x2,1x3,2x1,2x2,2x3" {
		t.Fatalf("file order = %v", order)
	}
	meta, _ = importer.ReadMeta(showDir)
	if st := meta.State["someone"]; st.Watched || st.Progress == nil || st.Progress.File != "2x1" || st.Rating != 8 {
		t.Fatalf("finished user state = %+v, want a pointer at the new season", st)
	}
	if st := meta.State["other"]; st.Watched || st.Progress != nil {
		t.Fatalf("untouched user state changed: %+v", st)
	}

	// A release that states season 2 again cannot land on it: the page suggests season 3,
	// and asking for season 2 anyway is refused rather than overwriting anything.
	writeEpisodes(t, filepath.Join(imp, "[Erai-raws] Kusuriya no Hitorigoto S2 [1080p]"),
		"[Erai-raws] Kusuriya no Hitorigoto S2 - NN [1080p].mkv", 1, 3)
	items = scanSeasons(t, h, admin)
	if len(items) != 1 || items[0].Season == nil || items[0].Season.Start != 3 || items[0].Season.Add {
		t.Fatalf("rescan = %+v, want season 3 suggested and not preselected (it overlaps season 2)", items[0].Season)
	}
	rr := startSeasonImport(t, h, admin, catID, items[0], showID, 2, false)
	var res struct{ Started, Skipped int }
	_ = json.Unmarshal(rr.Body.Bytes(), &res)
	if rr.Code != 200 || res.Started != 0 || res.Skipped != 1 {
		t.Fatalf("clashing start = %d %s, want nothing staged", rr.Code, rr.Body.String())
	}
}

// seedSeasonOne imports a three-episode season 1 and returns the show's media id and folder.
func seedSeasonOne(t *testing.T, s *Server, h http.Handler, admin *http.Cookie, catID int64, imp string) (string, string) {
	t.Helper()
	writeEpisodes(t, filepath.Join(imp, "(2023) Kusuriya no Hitorigoto"), "[SubsPlease] Kusuriya no Hitorigoto - NN (1080p) [AAAAAAAA].mkv", 1, 3)
	importFolder(t, h, admin, catID, true)
	drainImports(t, s)
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	var id string
	if err := pool.QueryRowContext(ctx, `SELECT id FROM media`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id, filepath.Join(s.cfg.DataDir, "Movies", "(2023) Kusuriya no Hitorigoto")
}

// Two rows of one batch asking for the same season cannot both have it: the first is staged,
// the second is refused, and nothing in the library is overwritten.
func TestOneBatchCannotPlaceTwoRowsOnOneSeason(t *testing.T) {
	imp := t.TempDir()
	s, h, admin, catID := importServer(t, imp)
	showID, _ := seedSeasonOne(t, s, h, admin, catID, imp)
	writeEpisodes(t, filepath.Join(imp, "Kusuriya no Hitorigoto 2nd Season"), "Kusuriya no Hitorigoto 2nd Season - NN.mkv", 1, 2)
	writeEpisodes(t, filepath.Join(imp, "[Group] Kusuriya no Hitorigoto S2"), "[Group] Kusuriya no Hitorigoto S2 - NN [1080p].mkv", 1, 2)
	items := scanSeasons(t, h, admin)
	if len(items) != 2 {
		t.Fatalf("scan = %+v, want two rows", items)
	}
	var reqItems []map[string]any
	for _, it := range items {
		if it.Season == nil || it.Season.MediaID != showID || it.Season.Start != 2 {
			t.Fatalf("row %q plan = %+v, want season 2 of the show", it.Title, it.Season)
		}
		reqItems = append(reqItems, map[string]any{"id": it.ID, "title": it.Title, "categoryId": catID,
			"season": map[string]any{"mediaId": showID, "start": 2}})
	}
	b, _ := json.Marshal(map[string]any{"items": reqItems})
	rr := do(t, h, "POST", "/api/admin/import/folder/start", string(b), admin)
	var res struct{ Started, Skipped int }
	_ = json.Unmarshal(rr.Body.Bytes(), &res)
	if res.Started != 2 || res.Skipped != 1 {
		t.Fatalf("start = %s, want one row staged and one refused", rr.Body.String())
	}
}

// A show that left the library between the scan and the import does not lose the files: the
// row imports as a show of its own.
func TestVanishedShowImportsAsNew(t *testing.T) {
	imp := t.TempDir()
	s, h, admin, catID := importServer(t, imp)
	showID, _ := seedSeasonOne(t, s, h, admin, catID, imp)
	writeEpisodes(t, filepath.Join(imp, "Kusuriya no Hitorigoto 2nd Season"), "Kusuriya no Hitorigoto 2nd Season - NN.mkv", 1, 2)
	items := scanSeasons(t, h, admin)
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	if _, err := pool.ExecContext(ctx, `DELETE FROM media WHERE id = ?`, showID); err != nil {
		t.Fatal(err)
	}
	if rr := startSeasonImport(t, h, admin, catID, items[0], showID, 2, false); rr.Code != 200 {
		t.Fatalf("start: %d %s", rr.Code, rr.Body.String())
	}
	rows, _ := db.ListImports(ctx, pool, db.StatusImport)
	if len(rows) != 2 || rows[0].AddToMediaID != "" || rows[0].Season != 1 || rows[0].Episode != 1 {
		t.Fatalf("staged = %+v, want a new show from season 1", rows)
	}
}

// The upload / preCheck flow places a staged show through its own endpoint: the plan answers
// the match and suggestion for the staged rows, and applying it rewrites them.
func TestApplySeasonToStagedRows(t *testing.T) {
	imp := t.TempDir()
	s, h, admin, catID := importServer(t, imp)
	showID, showDir := seedSeasonOne(t, s, h, admin, catID, imp)
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	src := t.TempDir()
	writeEpisodes(t, src, "[SubsPlease] Kusuriya no Hitorigoto - NN (1080p) [CCCCCCCC].mkv", 4, 6)
	var ids []int64
	for e := 4; e <= 6; e++ {
		name := "[SubsPlease] Kusuriya no Hitorigoto - 0" + string(rune('0'+e)) + " (1080p) [CCCCCCCC].mkv"
		id, err := db.InsertImport(ctx, pool, db.Import{CategoryID: catID, SourcePath: filepath.Join(src, name),
			Filename: name, Title: "Kusuriya no Hitorigoto", Season: 1, Episode: e, Status: db.StatusPreCheck})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	b, _ := json.Marshal(map[string]any{"ids": ids})
	rr := do(t, h, "POST", "/api/admin/import/season/plan", string(b), admin)
	var plan seasonPlan
	_ = json.Unmarshal(rr.Body.Bytes(), &plan)
	if rr.Code != 200 || plan.MediaID != showID || !plan.Add || plan.Start != 2 || !plan.Renumber {
		t.Fatalf("plan = %d %s", rr.Code, rr.Body.String())
	}

	// Season 1 already holds episodes 1-3, so placing these there renumbered is refused.
	b, _ = json.Marshal(map[string]any{"ids": ids, "mediaId": showID, "start": 1, "renumber": true})
	if rr := do(t, h, "POST", "/api/admin/imports/season", string(b), admin); rr.Code != 409 ||
		!strings.Contains(rr.Body.String(), "season 1 already holds 3 of these episodes") {
		t.Fatalf("clashing apply = %d %s, want 409", rr.Code, rr.Body.String())
	}

	b, _ = json.Marshal(map[string]any{"ids": ids, "mediaId": showID, "start": 2, "renumber": true})
	rr = do(t, h, "POST", "/api/admin/imports/season", string(b), admin)
	var rows []db.Import
	_ = json.Unmarshal(rr.Body.Bytes(), &rows)
	if rr.Code != 200 || len(rows) != 3 || rows[0].AddToMediaID != showID || rows[0].Season != 2 || rows[0].Episode != 1 {
		t.Fatalf("apply = %d %s", rr.Code, rr.Body.String())
	}
	if rr := do(t, h, "POST", "/api/admin/import/start", `{}`, admin); rr.Code != 200 {
		t.Fatalf("start: %d %s", rr.Code, rr.Body.String())
	}
	drainImports(t, s)
	if _, err := os.Stat(filepath.Join(showDir, "(2023) Kusuriya no Hitorigoto - 2x3.mkv")); err != nil {
		t.Fatalf("staged season did not land in the show folder: %v", err)
	}
}
