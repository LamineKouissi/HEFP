package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LamineKouissi/HEFP/filters"
)

// memCache is an in-memory filters.CacheService, so these tests exercise the
// whole proxy without a Redis server.
type memCache struct {
	mu      sync.Mutex
	entries map[string]memEntry
}

type memEntry struct {
	status int
	header http.Header
	body   []byte
}

func newMemCache() *memCache { return &memCache{entries: map[string]memEntry{}} }

func (c *memCache) key(req *http.Request) string { return req.Method + " " + req.URL.String() }

func (c *memCache) Get(_ context.Context, req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	e, ok := c.entries[c.key(req)]
	c.mu.Unlock()
	if !ok {
		return nil, filters.ErrCacheMiss{Msg: "miss"}
	}
	return &http.Response{
		StatusCode:    e.status,
		Header:        e.header.Clone(),
		Body:          io.NopCloser(bytes.NewReader(e.body)),
		ContentLength: int64(len(e.body)),
	}, nil
}

func (c *memCache) Set(_ context.Context, req *http.Request, res *http.Response, _ time.Duration) error {
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	res.Body.Close()
	res.Body = io.NopCloser(bytes.NewReader(body))

	c.mu.Lock()
	c.entries[c.key(req)] = memEntry{status: res.StatusCode, header: res.Header.Clone(), body: body}
	c.mu.Unlock()
	return nil
}

func (c *memCache) Delete(_ context.Context, req *http.Request) error {
	c.mu.Lock()
	delete(c.entries, c.key(req))
	c.mu.Unlock()
	return nil
}

// startProxy runs the real router, wired exactly as main wires it, and
// returns a client that sends every request through it.
func startProxy(tb testing.TB, tlsCfg *tls.Config) (*httptest.Server, *http.Client) {
	tb.Helper()
	router, err := newRouter(context.Background(), newMemCache())
	if err != nil {
		tb.Fatalf("newRouter: %v", err)
	}
	proxy := httptest.NewServer(router)
	tb.Cleanup(proxy.Close)

	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		tb.Fatal(err)
	}
	transport := &http.Transport{
		Proxy:               http.ProxyURL(proxyURL),
		TLSClientConfig:     tlsCfg,
		MaxIdleConnsPerHost: 64,
	}
	tb.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return proxy, client
}

func readAll(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func TestProxyForwardsAndRewritesHeaders(t *testing.T) {
	var seen http.Header
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Origin", "yes")
		io.WriteString(w, "from origin")
	}))
	defer origin.Close()
	_, client := startProxy(t, nil)

	req, _ := http.NewRequest(http.MethodGet, origin.URL+"/page", nil)
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	req.Header.Set("X-End-To-End", "kept")
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET through proxy: %v", err)
	}
	if body := readAll(t, res); res.StatusCode != http.StatusOK || body != "from origin" {
		t.Fatalf("got %d %q, want 200 \"from origin\"", res.StatusCode, body)
	}
	if res.Header.Get("X-Origin") != "yes" {
		t.Error("origin response header did not reach the client")
	}
	if seen.Get("Proxy-Authorization") != "" {
		t.Error("Proxy-Authorization was forwarded to the origin")
	}
	if seen.Get("X-End-To-End") != "kept" {
		t.Error("end-to-end request header was dropped")
	}
	if got := seen.Get("X-Forwarded-For"); got != "127.0.0.1" {
		t.Errorf("X-Forwarded-For = %q, want 127.0.0.1", got)
	}
}

func TestProxyServesRepeatedGETFromCache(t *testing.T) {
	var hits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Cache-Control", "max-age=60")
		io.WriteString(w, "cacheable")
	}))
	defer origin.Close()
	_, client := startProxy(t, nil)

	for i, want := range []string{"MISS", "HIT", "HIT"} {
		res, err := client.Get(origin.URL + "/asset")
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if body := readAll(t, res); body != "cacheable" {
			t.Errorf("request %d: body = %q", i, body)
		}
		if got := res.Header.Get(filters.CacheStatusHeader); got != want {
			t.Errorf("request %d: %s = %q, want %q", i, filters.CacheStatusHeader, got, want)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("origin served %d requests, want 1", n)
	}
}

func TestProxyDoesNotCachePOST(t *testing.T) {
	var hits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		w.Write(bytes.ToUpper(body))
	}))
	defer origin.Close()
	_, client := startProxy(t, nil)

	for i := 0; i < 2; i++ {
		res, err := client.Post(origin.URL+"/submit", "text/plain", strings.NewReader("payload"))
		if err != nil {
			t.Fatalf("POST through proxy: %v", err)
		}
		if body := readAll(t, res); body != "PAYLOAD" {
			t.Errorf("body = %q, want PAYLOAD", body)
		}
	}
	if n := hits.Load(); n != 2 {
		t.Errorf("origin served %d requests, want 2", n)
	}
}

func TestProxyRelaysRedirectsInsteadOfFollowingThem(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer origin.Close()
	_, client := startProxy(t, nil)

	res, err := client.Get(origin.URL + "/start")
	if err != nil {
		t.Fatalf("GET through proxy: %v", err)
	}
	readAll(t, res)
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/elsewhere" {
		t.Errorf("got %d Location=%q, want 302 /elsewhere", res.StatusCode, res.Header.Get("Location"))
	}
}

// An origin that cannot be reached costs that one request a 502. It used to
// end the whole process.
func TestProxySurvivesUnreachableOrigin(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + l.Addr().String()
	l.Close()

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "alive")
	}))
	defer origin.Close()
	_, client := startProxy(t, nil)

	res, err := client.Get(dead + "/")
	if err != nil {
		t.Fatalf("GET to dead origin: %v", err)
	}
	readAll(t, res)
	if res.StatusCode != http.StatusBadGateway {
		t.Errorf("dead origin: status = %d, want 502", res.StatusCode)
	}

	res, err = client.Get(origin.URL + "/")
	if err != nil {
		t.Fatalf("GET after a failed request: %v", err)
	}
	if body := readAll(t, res); body != "alive" {
		t.Errorf("after a failed request: body = %q, want alive", body)
	}
}

func TestProxyRejectsRequestsAddressedToItself(t *testing.T) {
	proxy, _ := startProxy(t, nil)

	res, err := http.Get(proxy.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, res)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", res.StatusCode)
	}
}

func TestProxyTunnelsHTTPSWithCONNECT(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "over tls")
	}))
	defer origin.Close()

	pool := x509.NewCertPool()
	pool.AddCert(origin.Certificate())
	_, client := startProxy(t, &tls.Config{RootCAs: pool})

	for i := 0; i < 2; i++ {
		res, err := client.Get(origin.URL + "/secure")
		if err != nil {
			t.Fatalf("GET through tunnel: %v", err)
		}
		if body := readAll(t, res); body != "over tls" {
			t.Errorf("body = %q, want \"over tls\"", body)
		}
		// The proxy cannot see inside the tunnel, so it cannot have
		// added its cache header.
		if res.Header.Get(filters.CacheStatusHeader) != "" {
			t.Error("tunnelled response carries the proxy's cache header")
		}
	}
}

func TestProxyAnswers502WhenCONNECTTargetIsDown(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "https://" + l.Addr().String()
	l.Close()
	_, client := startProxy(t, nil)

	_, err = client.Get(dead + "/")
	if err == nil || !strings.Contains(err.Error(), "Bad Gateway") {
		t.Errorf("error = %v, want the proxy's 502 Bad Gateway", err)
	}
}

func BenchmarkProxyGET(b *testing.B) {
	payload := bytes.Repeat([]byte("x"), 1024)
	for _, bc := range []struct{ name, cacheControl string }{
		{"origin", "no-store"},
		{"cached", "max-age=60"},
	} {
		b.Run(bc.name, func(b *testing.B) {
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", bc.cacheControl)
				w.Write(payload)
			}))
			defer origin.Close()
			_, client := startProxy(b, nil)

			b.ReportAllocs()
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					res, err := client.Get(origin.URL + "/bench")
					if err != nil {
						b.Error(err)
						return
					}
					io.Copy(io.Discard, res.Body)
					res.Body.Close()
				}
			})
		})
	}
}
