package readings

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/misc"
)

const (
	// cacheFormat 2 holds /api/v3 assets. A file of another format is refused and replaced at the next refresh.
	cacheFormat             = 2
	maxCacheBytes           = 64 << 20
	maxSerializedCacheBytes = 160 << 20
)

var errOversized = errors.New("response exceeds size limit")

type asset struct {
	ETag *string         `json:"etag"`
	Body json.RawMessage `json:"body"`
	Raw  []byte          `json:"raw,omitempty"`
}

// cacheFile keeps each asset's exact bytes: Raw holds them where Body does not round-trip byte for byte.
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
	data, err := readBounded(f, maxSerializedCacheBytes)
	if err != nil {
		return path, cacheFile{}, err
	}
	var file cacheFile
	if err := json.Unmarshal(data, &file); err != nil {
		return path, cacheFile{}, err
	}
	if file.Format != cacheFormat {
		return path, cacheFile{}, fmt.Errorf("readings cache of format %d, not %d: the next refresh replaces it", file.Format, cacheFormat)
	}
	if _, ok := file.CheckedAt.calendar(); !ok || file.Providers == nil {
		return path, cacheFile{}, fmt.Errorf("invalid readings cache header")
	}
	if file.Meta, err = restoreAssetFromDisk(file.Meta); err != nil {
		return path, cacheFile{}, err
	}
	for id, a := range file.Providers {
		if a, err = restoreAssetFromDisk(a); err != nil {
			return path, cacheFile{}, err
		}
		file.Providers[id] = a
	}
	if file.logicalBytes() > maxCacheBytes {
		return path, cacheFile{}, fmt.Errorf("readings cache exceeds %d bytes", maxCacheBytes)
	}
	return path, file, nil
}

func (f cacheFile) logicalBytes() int64 {
	total := int64(len(f.Meta.Body))
	for _, a := range f.Providers {
		total += int64(len(a.Body))
	}
	return total
}

func restoreAssetFromDisk(a asset) (asset, error) {
	if len(a.Raw) > maxAssetBytes {
		return asset{}, fmt.Errorf("%w (%d bytes)", errOversized, maxAssetBytes)
	}
	if len(a.Raw) > 0 {
		a.Body = a.Raw
		a.Raw = nil
	}
	return a, nil
}

func prepareAssetForDisk(a asset) asset {
	a.Raw = nil
	data, err := json.Marshal(a.Body)
	var roundTripped json.RawMessage
	if err != nil || json.Unmarshal(data, &roundTripped) != nil || !bytes.Equal(roundTripped, a.Body) {
		a.Raw = a.Body
	}
	return a
}

func (f cacheFile) write(path string) error {
	if f.logicalBytes() > maxCacheBytes {
		return fmt.Errorf("readings cache exceeds %d bytes", maxCacheBytes)
	}
	out := f
	out.Meta = prepareAssetForDisk(f.Meta)
	out.Providers = make(map[string]asset, len(f.Providers))
	for id, a := range f.Providers {
		out.Providers[id] = prepareAssetForDisk(a)
	}
	data, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if len(data) > maxSerializedCacheBytes {
		return fmt.Errorf("readings cache exceeds %d bytes", maxSerializedCacheBytes)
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
