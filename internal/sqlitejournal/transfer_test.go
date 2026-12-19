package sqlitejournal

import (
	"errors"
	"testing"

	"mcp-telegram/internal/operations"
	"mcp-telegram/internal/publication"
)

func TestTransferClaimsShareQuotaWithPostsAndDigests(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	s.SetPublicationLimit(3)
	claim := func(id, action string) *operations.Record {
		return &operations.Record{Token: id, Status: operations.Status{ID: id, Action: action, State: "sending_review"}}
	}
	a := claim("first", "copy")
	if err := s.SaveOperation(ctx, a); err != nil {
		t.Fatal(err)
	}
	a.State = "pending"
	if err := s.SaveOperation(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, digest(), []string{"text"}, 3); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveOperation(ctx, claim("second", "forward")); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveOperation(ctx, claim("third", "copy")); !errors.Is(err, publication.Code("publication_rate_limited")) {
		t.Fatal(err)
	}
	if _, err := s.Operation(ctx, "third", false); !errors.Is(err, publication.Code("operation_not_found")) {
		t.Fatal(err)
	}
	if _, err := s.ReserveArticle(ctx, "post", articleTestChannel, articleTestHash, publication.PostFormatVersion, 3); !errors.Is(err, publication.Code("publication_rate_limited")) {
		t.Fatal(err)
	}
	if err := s.SaveOperation(ctx, claim("other", "pin")); err != nil {
		t.Fatal(err)
	}
	a.State = "executing"
	if err := s.SaveOperation(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE transfer_claims SET created=0 WHERE operation_id='first'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveArticle(ctx, "post", articleTestChannel, articleTestHash, publication.PostFormatVersion, 3); err != nil {
		t.Fatal(err)
	}
}
