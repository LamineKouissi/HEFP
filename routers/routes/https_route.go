package routes

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"time"
)

// HttpsRoute serves CONNECT: it opens a TCP connection to the requested host
// and relays bytes in both directions without looking at them, which is how
// a forward proxy carries TLS traffic it cannot read.
type HttpsRoute struct {
	dialTimeout time.Duration
}

func NewHttspRoute() (*HttpsRoute, error) {
	return &HttpsRoute{dialTimeout: 10 * time.Second}, nil
}

func (hs *HttpsRoute) HandleF(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "tunnelling is not supported on this connection", http.StatusInternalServerError)
		return
	}

	dialer := net.Dialer{Timeout: hs.dialTimeout}
	destConn, err := dialer.DialContext(ctx, "tcp", r.Host)
	if err != nil {
		log.Printf("CONNECT %s: %v", r.Host, err)
		status := upstreamErrorStatus(err)
		http.Error(w, http.StatusText(status), status)
		return
	}

	clientConn, clientBuf, err := hijacker.Hijack()
	if err != nil {
		destConn.Close()
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	// From here on the connection is ours: net/http will not write to it.
	if _, err := clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		clientConn.Close()
		destConn.Close()
		return
	}

	// Either side closing ends the tunnel for both. The client side is read
	// through clientBuf because net/http may already have buffered bytes the
	// client sent right after its CONNECT request.
	var once sync.Once
	closeBoth := func() {
		clientConn.Close()
		destConn.Close()
	}
	go hs.transfer(destConn, clientBuf, &once, closeBoth)
	go hs.transfer(clientConn, destConn, &once, closeBoth)
}

func (hs *HttpsRoute) transfer(destination io.Writer, source io.Reader, once *sync.Once, closeBoth func()) {
	io.Copy(destination, source)
	once.Do(closeBoth)
}
