package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filefin/internal/db"
)

// writeTree creates each file (with parents) under root.
func writeTree(t *testing.T, root string, files ...string) {
	t.Helper()
	for _, f := range files {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func itemByTitle(t *testing.T, items []scanItem, title string) scanItem {
	t.Helper()
	for _, it := range items {
		if it.Title == title {
			return it
		}
	}
	t.Fatalf("no row titled %q in %+v", title, items)
	return scanItem{}
}

func TestDeleteImportSoleRowTakesEntryFolder(t *testing.T) {
	imp := t.TempDir()
	writeTree(t, imp, "Firefly/Season 01/01.mkv", "Firefly/Season 01/02.mkv", "Firefly/release.nfo",
		"Firefly/Sample/sample.mkv", "Keep.Me.2001.mkv")
	_, h, admin, _ := importServer(t, imp)
	row := itemByTitle(t, scanImport(t, h, admin), "Firefly")
	if !row.WholeEntry {
		t.Fatalf("Firefly is its entry's only media: %+v", row)
	}
	// A page that promised single files never takes the folder.
	if rr := do(t, h, "DELETE", "/api/admin/import/folder/"+row.ID+"?whole=0", "", admin); rr.Code != 409 {
		t.Fatalf("mismatched promise: %d %s, want 409", rr.Code, rr.Body.String())
	}
	rr := do(t, h, "DELETE", "/api/admin/import/folder/"+row.ID+"?whole=1", "", admin)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"folder":true`) {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body.String())
	}
	if exists(filepath.Join(imp, "Firefly")) {
		t.Fatal("the entry folder survived")
	}
	if !exists(filepath.Join(imp, "Keep.Me.2001.mkv")) {
		t.Fatal("a neighbour went too")
	}
	if rr := do(t, h, "DELETE", "/api/admin/import/folder/"+row.ID, "", admin); rr.Code != 404 {
		t.Fatalf("second delete: %d, want 404", rr.Code)
	}
}

func TestDeleteImportMultiRowEntryTakesOnlyItsFiles(t *testing.T) {
	imp := t.TempDir()
	writeTree(t, imp, "Pack/Films/Alien.1979.mkv", "Pack/Films/Alien.1979.srt",
		"Pack/Films/Blade.Runner.1982.mkv", "Pack/Films/poster.jpg")
	_, h, admin, _ := importServer(t, imp)
	items := scanImport(t, h, admin)
	alien := itemByTitle(t, items, "Alien")
	if alien.WholeEntry {
		t.Fatalf("Alien shares its entry: %+v", alien)
	}
	rr := do(t, h, "DELETE", "/api/admin/import/folder/"+alien.ID, "", admin)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"folder":false`) || !strings.Contains(rr.Body.String(), `"files":2`) {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body.String())
	}
	dir := filepath.Join(imp, "Pack", "Films")
	if exists(filepath.Join(dir, "Alien.1979.mkv")) || exists(filepath.Join(dir, "Alien.1979.srt")) {
		t.Fatal("Alien's files survived")
	}
	// The folder poster belongs to the film still waiting too.
	if !exists(filepath.Join(dir, "Blade.Runner.1982.mkv")) || !exists(filepath.Join(dir, "poster.jpg")) {
		t.Fatal("the sibling row lost files")
	}
	left := scanImport(t, h, admin)
	if len(left) != 1 || left[0].Title != "Blade Runner" || !left[0].HasPoster {
		t.Fatalf("after delete: %+v", left)
	}
	// Now the last row of the entry takes the whole folder.
	if !left[0].WholeEntry {
		t.Fatalf("the remaining row is the entry's only media now: %+v", left[0])
	}
}

func TestDeleteImportLooseFileAndSubtitle(t *testing.T) {
	imp := t.TempDir()
	writeTree(t, imp, "The.Matrix.1999.mkv", "The.Matrix.1999.en.srt", "Other.Film.2004.mkv", "Other.Film.2004.srt")
	_, h, admin, _ := importServer(t, imp)
	row := itemByTitle(t, scanImport(t, h, admin), "The Matrix")
	if row.WholeEntry {
		t.Fatal("a loose file is never a whole entry")
	}
	if rr := do(t, h, "DELETE", "/api/admin/import/folder/"+row.ID, "", admin); rr.Code != 200 {
		t.Fatalf("delete: %d %s", rr.Code, rr.Body.String())
	}
	if exists(filepath.Join(imp, "The.Matrix.1999.mkv")) || exists(filepath.Join(imp, "The.Matrix.1999.en.srt")) {
		t.Fatal("the film or its subtitle survived")
	}
	if !exists(imp) || !exists(filepath.Join(imp, "Other.Film.2004.srt")) {
		t.Fatal("the import folder or a neighbour went")
	}
}

func TestDeleteImportRefusedWhileStaged(t *testing.T) {
	imp := t.TempDir()
	writeTree(t, imp, "Firefly/01.mkv", "Firefly/02.mkv")
	s, h, admin, catID := importServer(t, imp)
	ctx := context.Background()
	pool, _ := s.ensureDB(ctx)
	row := itemByTitle(t, scanImport(t, h, admin), "Firefly")
	if _, err := db.InsertImport(ctx, pool, db.Import{CategoryID: catID, SourcePath: filepath.Join(imp, "Firefly", "02.mkv"),
		Filename: "02.mkv", Title: "Firefly", Status: db.StatusPreCheck}); err != nil {
		t.Fatal(err)
	}
	if rr := do(t, h, "DELETE", "/api/admin/import/folder/"+row.ID, "", admin); rr.Code != 409 {
		t.Fatalf("delete while staged: %d %s, want 409", rr.Code, rr.Body.String())
	}
	if !exists(filepath.Join(imp, "Firefly", "02.mkv")) {
		t.Fatal("a staged source was removed")
	}
}

func TestDeleteImportReportsPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	imp := t.TempDir()
	writeTree(t, imp, "Kusuriya no Hitorigoto/01.mkv", "Kusuriya no Hitorigoto/02.mkv")
	locked := filepath.Join(imp, "Kusuriya no Hitorigoto")
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	_, h, admin, _ := importServer(t, imp)
	row := itemByTitle(t, scanImport(t, h, admin), "Kusuriya no Hitorigoto")
	rr := do(t, h, "DELETE", "/api/admin/import/folder/"+row.ID, "", admin)
	if rr.Code != 500 || !strings.Contains(rr.Body.String(), "belongs to another user") ||
		!strings.Contains(rr.Body.String(), "Kusuriya no Hitorigoto") {
		t.Fatalf("delete locked: %d %s", rr.Code, rr.Body.String())
	}
}
