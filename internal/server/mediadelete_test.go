package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filefin/internal/db"
	"filefin/internal/importer"
)

func TestDeleteMediaRemovesFolderAndCache(t *testing.T) {
	s, h, admin, catID := importServer(t, t.TempDir())
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	id, dir := seedMedia(t, s, s.dataDir(), "Movies", catID, "(0) Kusuriya no Hitorigoto", "a.mkv",
		importer.Meta{Title: "Kusuriya no Hitorigoto", Genres: []string{"Drama"}})
	keep, keepDir := seedMedia(t, s, s.dataDir(), "Movies", catID, "(2023) Kusuriya no Hitorigoto", "a.mkv",
		importer.Meta{Title: "Kusuriya no Hitorigoto", Year: 2023})
	if err := db.UpsertHealth(ctx, pool, id, "fp", true, "", 1); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertPendingTask(ctx, pool, id, 0, filepath.Join(dir, "a.mkv"), filepath.Join(dir, "a.optimized.mp4")); err != nil {
		t.Fatal(err)
	}

	rr := do(t, h, "DELETE", "/api/admin/media/"+id, "", admin)
	if rr.Code != 200 {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body.String())
	}
	var got struct {
		Files      int   `json:"files"`
		Bytes      int64 `json:"bytes"`
		CategoryID int64 `json:"categoryId"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Files != 3 || got.Bytes == 0 || got.CategoryID != catID { // video, poster, meta.json
		t.Fatalf("answer = %+v", got)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("folder still there: %v", err)
	}
	if _, err := db.GetMedia(ctx, pool, id); err == nil {
		t.Fatal("media row survived")
	}
	if files, _ := db.MediaFiles(ctx, pool, id); len(files) != 0 {
		t.Fatalf("file rows survived: %d", len(files))
	}
	if fp, _ := db.HealthFingerprint(ctx, pool, id); fp != "" {
		t.Fatal("health row survived")
	}
	if n, _ := db.CountPending(ctx, pool); n != 0 {
		t.Fatalf("optimize task survived: %d", n)
	}
	// The neighbour is untouched.
	if _, err := db.GetMedia(ctx, pool, keep); err != nil {
		t.Fatal("the other item went too")
	}
	if _, err := os.Stat(keepDir); err != nil {
		t.Fatal(err)
	}

	if rr := do(t, h, "DELETE", "/api/admin/media/"+id, "", admin); rr.Code != 404 {
		t.Fatalf("second delete: %d, want 404", rr.Code)
	}
}

func TestDeleteMediaRefusesPathOutsideDataDir(t *testing.T) {
	s, h, admin, catID := importServer(t, t.TempDir())
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	outside := filepath.Join(t.TempDir(), "(2001) Elsewhere")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	id := mediaID("Movies", "(2001) Elsewhere")
	if err := db.InsertMedia(ctx, pool, db.Media{ID: id, CategoryID: catID, Path: outside, Title: "Elsewhere"}); err != nil {
		t.Fatal(err)
	}
	if rr := do(t, h, "DELETE", "/api/admin/media/"+id, "", admin); rr.Code != 409 {
		t.Fatalf("delete outside: %d %s, want 409", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("a folder outside the data dir was removed")
	}

	// The category folder itself is never a media folder, even when a row claims it.
	catDir := filepath.Join(s.dataDir(), "Movies")
	if err := db.InsertMedia(ctx, pool, db.Media{ID: mediaID("", "Movies"), CategoryID: catID, Path: catDir, Title: "Movies"}); err != nil {
		t.Fatal(err)
	}
	if rr := do(t, h, "DELETE", "/api/admin/media/"+mediaID("", "Movies"), "", admin); rr.Code != 409 {
		t.Fatalf("delete category: %d, want 409", rr.Code)
	}
	if _, err := os.Stat(filepath.Join(catDir, "config.json")); err != nil {
		t.Fatal("the category was removed")
	}
}

func TestDeleteMediaRefusedWhileImporting(t *testing.T) {
	s, h, admin, catID := importServer(t, t.TempDir())
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	id, dir := seedMedia(t, s, s.dataDir(), "Movies", catID, "(2023) Kusuriya no Hitorigoto", "a.mkv",
		importer.Meta{Title: "Kusuriya no Hitorigoto", Year: 2023})

	cases := []db.Import{
		{AddToMediaID: id, Title: "Other", Year: 1999},
		{ReplaceMediaID: id, Title: "Other", Year: 1999},
		{Title: "Kusuriya no Hitorigoto", Year: 2023}, // lands in the same folder by name
	}
	for i, c := range cases {
		c.CategoryID, c.SourcePath, c.Filename, c.Status = catID, "/import/x.mkv", "x.mkv", db.StatusImporting
		rowID, err := db.InsertImport(ctx, pool, c)
		if err != nil {
			t.Fatal(err)
		}
		rr := do(t, h, "DELETE", "/api/admin/media/"+id, "", admin)
		if rr.Code != 409 || !strings.Contains(rr.Body.String(), "imported") {
			t.Fatalf("case %d: %d %s, want 409 naming the import", i, rr.Code, rr.Body.String())
		}
		if err := db.DeleteImport(ctx, pool, rowID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("the folder went while an import targeted it")
	}
	// A finished row is no reason to wait.
	if _, err := db.InsertImport(ctx, pool, db.Import{CategoryID: catID, SourcePath: "/import/x.mkv", Filename: "x.mkv",
		ReplaceMediaID: id, Status: db.StatusDone}); err != nil {
		t.Fatal(err)
	}
	if rr := do(t, h, "DELETE", "/api/admin/media/"+id, "", admin); rr.Code != 200 {
		t.Fatalf("delete after import: %d %s", rr.Code, rr.Body.String())
	}
}

func TestDeleteMediaNeedsAdmin(t *testing.T) {
	dataDir := t.TempDir()
	_, h, _, bob := installedServer(t, dataDir)
	if rr := do(t, h, "DELETE", "/api/admin/media/abc", "", bob); rr.Code != 403 {
		t.Fatalf("non-admin: %d, want 403", rr.Code)
	}
}
