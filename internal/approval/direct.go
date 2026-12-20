package approval

import (
	"context"
	"encoding/json"
	"errors"

	"mcp-telegram/internal/publication"
)

// Direct publishes new requests without a review. Switching modes must never
// turn an old rejected or pending review into a direct publication.
type Direct struct{ history Service }

func NewDirect(j Journal, p Publisher, channel string, targets *publication.Targets) *Direct {
	return &Direct{history: Service{journal: j, publisher: p, channel: channel, targets: targets}}
}

func (d *Direct) ArticleStatus(ctx context.Context, id string) (publication.ArticleStatus, error) {
	if !publication.ValidID(id) {
		return publication.ArticleStatus{}, publication.Code("invalid_publication_id")
	}
	draft, err := d.history.journal.Review(ctx, id)
	if errors.Is(err, publication.Code("publication_not_found")) {
		return d.history.publisher.ArticleStatus(ctx, id)
	}
	if err != nil {
		return publication.ArticleStatus{}, err
	}
	return d.reviewStatus(ctx, id, draft)
}

func (d *Direct) reviewStatus(ctx context.Context, id string, draft Draft) (publication.ArticleStatus, error) {
	status, err := d.history.reviewStatus(ctx, id, draft)
	if err == nil && ((status.Stage == "review" && status.Status != "rejected") || status.NextAction == "retry_same_request") {
		status.NextAction = "restore_approval_mode"
	}
	return status, err
}

func (d *Direct) PublishArticle(ctx context.Context, in publication.ArticleRequest) (publication.ArticleStatus, error) {
	if !publication.ValidID(in.PublicationID) {
		return publication.ArticleStatus{}, publication.Code("invalid_publication_id")
	}
	draft, err := d.history.journal.Review(ctx, in.PublicationID)
	if errors.Is(err, publication.Code("publication_not_found")) {
		return d.history.publisher.PublishArticle(ctx, in)
	}
	if err != nil {
		return publication.ArticleStatus{}, err
	}
	var original publication.ArticleRequest
	if err = json.Unmarshal([]byte(draft.Original), &original); err != nil {
		return publication.ArticleStatus{}, err
	}
	if original.PublicationID != in.PublicationID || original.Hash() != in.Hash() {
		return publication.ArticleStatus{}, publication.Code("publication_conflict")
	}
	if t := d.history.targets; t != nil {
		if _, err = t.Check(draft.ChatID, draft.MessageThreadID); err != nil {
			return publication.ArticleStatus{}, err
		}
	}
	return d.reviewStatus(ctx, in.PublicationID, draft)
}
