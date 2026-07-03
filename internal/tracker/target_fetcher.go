package tracker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"

	"github.com/iagopiresdev/spotter/internal/proxy"
	"github.com/iagopiresdev/spotter/pkg/target"
)

// TargetFetcher is the tracker.Fetcher adapter for the Target Redsky endpoint.
// It stitches the retailer-agnostic tracker to the retailer-specific parser.
type TargetFetcher struct {
	APIKey    string
	StoreID   string
	UserAgent string
}

// Fetch runs one Redsky call on the proxy's HTTP client, then folds the
// retailer-specific Stock into an Observation the tracker can persist.
func (t *TargetFetcher) Fetch(ctx context.Context, sku SKU, p *proxy.Proxy) (Observation, error) {
	client := p.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	stock, err := target.FetchStock(ctx, &target.DefaultFetcher{Client: client}, sku.ExternalID, t.StoreID, t.APIKey, t.UserAgent, randomHex(16))
	if err != nil {
		return Observation{}, err
	}
	status := "out_of_stock"
	if stock.AvailableOnline || stock.AvailableAtStore {
		status = "in_stock"
	}
	return Observation{
		Status:   status,
		PriceUSD: stock.PriceUSD,
		Raw:      stock.Raw,
	}, nil
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}
