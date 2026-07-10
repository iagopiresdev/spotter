package tracker

import (
	"context"
	"errors"
	"fmt"

	"github.com/iagopiresdev/spotter/internal/proxy"
)

// RouterFetcher delegates each SKU to the adapter registered for its retailer.
type RouterFetcher struct {
	byRetailer map[string]Fetcher
}

// NewRouterFetcher validates and copies the retailer adapter map.
func NewRouterFetcher(fetchers map[string]Fetcher) (*RouterFetcher, error) {
	if len(fetchers) == 0 {
		return nil, errors.New("tracker: retailer router requires at least one fetcher")
	}
	copyOf := make(map[string]Fetcher, len(fetchers))
	for retailer, fetcher := range fetchers {
		if retailer == "" {
			return nil, errors.New("tracker: retailer router contains an empty retailer")
		}
		if fetcher == nil {
			return nil, fmt.Errorf("tracker: retailer router has nil fetcher for %s", retailer)
		}
		copyOf[retailer] = fetcher
	}
	return &RouterFetcher{byRetailer: copyOf}, nil
}

// Fetch routes the observation request by the SKU's canonical retailer slug.
func (r *RouterFetcher) Fetch(ctx context.Context, sku SKU, reservation *proxy.Proxy) (Observation, error) {
	if r == nil {
		return Observation{}, errors.New("tracker: nil retailer router")
	}
	fetcher, ok := r.byRetailer[sku.Retailer]
	if !ok {
		return Observation{}, fmt.Errorf("tracker: unsupported retailer %q", sku.Retailer)
	}
	return fetcher.Fetch(ctx, sku, reservation)
}
