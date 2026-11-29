package config

import (
	"errors"
	"testing"
)

func TestApprovalConfigurationRequiresAppointedEditor(t *testing.T) {
	defaults, err := parseEnvironment(validEnvironment())
	if err != nil || defaults.ApprovalRequired || defaults.ReviewerID != 0 {
		t.Fatal("default configuration changed", err)
	}
	for _, tc := range []struct {
		name, required, reviewer string
		valid                    bool
		wantReviewer             int64
	}{
		{"disabled without editor", "false", "", true, 0},
		{"disabled with appointed editor", "false", "123456789", true, 123456789},
		{"enabled with appointed editor", "true", "123456789", true, 123456789},
		{"enabled with large user ID", "true", "4503599627370495", true, 4503599627370495},
		{"missing editor", "true", "", false, 0},
		{"zero editor", "true", "0", false, 0},
		{"channel is not an editor", "true", "-100123456", false, 0},
		{"username is not an ID", "true", "@editor", false, 0},
		{"overflow", "true", "9223372036854775808", false, 0},
		{"invalid switch", "maybe", "123456789", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := validEnvironment()
			values["TELEGRAM_APPROVAL_REQUIRED"] = tc.required
			values["TELEGRAM_REVIEWER_ID"] = tc.reviewer
			got, err := parseEnvironment(values)
			if tc.valid {
				if err != nil || got.ApprovalRequired != (tc.required == "true") || got.ReviewerID != tc.wantReviewer {
					t.Fatalf("invalid approval settings: required=%v reviewer=%d err=%v", got.ApprovalRequired, got.ReviewerID, err)
				}
			} else if !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid editor configuration was accepted", err)
			}
		})
	}
}
