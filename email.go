package mxforwarder

import "encoding/json"

// LinkKind classifies a link extracted from an email.
type LinkKind = string

const (
	LinkKindVerify      LinkKind = "verify"
	LinkKindMagicLink   LinkKind = "magic_link"
	LinkKindReset       LinkKind = "reset"
	LinkKindInvite      LinkKind = "invite"
	LinkKindToken       LinkKind = "token"
	LinkKindUnsubscribe LinkKind = "unsubscribe"
	LinkKindOther       LinkKind = "other"
)

// ExtractedLink is a hyperlink found in an email's HTML body.
type ExtractedLink struct {
	URL  string `json:"url"`
	Text string `json:"text"`
	// Action is true for one-shot flow links (verify, sign in, reset, invite).
	Action bool     `json:"action"`
	Kind   LinkKind `json:"kind"`
}

// Email is a message as returned by the API.
// Extra holds any fields added by the API after this SDK was released.
type Email struct {
	ID           string          `json:"id"`
	AddressID    string          `json:"address_id"`
	Tag          *string         `json:"tag"`
	MessageID    *string         `json:"message_id"`
	EnvelopeFrom string          `json:"envelope_from"`
	EnvelopeTo   string          `json:"envelope_to"`
	FromAddr     *string         `json:"from_addr"`
	ToAddr       *string         `json:"to_addr"`
	Subject      *string         `json:"subject"`
	TextBody     *string         `json:"text_body"`
	HTMLBody     *string         `json:"html_body"`
	SPFResult    *string         `json:"spf_result"`
	DKIMResult   *string         `json:"dkim_result"`
	DMARCResult  *string         `json:"dmarc_result"`
	SizeBytes    int64           `json:"size_bytes"`
	ReceivedAt   string          `json:"received_at"`
	StoredAt     *string         `json:"stored_at"`
	Codes        []string        `json:"codes"`
	Links        []ExtractedLink `json:"links"`
	// Extra holds unknown fields from the API response.
	Extra map[string]json.RawMessage `json:"-"`
}

var emailKnownFields = map[string]bool{
	"id": true, "address_id": true, "tag": true, "message_id": true,
	"envelope_from": true, "envelope_to": true, "from_addr": true, "to_addr": true,
	"subject": true, "text_body": true, "html_body": true, "spf_result": true,
	"dkim_result": true, "dmarc_result": true, "size_bytes": true,
	"received_at": true, "stored_at": true, "codes": true, "links": true,
}

// UnmarshalJSON decodes known fields normally and captures unknown fields in Extra.
func (e *Email) UnmarshalJSON(data []byte) error {
	// Use a type alias to avoid infinite recursion.
	type emailAlias Email
	var known emailAlias
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	*e = Email(known)

	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for k, v := range all {
		if !emailKnownFields[k] {
			if e.Extra == nil {
				e.Extra = make(map[string]json.RawMessage)
			}
			e.Extra[k] = v
		}
	}
	return nil
}
