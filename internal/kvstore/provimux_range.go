package kvstore

import (
	"bytes"
	"context"
	"strings"
	"time"

	"go.etcd.io/bbolt"
)

// ProvimuxRange visits live values in the half-open suffix range [from, to)
// under prefix. An empty to means the end of the prefix. The callback must
// consume the value inside the transaction and return false to stop early.
func (s *BoltStore) ProvimuxRange(ctx context.Context, prefix, from, to string, visit func(string, []byte) bool) error {
	if err := checkContext(ctx); err != nil {
		return err
	}
	if s == nil || s.db == nil {
		return errStoreClosed
	}
	lower := []byte(prefix + from)
	return s.view(func(tx *bbolt.Tx, now time.Time) error {
		bucket := tx.Bucket(boltKVBucket)
		if bucket == nil {
			return nil
		}
		cursor := bucket.Cursor()
		for key, raw := cursor.Seek(lower); key != nil; key, raw = cursor.Next() {
			suffix, within := strings.CutPrefix(string(key), prefix)
			if !within || to != "" && bytes.Compare(key, []byte(prefix+to)) >= 0 {
				break
			}
			if err := checkContext(ctx); err != nil {
				return err
			}
			payload, _, expired, err := decodeEnvelope(raw, now.UnixNano())
			if err != nil {
				return err
			}
			if !expired && !visit(suffix, payload) {
				break
			}
		}
		return nil
	})
}
