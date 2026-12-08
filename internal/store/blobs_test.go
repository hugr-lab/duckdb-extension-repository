package store_test

import (
	"bytes"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

func blobRec(body, stream string, streamLen int64) store.Blob {
	return store.Blob{Domain: "default", BodyHash: strings.Repeat(body, 64), StreamHash: strings.Repeat(stream, 64),
		BodyLen: 3 << 20, BodyCRC32: 0xfedcba98, StreamLen: streamLen,
		StreamChunks: bytes.Repeat([]byte{0xab}, int((streamLen+(1<<20)-1)>>20)*32)}
}

func putBlob(t *testing.T, s *store.Store, b *store.Blob) error {
	t.Helper()
	return s.InTx(ctx, "", func(tx *store.Tx) error { return tx.PutBlob(ctx, b) })
}

func TestBlobs(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		b := blobRec("a", "1", 2<<20+5)
		if err := putBlob(t, s, &b); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetBlob(ctx, "default", b.BodyHash)
		if err != nil {
			t.Fatal(err)
		}
		if got.StreamHash != b.StreamHash || got.BodyCRC32 != 0xfedcba98 || got.StreamLen != b.StreamLen ||
			got.BodyLen != b.BodyLen || !bytes.Equal(got.StreamChunks, b.StreamChunks) || !got.CorruptAt.IsZero() ||
			!got.CreatedAt.Equal(b.CreatedAt) {
			t.Fatalf("round trip: %+v", got)
		}
		if _, err := s.GetBlob(ctx, "other", b.BodyHash); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("another domain: %v", err)
		}

		// corrupt (once), unmarked from a full read (spec 0018), marked again; then a commit of the same
		// stream clears it and keeps the record
		if marked, err := s.MarkBlobCorrupt(ctx, b); err != nil || !marked {
			t.Fatalf("mark: %v %v", marked, err)
		}
		if marked, err := s.MarkBlobCorrupt(ctx, b); err != nil || marked {
			t.Fatalf("a second mark: %v %v", marked, err)
		}
		if unmarked, err := s.UnmarkBlob(ctx, b); err != nil || !unmarked {
			t.Fatalf("unmark: %v %v", unmarked, err)
		}
		if unmarked, err := s.UnmarkBlob(ctx, b); err != nil || unmarked {
			t.Fatalf("a second unmark: %v %v", unmarked, err)
		}
		if marked, err := s.MarkBlobCorrupt(ctx, b); err != nil || !marked {
			t.Fatalf("mark again: %v %v", marked, err)
		}
		if got, _ := s.GetBlob(ctx, "default", b.BodyHash); got.CorruptAt.IsZero() {
			t.Fatal("corrupt_at not set")
		}
		time.Sleep(time.Millisecond) // distinct committed_at
		again := blobRec("a", "1", 2<<20+5)
		if err := putBlob(t, s, &again); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.GetBlob(ctx, "default", b.BodyHash); !got.CorruptAt.IsZero() || !got.CreatedAt.Equal(b.CreatedAt) ||
			!got.CommittedAt.Equal(again.CommittedAt) || got.CommittedAt.Before(b.CommittedAt) {
			t.Fatalf("after recommit: %+v", got)
		}
		// a reader that saw the earlier commit cannot mark the repaired record, nor unmark it
		if marked, err := s.MarkBlobCorrupt(ctx, b); err != nil || marked {
			t.Fatalf("a stale mark: %v %v", marked, err)
		}
		if again.CommittedAt.Equal(b.CommittedAt) {
			t.Fatal("two commits share committed_at; the generation check proves nothing")
		}
		if got, _ := s.GetBlob(ctx, "default", b.BodyHash); !got.CorruptAt.IsZero() {
			t.Fatal("a stale mark landed on a newer commit")
		}

		// a new stream for the same body replaces the record; marking the old stream changes nothing
		other := blobRec("a", "2", 100)
		if err := putBlob(t, s, &other); err != nil {
			t.Fatal(err)
		}
		if marked, err := s.MarkBlobCorrupt(ctx, b); err != nil || marked {
			t.Fatalf("a mark of the old stream: %v %v", marked, err)
		}
		if marked, err := s.MarkBlobCorrupt(ctx, other); err != nil || !marked {
			t.Fatal(err)
		}
		if unmarked, err := s.UnmarkBlob(ctx, b); err != nil || unmarked {
			t.Fatalf("an unmark from the old stream: %v %v", unmarked, err)
		}
		if unmarked, err := s.UnmarkBlob(ctx, other); err != nil || !unmarked {
			t.Fatal(err)
		}
		got, _ = s.GetBlob(ctx, "default", b.BodyHash)
		if got.StreamHash != other.StreamHash || got.StreamLen != 100 || len(got.StreamChunks) != 32 || !got.CorruptAt.IsZero() {
			t.Fatalf("after a new stream: %+v", got)
		}

		for name, bad := range map[string]func(*store.Blob){
			"upper hash":   func(b *store.Blob) { b.BodyHash = strings.Repeat("A", 64) },
			"short chunks": func(b *store.Blob) { b.StreamChunks = b.StreamChunks[1:] },
			"domain":       func(b *store.Blob) { b.Domain = "Default" },
			"empty stream": func(b *store.Blob) { b.StreamLen = 0; b.StreamChunks = nil },
		} {
			r := blobRec("c", "3", 10)
			bad(&r)
			if err := putBlob(t, s, &r); !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}

		// racing commits of one body both succeed
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := blobRec("d", "4", 10)
				errs[i] = putBlob(t, s, &r)
			}()
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil && !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrExists) {
				t.Fatal(err)
			}
		}
	})
}

// The deployment's id, made once, and its blob pin (spec 0053 phase 5a-2: the one domain's store,
// kept with the deployment): read back, pinned once.
func TestDeploymentAndBlobPin(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		var id1, id2 string
		err := s.InTx(ctx, "", func(tx *store.Tx) error {
			var err error
			if id1, err = tx.DeploymentID(ctx); err != nil {
				return err
			}
			id2, err = tx.DeploymentID(ctx)
			return err
		})
		if err != nil || id1 == "" || id1 != id2 {
			t.Fatalf("deployment id: %q %q %v", id1, id2, err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			_, err := tx.GetBlobPin(ctx)
			return err
		}); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("no pin yet: %v", err)
		}
		pin := store.BlobPin{Kind: "s3", StoreID: strings.Repeat("f", 64)}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error { return tx.PinBlob(ctx, pin) }); err != nil {
			t.Fatal(err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			got, err := tx.GetBlobPin(ctx)
			if err == nil && got != pin {
				t.Errorf("pin: %+v", got)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.InTx(ctx, "", func(tx *store.Tx) error {
			return tx.PinBlob(ctx, store.BlobPin{Kind: "fs", StoreID: strings.Repeat("e", 64)})
		}); !errors.Is(err, store.ErrExists) {
			t.Fatalf("pinning twice: %v", err)
		}
	})
}

// A domain's records by body hash, page by page; a damaged record is listed with its error
// (spec 0018).
func TestListBlobs(t *testing.T) {
	each(t, func(t *testing.T, e storetest.Engine) {
		s := e.Open(t)
		for _, c := range []string{"a", "b", "c", "d"} {
			b := blobRec(c, c, 1<<20+1)
			if err := putBlob(t, s, &b); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.ExecRaw(ctx, s, "UPDATE blobs SET stream_chunks = ? WHERE body_hash = ?", []byte{1}, strings.Repeat("c", 64)); err != nil {
			t.Fatal(err)
		}
		var seen []string
		after := ""
		for {
			rows, err := s.ListBlobs(ctx, "default", after, 3)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) == 0 {
				break
			}
			for _, r := range rows {
				seen = append(seen, r.BodyHash[:1])
				if (r.BodyHash[0] == 'c') != (r.Err != nil) {
					t.Errorf("%s: err %v", r.BodyHash[:1], r.Err)
				}
			}
			after = rows[len(rows)-1].BodyHash
		}
		if strings.Join(seen, "") != "abcd" {
			t.Fatalf("listed %v", seen)
		}
		if rows, err := s.ListBlobs(ctx, "other", "", 10); err != nil || len(rows) != 0 {
			t.Fatalf("another domain: %v %v", rows, err)
		}
	})
}
