package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cf-r2-manager/cf-r2-manager/internal/modules/r2"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/accounts"
)

func TestOverviewTotalsRecentAndAdoption(t *testing.T) {
	f := newR2DeletionAPIFixture(t, nil)
	ctx := context.Background()
	registration := f.request(t, "POST", "/api/v1/r2/buckets", map[string]any{"name": "bucket", "account_id": f.account.ID, "adopted": true})
	var item struct {
		ID   string `json:"id"`
		Scan string `json:"scan_job_id"`
	}
	if registration.Code != 201 || json.Unmarshal(registration.Body.Bytes(), &item) != nil || item.Scan == "" {
		t.Fatal(registration.Body.String())
	}
	job, err := f.jobs.Get(ctx, item.Scan)
	if err != nil || job.Type != r2.AdoptBucketJobType {
		t.Fatal(job, err)
	}
	repeat := f.request(t, "POST", "/api/v1/r2/buckets/"+item.ID+"/adopt", nil)
	if !strings.Contains(repeat.Body.String(), item.Scan) {
		t.Fatal("duplicate adoption", repeat.Body.String())
	}
	for i := 0; i < 12; i++ {
		if _, err := f.jobs.Enqueue(ctx, "test", nil, 1); err != nil {
			t.Fatal(err)
		}
	}
	_, err = f.db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<501)
    INSERT INTO r2_objects(object_key,object_id,physical_bucket_id,physical_key,state,size,etag,content_type,metadata_json,last_modified,error,created_at,updated_at)
    SELECT 'file-'||i, 'id'||i, ?, 'key-'||i,'committed',1,'etag','','{}',i,'',1,1 FROM seq`, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	response := f.request(t, "GET", "/api/v1/overview", nil)
	var summary struct {
		Count  int         `json:"object_count"`
		Active int         `json:"active_jobs"`
		Recent []r2.Object `json:"recent"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &summary); err != nil || summary.Count != 501 || summary.Active != 14 || len(summary.Recent) != 8 || summary.Recent[0].Key != "file-501" {
		t.Fatal(response.Body.String(), err)
	}
	if !strings.Contains(response.Header().Get("Cache-Control"), "no-store") {
		t.Fatal("missing cache policy")
	}
}

func TestLoginWindowAndUntrustedPeer(t *testing.T) {
	var l loginLimiter
	now := time.Now()
	for i := 0; i < 8; i++ {
		if !l.allow("peer", now) {
			t.Fatal(i)
		}
	}
	if l.allow("peer", now) || !l.allow("peer", now.Add(time.Minute)) {
		t.Fatal("invalid window")
	}
	req := httptest.NewRequest(http.MethodGet, "http://local/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	if (&API{}).forwardedHTTPS(req) {
		t.Fatal("untrusted forwarded proto accepted")
	}
}

func TestUnlinkIsLocalAndReportsReferences(t *testing.T) {
	ctx := context.Background()
	f := newR2DeletionAPIFixture(t, func(_ http.ResponseWriter, _ *http.Request) { t.Error("unlink contacted the remote bucket") })
	account, err := f.accountStore.Create(ctx, accounts.CreateInput{Name: "storage", CloudflareAccountID: "mock", APIToken: "sample", R2AccessKeyID: "test", R2SecretAccessKey: "test"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.index.CreateBucket(ctx, r2.CreateBucketInput{AccountID: account.ID, Name: "local-only"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.index.FinishBucketScan(ctx, b.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	upload, err := f.index.BeginMultipart(ctx, r2.ObjectInput{Key: "in-progress"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/r2/buckets/" + b.ID
	res := f.request(t, http.MethodDelete, path, nil)
	if res.Code != 409 || !strings.Contains(res.Body.String(), "分片上传 1 项") || !strings.Contains(res.Body.String(), "无需清空云端桶") {
		t.Fatal(res.Code, res.Body.String())
	}
	if err := f.index.AbortClientMultipart(ctx, upload.ID); err != nil {
		t.Fatal(err)
	}
	if res = f.request(t, http.MethodDelete, path, nil); res.Code != 204 {
		t.Fatal(res.Code, res.Body.String())
	}
	// Simulate a local schema failure on a fresh bucket. The user should not be
	// told to migrate data when checking for active references failed.
	b, err = f.index.CreateBucket(ctx, r2.CreateBucketInput{AccountID: f.account.ID, Name: "broken"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.db.Exec("ALTER TABLE r2_physical_cleanups RENAME TO unavailable_cleanups"); err != nil {
		t.Fatal(err)
	}
	res = f.request(t, http.MethodDelete, "/api/v1/r2/buckets/"+b.ID, nil)
	if res.Code != 500 || !strings.Contains(res.Body.String(), "数据库") {
		t.Fatal(res.Code, res.Body.String())
	}
}
