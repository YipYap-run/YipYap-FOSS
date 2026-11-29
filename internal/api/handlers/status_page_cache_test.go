package handlers

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type blockingBuild struct {
	builds  atomic.Int32
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newBlockingBuild() *blockingBuild {
	return &blockingBuild{started: make(chan struct{}), release: make(chan struct{})}
}

func (b *blockingBuild) build() renderedPage {
	n := b.builds.Add(1)
	b.once.Do(func() { close(b.started) })
	<-b.release
	return renderedPage{status: http.StatusOK, contentType: "text/html", body: []byte{byte('0' + n)}}
}

func TestStatusPageCacheBuildsOnceForConcurrentRequests(t *testing.T) {
	cache := NewStatusPageCache(time.Minute, time.Now)
	key := statusPageKey{format: "html", orgSlug: "acme", pageSlug: "status"}
	b := newBlockingBuild()

	var wg sync.WaitGroup
	pages := make([]renderedPage, 20)
	serve := func(i int) {
		defer wg.Done()
		pages[i] = cache.serve(key, b.build)
	}
	wg.Add(1)
	go serve(0)
	<-b.started
	for i := 1; i < len(pages); i++ {
		wg.Add(1)
		go serve(i)
	}
	time.Sleep(50 * time.Millisecond)
	close(b.release)
	wg.Wait()

	if got := b.builds.Load(); got != 1 {
		t.Fatalf("%d concurrent requests built the page %d times, want 1", len(pages), got)
	}
	for i, page := range pages {
		if string(page.body) != "1" {
			t.Fatalf("request %d got body %q, want the shared build", i, page.body)
		}
	}
}

func TestStatusPageCacheDropsABuildInvalidatedInFlight(t *testing.T) {
	cache := NewStatusPageCache(time.Minute, time.Now)
	key := statusPageKey{format: "html", orgSlug: "acme", pageSlug: "status"}
	b := newBlockingBuild()

	done := make(chan renderedPage)
	go func() { done <- cache.serve(key, b.build) }()
	<-b.started
	cache.ForgetOrg("acme")
	close(b.release)
	if page := <-done; string(page.body) != "1" {
		t.Fatalf("in-flight request got %q, want its own build", page.body)
	}

	if page := cache.serve(key, b.build); string(page.body) != "2" {
		t.Fatalf("request after the invalidation got %q, want a fresh build", page.body)
	}
	if page := cache.serve(key, b.build); string(page.body) != "2" {
		t.Fatalf("request after the fresh build got %q, want it served from the cache", page.body)
	}
	if got := b.builds.Load(); got != 2 {
		t.Fatalf("built %d times, want 2", got)
	}
}
