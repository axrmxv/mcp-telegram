package publication

import (
	"errors"
	"time"
)

// Code is safe for client responses. Never construct it from external error text.
type Code string

func (e Code) Error() string { return string(e) }

func SafeError(err error) string {
	var code Code
	if errors.As(err, &code) {
		return string(code)
	}
	return "internal_error_check_status_before_retry"
}

// SendFailure describes what is known about a single external send attempt.
// Only PartFailed with a bounded RetryAfter permits an automatic retry.
type SendFailure struct {
	Outcome    PartState
	Code       string
	RetryAfter *time.Duration
}

func (e *SendFailure) Error() string { return e.Code }
