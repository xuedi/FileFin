package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"filefin/internal/db"
	"filefin/internal/importer"
	"filefin/internal/logging"
)

// Deleting a row of the import page from the import folder itself. The row is resolved by
// re-scanning, exactly as Import does, so the browser never names a path. A row that is the
// only media of its entry folder takes the whole folder; any other row takes only its own
// videos and the sidecars that belong to them, never a file another row would import.

// importRemoval is what deleting one import row takes away.
type importRemoval struct {
	entryDir string   // set when the whole entry folder goes
	files    []string // otherwise the single files, each inside the import folder
}

// handleDeleteImportSource removes one import row's sources from the import folder.
func (s *Server) handleDeleteImportSource(w http.ResponseWriter, r *http.Request) {
	folder := s.importFolder()
	if folder == "" {
		http.Error(w, "no import folder configured", http.StatusBadRequest)
		return
	}
	root := filepath.Clean(folder)
	dataDir := s.dataDir()
	if dataDir != "" && (root == filepath.Clean(dataDir) || within(root, dataDir)) {
		http.Error(w, "the import folder holds the library, so nothing is deleted from it", http.StatusConflict)
		return
	}
	pool, err := s.ensureDB(r.Context())
	if err != nil {
		http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
		return
	}
	items, err := scanImportFolder(root)
	if err != nil {
		http.Error(w, "could not read the import folder", http.StatusInternalServerError)
		return
	}
	it, ok := itemsByID(items)[r.PathValue("id")]
	if !ok {
		http.Error(w, "this media is no longer in the import folder", http.StatusNotFound)
		return
	}
	rm, reason := planImportRemoval(root, dataDir, it, items)
	if reason != "" {
		http.Error(w, reason, http.StatusConflict)
		return
	}
	// whole is what the page promised the admin; when the folder has changed since, the delete
	// would take more (or less) than the confirmation said.
	if q := r.URL.Query().Get("whole"); q != "" && (q == "1") != (rm.entryDir != "") {
		http.Error(w, "the import folder changed since the page was drawn; reload it and try again", http.StatusConflict)
		return
	}
	if busy := importRowsReading(r.Context(), pool, rm); busy > 0 {
		http.Error(w, plural(busy, "staged import")+" still reads these files; clear or finish it first", http.StatusConflict)
		return
	}

	files, bytes := rm.usage()
	if err := s.applyImportRemoval(rm); err != nil {
		s.logger().For(logging.Import).Error("could not delete "+it.Entry+" from the import folder",
			logging.Fields{"entry": it.Entry, "error": err.Error()})
		http.Error(w, removeErrText(err, root, "the import folder entry "+it.Entry), http.StatusInternalServerError)
		return
	}
	what := it.Title
	if rm.entryDir != "" {
		what = "the folder " + it.Entry
	}
	s.logger().For(logging.Import).Info("deleted "+what+" from the import folder",
		logging.Fields{"entry": it.Entry, "files": files, "bytes": bytes, "folder": rm.entryDir != ""})
	writeJSON(w, struct {
		Files  int   `json:"files"`
		Bytes  int64 `json:"bytes"`
		Folder bool  `json:"folder"`
	}{files, bytes, rm.entryDir != ""})
}

// planImportRemoval decides what deleting it takes, re-deriving whether the row is its
// entry's only media rather than trusting the page. Every path is checked to lie inside the
// import folder; the answer is why not, or "".
func planImportRemoval(root, dataDir string, it importItem, items []importItem) (importRemoval, string) {
	if it.WholeEntry {
		dir := filepath.Join(root, it.Entry)
		if filepath.Dir(dir) != root || it.Entry == "." || it.Entry == ".." {
			return importRemoval{}, "this entry is not inside the import folder"
		}
		if dataDir != "" && (dir == filepath.Clean(dataDir) || within(dir, dataDir)) {
			return importRemoval{}, "this entry holds the library, so it was not deleted"
		}
		return importRemoval{entryDir: dir}, ""
	}
	others := map[string]bool{}
	for _, o := range items {
		if o.ID == it.ID {
			continue
		}
		for _, p := range o.paths {
			others[p] = true
			for _, r := range scanResidue(p) {
				others[r] = true
			}
		}
	}
	seen := map[string]bool{}
	var files []string
	for _, p := range it.paths {
		for _, f := range append([]string{p}, scanResidue(p)...) {
			if seen[f] || others[f] {
				continue
			}
			seen[f] = true
			if !within(root, f) {
				return importRemoval{}, "a file of this media is not inside the import folder"
			}
			files = append(files, f)
		}
	}
	return importRemoval{files: files}, ""
}

// scanResidue lists the sidecars that would ride along with a scanned video, by the same rule
// the vacuum applies after an import: its subtitles and its poster, in its own directory.
func scanResidue(videoPath string) []string {
	row := db.Import{SourcePath: videoPath, Poster: importer.FindSidecarPoster(videoPath)}
	if subs := importer.FindSidecarSubtitles(videoPath); len(subs) > 0 {
		if b, err := json.Marshal(subs); err == nil {
			row.Subtitles = string(b)
		}
	}
	var out []string
	for _, p := range sourceResidue(row) {
		if _, err := os.Lstat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// importRowsReading counts the staged or copying import rows that still read a file the
// removal would take.
func importRowsReading(ctx context.Context, pool *sql.DB, rm importRemoval) int {
	rows, err := db.ListImports(ctx, pool, "")
	if err != nil {
		return 1
	}
	taking := map[string]bool{}
	for _, f := range rm.files {
		taking[f] = true
	}
	n := 0
	for _, row := range rows {
		if row.Status != db.StatusPreCheck && row.Status != db.StatusImport && row.Status != db.StatusImporting {
			continue
		}
		for _, p := range append([]string{row.SourcePath}, sourceResidue(row)...) {
			if taking[p] || (rm.entryDir != "" && within(rm.entryDir, p)) {
				n++
				break
			}
		}
	}
	return n
}

// usage counts the files and bytes a removal takes, for the log line and the answer.
func (rm importRemoval) usage() (int, int64) {
	if rm.entryDir != "" {
		return folderUsage(rm.entryDir)
	}
	var bytes int64
	for _, f := range rm.files {
		if info, err := os.Lstat(f); err == nil {
			bytes += info.Size()
		}
	}
	return len(rm.files), bytes
}

// applyImportRemoval deletes the entry folder, or the single files and then the folders that
// emptied. The first failure is returned; files that could go are gone.
func (s *Server) applyImportRemoval(rm importRemoval) error {
	if rm.entryDir != "" {
		return os.RemoveAll(rm.entryDir)
	}
	var first error
	dirs := map[string]bool{}
	for _, f := range rm.files {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) && first == nil {
			first = err
		}
		dirs[filepath.Dir(f)] = true
	}
	for d := range dirs {
		s.pruneEmptyDirs(d)
	}
	return first
}

// within reports whether p lies strictly inside dir.
func within(dir, p string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(p))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
