package mxforwarder

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// GetCode returns the best OTP-like code from an email.
// If pattern is non-nil, it first looks for an extracted code matching it, then falls
// back to searching the subject and text body. When the pattern has a capture group,
// group 1 is returned when it participated; otherwise the whole match is returned.
// Returns an error when no code is found.
func GetCode(email *Email, pattern *regexp.Regexp) (string, error) {
	if pattern == nil {
		if len(email.Codes) > 0 {
			return email.Codes[0], nil
		}
		return "", fmt.Errorf("no code found in email %s (subject %s)", email.ID, describeSubject(email))
	}

	// Look for an extracted code that matches.
	for _, c := range email.Codes {
		if pattern.MatchString(c) {
			return c, nil
		}
	}

	// Fall back to subject and text body.
	for _, text := range []*string{email.Subject, email.TextBody} {
		if text == nil {
			continue
		}
		idx := pattern.FindStringSubmatchIndex(*text)
		if idx == nil {
			continue
		}
		// Return group 1 only when it participated (index != -1).
		if len(idx) >= 4 && idx[2] >= 0 {
			return (*text)[idx[2]:idx[3]], nil
		}
		return (*text)[idx[0]:idx[1]], nil
	}
	return "", fmt.Errorf("no code matching %s in email %s (subject %s)", pattern, email.ID, describeSubject(email))
}

// LinkMatch specifies which link to find with GetLink.
// Fields combine with AND. Zero-value means "no constraint" on that field.
// URL = contains, URLPattern = regexp, Text = case-insensitive contains, TextPattern = regexp.
type LinkMatch struct {
	Kind        string
	URL         string         // substring that the URL must contain
	URLPattern  *regexp.Regexp // regexp tested on the URL
	Text        string         // case-insensitive substring that the anchor text must contain
	TextPattern *regexp.Regexp // regexp tested on the anchor text
	Action      *bool          // nil = no constraint
}

// GetLink returns the URL of the first link in email that matches match.
// Called with no match argument, it returns the first action link (verify, sign-in, reset, invite).
// Returns an error when no link matches.
func GetLink(email *Email, match ...LinkMatch) (string, error) {
	var m LinkMatch
	if len(match) > 0 {
		m = match[0]
	} else {
		t := true
		m = LinkMatch{Action: &t}
	}

	for _, l := range email.Links {
		if linkMatches(l, m) {
			return l.URL, nil
		}
	}

	return "", fmt.Errorf("no link matching %s in email %s (subject %s); links: %s",
		describeLinkMatch(m), email.ID, describeSubject(email), linkSummary(email.Links))
}

func linkMatches(l ExtractedLink, m LinkMatch) bool {
	if m.Kind != "" && l.Kind != m.Kind {
		return false
	}
	if m.Action != nil && l.Action != *m.Action {
		return false
	}
	if m.URL != "" && !strings.Contains(l.URL, m.URL) {
		return false
	}
	if m.URLPattern != nil && !m.URLPattern.MatchString(l.URL) {
		return false
	}
	if m.Text != "" && !strings.Contains(strings.ToLower(l.Text), strings.ToLower(m.Text)) {
		return false
	}
	if m.TextPattern != nil && !m.TextPattern.MatchString(l.Text) {
		return false
	}
	return true
}

// describeLinkMatch formats a LinkMatch without printing *bool pointer addresses.
func describeLinkMatch(m LinkMatch) string {
	var parts []string
	if m.Kind != "" {
		parts = append(parts, fmt.Sprintf("kind=%q", m.Kind))
	}
	if m.URL != "" {
		// R7: do not print the URL value — it may carry a token.
		parts = append(parts, "url_contains=<given>")
	}
	if m.URLPattern != nil {
		parts = append(parts, "url_pattern=<given>")
	}
	if m.Text != "" {
		parts = append(parts, fmt.Sprintf("text_contains=%q", m.Text))
	}
	if m.TextPattern != nil {
		parts = append(parts, fmt.Sprintf("text_pattern=%s", m.TextPattern))
	}
	if m.Action != nil {
		parts = append(parts, fmt.Sprintf("action=%v", *m.Action))
	}
	if len(parts) == 0 {
		return "{}"
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// linkSummary returns a safe summary of links: "kind scheme://host/path" (no query/fragment).
func linkSummary(links []ExtractedLink) string {
	if len(links) == 0 {
		return "none"
	}
	n := len(links)
	if n > 10 {
		n = 10
	}
	parts := make([]string, n)
	for i := 0; i < n; i++ {
		l := links[i]
		u, err := url.Parse(l.URL)
		var origin string
		if err == nil && u.Host != "" {
			origin = u.Scheme + "://" + u.Host + u.Path
		} else {
			origin = "[unparseable]"
		}
		parts[i] = l.Kind + " " + origin
	}
	return strings.Join(parts, ", ")
}

func describeSubject(e *Email) string {
	if e.Subject == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%q", *e.Subject)
}
