package mxforwarder_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"testing"
	"time"

	mxforwarder "github.com/mx-forwarder/go-sdk"
)

// conformanceData mirrors the structure of testdata/conformance.json.
type conformanceData struct {
	Webhook struct {
		Cases []webhookCase `json:"cases"`
	} `json:"webhook"`
	Tags struct {
		Valid   []string `json:"valid"`
		Invalid []string `json:"invalid"`
	} `json:"tags"`
	TagOfAddress []tagOfAddressCase `json:"tag_of_address"`
	GetCode      []getCodeCase      `json:"get_code"`
	GetLink      []getLinkCase      `json:"get_link"`
}

type webhookCase struct {
	Name       string  `json:"name"`
	BodyBase64 string  `json:"body_base64"`
	DeliveryID string  `json:"delivery_id"`
	Timestamp  string  `json:"timestamp"`
	Now        float64 `json:"now"` // float64 to support fractional seconds
	Secret     string  `json:"secret"`
	Signature  string  `json:"signature"`
	Valid      bool    `json:"valid"`
}

type tagOfAddressCase struct {
	Address string  `json:"address"`
	Tag     *string `json:"tag"`
}

type getCodeCase struct {
	Name     string          `json:"name"`
	Email    json.RawMessage `json:"email"`
	Pattern  string          `json:"pattern"`
	Expected string          `json:"expected"`
	Error    bool            `json:"error"`
}

type getLinkCase struct {
	Name     string          `json:"name"`
	Email    json.RawMessage `json:"email"`
	Match    *linkMatchJSON  `json:"match"`
	Expected string          `json:"expected"`
	Error    bool            `json:"error"`
}

type linkMatchJSON struct {
	Kind        string `json:"kind"`
	URL         string `json:"url"`
	URLPattern  string `json:"url_pattern"`
	Text        string `json:"text"`
	TextPattern string `json:"text_pattern"`
	Action      *bool  `json:"action"`
}

func loadConformance(t *testing.T) conformanceData {
	t.Helper()
	raw, err := os.ReadFile("testdata/conformance.json")
	if err != nil {
		t.Fatalf("read conformance.json: %v", err)
	}
	var d conformanceData
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("parse conformance.json: %v", err)
	}
	return d
}

func TestConformance_Webhook(t *testing.T) {
	d := loadConformance(t)
	for _, tc := range d.Webhook.Cases {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			body, err := base64.StdEncoding.DecodeString(tc.BodyBase64)
			if err != nil {
				t.Fatalf("decode body: %v", err)
			}

			h := make(http.Header)
			h.Set("X-MailForwarder-Delivery-ID", tc.DeliveryID)
			h.Set("X-MailForwarder-Timestamp", tc.Timestamp)
			h.Set("X-MailForwarder-Signature-V2", tc.Signature)

			sec := int64(tc.Now)
			nsec := int64((tc.Now - float64(sec)) * 1e9)
			fixedNow := time.Unix(sec, nsec)
			err = mxforwarder.VerifyWebhook(body, h, tc.Secret,
				mxforwarder.WithNow(func() time.Time { return fixedNow }),
			)
			got := err == nil
			if got != tc.Valid {
				t.Errorf("valid=%v want=%v: %v", got, tc.Valid, err)
			}
		})
	}
}

func TestConformance_Tags(t *testing.T) {
	d := loadConformance(t)
	for _, tag := range d.Tags.Valid {
		if !mxforwarder.ValidTag(tag) {
			t.Errorf("ValidTag(%q) = false, want true", tag)
		}
	}
	for _, tag := range d.Tags.Invalid {
		if mxforwarder.ValidTag(tag) {
			t.Errorf("ValidTag(%q) = true, want false", tag)
		}
	}
}

func TestConformance_TagOfAddress(t *testing.T) {
	d := loadConformance(t)
	for _, tc := range d.TagOfAddress {
		tc := tc
		t.Run(tc.Address, func(t *testing.T) {
			tag, ok := mxforwarder.TagOfAddress(tc.Address)
			if tc.Tag == nil {
				if ok {
					t.Errorf("TagOfAddress(%q) = (%q, true), want (_, false)", tc.Address, tag)
				}
			} else {
				if !ok || tag != *tc.Tag {
					t.Errorf("TagOfAddress(%q) = (%q, %v), want (%q, true)", tc.Address, tag, ok, *tc.Tag)
				}
			}
		})
	}
}

func TestConformance_GetCode(t *testing.T) {
	d := loadConformance(t)
	for _, tc := range d.GetCode {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			var email mxforwarder.Email
			if err := json.Unmarshal(tc.Email, &email); err != nil {
				t.Fatalf("parse email: %v", err)
			}
			var pattern *regexp.Regexp
			if tc.Pattern != "" {
				var err error
				pattern, err = regexp.Compile(tc.Pattern)
				if err != nil {
					t.Fatalf("compile pattern %q: %v", tc.Pattern, err)
				}
			}
			got, err := mxforwarder.GetCode(&email, pattern)
			if tc.Error {
				if err == nil {
					t.Errorf("GetCode() = %q, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetCode() error: %v", err)
			}
			if got != tc.Expected {
				t.Errorf("GetCode() = %q, want %q", got, tc.Expected)
			}
		})
	}
}

func TestConformance_GetLink(t *testing.T) {
	d := loadConformance(t)
	for _, tc := range d.GetLink {
		tc := tc
		t.Run(tc.Name, func(t *testing.T) {
			var email mxforwarder.Email
			if err := json.Unmarshal(tc.Email, &email); err != nil {
				t.Fatalf("parse email: %v", err)
			}

			var args []mxforwarder.LinkMatch
			if tc.Match != nil {
				m := mxforwarder.LinkMatch{
					Kind:   tc.Match.Kind,
					URL:    tc.Match.URL,
					Text:   tc.Match.Text,
					Action: tc.Match.Action,
				}
				if tc.Match.URLPattern != "" {
					re, err := regexp.Compile(tc.Match.URLPattern)
					if err != nil {
						t.Fatalf("compile url_pattern: %v", err)
					}
					m.URLPattern = re
				}
				if tc.Match.TextPattern != "" {
					re, err := regexp.Compile(tc.Match.TextPattern)
					if err != nil {
						t.Fatalf("compile text_pattern: %v", err)
					}
					m.TextPattern = re
				}
				args = []mxforwarder.LinkMatch{m}
			}

			got, err := mxforwarder.GetLink(&email, args...)
			if tc.Error {
				if err == nil {
					t.Errorf("GetLink() = %q, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetLink() error: %v", err)
			}
			if got != tc.Expected {
				t.Errorf("GetLink() = %q, want %q", got, tc.Expected)
			}
		})
	}
}
