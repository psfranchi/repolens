package store

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// Content snapshots are stored once per distinct content: a blob's hash is
// the sha256 of its raw bytes; data is deflate-compressed unless that does
// not make it smaller. meta.blob_bytes tracks the stored bytes of all blobs
// and changes in the same transaction as the blob rows.

const blobBytesKey = "blob_bytes"

// ErrNoBlob is returned for an unknown hash.
var ErrNoBlob = errors.New("store: no such blob")

// HashBytes is the blob hash of data.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PutBlob stores data and returns its hash.
func (s *Store) PutBlob(ctx context.Context, data []byte) (string, error) {
	var hash string
	err := s.do(ctx, func(tx *sql.Tx) error {
		var err error
		hash, err = s.putBlob(ctx, tx, data)
		return err
	})
	return hash, err
}

// putBlob stores data inside tx unless a blob with its hash exists.
func (s *Store) putBlob(ctx context.Context, tx *sql.Tx, data []byte) (string, error) {
	hash := HashBytes(data)
	stored, codec, err := encode(data)
	if err != nil {
		return "", err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO blobs(hash, size, stored_size, codec, data, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		hash, len(data), len(stored), codec, stored, unixNano(s.clock()))
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return hash, err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO meta(k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v = v + excluded.v`,
		blobBytesKey, len(stored))
	return hash, err
}

// Blob returns the raw bytes stored under hash.
func (s *Store) Blob(ctx context.Context, hash string) ([]byte, error) {
	var codec string
	var data []byte
	err := s.r.QueryRowContext(ctx, `SELECT codec, data FROM blobs WHERE hash = ?`, hash).Scan(&codec, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoBlob
	}
	if err != nil {
		return nil, err
	}
	raw, err := decode(codec, data)
	if err != nil {
		return nil, err
	}
	if HashBytes(raw) != hash {
		return nil, fmt.Errorf("store: blob %s is corrupt", hash)
	}
	return raw, nil
}

// BlobBytes is the stored size of all blobs.
func (s *Store) BlobBytes(ctx context.Context) (int64, error) {
	var n sql.NullInt64
	err := s.r.QueryRowContext(ctx, `SELECT v FROM meta WHERE k = ?`, blobBytesKey).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n.Int64, err
}

func encode(data []byte) ([]byte, string, error) {
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		return nil, "", err
	}
	if _, err := w.Write(data); err != nil {
		return nil, "", err
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	if buf.Len() >= len(data) {
		return append([]byte{}, data...), "raw", nil // never nil: data is NOT NULL
	}
	return buf.Bytes(), "deflate", nil
}

func decode(codec string, data []byte) ([]byte, error) {
	switch codec {
	case "raw":
		return data, nil
	case "deflate":
		return io.ReadAll(flate.NewReader(bytes.NewReader(data)))
	}
	return nil, fmt.Errorf("store: unknown blob codec %q", codec)
}
