package main

import "testing"

func TestBrowserCommandUsesVisiblePlatformBrowser(t *testing.T) {
	productURL := "https://www.pokemoncenter.com/product/699-85363/"
	tests := []struct {
		goos string
		want string
	}{
		{goos: "darwin", want: "open"},
		{goos: "linux", want: "xdg-open"},
		{goos: "windows", want: "rundll32"},
	}
	for _, test := range tests {
		t.Run(test.goos, func(t *testing.T) {
			name, args, err := browserCommand(test.goos, productURL)
			if err != nil {
				t.Fatalf("browserCommand: %v", err)
			}
			if name != test.want || args[len(args)-1] != productURL {
				t.Fatalf("browserCommand=%q %v", name, args)
			}
		})
	}
	if _, _, err := browserCommand("plan9", productURL); err == nil {
		t.Fatal("browserCommand accepted an unsupported platform")
	}
}

func TestValidateOfficialProductURLRejectsUntrustedDestinations(t *testing.T) {
	valid := "https://www.target.com/p/-/A-95120834"
	parsed, err := validateOfficialProductURL(valid)
	if err != nil || parsed.String() != valid {
		t.Fatalf("validateOfficialProductURL=%v, %v", parsed, err)
	}
	for _, rawURL := range []string{
		"http://www.target.com/p/-/A-95120834",
		"https://www.target.com.evil.invalid/item",
		"https://www.target.com:444/item",
		"https://operator@www.target.com/item",
		"not a URL",
	} {
		if _, err := validateOfficialProductURL(rawURL); err == nil {
			t.Fatalf("accepted untrusted URL %q", rawURL)
		}
	}
}
