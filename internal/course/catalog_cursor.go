package course

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// catalogCursor is the keyset position of the last card of a catalog
// page. Infinite scroll continues strictly after this tuple instead of
// OFFSET, so a course updated (recommended) or a seat taken
// (seats_desc) between two page loads cannot shift the window the way
// OFFSET does. Every sort ends in the unique id tiebreaker, making the
// order fully deterministic.
//
// Mutable sort keys (updated_at, lesson/seat counts, title) can still
// move a course across the cursor between pages, so the cursor also
// carries a snapshot: Snap is the database time when the first page
// was served (DB clock, not app clock, so clock skew between app and
// database cannot exclude courses the first page already showed) and
// continuation pages only consider courses created/updated no later
// than Snap, and Seen lists the ids already served (delta-packed,
// capped) which are excluded outright. Together these make duplicates
// impossible within the cap and keep newly-updated courses from
// jumping into an in-progress scroll; the residual is that an unseen
// course whose mutable key jumps ahead of the cursor (e.g. its seat
// count rises sharply) may be skipped until the next fresh catalog
// load — acceptable for a discovery list, and strictly better than
// OFFSET shifting.
//
// The cursor is HMAC-signed with a per-process key: clients cannot
// edit the snapshot/seen list (a forged future Snap would defeat the
// snapshot, a forged Seen could hide courses). A restart/deploy
// invalidates in-flight cursors; decode then falls back to plain
// page/OFFSET behaviour for that one scroll session.
type catalogCursor struct {
	Sort      string    `json:"s"`
	ID        int64     `json:"id"`
	UpdatedAt time.Time `json:"u"`
	Lessons   int       `json:"l"`
	Seats     int       `json:"k"`
	Title     string    `json:"t"`
	Snap      time.Time `json:"snap,omitempty"`
	Seen      []int64   `json:"-"`
	// SeenPacked is Seen as sorted delta-uvarints, base64url: roughly
	// 1-3 bytes per id instead of up to ~8 in a JSON array, so the cap
	// can cover far more scroll pages within a sane URL length.
	SeenPacked string `json:"sp,omitempty"`
}

// maxCursorSeen bounds the seen-id list: 2000 ids is ~166 default
// pages of scroll, far past realistic browsing. The packed encoding is
// additionally byte-capped in encodeCatalogCursor.
const maxCursorSeen = 2000

// maxCursorPackedSeen bounds the packed seen list inside the URL.
const maxCursorPackedSeen = 3000

var catalogCursorKey = func() []byte {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		// crypto/rand failure is effectively impossible on supported
		// platforms; a fixed fallback still beats unsigned cursors
		// only marginally, so fail loudly at startup instead.
		panic("catalog cursor key: " + err.Error())
	}
	return key
}()

func signCatalogCursor(payload []byte) []byte {
	mac := hmac.New(sha256.New, catalogCursorKey)
	mac.Write(payload)
	return mac.Sum(nil)[:16]
}

func packSeenIDs(seen []int64) string {
	if len(seen) == 0 {
		return ""
	}
	sorted := append([]int64{}, seen...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var buf []byte
	var prev int64
	var tmp [binary.MaxVarintLen64]byte
	for _, id := range sorted {
		if id <= prev {
			continue // duplicate or non-positive
		}
		n := binary.PutUvarint(tmp[:], uint64(id-prev))
		buf = append(buf, tmp[:n]...)
		prev = id
	}
	return base64.RawURLEncoding.EncodeToString(buf)
}

func unpackSeenIDs(packed string) ([]int64, bool) {
	if packed == "" {
		return nil, true
	}
	if len(packed) > maxCursorPackedSeen {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(packed)
	if err != nil {
		return nil, false
	}
	var seen []int64
	var prev int64
	for len(raw) > 0 {
		delta, n := binary.Uvarint(raw)
		if n <= 0 || delta == 0 || delta > 1<<62 {
			return nil, false
		}
		prev += int64(delta)
		seen = append(seen, prev)
		if len(seen) > maxCursorSeen {
			return nil, false
		}
		raw = raw[n:]
	}
	return seen, true
}

func encodeCatalogCursor(c catalogCursor) string {
	seen := c.Seen
	if len(seen) > maxCursorSeen {
		seen = seen[len(seen)-maxCursorSeen:]
	}
	packed := packSeenIDs(seen)
	for len(packed) > maxCursorPackedSeen && len(seen) > 0 {
		// Keep the most recently served ids: a mutable-key jump is
		// most likely to re-surface a card from recent pages.
		seen = seen[len(seen)/4+1:]
		packed = packSeenIDs(seen)
	}
	c.Seen = nil
	c.SeenPacked = packed
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw) + "." +
		base64.RawURLEncoding.EncodeToString(signCatalogCursor(raw))
}

// decodeCatalogCursor parses a client-supplied cursor. Anything
// unsigned, tampered, malformed, oversized, minted for a different
// sort, or carrying an implausible snapshot time is ignored (the
// caller falls back to plain page/OFFSET behaviour).
func decodeCatalogCursor(raw, sortBy string) (catalogCursor, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 8192 {
		return catalogCursor{}, false
	}
	payloadPart, sigPart, found := strings.Cut(raw, ".")
	if !found {
		return catalogCursor{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(payloadPart)
	if err != nil {
		return catalogCursor{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigPart)
	if err != nil || !hmac.Equal(sig, signCatalogCursor(data)) {
		return catalogCursor{}, false
	}
	var c catalogCursor
	if err := json.Unmarshal(data, &c); err != nil {
		return catalogCursor{}, false
	}
	if c.ID <= 0 || c.Sort != sortBy || len(c.Title) > 500 ||
		c.Lessons < 0 || c.Lessons > 1_000_000 ||
		c.Seats < 0 || c.Seats > 1_000_000 {
		return catalogCursor{}, false
	}
	if !c.Snap.IsZero() {
		now := time.Now()
		// Snapshot must be a plausible recent server time: a future
		// snap defeats the snapshot filter, an ancient one hides
		// everything updated since.
		if c.Snap.After(now.Add(5*time.Minute)) || c.Snap.Before(now.Add(-30*24*time.Hour)) {
			return catalogCursor{}, false
		}
	}
	seen, ok := unpackSeenIDs(c.SeenPacked)
	if !ok {
		return catalogCursor{}, false
	}
	c.Seen = seen
	c.SeenPacked = ""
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
