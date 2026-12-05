package filters

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"
)

// maxCacheableBody bounds the size of a response the cache will hold. A
// response is buffered in memory before it is stored, so anything larger, or
// of unknown length, is passed through without being cached.
const maxCacheableBody = 1 << 20 // 1 MiB

// CacheStatusHeader reports whether a response came from the cache.
const CacheStatusHeader = "X-Cache"

type ErrCacheMiss struct {
	Msg string
}

func (e ErrCacheMiss) Error() string {
	return e.Msg
}

type CacheService interface {
	Get(ctx context.Context, req *http.Request) (*http.Response, error)
	Set(ctx context.Context, req *http.Request, res *http.Response, expr time.Duration) error
	Delete(ctx context.Context, req *http.Request) error
}

type cacheMgrFilter struct {
	cs         CacheService
	nextFilter Filter
}

func NewCacheMgrFilter(cacheSrvs CacheService) (*cacheMgrFilter, error) {
	if cacheSrvs == nil {
		return nil, errors.New("CacheService = <nil>")
	}
	return &cacheMgrFilter{cs: cacheSrvs}, nil
}

func (cm *cacheMgrFilter) SetNextFilter(f Filter) error {
	if f == nil {
		return errors.New("nextFilter = <nil>")
	}
	cm.nextFilter = f
	return nil
}

func (cm *cacheMgrFilter) SetCacheService(cacheSrvs CacheService) error {
	if cacheSrvs == nil {
		return errors.New("CacheService = <nil>")
	}
	cm.cs = cacheSrvs
	return nil
}

// Process serves the response from the cache when it can and from the next
// filter otherwise. The policy is a deliberately small subset of RFC 9111:
// only GET requests without credentials are looked up, and only complete 200
// responses that do not forbid storage are stored. A cache failure never
// fails the request; the proxy falls back to the origin.
func (cm *cacheMgrFilter) Process(ctx context.Context, req *http.Request, res *http.Response) error {
	if !cacheableRequest(req) {
		return cm.nextFilter.Process(ctx, req, res)
	}

	cachedRes, err := cm.cs.Get(ctx, req)
	if err == nil && cachedRes != nil {
		*res = *cachedRes
		setCacheStatus(res, "HIT")
		return nil
	}
	var miss ErrCacheMiss
	if err != nil && !errors.As(err, &miss) {
		log.Printf("cache lookup failed, serving from origin: %v", err)
	}

	if err := cm.nextFilter.Process(ctx, req, res); err != nil {
		return err
	}

	if cacheableResponse(res) {
		if err := cm.cs.Set(ctx, req, res, 0); err != nil {
			log.Printf("cache store failed: %v", err)
		}
	}
	setCacheStatus(res, "MISS")
	return nil
}

func cacheableRequest(req *http.Request) bool {
	if req == nil || req.Method != http.MethodGet {
		return false
	}
	// A shared cache must not reuse a response to an authenticated request
	// (RFC 9111, section 3.5).
	if req.Header.Get("Authorization") != "" {
		return false
	}
	return !hasCacheDirective(req.Header, "no-store")
}

func cacheableResponse(res *http.Response) bool {
	if res == nil || res.StatusCode != http.StatusOK {
		return false
	}
	if res.Body == nil || res.ContentLength < 0 || res.ContentLength > maxCacheableBody {
		return false
	}
	// A response that sets a cookie is specific to one client.
	if res.Header.Get("Set-Cookie") != "" {
		return false
	}
	// The cache key is the method and URL only. A response that varies on
	// request headers cannot be told apart under that key, so it is not
	// stored (RFC 9111, section 4.1).
	if res.Header.Get("Vary") != "" {
		return false
	}
	for _, d := range []string{"no-store", "private", "no-cache"} {
		if hasCacheDirective(res.Header, d) {
			return false
		}
	}
	return true
}

func hasCacheDirective(h http.Header, directive string) bool {
	for _, v := range h.Values("Cache-Control") {
		for _, d := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(d), directive) {
				return true
			}
		}
	}
	return false
}

func setCacheStatus(res *http.Response, status string) {
	if res.Header == nil {
		res.Header = make(http.Header)
	}
	res.Header.Set(CacheStatusHeader, status)
}
