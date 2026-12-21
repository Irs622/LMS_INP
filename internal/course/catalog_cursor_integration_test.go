package course

import (
	"context"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

// Integration: keyset cursor pagination over a real database for every
// sort, plus snapshot semantics under concurrent edits. Only runs
// against a TEST_DATABASE_URL ending in _test (see internal/testdb).
func TestCatalogCursorIntegration(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	token := fmt.Sprintf("cursoruji%d", time.Now().UnixNano())
	const total = 30
	ids := make([]int64, 0, total)
	for i := 0; i < total; i++ {
		var id int64
		// Stagger updated_at so recommended order is deterministic;
		// titles sort in creation order for title_asc.
		err := pool.QueryRow(ctx, `
			INSERT INTO courses (code, slug, title, summary, status, audience, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'published', 'all',
			        NOW() - INTERVAL '2 hours', NOW() - ($5 || ' minutes')::interval)
			RETURNING id`,
			fmt.Sprintf("%s-%02d", token, i),
			fmt.Sprintf("%s-%02d", token, i),
			fmt.Sprintf("%s Kursus %02d", token, i),
			token,
			fmt.Sprintf("%d", total-i),
		).Scan(&id)
		if err != nil {
			t.Fatalf("insert course %d: %v", i, err)
		}
		ids = append(ids, id)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE code LIKE $1`, token+"%")
	})

	svc := NewService(pool, nil)
	collect := func(sortBy string) []int64 {
		t.Helper()
		var got []int64
		seen := map[int64]bool{}
		cursor := ""
		for page := 1; page <= 10; page++ {
			res, err := svc.ListCatalogCards(ctx, nil, CatalogFilter{
				Search: token, Sort: sortBy, Page: page, PageSize: 7,
				Cursor: cursor, CardsOnly: cursor != "",
			})
			if err != nil {
				t.Fatalf("ListCatalogCards sort=%s page=%d: %v", sortBy, page, err)
			}
			for _, item := range res.Items {
				if seen[item.Course.ID] {
					t.Fatalf("sort=%s: course %d served twice", sortBy, item.Course.ID)
				}
				seen[item.Course.ID] = true
				got = append(got, item.Course.ID)
			}
			if !res.HasMore {
				if res.NextCursor != "" {
					t.Fatalf("sort=%s: NextCursor set without HasMore", sortBy)
				}
				return got
			}
			if res.NextCursor == "" {
				t.Fatalf("sort=%s: HasMore without NextCursor", sortBy)
			}
			cursor = res.NextCursor
		}
		t.Fatalf("sort=%s: pagination did not terminate", sortBy)
		return nil
	}

	for _, sortBy := range []string{"recommended", "title_asc", "lessons_desc", "seats_desc"} {
		got := collect(sortBy)
		if len(got) != total {
			t.Errorf("sort=%s: collected %d courses, want %d", sortBy, len(got), total)
		}
	}
	// title_asc must be exactly creation order (titles are numbered).
	got := collect("title_asc")
	for i, id := range got {
		if id != ids[i] {
			t.Fatalf("title_asc order[%d] = %d, want %d", i, id, ids[i])
		}
	}

	// Snapshot: after page 1, a brand-new course and an edit to an
	// unseen course (updated_at jumps past the snapshot) must not
	// enter the in-progress scroll, and nothing may duplicate.
	first, err := svc.ListCatalogCards(ctx, nil, CatalogFilter{
		Search: token, Sort: "recommended", Page: 1, PageSize: 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !first.HasMore || first.NextCursor == "" {
		t.Fatal("first page must carry a continuation cursor")
	}
	served := map[int64]bool{}
	for _, item := range first.Items {
		served[item.Course.ID] = true
	}
	var unseen int64
	for _, id := range ids {
		if !served[id] {
			unseen = id
			break
		}
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO courses (code, slug, title, summary, status, audience)
		VALUES ($1, $2, $3, $4, 'published', 'all')`,
		token+"-baru", token+"-baru", token+" Kursus Baru", token); err != nil {
		t.Fatalf("insert post-snapshot course: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE courses SET updated_at = NOW() WHERE id = $1`, unseen); err != nil {
		t.Fatalf("edit unseen course: %v", err)
	}

	rest := []int64{}
	cursor := first.NextCursor
	for page := 2; page <= 10; page++ {
		res, err := svc.ListCatalogCards(ctx, nil, CatalogFilter{
			Search: token, Sort: "recommended", Page: page, PageSize: 7,
			Cursor: cursor, CardsOnly: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range res.Items {
			if served[item.Course.ID] {
				t.Fatalf("course %d duplicated after snapshot edits", item.Course.ID)
			}
			served[item.Course.ID] = true
			rest = append(rest, item.Course.ID)
		}
		if !res.HasMore {
			break
		}
		cursor = res.NextCursor
	}
	if served[unseen] {
		t.Error("course edited after the snapshot entered the in-progress scroll")
	}
	if len(served) != total-1 {
		t.Errorf("snapshot scroll served %d courses, want %d (all but the edited one; the new course waits for a fresh load)",
			len(served), total-1)
	}
	_ = rest
}
