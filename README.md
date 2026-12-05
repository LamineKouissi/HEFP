# HEFP: Highly Extensible Forward Proxy

[![CI](https://github.com/LamineKouissi/HEFP/actions/workflows/ci.yml/badge.svg)](https://github.com/LamineKouissi/HEFP/actions/workflows/ci.yml)

A forward HTTP proxy written in Go on top of the standard library.
Plain HTTP requests pass through a chain of filters, and HTTPS is carried through `CONNECT` tunnels.
New behaviour is added by writing a filter, not by changing the proxy.

It is a learning project: small enough to read in one sitting, and strict about the parts of the HTTP specifications it does implement.

## What it does

- Forwards plain HTTP requests and rewrites them the way RFC 9110 asks a proxy to: hop-by-hop headers are removed in both directions, including the ones named by `Connection`, and the client address is appended to `X-Forwarded-For`.
- Tunnels HTTPS with `CONNECT`. The proxy relays bytes and never sees inside the TLS session.
- Caches `GET` responses in Redis, with a lifetime taken from `Cache-Control: max-age` or `Expires`. Each response carries `X-Cache: HIT` or `X-Cache: MISS`.
- Keeps serving when something fails: an unreachable origin costs that one request a `502`, and an unreachable Redis means requests are served from the origin.
- Shuts down gracefully on `SIGINT` or `SIGTERM`, waiting up to 15 seconds for in-flight requests.

## How a request flows

```mermaid
flowchart LR
    C[Client] --> L[Listener]
    L --> R{Router}
    R -- CONNECT --> T[Tunnel route]
    T <--> O1[Origin, raw TCP]
    R -- other methods --> F1[Cache filter]
    F1 --> F2[Message transformer]
    F2 --> F3[HTTPS connector]
    F3 --> O2[Origin]
    F1 <--> RD[(Redis)]
```

Every stage of the chain implements one interface:

```go
type Filter interface {
    Process(ctx context.Context, req *http.Request, res *http.Response) error
}
```

A filter reads or rewrites the request, calls the next filter, then reads or rewrites the response on the way back.
The last stage is a connector, which makes the upstream call.
`filters.ConstructFilterChain` links the stages, and `newRouter` in [main.go](main.go) shows the whole wiring in about thirty lines.

| Package | Role |
| --- | --- |
| `listeners` | The HTTP server, with or without TLS, and graceful shutdown |
| `routers`, `routers/routes` | Sends `CONNECT` to the tunnel route and everything else to the filter chain |
| `filters` | The `Filter` interface, the cache filter and the message transformer |
| `filters/connectors` | The connector that calls the origin |
| `adapters` | The Redis implementation of the cache |

## Run it

You need Go 1.20 or newer and, for caching, a Redis server.

```sh
make redis   # starts Redis in Docker, in its own terminal
make run     # starts the proxy on :7000
```

Then send requests through it:

```sh
curl -x http://localhost:7000 -I http://example.com/     # X-Cache: MISS
curl -x http://localhost:7000 -I http://example.com/     # X-Cache: HIT
curl -x http://localhost:7000 -I https://example.com/    # CONNECT tunnel
```

### Settings

Settings come from the environment. `make run` also loads a `.env` file when one exists; copy [.env.example](.env.example) to start.

| Variable | Default | Meaning |
| --- | --- | --- |
| `LISTEN_ADDR` | `:7000` | Address the proxy listens on |
| `TLS_SERVER` | empty | Path to a certificate file. Set it together with `TLS_KEY` to serve the proxy over TLS |
| `TLS_KEY` | empty | Path to the private key for `TLS_SERVER` |
| `REDIS_ADDR` | `localhost:6379` | Redis server used by the cache |
| `REDIS_USER` | empty | Redis username |
| `REDIS_PASSWORD` | empty | Redis password |
| `REDIS_DB` | `0` | Redis database number |

## Test it

```sh
make check   # go vet, gofmt check, and the tests with the race detector
make cover   # total statement coverage
make bench   # one GET through the proxy, from the origin and from the cache
```

The tests need nothing installed besides Go.
The Redis adapter is tested against [miniredis](https://github.com/alicebob/miniredis), and the end-to-end tests in [main_test.go](main_test.go) start the real router against `httptest` origins, including a TLS origin reached through a `CONNECT` tunnel.

## Design notes

**Hop-by-hop headers.**
A header named in `Connection` applies to one connection only, so the proxy must not forward it (RFC 9110, section 7.6.1).
Those names can only be read while `Connection` is still there, so the transformer removes the named headers first and the fixed hop-by-hop list second.

**What gets cached.**
The cache is a deliberately small subset of RFC 9111.
A request is looked up only if it is a `GET` without `Authorization` and without `Cache-Control: no-store`.
A response is stored only if it is a `200` with a known length of at most 1 MiB, and it has no `Set-Cookie`, no `Vary`, and none of `no-store`, `private` or `no-cache`.
The key is the method and the URL, which is why a response with `Vary` is not stored.
In Redis, the entry and its expiry are written in one transaction, so an entry can never be left behind without a lifetime.

**Failures stay local.**
A filter returns an error and leaves the response alone.
The route turns a failed chain into a `502`, or a `504` when the deadline passed.
A cache error is logged and the request goes to the origin.

**Timeouts and cancellation.**
Every upstream call carries the client request's context, so a client that goes away cancels its upstream call.
Dialling, the TLS handshake and waiting for response headers each have a timeout.
There is no overall write timeout, because tunnels and large downloads are legitimately long.

**Redirects.**
The proxy relays a redirect to the client and does not follow it.

**CONNECT.**
The tunnel route dials the target before taking over the client connection, so a target that is down gets a normal `502`.
The server stays on HTTP/1.1 when it serves TLS, because a tunnel needs the raw connection.

## Limits

- There is no access control. Anyone who can reach the proxy can use it to reach any host and port, so do not expose it to the internet.
- The cache does not revalidate (`ETag`, `If-Modified-Since`), does not add `Age`, and does not store responses that have `Vary`.
- There are no metrics, and logging is the standard `log` package.

## Not implemented yet

These exist in the tree as placeholders and are not wired into the proxy:

- `filters/auth.go`: an authentication filter.
- `filters/connectors/upstream_proxy_connector.go`: a connector that chains to another proxy.
- `config` and `adapters/json_conf_validator.go`: routes and filter chains loaded from a JSON file. Today the chain is built in code.

## License

[GPL-3.0](LICENSE)
