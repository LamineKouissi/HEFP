package routes

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"

	"github.com/LamineKouissi/HEFP/filters"
)

type HttpRoute struct {
	HttpFilterChaine filters.Filter
}

func NewHttpRoute(filterChaine filters.Filter) (*HttpRoute, error) {
	if filterChaine == nil {
		return nil, errors.New("nil filterChaine")
	}
	return &HttpRoute{HttpFilterChaine: filterChaine}, nil
}

func (h *HttpRoute) SetHttpFilterChaine(hfc filters.Filter) error {
	if hfc == nil {
		return errors.New("nil filterChaine")
	}
	h.HttpFilterChaine = hfc
	return nil
}

// HandleF runs a plain HTTP proxy request through the filter chain and writes
// the result to the client. A failure anywhere in the chain becomes a 502 or
// 504 for that one request; it never takes the proxy down.
func (h *HttpRoute) HandleF(ctx context.Context, w http.ResponseWriter, req *http.Request) {
	// A forward proxy is addressed with the absolute form of the request
	// target (RFC 9112, section 3.2.2). Anything else is a request for the
	// proxy itself, which serves no content.
	if !req.URL.IsAbs() {
		http.Error(w, "this is a forward proxy: the request target must be an absolute URI", http.StatusBadRequest)
		return
	}

	resp := &http.Response{}
	if err := h.HttpFilterChaine.Process(ctx, req, resp); err != nil {
		log.Printf("proxy %s %s: %v", req.Method, req.URL, err)
		status := upstreamErrorStatus(err)
		http.Error(w, http.StatusText(status), status)
		return
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}

	h.copyHeader(w.Header(), resp.Header)
	status := resp.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if resp.Body != nil {
		if _, err := io.Copy(w, resp.Body); err != nil {
			log.Printf("proxy %s %s: copy response body: %v", req.Method, req.URL, err)
		}
	}
}

// upstreamErrorStatus maps a failed upstream call to the status the client
// sees: 504 when the upstream did not answer in time, 502 for anything else.
func upstreamErrorStatus(err error) int {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func (hs *HttpRoute) copyHeader(dst, src http.Header) {
	for k, vv := range src {
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}
