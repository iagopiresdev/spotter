package main

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"runtime"
)

var allowedProductHosts = map[string]struct{}{
	"www.pokemoncenter.com": {},
	"www.target.com":        {},
}

func openOfficialProductURL(ctx context.Context, rawURL string) error {
	parsed, err := validateOfficialProductURL(rawURL)
	if err != nil {
		return err
	}
	name, args, err := browserCommand(runtime.GOOS, parsed.String())
	if err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, name, args...).Run(); err != nil {
		return errors.New("handoff_open_failed")
	}
	return nil
}

func validateOfficialProductURL(rawURL string) (*url.URL, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Port() != "" {
		return nil, errors.New("handoff_open_invalid_url")
	}
	if _, allowed := allowedProductHosts[parsed.Hostname()]; !allowed {
		return nil, errors.New("handoff_open_invalid_url")
	}
	return parsed, nil
}

func browserCommand(goos, productURL string) (string, []string, error) {
	switch goos {
	case "darwin":
		return "open", []string{productURL}, nil
	case "linux":
		return "xdg-open", []string{productURL}, nil
	case "windows":
		return "rundll32", []string{"url.dll,FileProtocolHandler", productURL}, nil
	default:
		return "", nil, errors.New("handoff_open_unsupported_platform")
	}
}
