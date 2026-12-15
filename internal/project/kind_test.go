package project

import (
	"strings"
	"testing"
)

func TestNormalizeKind(t *testing.T) {
	if got, err := NormalizeKind(""); err != nil || got != KindRepository {
		t.Fatalf("empty kind: got=%q err=%v", got, err)
	}
	if got, err := NormalizeKind("  SPACE "); err != nil || got != KindSpace {
		t.Fatalf("space kind: got=%q err=%v", got, err)
	}
	if got, err := NormalizeKind("repository"); err != nil || got != KindRepository {
		t.Fatalf("repository kind: got=%q err=%v", got, err)
	}
	if _, err := NormalizeKind("folder"); err == nil {
		t.Fatalf("expected error for invalid kind")
	}
}

func TestNormalizeDescriptionAndRelationNote(t *testing.T) {
	if got, err := NormalizeDescription("  LAN & Tailscale topology  "); err != nil || got != "LAN & Tailscale topology" {
		t.Fatalf("description: got=%q err=%v", got, err)
	}
	if _, err := NormalizeDescription(strings.Repeat("a", MaxDescriptionRunes+1)); err == nil {
		t.Fatalf("expected error for overly long description")
	}
	if got, err := NormalizeRelationNote("  depends on gateway  "); err != nil || got != "depends on gateway" {
		t.Fatalf("relation note: got=%q err=%v", got, err)
	}
	if _, err := NormalizeRelationNote(strings.Repeat("b", MaxRelationNoteRunes+1)); err == nil {
		t.Fatalf("expected error for overly long relation note")
	}
}
