package retailer

import "testing"

func TestProductURLUsesOfficialRetailerPages(t *testing.T) {
	tests := []struct {
		retailer string
		sku      string
		want     string
	}{
		{
			retailer: "pokemoncenter_us",
			sku:      "699-85363",
			want:     "https://www.pokemoncenter.com/product/699-85363/",
		},
		{
			retailer: "target",
			sku:      "95120834",
			want:     "https://www.target.com/p/-/A-95120834",
		},
	}
	for _, test := range tests {
		t.Run(test.retailer, func(t *testing.T) {
			got, err := ProductURL(test.retailer, test.sku)
			if err != nil {
				t.Fatalf("ProductURL: %v", err)
			}
			if got != test.want {
				t.Fatalf("ProductURL=%q, want %q", got, test.want)
			}
		})
	}
}

func TestProductURLRejectsUnsupportedRetailersAndInvalidSKUs(t *testing.T) {
	for _, test := range []struct {
		retailer string
		sku      string
	}{
		{retailer: "example", sku: "123"},
		{retailer: "pokemoncenter_us", sku: "bad/sku"},
		{retailer: "target", sku: "not-a-tcin"},
	} {
		if _, err := ProductURL(test.retailer, test.sku); err == nil {
			t.Fatalf("ProductURL(%q, %q) accepted invalid input", test.retailer, test.sku)
		}
	}
}
