package r2

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type disconnectReader struct{ cancel context.CancelFunc }

func (d disconnectReader) Read(_ []byte) (int, error) { d.cancel(); return 0, context.Canceled }
func TestReviewDisconnect(t *testing.T) {
	s, _, _ := newChunkedTestService(t, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := s.Put(ctx, PutRequest{Key: "save", Size: 12, Body: disconnectReader{cancel}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	ctx = context.Background()
	pending, err := s.Index.ListWriteIntents(ctx, 100)
	if err != nil || len(pending) != 0 {
		t.Fatal("aborted upload left an active intent", pending, err)
	}
	if _, err = s.Put(ctx, PutRequest{Key: "save", Size: 1, Body: strings.NewReader("a")}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestReviewQuotaDelete(t *testing.T) {
	s, _, _ := newChunkedTestService(t, 4)
	ctx := context.Background()
	s.Index.limits.ClassA = 1
	_, err := s.Put(ctx, PutRequest{Key: "file", Size: 1, Body: strings.NewReader("x")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "file"); err != nil {
		t.Errorf("DELETE after Class A limit: %v", err)
	}
}

func TestReviewMultipartSize(t *testing.T) {
	s, _, _ := newChunkedTestService(t, 4)
	ctx := context.Background()
	u, err := s.CreateMultipart(ctx, CreateMultipartInput{Key: "file"})
	if err != nil {
		t.Fatal(err)
	}
	s.MaxPartBytes = 40
	_, err = s.UploadPart(ctx, UploadPartRequest{Key: "file", UploadID: u.ID, PartNumber: 1, Size: 80, Body: strings.NewReader(strings.Repeat("x", 80))})
	if !errors.Is(err, ErrStagingLimit) {
		t.Fatalf("oversized part: %v", err)
	}
	s.StagingBytes = 8
	first, _, _, err := s.spool(strings.NewReader("abcde"), 5, 40)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, e := s.spool(strings.NewReader("abcd"), -1, 40); !errors.Is(e, ErrStagingLimit) {
		t.Fatalf("concurrent budget %v", e)
	}
	removeStagedFile(first)
	if s.Index.stagedBytes != 0 || s.Index.stagedPending != 0 {
		t.Fatal("staging bytes leaked")
	}
}

func TestPartQuotaRejectionDoesNotReserveSpace(t *testing.T) {
	s, _, _ := newChunkedTestService(t, 4)
	ctx := context.Background()
	s.Index.limits.ClassA = 1
	upload, err := s.CreateMultipart(ctx, CreateMultipartInput{Key: "save"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.UploadPart(ctx, UploadPartRequest{Key: upload.Key, UploadID: upload.ID, PartNumber: 1, Size: 4, Body: strings.NewReader("data")})
	if !errors.Is(err, ErrQuotaExceeded) {
		t.Fatal(err)
	}
	intent, err := s.Index.GetWriteIntent(ctx, upload.WriteIntentID)
	if err != nil || intent.ReservedBytes != 0 {
		t.Fatal(intent, err)
	}
	if err := s.AbortMultipart(ctx, upload.Key, upload.ID); err != nil {
		t.Fatal(err)
	}
}

func TestMultipartExactPrefixes(t *testing.T) {
	s, _, _ := newChunkedTestService(t, 4)
	ctx := context.Background()
	for _, name := range []string{"A%_/1", "A%_/2", "a%_/1", "AXY/1"} {
		if _, err := s.CreateMultipart(ctx, CreateMultipartInput{Key: name}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.Index.ListMultipart(ctx, ListMultipartOptions{Prefix: "A%_/", Limit: 1})
	if err != nil || len(first.Uploads) != 1 || first.NextMarker != "A%_/1" {
		t.Fatal(first, err)
	}
	last, err := s.Index.ListMultipart(ctx, ListMultipartOptions{Prefix: "A%_/", After: first.NextMarker})
	if err != nil || len(last.Uploads) != 1 || last.Uploads[0].Key != "A%_/2" || last.NextMarker != "" {
		t.Fatal(last, err)
	}
	all, err := s.Index.ListMultipart(ctx, ListMultipartOptions{})
	if err != nil || len(all.Uploads) != 4 {
		t.Fatal(all, err)
	}
}
