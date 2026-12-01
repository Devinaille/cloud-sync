package httpapi

import (
	"net/http"
	"sort"
	"strings"
)

// Sortable columns for GET /api/files, with the direction used when a column is
// first selected. Anything else in ?sort= falls back to sortBySyncedAt.
const (
	sortByKey      = "key"
	sortBySize     = "size"
	sortBySyncedAt = "synced_at"

	orderAsc  = "asc"
	orderDesc = "desc"

	defaultSort = sortBySyncedAt
)

func defaultOrderFor(by string) string {
	if by == sortByKey {
		return orderAsc
	}
	return orderDesc
}

// normalizeSort maps raw ?sort=&order= values onto a known column and a valid
// direction. An omitted or unknown order means "that column's default".
func normalizeSort(rawBy, rawOrder string) (by, order string) {
	switch rawBy {
	case sortByKey, sortBySize, sortBySyncedAt:
		by = rawBy
	default:
		by = defaultSort
	}
	switch strings.ToLower(strings.TrimSpace(rawOrder)) {
	case orderAsc:
		order = orderAsc
	case orderDesc:
		order = orderDesc
	default:
		order = defaultOrderFor(by)
	}
	return by, order
}

// sortItems orders items by the requested column and direction. Rows with no
// sync time (unsynced/syncing files that have no record yet) always sort last,
// whichever direction synced_at uses, and ties fall back to ascending key so
// paging stays deterministic across requests.
func sortItems(items []fileItem, by, order string) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if by == sortBySyncedAt {
			ea, eb := a.SyncedAt == "", b.SyncedAt == ""
			if ea != eb {
				return eb // empty goes last, not flipped by order
			}
		}
		if c := compareItems(a, b, by); c != 0 {
			if order == orderAsc {
				return c < 0
			}
			return c > 0
		}
		return a.Key < b.Key
	})
}

// compareItems returns -1/0/1 for a before b in ascending order of by.
//
// SyncedAt is safe to compare as text: recordToItem formats every timestamp as
// UTC RFC3339 with second precision (trailing "Z", no fractional digits), so
// lexical order equals chronological order.
func compareItems(a, b fileItem, by string) int {
	switch by {
	case sortBySize:
		switch {
		case a.Size < b.Size:
			return -1
		case a.Size > b.Size:
			return 1
		}
		return 0
	case sortBySyncedAt:
		return strings.Compare(a.SyncedAt, b.SyncedAt)
	default:
		return strings.Compare(a.Key, b.Key)
	}
}

func (w *WebServer) handleFiles(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(rw, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	cfg, st, _, ok := w.sup.Snapshot()
	if !ok {
		writeError(rw, http.StatusServiceUnavailable, "supervisor not running")
		return
	}

	q := r.URL.Query()
	state := q.Get("state")
	if state == "" {
		state = "all"
	}
	page := parseIntDefault(q.Get("page"), 1)
	if page < 1 {
		page = 1
	}
	pageSize := parseIntDefault(q.Get("page_size"), defaultPageSize)
	if pageSize < 1 {
		pageSize = defaultPageSize
	}
	if pageSize > maxPageSize {
		pageSize = maxPageSize
	}

	records, err := listRecords(st)
	if err != nil {
		writeError(rw, http.StatusInternalServerError, err.Error())
		return
	}
	items, err := buildFileItems(cfg, st, records)
	if err != nil {
		writeError(rw, http.StatusInternalServerError, err.Error())
		return
	}
	applyCloudStatus(cfg, items)
	applyInflight(items, w.sup.Inflight())

	filtered := filterItems(items, state, q.Get("q"))
	by, order := normalizeSort(q.Get("sort"), q.Get("order"))
	sortItems(filtered, by, order)

	resp := filesResponse{
		Items:    paginate(filtered, page, pageSize),
		Total:    len(filtered),
		Page:     page,
		PageSize: pageSize,
		Sort:     by,
		Order:    order,
	}
	writeJSON(rw, http.StatusOK, resp)
}

func filterItems(items []fileItem, state, query string) []fileItem {
	out := make([]fileItem, 0, len(items))
	q := strings.ToLower(strings.TrimSpace(query))
	for _, item := range items {
		if state != "all" && item.State != state {
			continue
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(item.Key), q) &&
			!strings.Contains(strings.ToLower(item.SrcPath), q) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func paginate(items []fileItem, page, pageSize int) []fileItem {
	start := (page - 1) * pageSize
	if start >= len(items) {
		return []fileItem{}
	}
	end := start + pageSize
	if end > len(items) {
		end = len(items)
	}
	return items[start:end]
}
