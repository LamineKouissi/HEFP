package routes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

type filterFunc func(ctx context.Context, req *http.Request, res *http.Response) error

func (f filterFunc) Process(ctx context.Context, req *http.Request, res *http.Response) error {
	return f(ctx, req, res)
}

func TestHttpRouteMapsChainErrorsToGatewayStatuses(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{"origin refused the connection", errors.New("connection refused"), http.StatusBadGateway},
		{"context deadline passed", fmt.Errorf("upstream: %w", context.DeadlineExceeded), http.StatusGatewayTimeout},
		{"network timeout", fmt.Errorf("upstream: %w", os.ErrDeadlineExceeded), http.StatusGatewayTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			route, err := NewHttpRoute(filterFunc(func(context.Context, *http.Request, *http.Response) error {
				return tt.err
			}))
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)

			route.HandleF(req.Context(), rec, req)

			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d", rec.Code, tt.want)
			}
		})
	}
}

// A chain that leaves the status unset still produces a valid response.
func TestHttpRouteDefaultsToStatusOK(t *testing.T) {
	route, _ := NewHttpRoute(filterFunc(func(context.Context, *http.Request, *http.Response) error {
		return nil
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)

	route.HandleF(req.Context(), rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}
