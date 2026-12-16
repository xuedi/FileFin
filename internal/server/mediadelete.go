package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"

	"filefin/internal/db"
	"filefin/internal/library"
	"filefin/internal/logging"
	"filefin/internal/mediafmt"
)

// Deleting a library item: the one writer that removes a media folder from the data dir.
// The folder is resolved from the cache by id and checked to be a plain media folder inside
// its category before anything is touched; the browser never names a path.

// handleDeleteMedia removes one media folder from disk and every cache row keyed on it.
func (s *Server) handleDeleteMedia(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	pool, err := s.ensureDB(ctx)
	if err != nil {
		http.Error(w, "cache unavailable", http.StatusServiceUnavailable)
		return
	}
	m, err := db.GetMedia(ctx, pool, r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	cats, err := library.List(s.dataDir())
	if err != nil {
		http.Error(w, "could not read categories", http.StatusInternalServerError)
		return
	}
	cat, ok := categoryByID(cats, m.CategoryID)
	if !ok {
		http.Error(w, "the item's category is gone", http.StatusConflict)
		return
	}
	if reason := deletableMediaFolder(s.dataDir(), cat, m); reason != "" {
		http.Error(w, reason, http.StatusConflict)
		return
	}
	if busy, reason := s.deleteBlocked(ctx, pool, m); busy {
		http.Error(w, reason, http.StatusConflict)
		return
	}

	files, bytes := folderUsage(m.Path)
	rel := relTo(s.dataDir(), m.Path)
	if err := s.metaMgr.RemoveAll(m.Path); err != nil {
		// Whatever did go is for discovery to notice; the cache keeps the item until then so
		// the admin still sees what is left and can try again.
		s.logger().For(logging.Backend).Error("could not delete "+m.Title+" from the library",
			logging.Fields{"path": rel, "error": err.Error()})
		http.Error(w, removeErrText(err, s.dataDir(), "the media folder "+rel), http.StatusInternalServerError)
		return
	}
	s.dropMediaFromCache(ctx, pool, m.ID, "deleted")
	s.logger().For(logging.Backend).Info("deleted "+m.Title+" from the library",
		logging.Fields{"mediaId": m.ID, "files": files, "bytes": bytes, "path": rel})

	writeJSON(w, struct {
		Files      int   `json:"files"`
		Bytes      int64 `json:"bytes"`
		CategoryID int64 `json:"categoryId"`
	}{files, bytes, m.CategoryID})
}

// deletableMediaFolder checks that the cached path is exactly the media folder its id names:
// a direct child of its category's folder, holding no category of its own. It answers why
// not, or "" when the folder may go.
func deletableMediaFolder(dataDir string, cat library.Category, m db.Media) string {
	if dataDir == "" {
		return "no data folder is configured"
	}
	root := filepath.Clean(dataDir)
	catDir := filepath.Join(root, cat.Name)
	folder := filepath.Clean(m.Path)
	base := filepath.Base(folder)
	if folder == root || folder == catDir || filepath.Dir(folder) != catDir ||
		base == "." || base == ".." || mediaID(cat.Name, base) != m.ID {
		return "the item's folder is not where its category says it is, so it was not deleted"
	}
	if _, err := os.Stat(filepath.Join(folder, "config.json")); err == nil {
		return "the item's folder is a category, so it was not deleted"
	}
	if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
		return "the item's folder is missing; the next discovery sweep removes it from the library"
	}
	return ""
}

// deleteBlocked reports whether work in flight still writes into the item's folder: an import
// copying a file there (new, replacing, or adding a season) or the optimizer encoding one of
// its files. A running HLS session is no reason to wait - ffmpeg keeps its open file and the
// session is reaped once idle.
func (s *Server) deleteBlocked(ctx context.Context, pool *sql.DB, m db.Media) (bool, string) {
	if active, err := db.HasActiveOptimize(ctx, pool, m.ID); err != nil || active {
		return true, "this item is being optimized right now; try again once it has finished"
	}
	rows, err := db.ListActiveImports(ctx, pool)
	if err != nil {
		return true, "could not check the import queue"
	}
	dataDir, format := s.dataDir(), s.mediaFormat()
	folder := filepath.Clean(m.Path)
	n := 0
	for _, row := range rows {
		target := filepath.Join(dataDir, row.Category, mediafmt.FolderName(format, row.Year, row.Title))
		if row.ReplaceMediaID == m.ID || row.AddToMediaID == m.ID || filepath.Clean(target) == folder {
			n++
		}
	}
	if n > 0 {
		verb := "is"
		if n > 1 {
			verb = "are"
		}
		return true, fmt.Sprintf("%s %s still being imported into this item; try again once the import has finished",
			plural(n, "file"), verb)
	}
	return false, ""
}

// folderUsage counts the regular files under dir and what they weigh, for the log line and
// the answer.
func folderUsage(dir string) (files int, bytes int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Mode().IsRegular() {
			files++
			bytes += info.Size()
		}
		return nil
	})
	return files, bytes
}

// removeErrText turns a failed removal into words. A permission error is the common one - the
// files belong to another user than the one the server runs as - and naming the path that
// refused tells the admin where to look.
func removeErrText(err error, root, what string) string {
	var pe *fs.PathError
	at := ""
	if errors.As(err, &pe) {
		at = relTo(root, pe.Path)
	}
	if errors.Is(err, fs.ErrPermission) {
		if at == "" {
			return what + " belongs to another user and cannot be deleted by the server"
		}
		return what + " belongs to another user and cannot be deleted by the server (refused at " + at + ")"
	}
	if at != "" {
		return "could not delete " + what + " (failed at " + at + ")"
	}
	return "could not delete " + what
}
