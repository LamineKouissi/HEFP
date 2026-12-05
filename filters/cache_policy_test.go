package filters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// okResponse fills res the way a connector would for a small 200 response.
func okResponse(res *http.Response, header http.Header) {
	const body = "hello"
	if header == nil {
		header = http.Header{}
	}
	res.StatusCode = http.StatusOK
	res.Header = header
	res.Body = io.NopCloser(strings.NewReader(body))
	res.ContentLength = int64(len(body))
}

func TestCacheMgrFilterPolicy(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		reqHeader   http.Header
		resHeader   http.Header
		resStatus   int
		resLength   int64
		wantLookup  bool
		wantStored  bool
		wantXCache  string
		lookupError error
	}{
		{
			name:       "GET 200 is looked up and stored",
			method:     http.MethodGet,
			wantLookup: true, wantStored: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:        "POST bypasses the cache entirely",
			method:      http.MethodPost,
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:        "request with credentials bypasses the cache",
			method:      http.MethodGet,
			reqHeader:   http.Header{"Authorization": []string{"Bearer token"}},
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "no-store response is served but not stored",
			method:     http.MethodGet,
			resHeader:  http.Header{"Cache-Control": []string{"max-age=60, no-store"}},
			wantLookup: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "private response is not stored",
			method:     http.MethodGet,
			resHeader:  http.Header{"Cache-Control": []string{"private"}},
			wantLookup: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "response that sets a cookie is not stored",
			method:     http.MethodGet,
			resHeader:  http.Header{"Set-Cookie": []string{"session=abc"}},
			wantLookup: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "response that varies on request headers is not stored",
			method:     http.MethodGet,
			resHeader:  http.Header{"Vary": []string{"Accept-Encoding"}},
			wantLookup: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "404 is not stored",
			method:     http.MethodGet,
			resStatus:  http.StatusNotFound,
			wantLookup: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "response of unknown length is not stored",
			method:     http.MethodGet,
			resLength:  -1,
			wantLookup: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "response over the size limit is not stored",
			method:     http.MethodGet,
			resLength:  maxCacheableBody + 1,
			wantLookup: true, wantXCache: "MISS",
			lookupError: ErrCacheMiss{"miss"},
		},
		{
			name:       "a failing cache does not fail the request",
			method:     http.MethodGet,
			wantLookup: true, wantStored: true, wantXCache: "MISS",
			lookupError: errors.New("redis is down"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var lookedUp, stored bool
			cs := &MockCacheService{
				getFunc: func(context.Context, *http.Request) (*http.Response, error) {
					lookedUp = true
					return nil, tt.lookupError
				},
				setFunc: func(context.Context, *http.Request, *http.Response, time.Duration) error {
					stored = true
					return nil
				},
			}
			next := &MockFilter{processFunc: func(_ context.Context, _ *http.Request, res *http.Response) error {
				okResponse(res, tt.resHeader)
				if tt.resStatus != 0 {
					res.StatusCode = tt.resStatus
				}
				if tt.resLength != 0 {
					res.ContentLength = tt.resLength
				}
				return nil
			}}
			cm := &cacheMgrFilter{cs: cs, nextFilter: next}

			req := httptest.NewRequest(tt.method, "http://example.com/resource", nil)
			for k, v := range tt.reqHeader {
				req.Header[k] = v
			}
			res := &http.Response{}

			if err := cm.Process(context.Background(), req, res); err != nil {
				t.Fatalf("Process() returned %v, want nil", err)
			}
			if lookedUp != tt.wantLookup {
				t.Errorf("cache looked up = %v, want %v", lookedUp, tt.wantLookup)
			}
			if stored != tt.wantStored {
				t.Errorf("response stored = %v, want %v", stored, tt.wantStored)
			}
			if got := res.Header.Get(CacheStatusHeader); got != tt.wantXCache {
				t.Errorf("%s = %q, want %q", CacheStatusHeader, got, tt.wantXCache)
			}
		})
	}
}

func TestCacheMgrFilterHitSkipsOrigin(t *testing.T) {
	cs := &MockCacheService{getFunc: func(context.Context, *http.Request) (*http.Response, error) {
		res := &http.Response{}
		okResponse(res, nil)
		return res, nil
	}}
	next := &MockFilter{processFunc: func(context.Context, *http.Request, *http.Response) error {
		t.Error("the origin was called on a cache hit")
		return nil
	}}
	cm := &cacheMgrFilter{cs: cs, nextFilter: next}

	res := &http.Response{}
	req := httptest.NewRequest(http.MethodGet, "http://example.com/resource", nil)
	if err := cm.Process(context.Background(), req, res); err != nil {
		t.Fatalf("Process() returned %v, want nil", err)
	}
	if got := res.Header.Get(CacheStatusHeader); got != "HIT" {
		t.Errorf("%s = %q, want HIT", CacheStatusHeader, got)
	}
}

// The headers a sender lists in Connection are hop-by-hop too. They can only
// be found while Connection is still present, so the order of removal matters.
func TestTransformerRemovesHeadersNamedByConnection(t *testing.T) {
	var seen http.Header
	next := &MockFilter{processFunc: func(_ context.Context, req *http.Request, res *http.Response) error {
		seen = req.Header.Clone()
		okResponse(res, http.Header{
			"Connection":     []string{"X-Upstream-Hop"},
			"X-Upstream-Hop": []string{"1"},
			"X-Kept":         []string{"1"},
		})
		return nil
	}}
	tr, err := NewHttpMsgTransformerFilter(next)
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	req.RemoteAddr = "203.0.113.7:51234"
	req.Header.Set("Connection", "X-Client-Hop, keep-alive")
	req.Header.Set("X-Client-Hop", "1")
	req.Header.Set("Keep-Alive", "timeout=5")
	req.Header.Set("X-End-To-End", "1")
	res := &http.Response{}

	if err := tr.Process(context.Background(), req, res); err != nil {
		t.Fatalf("Process() returned %v, want nil", err)
	}

	for _, h := range []string{"Connection", "X-Client-Hop", "Keep-Alive"} {
		if seen.Get(h) != "" {
			t.Errorf("request header %s reached the origin", h)
		}
	}
	if seen.Get("X-End-To-End") != "1" {
		t.Error("end-to-end request header was dropped")
	}
	if got := seen.Get("X-Forwarded-For"); got != "203.0.113.7" {
		t.Errorf("X-Forwarded-For = %q, want 203.0.113.7", got)
	}
	for _, h := range []string{"Connection", "X-Upstream-Hop"} {
		if res.Header.Get(h) != "" {
			t.Errorf("response header %s reached the client", h)
		}
	}
	if res.Header.Get("X-Kept") != "1" {
		t.Error("end-to-end response header was dropped")
	}
}

func TestTransformerPropagatesNextFilterError(t *testing.T) {
	want := errors.New("origin unreachable")
	next := &MockFilter{processFunc: func(context.Context, *http.Request, *http.Response) error {
		return want
	}}
	tr, _ := NewHttpMsgTransformerFilter(next)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	if err := tr.Process(context.Background(), req, &http.Response{}); !errors.Is(err, want) {
		t.Fatalf("Process() returned %v, want %v", err, want)
	}
}
