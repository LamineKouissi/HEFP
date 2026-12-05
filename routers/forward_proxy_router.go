package routers

import (
	"errors"
	"net/http"

	"github.com/LamineKouissi/HEFP/routers/routes"
	"github.com/LamineKouissi/HEFP/util"
)

// ForwardProxyRouter sends CONNECT requests to the tunnelling route and every
// other method to the HTTP route with its filter chain.
type ForwardProxyRouter struct {
	httpsRoute routes.HttpsRoute
	httpRoute  routes.HttpRoute
}

func NewForwardProxyRouter(hsRoute routes.HttpsRoute, hRoute routes.HttpRoute) (*ForwardProxyRouter, error) {

	isEmpty, err := util.IsStructEmpty(hRoute)
	if err != nil || isEmpty {
		return nil, errors.New("invalid arg : HttpRoute")
	}

	return &ForwardProxyRouter{httpsRoute: hsRoute, httpRoute: hRoute}, nil
}

func (f *ForwardProxyRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The request's own context is cancelled when the client goes away, so
	// an abandoned request stops its upstream call.
	ctx := r.Context()
	switch r.Method {
	case http.MethodConnect:
		f.httpsRoute.HandleF(ctx, w, r)
	default:
		f.httpRoute.HandleF(ctx, w, r)
	}
}
