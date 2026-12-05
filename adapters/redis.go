package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LamineKouissi/HEFP/filters"
	"github.com/LamineKouissi/HEFP/util"
	"github.com/redis/go-redis/v9"
)

type redisCacheAdapter struct {
	client *redis.Client
}

// NewRedisCacheAdapter returns a cache backed by the Redis server at addr.
// DBnum is the logical database number; an empty string means database 0.
func NewRedisCacheAdapter(addr, usr, pass, DBnum string) (*redisCacheAdapter, error) {
	if addr == "" {
		return nil, errors.New("redis address is empty")
	}
	db := 0
	if DBnum != "" {
		n, err := strconv.Atoi(DBnum)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid redis database number %q", DBnum)
		}
		db = n
	}
	cl := redis.NewClient(&redis.Options{Addr: addr, Username: usr, Password: pass, DB: db})
	return &redisCacheAdapter{client: cl}, nil
}

func (r *redisCacheAdapter) GetClient() (*redis.Client, error) {
	return r.client, nil
}

type cachedBody []byte

func (cb cachedBody) MarshalBinary() ([]byte, error) {
	return cb, nil
}

type cacheHttpResponse struct {
	Status     string `redis:"status"`
	StatusCode int    `redis:"status_code"`
	Proto      string `redis:"proto"`
	ProtoMajor int    `redis:"proto_major"`
	ProtoMinor int    `redis:"proto_minor"`
	HeaderJSON string `redis:"header"`
	Body       []byte `redis:"body"`
}

// Get returns the stored response for req, or filters.ErrCacheMiss when
// there is none.
func (r *redisCacheAdapter) Get(ctx context.Context, req *http.Request) (*http.Response, error) {
	k, err := r.getKey(req)
	if err != nil {
		return nil, err
	}

	var cachedRes cacheHttpResponse
	if err := r.client.HGetAll(ctx, k).Scan(&cachedRes); err != nil {
		if errors.Is(err, redis.Nil) {
			return nil, filters.ErrCacheMiss{Msg: "key does not exist"}
		}
		return nil, errors.Join(errors.New("redis Get() failed"), err)
	}

	// HGETALL on a missing key returns an empty hash, not an error.
	isEmpty, err := util.IsStructEmpty(cachedRes)
	if err != nil {
		return nil, err
	}
	if isEmpty {
		return nil, filters.ErrCacheMiss{Msg: "key does not exist"}
	}

	return r.getHttpRes(cachedRes)
}

// Set stores res under the key derived from req. With expr == 0 the lifetime
// comes from the response's own caching headers; a response that may not be
// stored, or is already stale, is skipped without error.
func (r *redisCacheAdapter) Set(ctx context.Context, req *http.Request, res *http.Response, expr time.Duration) error {
	if res == nil {
		return errors.New("Set(*http.Response = nil)")
	}
	k, err := r.getKey(req)
	if err != nil {
		return err
	}

	if expr == 0 {
		expr, err = r.getExprDur(res)
		if err != nil {
			return err
		}
	}
	if expr <= 0 {
		return nil
	}

	cacheHttpRes, err := r.getCacheHttpRes(res)
	if err != nil {
		return err
	}

	// The three commands run as one transaction: the old entry is dropped so
	// no stale field survives, and the expiry is set after the hash exists.
	// EXPIRE on a key that does not exist yet is a no-op, which would leave
	// the entry in the cache for ever.
	_, err = r.client.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.Del(ctx, k)
		p.HSet(ctx, k, cacheHttpRes)
		p.Expire(ctx, k, expr)
		return nil
	})
	if err != nil {
		return errors.Join(errors.New("redis Set(...) failed"), err)
	}
	return nil
}

// Delete removes the stored response for req. Deleting a missing key is not
// an error.
func (r *redisCacheAdapter) Delete(ctx context.Context, req *http.Request) error {
	k, err := r.getKey(req)
	if err != nil {
		return err
	}
	if err := r.client.Del(ctx, k).Err(); err != nil {
		return errors.Join(errors.New("redis Delete() failed"), err)
	}
	return nil
}

func (cm *redisCacheAdapter) getKey(req *http.Request) (string, error) {
	if req == nil {
		return "", errors.New("getKey(*http.Request = nil)")
	}
	k := "cache:" + req.Method + ":" + req.URL.String()
	return k, nil
}

func (cm *redisCacheAdapter) getCacheHttpRes(res *http.Response) (*cacheHttpResponse, error) {
	var body []byte
	if res.Body != nil {
		b, err := io.ReadAll(res.Body)
		if err != nil {
			return nil, err
		}
		res.Body.Close()
		body = b
	}
	// Reset the response body so it can be read again
	res.Body = io.NopCloser(bytes.NewReader(body))
	jsonFormatHeader, err := headerToJSON(res.Header)
	if err != nil {
		return nil, err
	}

	resToBeCached := cacheHttpResponse{
		Status:     res.Status,
		StatusCode: res.StatusCode,
		Proto:      res.Proto,
		ProtoMajor: res.ProtoMajor,
		ProtoMinor: res.ProtoMinor,
		HeaderJSON: jsonFormatHeader,
		Body:       body,
	}
	return &resToBeCached, nil
}

func headerToJSON(header http.Header) (string, error) {
	if header == nil {
		return "{}", nil
	}

	// Create a map to hold the header data
	headerMap := make(map[string][]string)

	// Copy the header data into the map
	for key, values := range header {
		headerMap[key] = values
	}

	// Marshal the map to JSON
	jsonBytes, err := json.Marshal(headerMap)
	if err != nil {
		return "", err
	}

	return string(jsonBytes), nil
}

// getExprDur returns how long res may be kept. Zero means "do not store".
func (cm *redisCacheAdapter) getExprDur(res *http.Response) (time.Duration, error) {
	if res == nil {
		return 0, errors.New("getExprDur(*http.Response = nil)")
	}

	// Check for Cache-Control header
	cacheControl := res.Header.Get("Cache-Control")
	if cacheControl != "" {
		for _, d := range strings.Split(cacheControl, ",") {
			switch strings.ToLower(strings.TrimSpace(d)) {
			case "no-store", "private", "no-cache", "max-age=0":
				return 0, nil // Do not cache
			}
		}
		if maxAge := cm.extractMaxAge(cacheControl); maxAge > 0 {
			return time.Duration(maxAge) * time.Second, nil
		}
	}

	// Check for Expires header
	expires := res.Header.Get("Expires")
	if expires != "" {
		expiresTime, err := http.ParseTime(expires)
		if err != nil {
			// Be lenient with senders that name a zone other than GMT.
			expiresTime, err = time.Parse(time.RFC1123, expires)
		}
		if err == nil {
			return time.Until(expiresTime), nil
		}
	}

	// Default expiration
	return 5 * time.Minute, nil
}

// Helper function to extract max-age from Cache-Control header
func (cm *redisCacheAdapter) extractMaxAge(cacheControl string) int {
	// This is a simplified version. A real implementation would need to handle
	// multiple directives and quoted strings.
	if maxAgeIndex := bytes.Index([]byte(cacheControl), []byte("max-age=")); maxAgeIndex != -1 {
		maxAgeStr := cacheControl[maxAgeIndex+8:]
		if commaIndex := bytes.IndexByte([]byte(maxAgeStr), ','); commaIndex != -1 {
			maxAgeStr = maxAgeStr[:commaIndex]
		}
		if maxAge, err := strconv.Atoi(maxAgeStr); err == nil {
			return maxAge
		}
	}
	return 0
}

func (cm *redisCacheAdapter) getHttpRes(cacheHttpRes cacheHttpResponse) (*http.Response, error) {
	header, err := JSONToHeader(cacheHttpRes.HeaderJSON)
	if err != nil {

		return nil, err
	}

	return &http.Response{
		Status:        cacheHttpRes.Status,
		StatusCode:    cacheHttpRes.StatusCode,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(cacheHttpRes.Body)),
		Proto:         cacheHttpRes.Proto,
		ProtoMajor:    cacheHttpRes.ProtoMajor,
		ProtoMinor:    cacheHttpRes.ProtoMinor,
		ContentLength: int64(len(cacheHttpRes.Body)),
	}, nil
}

func JSONToHeader(stringStringJSON string) (http.Header, error) {
	var header http.Header
	err := json.Unmarshal([]byte(stringStringJSON), &header)
	if err != nil {
		return nil, err
	}
	return header, nil

}
