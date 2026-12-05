package connectors

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// HttpsConnector is the last stage of a filter chain: it sends the request to
// the origin server and copies the origin's response into res.
type HttpsConnector struct {
	client *http.Client
}

func (usc *HttpsConnector) Process(ctx context.Context, req *http.Request, res *http.Response) error {
	if req == nil || res == nil {
		return errors.New("HttpsConnector.Process: nil request or response")
	}
	trgtRes, err := usc.client.Do(req.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("upstream request failed: %w", err)
	}

	*res = *trgtRes
	return nil
}

func NewHttpsConnector() (*HttpsConnector, error) {
	rootCertPool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("read system certificates: %w", err)
	}
	if rootCertPool == nil {
		return nil, errors.New("read system certificates: rootCertPool == nil")
	}

	tr := &http.Transport{
		// The proxy itself never goes through another proxy, whatever the
		// environment says.
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSClientConfig: &tls.Config{
			RootCAs:    rootCertPool,
			MinVersion: tls.VersionTLS12,
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   32,
	}

	client := &http.Client{
		Transport: tr,
		// A proxy relays redirects to the client; it does not follow them.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &HttpsConnector{client: client}, nil
}
