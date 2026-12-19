// Package publication defines the digest contract and delivery rules.
// It depends only on the standard library, never on HTTP, OAuth or SQLite.
package publication

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxTextRunes = 40000
	MaxPartUnits = 4000
	MaxParts     = 20
)

var (
	idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$`)
	citations = regexp.MustCompile("[\ue200\ue201\ue202]|turn[0-9]+(?:search|view|file)[0-9]+|contentReference\\[")
)

// Digest contains the exact caller-supplied payload. No normalization is applied.
type Digest struct {
	TargetChatID    string `json:"target_chat_id,omitempty" jsonschema:"Canonical id from list_telegram_targets. Omit only for the configured default."`
	MessageThreadID int64  `json:"message_thread_id,omitempty" jsonschema:"Optional allowed topic in the selected supergroup."`

	PublicationID   string `json:"publication_id"`
	PublicationDate string `json:"publication_date"`
	Text            string `json:"text"`
}

func ValidID(id string) bool { return idPattern.MatchString(id) }

func (d Digest) Validate() error {
	if !ValidID(d.PublicationID) {
		return Code("invalid_digest")
	}
	date, err := time.Parse(time.DateOnly, d.PublicationDate)
	if err != nil || date.Year() < 1 || date.Format(time.DateOnly) != d.PublicationDate {
		return Code("invalid_digest")
	}
	if !utf8.ValidString(d.Text) || utf8.RuneCountInString(d.Text) > MaxTextRunes || strings.TrimSpace(d.Text) == "" || citations.MatchString(d.Text) {
		return Code("invalid_digest")
	}
	for _, r := range d.Text {
		if r < 32 && r != '\r' && r != '\n' && r != '\t' {
			return Code("invalid_digest")
		}
	}
	return nil
}

type PartState string

const (
	PartPending PartState = "pending"
	PartSending PartState = "sending"
	PartSent    PartState = "sent"
	PartFailed  PartState = "failed"
	PartUnknown PartState = "unknown"
)

// CanTransitionTo applies only to automatic delivery, never operator reconciliation.
func (s PartState) CanTransitionTo(next PartState) bool {
	switch s {
	case PartPending, PartFailed:
		return next == PartSending
	case PartSending:
		return next == PartSent || next == PartFailed || next == PartUnknown
	default:
		return false
	}
}

type State string

const (
	Publishing State = "publishing"
	Published  State = "published"
	Failed     State = "failed"
	Partial    State = "partial"
	Unknown    State = "unknown"
)

func (s State) NeedsReconciliation() bool { return s == Unknown || s == Partial || s == Failed }

type Part struct {
	Number    int       `json:"number"`
	State     PartState `json:"state"`
	MessageID *int64    `json:"message_id"`
	Attempts  int       `json:"attempts"`
	Error     *string   `json:"error"`
}

// Snapshot is the public, secret-free view of a publication.
type Snapshot struct {
	ChatID              string `json:"chat_id,omitempty"`
	MessageThreadID     int64  `json:"message_thread_id,omitempty"`
	PublicationID       string `json:"publication_id"`
	PublicationDate     string `json:"publication_date"`
	Status              State  `json:"status"`
	ContentSHA256       string `json:"content_sha256"`
	Parts               []Part `json:"parts"`
	NeedsReconciliation bool   `json:"needs_reconciliation"`
}

type PendingPart struct {
	Number int
	Text   string
}

// StateOf derives status from one consistent journal snapshot.
func StateOf(active bool, parts []Part) State {
	sent := 0
	for _, part := range parts {
		if part.State == PartUnknown {
			return Unknown
		}
		if part.State == PartSent {
			sent++
		}
	}
	switch {
	case active:
		return Publishing
	case len(parts) > 0 && sent == len(parts):
		return Published
	case sent > 0:
		return Partial
	default:
		return Failed
	}
}
