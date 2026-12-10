package store

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestBlobRoundTripAndDedupe(t *testing.T) {
	s := openTest(t)
	ctx := context.Background()
	text := []byte(strings.Repeat("package main\n", 200))
	random := []byte{0, 1, 2, 3, 255}
	var total int64
	for _, data := range [][]byte{text, random, {}} {
		h, err := s.PutBlob(ctx, data)
		if err != nil {
			t.Fatal(err)
		}
		if h != HashBytes(data) {
			t.Errorf("hash = %s, want sha256", h)
		}
		got, err := s.Blob(ctx, h)
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("Blob = %q, %v", got, err)
		}
		var stored int64
		s.r.QueryRow(`SELECT stored_size FROM blobs WHERE hash = ?`, h).Scan(&stored)
		total += stored
	}
	var codec string
	var stored int
	s.r.QueryRow(`SELECT codec, stored_size FROM blobs WHERE hash = ?`, HashBytes(text)).Scan(&codec, &stored)
	if codec != "deflate" || stored >= len(text) {
		t.Errorf("text blob codec %s, %d bytes; want deflate, < %d", codec, stored, len(text))
	}
	s.r.QueryRow(`SELECT codec FROM blobs WHERE hash = ?`, HashBytes(random)).Scan(&codec)
	if codec != "raw" {
		t.Errorf("incompressible blob codec = %s, want raw", codec)
	}
	if b, _ := s.BlobBytes(ctx); b != total {
		t.Errorf("blob_bytes = %d, want %d", b, total)
	}
	if _, err := s.PutBlob(ctx, text); err != nil {
		t.Fatal(err)
	}
	var n int
	s.r.QueryRow(`SELECT count(*) FROM blobs`).Scan(&n)
	if n != 3 {
		t.Errorf("blobs = %d after a duplicate put, want 3", n)
	}
	if b, _ := s.BlobBytes(ctx); b != total {
		t.Errorf("blob_bytes = %d after a duplicate put, want %d", b, total)
	}
	if _, err := s.Blob(ctx, "nope"); !errors.Is(err, ErrNoBlob) {
		t.Errorf("unknown blob err = %v", err)
	}
}
