package course

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseCatalogRequestInfiniteScroll(t *testing.T) {
	t.Run("cards partial keeps filters and page", func(t *testing.T) {
		q := url.Values{"q": {"AI & Data"}, "topic": {"MEAL"}, "audience": {"public"}, "sort": {"title_asc"}, "page": {"3"}, "partial": {"cards"}}
		filter, cardsOnly := parseCatalogRequest(q, "external")
		if !cardsOnly {
			t.Fatal("cardsOnly = false, want true for partial=cards")
		}
		if filter.Page != 3 || filter.PageSize != catalogPageSize || filter.Search != "AI & Data" || filter.Topic != "MEAL" || filter.Audience != "public" || filter.Sort != "title_asc" {
			t.Errorf("filter = %+v", filter)
		}
	})

	t.Run("internal audience clamped for external viewer", func(t *testing.T) {
		q := url.Values{"audience": {"internal"}, "partial": {"cards"}}
		filter, _ := parseCatalogRequest(q, "external")
		if filter.Audience != "" {
			t.Errorf("audience = %q, want clamped to empty for external viewer", filter.Audience)
		}
		filter, _ = parseCatalogRequest(q, "internal")
		if filter.Audience != "internal" {
			t.Errorf("audience = %q, want internal for internal viewer", filter.Audience)
		}
	})

	t.Run("page bounds and unknown partial", func(t *testing.T) {
		filter, cardsOnly := parseCatalogRequest(url.Values{"page": {"999999"}, "partial": {"bogus"}}, "external")
		if filter.Page != maxCatalogPage {
			t.Errorf("page = %d, want capped at %d", filter.Page, maxCatalogPage)
		}
		if cardsOnly {
			t.Error("cardsOnly = true for unknown partial, want false")
		}
		filter, _ = parseCatalogRequest(url.Values{"page": {"-2"}}, "external")
		if filter.Page != 1 {
			t.Errorf("page = %d, want 1", filter.Page)
		}
	})
}

func lazyTestVM(page, total int) CatalogVM {
	items := make([]CatalogCard, 0, 2)
	for _, slug := range []string{"kursus-a", "kursus-b"} {
		items = append(items, CatalogCard{
			Course:   Course{Slug: slug, Title: "Kursus " + slug, Audience: "all"},
			Topic:    "MEAL",
			ImageURL: "/static/img/course-meal.jpg",
		})
	}
	return CatalogVM{
		// HasMore mirrors the server-side +1-row proof ListCatalogCards
		// sets; the sentinel must not be derived from totals.
		Result: CatalogResult{Items: items, TotalFiltered: total, TotalAll: total, TotalPublic: total,
			HasMore: page*catalogPageSize < total, NextCursor: "cursor-uji"},
		Filter:   CatalogFilter{Search: "AI & Data", Sort: "recommended", Page: page, PageSize: catalogPageSize},
		Page:     page,
		PageSize: catalogPageSize,
	}
}

func renderToString(t *testing.T, render func(context.Context, *strings.Builder) error) string {
	t.Helper()
	var buf strings.Builder
	if err := render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return buf.String()
}

func TestCatalogInfiniteScrollSentinel(t *testing.T) {
	vm := lazyTestVM(1, 30) // 3 pages at 12 per page
	html := renderToString(t, func(ctx context.Context, buf *strings.Builder) error {
		return CatalogResultsPartial(vm).Render(ctx, buf)
	})

	for _, want := range []string{
		`id="catalog-grid"`,
		`id="catalog-sentinel"`,
		`hx-trigger="revealed"`,
		`hx-swap="outerHTML"`,
		"Muat lagi",
		"inp-no-js-only", // pagination nav + plain link stay for no-JS
		`loading="lazy"`,
		"inp-lazy-img",
		"data-catalog-summary",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("results partial missing %q", want)
		}
	}
	// The live region is persistent page chrome, not part of the
	// swapped partial (layered live regions announced twice).
	if strings.Contains(html, "catalog-live-status") || strings.Contains(html, "aria-live") {
		t.Error("results partial must not carry its own live region")
	}
	// Filter values must be escaped in the sentinel request URL.
	if !strings.Contains(html, "q=AI+%26+Data") || !strings.Contains(html, "partial=cards") || !strings.Contains(html, "page=2") {
		t.Errorf("sentinel URL not escaped/complete in:\n%s", html)
	}
	if strings.Contains(html, "Semua kursus sudah ditampilkan") {
		t.Error("end-of-list marker shown before the last page")
	}
}

func TestCatalogCardsPartialEndsAtLastPage(t *testing.T) {
	vm := lazyTestVM(3, 30)
	html := renderToString(t, func(ctx context.Context, buf *strings.Builder) error {
		return CatalogCardsPartial(vm).Render(ctx, buf)
	})
	if strings.Contains(html, `id="catalog-sentinel"`) {
		t.Error("sentinel rendered on last page; infinite scroll would loop")
	}
	if !strings.Contains(html, "Semua kursus sudah ditampilkan") {
		t.Error("end-of-list marker missing on last page")
	}
	if strings.Count(html, "<article") != 2 {
		t.Errorf("cards partial rendered %d articles, want 2", strings.Count(html, "<article"))
	}

	// A single-page catalog gets neither sentinel nor end marker.
	html = renderToString(t, func(ctx context.Context, buf *strings.Builder) error {
		return CatalogResultsPartial(lazyTestVM(1, 2)).Render(ctx, buf)
	})
	if strings.Contains(html, `id="catalog-sentinel"`) || strings.Contains(html, "Semua kursus sudah ditampilkan") {
		t.Error("single-page catalog should have no sentinel or end marker")
	}
}

func TestCatalogCursorRoundTripAndGuards(t *testing.T) {
	raw := encodeCatalogCursor(catalogCursor{Sort: "seats_desc", ID: 42, Lessons: 3, Seats: 7, Title: "AI Dasar"})
	got, ok := decodeCatalogCursor(raw, "seats_desc")
	if !ok || got.ID != 42 || got.Seats != 7 || got.Title != "AI Dasar" {
		t.Fatalf("round trip = %+v ok=%v", got, ok)
	}
	if _, ok := decodeCatalogCursor(raw, "recommended"); ok {
		t.Fatal("cursor minted for another sort must be ignored")
	}
	for _, bad := range []string{"", "!!!", "aGVsbG8", strings.Repeat("a", 600)} {
		if _, ok := decodeCatalogCursor(bad, "seats_desc"); ok {
			t.Fatalf("malformed cursor %q accepted", bad)
		}
	}
	// Every sort order ends in the unique id tiebreaker.
	for _, sortBy := range []string{"recommended", "lessons_desc", "seats_desc", "title_asc", "bogus"} {
		if clause := catalogOrderClause(sortBy); !strings.HasSuffix(clause, "id DESC") && !strings.HasSuffix(clause, "id ASC") {
			t.Errorf("order clause for %q lacks id tiebreaker: %q", sortBy, clause)
		}
		if clause := catalogKeysetClause(sortBy); !strings.Contains(clause, "$9::bigint") {
			t.Errorf("keyset clause for %q lacks id tuple: %q", sortBy, clause)
		}
	}
}

func TestCatalogCursorSnapshotAndSeen(t *testing.T) {
	snap := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	raw := encodeCatalogCursor(catalogCursor{
		Sort: "recommended", ID: 9, Snap: snap, Seen: []int64{3, 5, 9},
	})
	got, ok := decodeCatalogCursor(raw, "recommended")
	if !ok || !got.Snap.Equal(snap) || len(got.Seen) != 3 || got.Seen[2] != 9 {
		t.Fatalf("snapshot cursor roundtrip = %+v ok=%v", got, ok)
	}
	// Seen ids survive delta packing, including large gaps.
	got2, ok := decodeCatalogCursor(encodeCatalogCursor(catalogCursor{
		Sort: "recommended", ID: 100000, Seen: []int64{3, 5000, 99999, 100000},
	}), "recommended")
	if !ok || len(got2.Seen) != 4 || got2.Seen[2] != 99999 {
		t.Fatalf("packed seen roundtrip = %+v ok=%v", got2, ok)
	}
	// Tampered or unsigned cursors are ignored: clients cannot edit
	// the snapshot/seen list.
	signed := encodeCatalogCursor(catalogCursor{Sort: "recommended", ID: 9, Snap: snap})
	// Change the first signature character: the last one also carries unused
	// bits, so replacing the tail can decode to the same signature.
	sigAt := strings.IndexByte(signed, '.') + 1
	flipped := "A"
	if signed[sigAt] == 'A' {
		flipped = "B"
	}
	tampered := signed[:sigAt] + flipped + signed[sigAt+1:]
	if _, ok := decodeCatalogCursor(tampered, "recommended"); ok {
		t.Fatal("tampered cursor accepted")
	}
	if _, ok := decodeCatalogCursor("eyJzIjoicmVjb21tZW5kZWQiLCJpZCI6OX0", "recommended"); ok {
		t.Fatal("unsigned legacy cursor accepted")
	}
	// Implausible snapshot times are ignored even when signed.
	for _, badSnap := range []time.Time{time.Now().Add(time.Hour), time.Now().Add(-90 * 24 * time.Hour)} {
		if _, ok := decodeCatalogCursor(encodeCatalogCursor(catalogCursor{
			Sort: "recommended", ID: 9, Snap: badSnap,
		}), "recommended"); ok {
			t.Fatalf("cursor with snap %v accepted", badSnap)
		}
	}
}

func TestCatalogNextCardsURLCarriesCursor(t *testing.T) {
	vm := lazyTestVM(1, 30)
	vm.Result.HasMore = true
	vm.Result.NextCursor = "abc123"
	vm.Result.HasAnySeatCap = true
	vm.Result.TotalSeats = 55
	url := vm.NextCardsURL()
	for _, want := range []string{"partial=cards", "after=abc123", "total=30", "cap=1", "seats=55"} {
		if !strings.Contains(url, want) {
			t.Errorf("NextCardsURL %q missing %s", url, want)
		}
	}
	if !vm.HasNextPage() {
		t.Error("HasMore must drive HasNextPage")
	}
	// A tampered client-carried total must not resurrect the sentinel
	// when the server proved there is no next page.
	vmTamper := lazyTestVM(3, 1000000)
	vmTamper.Result.HasMore = false
	vmTamper.Result.NextCursor = ""
	if vmTamper.HasNextPage() {
		t.Error("HasNextPage must ignore client-carried totals")
	}
	// Cursor-mode last page (totals carried, page > 1) shows end marker.
	vm2 := lazyTestVM(3, 30)
	vm2.Result.HasMore = false
	html := renderToString(t, func(ctx context.Context, buf *strings.Builder) error {
		return CatalogCardsPartial(vm2).Render(ctx, buf)
	})
	if !strings.Contains(html, "Semua kursus sudah ditampilkan") {
		t.Error("end marker missing on cursor-mode last page")
	}
}

func TestCatalogPageTypingReplaceAndReset(t *testing.T) {
	vm := lazyTestVM(1, 30)
	vm.Result.Topics = []string{"MEAL"}
	html := renderToString(t, func(ctx context.Context, buf *strings.Builder) error {
		return CatalogPage(vm).Render(ctx, buf)
	})
	for _, want := range []string{
		`hx-replace-url="true"`,    // typing replaces, not pushes, history
		"delay:500ms",              // debounced live search
		`id="catalog-live-status"`, // single persistent live region
		"data-catalog-reset",       // reset also clears the form (catalog.js)
		`hx-sync="#catalog-results:replace"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("catalog page missing %q", want)
		}
	}
	if strings.Count(html, "aria-live") != 1 {
		t.Errorf("catalog page aria-live count = %d, want exactly 1", strings.Count(html, "aria-live"))
	}
}
