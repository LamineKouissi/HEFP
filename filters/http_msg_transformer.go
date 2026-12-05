package filters

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
)

type HttpMsgTransformerFilter struct {
	nextFilter Filter
}

func NewHttpMsgTransformerFilter(nextF Filter) (*HttpMsgTransformerFilter, error) {
	if nextF == nil {
		return nil, errors.New("invalid input : nextFilter <nil>")
	}
	return &HttpMsgTransformerFilter{nextFilter: nextF}, nil
}

func (hmt *HttpMsgTransformerFilter) SetNextFilter(nextF Filter) error {
	if nextF == nil {
		return errors.New("invalid input : nextFilter <nil>")
	}
	hmt.nextFilter = nextF
	return nil
}

// Process rewrites the client's request into the request the proxy sends
// upstream, calls the next filter, then rewrites the upstream response into
// the response the proxy returns to the client.
func (hmt *HttpMsgTransformerFilter) Process(ctx context.Context, req *http.Request, res *http.Response) error {
	req, err := hmt.transformReqFromSourceToTarget(req)
	if err != nil {
		return fmt.Errorf("transform request: %w", err)
	}

	if err := hmt.nextFilter.Process(ctx, req, res); err != nil {
		return err
	}

	if _, err := hmt.transformResFromTargetToSource(res); err != nil {
		return fmt.Errorf("transform response: %w", err)
	}
	return nil
}

func (hmt *HttpMsgTransformerFilter) transformReqFromSourceToTarget(sourceReq *http.Request) (trgtReq *http.Request, trsfrmErr error) {
	if sourceReq == nil {
		return nil, errors.New("request is nil")
	}
	// An outgoing client request must not carry RequestURI.
	sourceReq.RequestURI = ""
	// The headers named by Connection have to be removed before Connection
	// itself is, otherwise there is nothing left to tell us which they were
	// (RFC 9110, section 7.6.1).
	hmt.removeConnectionHeaders(sourceReq.Header)
	hmt.removeHopHeaders(sourceReq.Header)

	if clientIP, _, err := net.SplitHostPort(sourceReq.RemoteAddr); err == nil {
		hmt.appendHostToXForwardHeader(sourceReq.Header, clientIP)
	}
	trgtReq = sourceReq
	return trgtReq, nil
}

func (hmt *HttpMsgTransformerFilter) transformResFromTargetToSource(targetRes *http.Response) (sourceRes *http.Response, trnsfrmError error) {
	if targetRes == nil {
		return nil, errors.New("response is nil")
	}
	if targetRes.Header == nil {
		targetRes.Header = make(http.Header)
	}
	hmt.removeConnectionHeaders(targetRes.Header)
	hmt.removeHopHeaders(targetRes.Header)
	sourceRes = targetRes
	return sourceRes, nil
}

func (hmt *HttpMsgTransformerFilter) removeHopHeaders(header http.Header) {
	var hopHeaders = []string{
		"Connection",
		"Proxy-Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Te",      // canonicalized version of "TE"
		"Trailer", // spelling per https://www.rfc-editor.org/errata_search.php?eid=4522
		"Transfer-Encoding",
		"Upgrade",
	}
	for _, h := range hopHeaders {
		header.Del(h)
	}
}

func (hmt *HttpMsgTransformerFilter) removeConnectionHeaders(h http.Header) {
	for _, f := range h["Connection"] {
		for _, sf := range strings.Split(f, ",") {
			if sf = strings.TrimSpace(sf); sf != "" {
				h.Del(sf)
			}
		}
	}
}

func (hmt *HttpMsgTransformerFilter) appendHostToXForwardHeader(header http.Header, host string) {
	if prior, ok := header["X-Forwarded-For"]; ok {
		host = strings.Join(prior, ", ") + ", " + host
	}
	header.Set("X-Forwarded-For", host)
}
