package handlers

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	chimw "github.com/go-chi/chi/v5/middleware"
	"golang.org/x/sync/singleflight"

	"github.com/YipYap-run/YipYap-FOSS/internal/api/middleware"
	"github.com/YipYap-run/YipYap-FOSS/internal/store"
)

const StatusPageCacheTTL = 30 * time.Second

type renderedPage struct {
	status      int
	contentType string
	body        []byte
}

func (p renderedPage) write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", p.contentType)
	w.WriteHeader(p.status)
	_, _ = w.Write(p.body)
}

type statusPageKey struct {
	format   string
	orgSlug  string
	pageSlug string
}

func (k statusPageKey) flightKey(generation uint64) string {
	return strconv.FormatUint(generation, 10) + "\x00" + k.format + "\x00" + k.orgSlug + "\x00" + k.pageSlug
}

type cachedPage struct {
	page    renderedPage
	expires time.Time
}

type StatusPageCache struct {
	ttl        time.Duration
	now        func() time.Time
	mu         sync.Mutex
	generation uint64
	entries    map[statusPageKey]cachedPage
	flights    singleflight.Group
}

func NewStatusPageCache(ttl time.Duration, now func() time.Time) *StatusPageCache {
	return &StatusPageCache{ttl: ttl, now: now, entries: map[statusPageKey]cachedPage{}}
}

func (c *StatusPageCache) ForgetOrg(orgSlug string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	for key := range c.entries {
		if key.orgSlug == orgSlug {
			delete(c.entries, key)
		}
	}
}

func (c *StatusPageCache) ForgetOrgOnWrite(s store.Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			if r.Method == http.MethodGet || r.Method == http.MethodHead || ww.Status() >= http.StatusBadRequest {
				return
			}
			c.forgetClaimedOrg(r, s)
		})
	}
}

func (c *StatusPageCache) forgetClaimedOrg(r *http.Request, s store.Store) {
	claims := middleware.GetClaims(r.Context())
	if c == nil || claims == nil || claims.OrgID == "" {
		return
	}
	org, err := middleware.RequestOrg(r.Context(), s, claims.OrgID)
	if err != nil {
		c.forgetAll()
		return
	}
	c.ForgetOrg(org.Slug)
}

func (c *StatusPageCache) forgetAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	clear(c.entries)
}

func (c *StatusPageCache) serve(key statusPageKey, build func() renderedPage) renderedPage {
	if c == nil {
		return build()
	}
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok && c.now().Before(entry.expires) {
		c.mu.Unlock()
		return entry.page
	}
	generation := c.generation
	c.mu.Unlock()

	shared, _, _ := c.flights.Do(key.flightKey(generation), func() (any, error) {
		page := build()
		c.store(key, generation, page)
		return page, nil
	})
	return shared.(renderedPage)
}

func (c *StatusPageCache) store(key statusPageKey, generation uint64, page renderedPage) {
	if page.status != http.StatusOK {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation {
		return
	}
	now := c.now()
	for k, entry := range c.entries {
		if !now.Before(entry.expires) {
			delete(c.entries, k)
		}
	}
	c.entries[key] = cachedPage{page: page, expires: now.Add(c.ttl)}
}
