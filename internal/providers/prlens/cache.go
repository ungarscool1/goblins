package prlens

import (
	"cmp"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	maxCached = 200
	cacheExt  = ".json"
)

// cache keeps the last reports in files named after what they are about. Losing one only costs
// another run, so nothing here fails a review.
type cache struct{ dir string }

// cacheDir is where reports go in the installation's data directory, if it has one.
func cacheDir(data string) string {
	if data == "" {
		return ""
	}
	return filepath.Join(data, "cache", typeName)
}

func (c cache) get(key string) (string, bool) {
	if c.dir == "" {
		return "", false
	}
	f, err := os.Open(filepath.Join(c.dir, key+cacheExt))
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxReport+1))
	if err != nil || len(data) > maxReport {
		return "", false
	}
	return string(data), true
}

func (c cache) put(key, line string) {
	if c.dir == "" || os.MkdirAll(c.dir, 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(c.dir, "tmp-*")
	if err != nil {
		return
	}
	_, err = tmp.WriteString(line)
	if cerr := tmp.Close(); err != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return
	}
	if os.Rename(tmp.Name(), filepath.Join(c.dir, key+cacheExt)) != nil {
		_ = os.Remove(tmp.Name())
	}
	c.prune()
}

// prune removes the oldest reports beyond the limit, and nothing it did not write.
func (c cache) prune() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type file struct {
		path string
		at   time.Time
	}
	var files []file
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || !strings.HasSuffix(e.Name(), cacheExt) {
			continue
		}
		files = append(files, file{filepath.Join(c.dir, e.Name()), info.ModTime()})
	}
	slices.SortFunc(files, func(a, b file) int {
		return cmp.Or(b.at.Compare(a.at), strings.Compare(a.path, b.path))
	})
	for i := maxCached; i < len(files); i++ {
		_ = os.Remove(files[i].path)
	}
}
