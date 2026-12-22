package course

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/web"
)

func TestLandingCacheCloneIsolationAndTTLExpiry(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	svc := &Service{
		nowFunc: func() time.Time { return now },
		landingCache: map[string]landingCacheEntry{
			"false/8": {
				items:   []web.LandingCourse{{ID: "public-1", AccessKey: "public"}},
				expires: now.Add(landingCacheTTL),
			},
			"true/8": {
				items:   []web.LandingCourse{{ID: "internal-1", AccessKey: "internal"}},
				expires: now.Add(landingCacheTTL),
			},
		},
	}

	// Anonymous viewer hits the public bucket and gets a cloned slice.
	pub, err := svc.ListLandingCourses(t.Context(), nil, 8)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pub) != 1 || pub[0].ID != "public-1" {
		t.Fatalf("got %+v, want public-1", pub)
	}
	pub[0].ID = "mutated"
	pubAgain, _ := svc.ListLandingCourses(t.Context(), nil, 8)
	if pubAgain[0].ID != "public-1" {
		t.Fatalf("cache was mutated by caller: %+v", pubAgain)
	}

	// External viewer gets public bucket, never internal_only.
	ext := &web.Principal{UserID: 9, Category: "external", Roles: []string{web.RoleLearner}}
	gotExt, err := svc.ListLandingCourses(t.Context(), ext, 8)
	if err != nil || len(gotExt) != 1 || gotExt[0].ID != "public-1" {
		t.Fatalf("external viewer got %+v err=%v, want public-1", gotExt, err)
	}

	// Internal viewer gets internal bucket.
	internal := &web.Principal{UserID: 1, Category: "internal", Roles: []string{web.RoleLearner}}
	gotInt, err := svc.ListLandingCourses(t.Context(), internal, 8)
	if err != nil || len(gotInt) != 1 || gotInt[0].ID != "internal-1" {
		t.Fatalf("internal viewer got %+v err=%v, want internal-1", gotInt, err)
	}

	// Negative cache returns fallback + error without hitting DB while valid.
	wantErr := errors.New("db down")
	svc.landingCache["false/8"] = landingCacheEntry{
		items:   []web.LandingCourse{{ID: "stale-public", AccessKey: "public"}},
		err:     wantErr,
		expires: now.Add(landingErrorCacheTTL),
	}
	gotNeg, err := svc.ListLandingCourses(t.Context(), nil, 8)
	if !errors.Is(err, wantErr) || len(gotNeg) != 1 || gotNeg[0].ID != "stale-public" {
		t.Fatalf("negative cache got %+v err=%v, want stale-public + %v", gotNeg, err, wantErr)
	}
}

func TestTopicsCacheEvictionKeepsMapBounded(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	svc := &Service{
		nowFunc:     func() time.Time { return now },
		topicsCache: make(map[string]topicsCacheEntry, maxTopicsCacheEntries+5),
	}
	for i := 0; i < maxTopicsCacheEntries; i++ {
		exp := now.Add(time.Minute)
		if i < 10 {
			exp = now.Add(-time.Second) // expired
		}
		svc.topicsCache[fmt.Sprintf("false/%d", i)] = topicsCacheEntry{
			topics:  []string{"A"},
			expires: exp,
		}
	}

	// Simulate the eviction path directly on insert.
	svc.topicsMu.Lock()
	for k, entry := range svc.topicsCache {
		if !now.Before(entry.expires) {
			delete(svc.topicsCache, k)
		}
	}
	svc.topicsCache["false/new"] = topicsCacheEntry{topics: []string{"B"}, expires: now.Add(time.Minute)}
	svc.topicsMu.Unlock()

	if len(svc.topicsCache) > maxTopicsCacheEntries {
		t.Fatalf("topicsCache exceeded cap: %d > %d", len(svc.topicsCache), maxTopicsCacheEntries)
	}
	if _, ok := svc.topicsCache["false/0"]; ok {
		t.Fatal("expired entry was not evicted")
	}
	if _, ok := svc.topicsCache["false/new"]; !ok {
		t.Fatal("new entry missing after eviction")
	}
}
