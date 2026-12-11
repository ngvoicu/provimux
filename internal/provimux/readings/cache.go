package readings

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/misc"
)

const maxCacheBytes = 64 << 20

var errOversized = errors.New("response exceeds size limit")

type asset struct {
	ETag *string         `json:"etag"`
	Body json.RawMessage `json:"body"`
}

type cacheFile struct {
	Format    int              `json:"format"`
	CheckedAt Instant          `json:"checked_at"`
	Meta      asset            `json:"meta"`
	Providers map[string]asset `json:"providers"`
}

func openCache(root string) (string, cacheFile, error) {
	if root == "" {
		return "", cacheFile{}, nil
	}
	path := filepath.Join(root, "readings", "current.json")
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return path, cacheFile{}, nil
	}
	if err != nil {
		return path, cacheFile{}, err
	}
	defer f.Close()
	data, err := readBounded(f, maxCacheBytes)
	if err != nil {
		return path, cacheFile{}, err
	}
	var file cacheFile
	if err := json.Unmarshal(data, &file); err != nil {
		return path, cacheFile{}, err
	}
	if _, ok := file.CheckedAt.calendar(); file.Format != 1 || !ok || file.Providers == nil {
		return path, cacheFile{}, fmt.Errorf("invalid readings cache header")
	}
	return path, file, nil
}

func (f cacheFile) write(path string) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(data) > maxCacheBytes {
		return fmt.Errorf("readings cache exceeds %d bytes", maxCacheBytes)
	}
	return misc.WriteFileAtomic(path, data, 0600)
}

func (f cacheFile) catalog(wanted map[string]bool, clock time.Time) (*Catalog, error) {
	meta, err := decodeMeta(f.Meta.Body, clock)
	if err != nil {
		return nil, err
	}
	providers := selectProviders(meta.Directory, wanted)
	if len(f.Providers) != len(providers) {
		return nil, fmt.Errorf("incomplete readings cache")
	}
	candidate := newCatalog(meta.Snapshot)
	for _, id := range providers {
		body := f.Providers[id].Body
		if err := addAsset(candidate, id, body); err != nil {
			return nil, err
		}
	}
	candidate.keepRaw(f.Meta, f.Providers, providers)
	return candidate, nil
}

func readBounded(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = fmt.Errorf("%w (%d bytes)", errOversized, limit)
	}
	return data, err
}
