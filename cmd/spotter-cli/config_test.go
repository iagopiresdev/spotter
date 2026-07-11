package main

import (
	"strings"
	"testing"
)

func TestOpenDBRequiresExplicitDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "   ")
	db, err := openDB()
	if db != nil {
		_ = db.Close()
		t.Fatal("openDB returned a database without an explicit URL")
	}
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
		t.Fatalf("openDB error = %v", err)
	}
}
