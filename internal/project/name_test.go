package project

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
)

func TestDisambiguatedName(t *testing.T) {
	id := uuid.MustParse("1234abcd-0000-4000-8000-000000000000")
	if got := DisambiguatedName("  Demo  ", id); got != "Demo (1234abcd)" {
		t.Fatalf("short name: got %q", got)
	}
	long := strings.Repeat("网", MaxNameRunes)
	got := DisambiguatedName(long, id)
	if n := utf8.RuneCountInString(got); n != MaxNameRunes {
		t.Fatalf("long name must fit %d runes, got %d", MaxNameRunes, n)
	}
	if !utf8.ValidString(got) || !strings.HasSuffix(got, " (1234abcd)") {
		t.Fatalf("long name truncated badly: %q", got)
	}
}

func TestNameMatchSQLMatchesUniqueIndexExpression(t *testing.T) {
	if got := NameMatchSQL("p.name", "$2"); got != "lower(btrim(p.name)) = lower(btrim($2))" {
		t.Fatalf("unexpected predicate %q", got)
	}
}
