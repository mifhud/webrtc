package admin

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
)

// WebFS serves static web files.
// For single-binary distribution, embed the web/ directory into the build.
// For development, we use os.DirFS relative to the executable or working directory.
func WebFS() http.FileSystem {
	// Try relative to the executable
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Join(filepath.Dir(exe), "web")
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return http.Dir(dir)
		}
	}
	// Fallback: relative to working directory (dev mode)
	if fi, err := os.Stat("web"); err == nil && fi.IsDir() {
		return http.Dir("web")
	}
	// Return empty FS as last resort
	return http.FS(emptyFS{})
}

// emptyFS returns an empty directory listing.
type emptyFS struct{}

func (emptyFS) Open(name string) (fs.File, error) { return nil, fs.ErrNotExist }
