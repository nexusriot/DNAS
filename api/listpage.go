package api

import (
	"net/http"
	"strconv"
)

// Paging for the list endpoints that are not indexed by height: /mempool,
// /names, /assets and an asset's holders.
//
// These were the only list endpoints without a bound, and each grows with
// something an outsider controls (a full mempool is thousands of transactions,
// and names and assets cost only a fee). They take the same parameters as the
// height-paged reads, with `from` meaning a position in the list instead of a
// height: ?from=OFFSET&limit=N, or ?last=N for the final N. The body stays a
// plain JSON array — what every existing client decodes — and the full length
// travels in the X-Total-Count header so a client knows when to stop.

// listPage resolves the paging parameters against a list of n entries,
// returning the half-open window [lo, hi). It writes the error itself and
// reports false on a malformed request.
func listPage(w http.ResponseWriter, r *http.Request, n int) (lo, hi int, ok bool) {
	q := r.URL.Query()
	limit := defaultPageLimit
	if v := q.Get("limit"); v != "" {
		x, err := strconv.Atoi(v)
		if err != nil || x < 1 {
			writeErr(w, http.StatusBadRequest, "limit must be a positive integer")
			return 0, 0, false
		}
		if limit = x; limit > maxPageLimit {
			limit = maxPageLimit
		}
	}
	if v := q.Get("last"); v != "" {
		if q.Get("from") != "" {
			writeErr(w, http.StatusBadRequest, "give either from or last, not both")
			return 0, 0, false
		}
		x, err := strconv.Atoi(v)
		if err != nil || x < 1 {
			writeErr(w, http.StatusBadRequest, "last must be a positive integer")
			return 0, 0, false
		}
		if x > maxPageLimit {
			x = maxPageLimit
		}
		if x > n {
			x = n
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(n))
		return n - x, n, true
	}
	if v := q.Get("from"); v != "" {
		x, err := strconv.Atoi(v)
		if err != nil || x < 0 {
			writeErr(w, http.StatusBadRequest, "from must be a non-negative position")
			return 0, 0, false
		}
		lo = x
	}
	if lo > n {
		lo = n
	}
	hi = lo + limit
	if hi > n {
		hi = n
	}
	w.Header().Set("X-Total-Count", strconv.Itoa(n))
	return lo, hi, true
}

// listQuery is the parameter set every list endpoint documents.
func listQuery() []param {
	return []param{
		queryParam("from", "integer", "position in the list to start at (0-based)"),
		queryParam("last", "integer", "return the final N entries instead"),
		queryParam("limit", "integer", "how many entries (bounded server-side); the total is in X-Total-Count"),
	}
}
