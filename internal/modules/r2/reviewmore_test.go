package r2

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/jobs"
)

func TestReviewAlias(t *testing.T) {
	s, _, clean := newFileManagerFixture(t)
	defer clean()
	ctx := context.Background()
	o, err := s.Put(ctx, PutRequest{Key: "legacy.txt", Size: 3, Body: strings.NewReader("old")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Index.EnsureWebDAVNamespaces(ctx, []string{"first"}); err != nil {
		t.Fatal(err)
	}
	report, err := s.RebuildIndex(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.Index.db.QueryRow("SELECT count(*) FROM r2_objects WHERE physical_bucket_id=? AND physical_key=?", o.BucketID, o.PhysicalKey).Scan(&n); err != nil {
		t.Fatal(err)
	}
	t.Logf("rebuild=%+v mappings=%d", report, n)
	if n != 1 {
		t.Fatalf("wanted exactly one physical mapping, found %d", n)
	}
	if _, err = s.RebuildIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Put(ctx, PutRequest{Key: "legacy.txt", Size: 3, Body: strings.NewReader("new")}); !errors.Is(err, ErrObjectConflict) {
		t.Fatalf("raw key reused after migration: %v", err)
	}
	result, err := s.Get(ctx, WebDAVMountPrefix("first")+"legacy.txt", GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer result.Body.Close()
	data, err := io.ReadAll(result.Body)
	if err != nil || string(data) != "old" {
		t.Fatalf("migrated file changed: %q %v", data, err)
	}
}

func TestReviewMove(t *testing.T) {
	s, js, clean := newFileManagerFixture(t)
	defer clean()
	ctx := context.Background()
	put := func(key, value string) {
		if _, err := s.Put(ctx, PutRequest{Key: key, Size: int64(len(value)), Body: strings.NewReader(value)}); err != nil {
			t.Fatal(err)
		}
	}
	put("source/a", "A")
	put("source/b", "B")
	s.Backend = &failDeleteOnceBackend{memoryBackend: s.Backend.(*memoryBackend), suffix: "source/b"}
	h := FileJobs{Service: s, Jobs: js}
	if _, err := js.Enqueue(ctx, FileMoveJobType, FileJobPayload{Source: "source/", Destination: "target/", Overwrite: false}, 3); err != nil {
		t.Fatal(err)
	}
	j, err := js.Claim(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	err = h.HandleMove(ctx, *j)
	if err == nil {
		t.Fatal("expected injected first failure")
	}
	t.Log("first move", err)
	if err := js.Fail(ctx, j.ID, "", err.Error(), time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	put("target/b", "updated during retry")
	j, err = js.Claim(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.HandleMove(ctx, *j); !errors.Is(err, ErrFileConflict) {
		t.Fatalf("expected conflict: %v", err)
	}
	if _, err := s.Stat(ctx, "source/b"); err != nil {
		t.Fatalf("source must stay intact: %v", err)
	}
	obj, err := s.Get(ctx, "target/b", GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(obj.Body)
	obj.Body.Close()
	t.Logf("retry: %q", b)
	if string(b) != "updated during retry" {
		t.Error("post-failure edit overwritten")
	}
}

func TestReviewScale(t *testing.T) {
	s, _, clean := newFileManagerFixture(t)
	defer clean()
	ctx := context.Background()
	db := s.Index.db
	_, err := db.Exec("WITH RECURSIVE gen(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM gen WHERE i<30000) INSERT INTO r2_objects(object_key,object_id,physical_bucket_id,physical_key,state,size,etag,content_type,metadata_json,last_modified,error,created_at,updated_at) SELECT 'folder/'||i, 'id'||i,(SELECT id FROM r2_physical_buckets LIMIT 1),'folder/'||i,'committed',1,'etag','','{}',1,'',1,1 FROM gen")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"list", "service", "mapping", "folder"} {
		start := time.Now()
		switch k {
		case "list":
			_, err = s.Index.ListObjects(ctx, ListOptions{Limit: 1000})
		case "service":
			_, err = s.List(ctx, ListOptions{Limit: 1000})
		case "mapping":
			buckets, e := s.Index.ListBuckets(ctx)
			if e != nil || len(buckets) == 0 {
				t.Fatal(e)
			}
			for i := 0; i < 100; i++ {
				exists, e := s.Index.HasPhysicalMapping(ctx, buckets[0].ID, "folder/20000")
				if e != nil || !exists {
					t.Fatal(e)
				}
				if missing, e := s.Index.HasPhysicalMapping(ctx, buckets[0].ID, "missing"); e != nil || missing {
					t.Fatal(e)
				}
			}
		case "folder":
			_, err = s.Index.ListDirectory(ctx, DirectoryListOptions{Path: "folder/", Limit: 100})
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Log(k, time.Since(start))
	}
	rows, err := db.Query("EXPLAIN QUERY PLAN SELECT COUNT(*) FROM r2_objects WHERE physical_bucket_id=? AND physical_key=?", "x", "y")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a, b, c int
		var d string
		if err = rows.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		t.Log(d)
		if strings.Contains(d, "SCAN r2_objects") {
			t.Fatal("physical lookup performed a table scan")
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotDeleteIgnoresLateArrivals(t *testing.T) {
	s, js, clean := newFileManagerFixture(t)
	defer clean()
	ctx := context.Background()
	put := func(key string) {
		if _, err := s.Put(ctx, PutRequest{Key: key, Size: 1, Body: strings.NewReader("X")}); err != nil {
			t.Fatal(err)
		}
	}
	put("中文%_/a")
	put("中文%_/b")
	put("中文%_/z")
	put("中文XY/a")
	// Cross a 256-entry page before the failed deletion, including a same-name file.
	put("中文%_")
	_, err := s.Index.db.Exec(`WITH RECURSIVE gen(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM gen WHERE i<260)
 INSERT INTO r2_objects(object_key,object_id,physical_bucket_id,physical_key,state,size,etag,content_type,metadata_json,last_modified,error,created_at,updated_at)
 SELECT '中文%_/'||i, 'id'||i,(SELECT id FROM r2_physical_buckets LIMIT 1),'中文%_/'||i,'committed',0,'etag','','{}',1,'',1,1 FROM gen`)
	if err != nil {
		t.Fatal(err)
	}
	h := FileJobs{Service: s, Jobs: js}
	if _, err := js.Enqueue(ctx, FileDeleteJobType, FileJobPayload{Source: "中文%_/"}, 3); err != nil {
		t.Fatal(err)
	}
	j, e := js.Claim(ctx, time.Minute)
	if e != nil || j == nil {
		t.Fatal(e)
	}
	h.Service.Backend = &failDeleteOnceBackend{memoryBackend: s.Backend.(*memoryBackend), suffix: "中文%_/b"}
	if err := h.HandleDelete(ctx, *j); err == nil {
		t.Fatal("expected interruption")
	}
	if err := js.Fail(ctx, j.ID, "", "interrupted", time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, "中文%_/260"); !errors.Is(err, ErrObjectNotFound) {
		t.Fatal("first page was not processed", err)
	}
	js = jobs.NewStore(s.Index.db)
	h = FileJobs{Service: s, Jobs: js}
	put("中文%_/new")
	put("中文%_/z")
	j, e = js.Claim(ctx, time.Minute)
	if e != nil || j == nil {
		t.Fatal(e)
	}
	if err := h.HandleDelete(ctx, *j); !errors.Is(err, ErrFileConflict) {
		t.Fatal(err)
	}
	for _, key := range []string{"中文%_/new", "中文%_/z", "中文XY/a", "中文%_"} {
		if _, err := s.Stat(ctx, key); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
}

func TestExistingPhysicalAliasIsProtected(t *testing.T) {
	s, _, clean := newFileManagerFixture(t)
	defer clean()
	ctx := context.Background()
	if _, err := s.Put(ctx, PutRequest{Key: "one", Size: 1, Body: strings.NewReader("A")}); err != nil {
		t.Fatal(err)
	}
	_, err := s.Index.db.Exec(`INSERT INTO r2_objects(object_key,object_id,physical_bucket_id,physical_key,state,size,etag,content_type,metadata_json,last_modified,error,created_at,updated_at)
   SELECT 'alias','alias-id',physical_bucket_id,physical_key,state,size,etag,content_type,metadata_json,last_modified,error,created_at,updated_at FROM r2_objects WHERE object_key='one'`)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "one"); !errors.Is(err, ErrObjectConflict) {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, PutRequest{Key: "alias", Size: 1, Body: strings.NewReader("B")}); !errors.Is(err, ErrObjectConflict) {
		t.Fatal(err)
	}
}
