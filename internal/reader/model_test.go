package reader

import (
	"math"
	"testing"

	"mcp-telegram/internal/publication"
)

func TestHistoryPeriod(t *testing.T) {
	valid := HistoryInput{From: "1970-01-01T03:01:00+03:00", To: "1970-01-01T00:02:00Z"}
	start, end, err := valid.Period()
	if err != nil || start != 60 || end != 120 || valid.Limit != 30 {
		t.Fatal(start, end, valid.Limit, err)
	}
	for _, value := range []string{"invalid", "1970-01-01T00:01:00Z", "1970-01-01T00:00:59Z", "1970-01-01T00:02:00.1Z", "2100-01-01T00:00:00Z"} {
		in := valid
		in.To = value
		if _, _, err := in.Period(); err != publication.Code("invalid_telegram_period") {
			t.Fatal(value, err)
		}
	}
	for _, in := range []HistoryInput{
		{From: valid.From, To: valid.To, Limit: 101},
		{From: valid.From, To: valid.To, Limit: -1},
		{From: valid.From, To: valid.To, BeforeID: -1},
	} {
		if _, _, err := in.Period(); err != publication.Code("invalid_telegram_page") {
			t.Fatal(in, err)
		}
	}
}

func TestFileRequest(t *testing.T) {
	for _, id := range []string{"photo:123", "document:8999911112222333344", "photo:-55"} {
		in := FileInput{MessageID: 10, AttachmentID: id, Offset: ChunkSize}
		if err := in.Validate(); err != nil {
			t.Fatal(id, err)
		}
	}
	for _, in := range []FileInput{
		{MessageID: 0, AttachmentID: "photo:1"},
		{MessageID: math.MaxInt32, AttachmentID: "photo:1"},
		{MessageID: 1, AttachmentID: "file:///data"},
		{MessageID: 1, AttachmentID: "photo:1", Offset: -ChunkSize},
		{MessageID: 1, AttachmentID: "document:1", Offset: 1},
	} {
		if err := in.Validate(); err != publication.Code("invalid_telegram_file_request") {
			t.Fatal(in, err)
		}
	}
}
