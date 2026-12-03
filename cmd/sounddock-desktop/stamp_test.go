package main

import (
	"strings"
	"testing"
)

// The server overwrites this exact slot (internal/httpapi/desktop.go).
func TestStampSlot(t *testing.T) {
	want := "SDDESKTOP-SERVER:" + strings.Repeat("#", 512)
	if serverStamp != want {
		t.Fatal("serverStamp must be the marker followed by 512 # characters")
	}
	if stampedServer() != "" {
		t.Fatal("an unstamped build has no server")
	}
}
