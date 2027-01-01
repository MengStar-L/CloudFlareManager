package webdavprotocol

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cf-r2-manager/cf-r2-manager/internal/modules/r2"
	"github.com/cf-r2-manager/cf-r2-manager/internal/platform/jobs"
)

func TestReviewCase(t *testing.T) {
	for _, mode := range []string{"FileJob", "DAV"} {
		t.Run(mode, func(t *testing.T) {
			h, s := newServiceDAVHandler(t)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			pre := r2.WebDAVMountPrefix("credential")
			for _, key := range []string{"Docs/a.txt", "docs/b.txt"} {
				if _, err := s.Put(ctx, r2.PutRequest{Key: pre + key, Body: strings.NewReader("x"), Size: 1}); err != nil {
					t.Fatal(err)
				}
			}
			dir, err := s.ListWebDAVDirectory(ctx, "credential", r2.DirectoryListOptions{Path: "Docs/"})
			if err != nil {
				t.Fatal(err)
			}
			if len(dir.Entries) != 1 {
				t.Fatalf("wrong listing: %+v", dir)
			}
			for _, item := range dir.Entries {
				t.Log("listed", item.Key)
			}
			if mode == "FileJob" {
				js := jobs.NewStore(s.WebDAVCoordinator.(*LockStore).db)
				if _, err := js.Enqueue(ctx, r2.FileDeleteJobType, r2.FileJobPayload{Source: pre + "Docs/"}, 3); err != nil {
					t.Fatal(err)
				}
				j, err := js.Claim(ctx, time.Minute)
				if err != nil || j == nil {
					t.Fatalf("claim %v", err)
				}
				if err := (r2.FileJobs{Service: s, Jobs: js}).HandleDelete(ctx, *j); err != nil {
					t.Fatal(err)
				}
			} else {
				res := performDAVRequest(h, "DELETE", "/Docs", "", nil)
				t.Logf("DAV status=%d, body=%s", res.Code, res.Body.String())
			}
			for _, key := range []string{"Docs/a.txt", "docs/b.txt"} {
				_, err := s.Stat(ctx, pre+key)
				if key == "Docs/a.txt" && !errors.Is(err, r2.ErrObjectNotFound) {
					t.Error("target was not deleted")
				}
				if key == "docs/b.txt" && err != nil {
					t.Error("expected sibling to remain")
				}
			}
		})
	}
}

func TestReadOnlyDAV(t *testing.T) {
	h, _ := newServiceDAVHandler(t)
	if res := performDAVRequest(h, "PUT", "/sample", "content", nil); res.Code != 201 {
		t.Fatal(res.Code)
	}
	h.Verify = func(context.Context, string, string) (Identity, error) {
		return Identity{ID: "credential", Scopes: []string{"r2:read"}}, nil
	}
	for _, method := range []string{"PUT", "MOVE", "COPY", "DELETE", "MKCOL", "LOCK"} {
		res := performDAVRequest(h, method, "/sample", "", map[string]string{"Destination": "/target"})
		if res.Code != 403 {
			t.Errorf("%s status %d", method, res.Code)
		}
	}
	if res := performDAVRequest(h, "GET", "/sample", "", nil); res.Code != 200 || res.Body.String() != "content" {
		t.Errorf("GET %d %q", res.Code, res.Body.String())
	}
}
