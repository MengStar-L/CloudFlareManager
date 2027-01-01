package r2

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/accounts"
)

type reviewSizeOnlyBackend struct {
	*memoryBackend
	single    int64
	multipart bool
}

func (b *reviewSizeOnlyBackend) Get(context.Context, Target, string, GetOptions) (GetResult, error) {
	return GetResult{Body: io.NopCloser(strings.NewReader("")), Size: 6 << 30, ETag: "etag"}, nil
}

func (b *reviewSizeOnlyBackend) Put(_ context.Context, _ Target, _ string, _ io.Reader, size int64, _ string, _ map[string]string, _ PutOptions) (string, error) {
	b.single = size
	return "", errors.New("mock single-part upload declined")
}

func (b *reviewSizeOnlyBackend) CreateMultipart(ctx context.Context, target Target, key, typ string, meta map[string]string) (string, error) {
	b.multipart = true
	return b.memoryBackend.CreateMultipart(ctx, target, key, typ, meta)
}

func TestReviewRebalance(t *testing.T) {
	const n = 6 << 30
	idx, as, ctx := newIntentTestStore(t, Limits{StorageBytes: 9_000_000_000, AccountStorageBytes: 9_000_000_000, ClassA: 1000, ClassB: 1000})
	var buckets []PhysicalBucket
	for _, name := range []string{"source", "target"} {
		a := createIntentAccount(t, as, ctx, name)
		b, err := idx.CreateBucket(ctx, CreateBucketInput{AccountID: a.ID, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		if err := idx.FinishBucketScan(ctx, b.ID, 0, false); err != nil {
			t.Fatal(err)
		}
		buckets = append(buckets, b)
	}
	if _, err := idx.AdoptObject(ctx, buckets[0].ID, RemoteObject{Key: "large", Size: n, ETag: "etag"}); err != nil {
		t.Fatal(err)
	}
	if err := idx.FinishBucketScan(ctx, buckets[0].ID, n, true); err != nil {
		t.Fatal(err)
	}
	backend := &reviewSizeOnlyBackend{memoryBackend: &memoryBackend{objects: map[string][]byte{}}}
	s := Service{Index: idx, Accounts: as, Backend: backend, ChunkBytes: 64 << 20, TempDir: t.TempDir()}
	_, err := s.Rebalance(ctx, buckets[0].ID, buckets[1].ID, "")
	t.Logf("single part bytes=%d, service result=%v", backend.single, err)
	if !backend.multipart || err == nil || backend.single > 5<<30 {
		t.Error("rebalance tried single part beyond limit")
	}
}

func TestReviewScan(t *testing.T) {
	s, _, clean := newFileManagerFixture(t)
	defer clean()
	ctx := context.Background()
	bs, err := s.Index.ListBuckets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b := bs[0]
	be := s.Backend.(*memoryBackend)
	be.objects["physical/import.txt"] = []byte("foreign")
	before, err := s.ScanOrphans(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.AdoptBucket(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	findings, err := s.Index.ListScanFindings(ctx, b.ID, OrphanFinding, 200)
	if err != nil {
		t.Fatal(err)
	}
	usage, err := s.Index.GetAccountUsage(ctx, b.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("orphans before=%d imported=%d orphans listed after=%d counted classA=%d classB=%d", before.Orphans, after.Imported, len(findings), usage.ClassAOps, usage.ClassBOps)
	if len(findings) != 0 {
		t.Error("stale orphan finding after adoption")
	}
	if usage.ClassAOps < 2 || usage.ClassBOps < 1 {
		t.Error("scan operations not accounted")
	}
}

func TestReviewCapacity(t *testing.T) {
	s, _, clean := newFileManagerFixture(t)
	defer clean()
	ctx := context.Background()
	bs, err := s.Index.ListBuckets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b := bs[0]
	be := s.Backend.(*memoryBackend)
	be.objects["physical/unindexed.txt"] = []byte("unindexed")
	if _, err = s.ScanOrphans(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	before, err := s.Index.GetAccountUsage(ctx, b.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	s.Usage = fakeUsageProvider{usage: map[string]map[string]accounts.BucketUsage{}}
	if err = s.SyncAccountCapacity(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := s.Index.GetAccountUsage(ctx, b.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("successful scan=%d after empty analytics=%d", before.ManagedBytes, after.ManagedBytes)
	if before.ManagedBytes != after.ManagedBytes {
		t.Error("usage dropped after missing sample")
	}
}

func TestRebalanceChunkedContent(t *testing.T) {
	s, backend, _ := newChunkedTestService(t, 4)
	ctx := context.Background()
	content := "abcdefghij"
	obj, err := s.Put(ctx, PutRequest{Key: "file", Size: int64(len(content)), Body: strings.NewReader(content)})
	if err != nil {
		t.Fatal(err)
	}
	source, err := s.Index.GetBucket(ctx, obj.BucketID)
	if err != nil {
		t.Fatal(err)
	}
	dest, err := s.Index.CreateBucket(ctx, CreateBucketInput{AccountID: source.AccountID, Name: "target"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Index.FinishBucketScan(ctx, dest.ID, 0, false); err != nil {
		t.Fatal(err)
	}
	moved, err := s.Rebalance(ctx, source.ID, dest.ID, "")
	if err != nil || moved != 1 {
		t.Fatalf("rebalance: %d, %v", moved, err)
	}
	current, e := s.Stat(ctx, "file")
	if e != nil || current.BucketID != dest.ID || string(backend.objects["target/file"]) != content {
		t.Fatal(current, e)
	}
}
