package project

import (
	"strings"
	"unicode/utf8"

	"engram/internal/apperror"
)

const (
	KindRepository = "repository"
	KindSpace      = "space"

	MaxDescriptionRunes  = 500
	MaxRelationNoteRunes = 300
)

// NormalizeKind validates and normalizes a project kind; empty defaults to repository.
func NormalizeKind(raw string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(raw))
	if k == "" {
		return KindRepository, nil
	}
	switch k {
	case KindRepository, KindSpace:
		return k, nil
	default:
		return "", apperror.New(apperror.CodeInvalidArgument, "kind must be 'repository' or 'space'")
	}
}

// NormalizeDescription trims and validates a project/space description.
func NormalizeDescription(raw string) (string, error) {
	d := strings.TrimSpace(raw)
	if utf8.RuneCountInString(d) > MaxDescriptionRunes {
		return "", apperror.New(apperror.CodeInvalidArgument, "description must be <= 500 characters")
	}
	return d, nil
}

// NormalizeRelationNote trims and validates a link relation note.
func NormalizeRelationNote(raw string) (string, error) {
	n := strings.TrimSpace(raw)
	if utf8.RuneCountInString(n) > MaxRelationNoteRunes {
		return "", apperror.New(apperror.CodeInvalidArgument, "relation_note must be <= 300 characters")
	}
	return n, nil
}
