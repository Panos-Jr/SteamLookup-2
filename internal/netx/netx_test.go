package netx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCacheRetryAndStale(t *testing.T) {
	var hits, mode atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if mode.Load() == 1 || mode.Load() == 0 && n == 1 {
			w.WriteHeader(503)
			return
		}
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}))
	defer s.Close()
	c := New(t.TempDir())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if b, _, err := c.Get(context.Background(), Request{URL: s.URL, TTL: time.Hour}); err != nil || string(b) != "ok" {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := hits.Load(); n != 2 { // one failure, one retry, shared by all eight
		t.Errorf("%d requests", n)
	}
	mode.Store(1)
	if _, m, err := c.Get(context.Background(), Request{URL: s.URL, TTL: time.Hour, Force: true}); err != nil || !m.Stale {
		t.Errorf("want saved copy when the source is down: %+v %v", m, err)
	}
}
