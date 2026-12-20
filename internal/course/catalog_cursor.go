package course

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// catalogCursor is the keyset position of the last card of a catalog
// page. Infinite scroll continues strictly after this tuple instead of
// OFFSET, so a course updated (recommended) or a seat taken
// (seats_desc) between two page loads cannot shift the window and
// duplicate or skip cards the way OFFSET does. Every sort ends in the
// unique id tiebreaker, making the order fully deterministic.
// The cursor is opaque to clients (base64 JSON) and carries no
// authority: filters and audience scoping still apply in SQL.
type catalogCursor struct {
	Sort      string    `json:"s"`
	ID        int64     `json:"id"`
	UpdatedAt time.Time `json:"u"`
	Lessons   int       `json:"l"`
	Seats     int       `json:"k"`
	Title     string    `json:"t"`
}

func encodeCatalogCursor(c catalogCursor) string {
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeCatalogCursor parses a client-supplied cursor. Anything
// malformed, oversized, or minted for a different sort is ignored
// (the caller falls back to plain page/OFFSET behaviour).
func decodeCatalogCursor(raw, sortBy string) (catalogCursor, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 512 {
		return catalogCursor{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return catalogCursor{}, false
	}
	var c catalogCursor
	if err := json.Unmarshal(data, &c); err != nil {
		return catalogCursor{}, false
	}
	if c.ID <= 0 || c.Sort != sortBy {
		return catalogCursor{}, false
	}
	return c, true
}

// catalogOrderClause maps a sort key to a deterministic ORDER BY over
// the filtered CTE columns, always ending in the id tiebreaker.
func catalogOrderClause(sortBy string) string {
	switch sortBy {
	case "lessons_desc":
		return "lesson_count DESC, updated_at DESC, id DESC"
	case "seats_desc":
		return "remaining_seats DESC, updated_at DESC, id DESC"
	case "title_asc":
		return "LOWER(title) ASC, id ASC"
	default: // recommended
		return "updated_at DESC, id DESC"
	}
}

// catalogKeysetClause is the WHERE fragment continuing strictly after
// the cursor tuple for the sort. Parameters are fixed positions in
// ListCatalogCards: $8 updated_at, $9 id, $10 lessons, $11 seats,
// $12 lower(title).
func catalogKeysetClause(sortBy string) string {
	switch sortBy {
	case "lessons_desc":
		return "(lesson_count, updated_at, id) < ($10::int, $8::timestamptz, $9::bigint)"
	case "seats_desc":
		return "(remaining_seats, updated_at, id) < ($11::int, $8::timestamptz, $9::bigint)"
	case "title_asc":
		return "(LOWER(title), id) > ($12::text, $9::bigint)"
	default:
		return "(updated_at, id) < ($8::timestamptz, $9::bigint)"
	}
}
