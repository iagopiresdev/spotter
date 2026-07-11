// Package retailer owns small cross-retailer presentation helpers.
package retailer

import (
	"fmt"

	"github.com/iagopiresdev/spotter/pkg/pokemoncenter"
	"github.com/iagopiresdev/spotter/pkg/target"
)

// ProductURL returns the official public product page for a supported SKU.
func ProductURL(retailer, externalSKU string) (string, error) {
	switch retailer {
	case "pokemoncenter_us":
		return pokemoncenter.ProductURL(externalSKU)
	case "target":
		return target.ProductURL(externalSKU)
	default:
		return "", fmt.Errorf("unsupported retailer %q", retailer)
	}
}
