package listeners

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"
)

// Listener accepts client connections for the proxy, with or without TLS.
type Listener struct {
	address string
	useTLS  bool
	server  *http.Server
}

// TLSListener is the previous name of Listener.
type TLSListener = Listener

// NewListener returns a plain-text listener. Use it for local development or
// behind something that already terminates TLS.
func NewListener(adrs string, router http.Handler) (*Listener, error) {
	if router == nil {
		return nil, errors.New("listener needs a handler")
	}
	return &Listener{address: adrs, server: newServer(adrs, router)}, nil
}

// NewTLSListener returns a listener that terminates TLS with the given
// certificate and key files.
func NewTLSListener(_ context.Context, adrs string, router http.Handler, crtFilePath string, keyFilePath string) (*Listener, error) {
	if router == nil {
		return nil, errors.New("listener needs a handler")
	}
	cert, err := tls.LoadX509KeyPair(crtFilePath, keyFilePath)
	if err != nil {
		return nil, fmt.Errorf("load X509 key pair: %w", err)
	}

	srv := newServer(adrs, router)
	srv.TLSConfig = &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}
	// CONNECT tunnelling takes over the raw connection, which HTTP/2 does
	// not allow. An empty, non-nil map keeps the server on HTTP/1.1.
	srv.TLSNextProto = map[string]func(*http.Server, *tls.Conn, http.Handler){}

	return &Listener{address: adrs, useTLS: true, server: srv}, nil
}

func newServer(adrs string, router http.Handler) *http.Server {
	return &http.Server{
		Addr:    adrs,
		Handler: router,
		// Bounds how long a client may take to send its request headers.
		// There is no write timeout: tunnels and large downloads are
		// legitimately long-lived.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
}

// Listen serves until Shutdown is called. It returns nil after a clean
// shutdown and the underlying error otherwise.
func (l *Listener) Listen() error {
	var err error
	if l.useTLS {
		log.Printf("proxy listening on %s (TLS)", l.address)
		err = l.server.ListenAndServeTLS("", "")
	} else {
		log.Printf("proxy listening on %s", l.address)
		err = l.server.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown stops accepting connections and waits for in-flight requests to
// finish, or for ctx to expire. Hijacked CONNECT tunnels are not tracked by
// net/http and end when either side closes them.
func (l *Listener) Shutdown(ctx context.Context) error {
	return l.server.Shutdown(ctx)
}
