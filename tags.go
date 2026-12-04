package mxforwarder

import (
	"fmt"
	"math/rand"
	"regexp"
	"strings"
	"time"
)

var tagPattern = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

// ValidTag reports whether tag is a valid MX Forwarder tag (1–64 chars of a-z 0-9 . _ -).
func ValidTag(tag string) bool {
	return tagPattern.MatchString(tag)
}

func assertTag(tag, what string) error {
	if !ValidTag(tag) {
		return fmt.Errorf("invalid %s %q: 1-64 characters of a-z, 0-9, '.', '_' and '-'", what, tag)
	}
	return nil
}

// UniqueTag returns a unique valid tag with the given prefix, e.g. "signup-1q2w3e-4r5t6y".
// The prefix is lowercased and sanitised; pass "" for a prefix-less tag.
// The suffix is hex-encoded: timestamp (ms) + random 24-bit hex.
func UniqueTag(prefix string) string {
	ts := fmt.Sprintf("%x", time.Now().UnixMilli())
	rnd := fmt.Sprintf("%06x", rand.Int63()&0xffffff) //nolint:gosec // non-crypto, test tagging
	suffix := ts + "-" + rnd
	clean := sanitisePrefix(prefix)
	if clean == "" {
		return suffix
	}
	maxPrefix := 64 - len(suffix) - 1
	if maxPrefix <= 0 {
		return suffix
	}
	if len(clean) > maxPrefix {
		clean = clean[:maxPrefix]
	}
	return clean + "-" + suffix
}

func sanitisePrefix(p string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(p) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	s := b.String()
	s = strings.Trim(s, "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return s
}

// TagOfAddress extracts the tag from "local+tag@domain".
// Returns ("", false) when there is no plus-extension. The tag is lowercased.
func TagOfAddress(address string) (tag string, ok bool) {
	at := strings.LastIndex(address, "@")
	local := address
	if at >= 0 {
		local = address[:at]
	}
	plus := strings.Index(local, "+")
	if plus < 0 {
		return "", false
	}
	return strings.ToLower(local[plus+1:]), true
}
