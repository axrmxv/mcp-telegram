package sqlitejournal

import (
	"context"
	"errors"
	"testing"
)

func TestCanceledTransactionDoesNotClaimID(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d := digest()
	if created, err := s.Create(ctx, d, []string{d.Text}, 6); created || !errors.Is(err, context.Canceled) {
		t.Fatal(created, err)
	}
	_, err := s.Status(context.Background(), d.PublicationID)
	checkCode(t, err, "publication_not_found")
}
