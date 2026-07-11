package main

import (
	"io"
	"os"
	"strings"
)

const maxTelegramTokenFileBytes = int64(4 << 10)

type relayDomainError struct {
	code string
}

func (e *relayDomainError) Error() string       { return "alert relay failed: " + e.code }
func (e *relayDomainError) FailureCode() string { return e.code }

func relayError(code string) error {
	return &relayDomainError{code: code}
}

func readTelegramToken(path string) (string, error) {
	if path == "" {
		return "", relayError("alert_telegram_token_file_missing")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", relayError("alert_telegram_token_file_unavailable")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", relayError("alert_telegram_token_file_unavailable")
	}
	if !info.Mode().IsRegular() {
		return "", relayError("alert_telegram_token_file_not_regular")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", relayError("alert_telegram_token_file_permissions")
	}
	if info.Size() > maxTelegramTokenFileBytes {
		return "", relayError("alert_telegram_token_file_too_large")
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxTelegramTokenFileBytes+1))
	if err != nil {
		return "", relayError("alert_telegram_token_file_unavailable")
	}
	if int64(len(raw)) > maxTelegramTokenFileBytes {
		return "", relayError("alert_telegram_token_file_too_large")
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", relayError("alert_telegram_token_file_empty")
	}
	for _, char := range token {
		if !telegramTokenCharacter(char) {
			return "", relayError("alert_telegram_token_invalid")
		}
	}
	return token, nil
}

func telegramTokenCharacter(char rune) bool {
	return char >= 'a' && char <= 'z' ||
		char >= 'A' && char <= 'Z' ||
		char >= '0' && char <= '9' ||
		char == ':' || char == '_' || char == '-'
}
