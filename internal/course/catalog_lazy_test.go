package course

import (
	"context"
	"net/url"
	"strings"
	"testing"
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
			ImageURL: "/static/img/course-ai.jpg",
		})
	}
	return CatalogVM{
		Result:   CatalogResult{Items: items, TotalFiltered: total, TotalAll: total, TotalPublic: total},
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
		"catalog-live-status",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("results partial missing %q", want)
		}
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
