package filters

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// Filter is one stage of the request pipeline. A filter reads or rewrites the
// request, hands it to the next stage, and reads or rewrites the response on
// the way back. The last stage is a connector, which performs the upstream
// call and has no next stage.
type Filter interface {
	Process(ctx context.Context, req *http.Request, res *http.Response) error
}

// HasNextFilter is implemented by every filter that is not a connector.
type HasNextFilter interface {
	SetNextFilter(f Filter) error
}

// ConstructFilterChain links the filters in the order given and terminates the
// chain with the connector. It returns the head of the chain.
func ConstructFilterChain(_ context.Context, chain []HasNextFilter, connector Filter) (Filter, error) {
	if connector == nil {
		return nil, errors.New("filter chain needs a connector")
	}
	head := connector
	for i := len(chain) - 1; i >= 0; i-- {
		f, ok := chain[i].(Filter)
		if !ok {
			return nil, fmt.Errorf("filter at position %d does not implement Filter", i)
		}
		if err := chain[i].SetNextFilter(head); err != nil {
			return nil, fmt.Errorf("link filter at position %d: %w", i, err)
		}
		head = f
	}
	return head, nil
}
