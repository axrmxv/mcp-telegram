package publication

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
	"unicode"
)

const ArticleLinkLabel = articleLinkLabel

type ArticleRequest struct {
	PublicationID string `json:"publication_id"`
	ArticleInput
}

type ArticleState string
type ArticleStage string

const (
	PageStage         ArticleStage = "telegraph"
	AnnouncementStage ArticleStage = "telegram"

	ArticlePending     ArticleState = "pending"
	ArticlePublishing  ArticleState = "publishing"
	ArticleFailed      ArticleState = "failed"
	ArticleNeedsReview ArticleState = "needs_review"
	ArticlePublished   ArticleState = "published"
)

type ArticleStatus struct {
	PublicationID string       `json:"publication_id"`
	Type          string       `json:"type"`
	Status        ArticleState `json:"status"`
	Stage         ArticleStage `json:"stage"`
	ChatID        string       `json:"chat_id"`
	ArticlePath   string       `json:"article_path,omitempty"`
	ArticleURL    string       `json:"article_url,omitempty"`
	MessageID     int64        `json:"message_id,omitempty"`
	Error         string       `json:"error,omitempty"`
	NextAction    string       `json:"next_action"`
	Revision      int64        `json:"-"`
	ImageFileID   string       `json:"-"`
}

func (s ArticleStatus) Action() string {
	switch s.Status {
	case ArticlePending, ArticleFailed:
		return "retry_same_request"
	case ArticlePublishing:
		return "check_status"
	case ArticleNeedsReview:
		return "operator_reconcile"
	case ArticlePublished:
		return "none"
	default:
		return "check_status"
	}
}

type ArticleOutcome struct {
	State     ArticleState
	Path      string
	URL       string
	MessageID int64
	Error     string
}

type ArticleJournal interface {
	ReserveArticle(ctx context.Context, id, channel, hash string, formatVersion, hourlyLimit int) (ArticleStatus, error)
	ReserveReviewArticle(ctx context.Context, id, token, channel, hash string, formatVersion, hourlyLimit int) (ArticleStatus, error)
	ArticleStatus(context.Context, string) (ArticleStatus, error)
	ClaimArticleStage(context.Context, ArticleStatus) (bool, error)
	FinishArticleStage(context.Context, string, ArticleStage, ArticleOutcome) error
}

type PageCreator interface {
	CreatePage(ctx context.Context, title string, content []byte) (path, url string, err error)
	EditPage(ctx context.Context, path, title string, content []byte) (string, string, error)
}

type AnnouncementSender interface {
	SendAnnouncement(ctx context.Context, text, url, image string) (int64, error)
}

type ArticlePublisher struct {
	journal     ArticleJournal
	pages       PageCreator
	sender      AnnouncementSender
	channel     string
	hourlyLimit int
}

func NewArticlePublisher(j ArticleJournal, pages PageCreator, sender AnnouncementSender, channel string, hourlyLimit int) *ArticlePublisher {
	return &ArticlePublisher{journal: j, pages: pages, sender: sender, channel: channel, hourlyLimit: hourlyLimit}
}

func (p *ArticlePublisher) ArticleStatus(ctx context.Context, id string) (ArticleStatus, error) {
	if !ValidID(id) {
		return ArticleStatus{}, Code("invalid_publication_id")
	}
	return p.journal.ArticleStatus(ctx, id)
}

// PublishArticle uses a durable claim for each external write. A losing caller
// reads status once, and never issues the competing request itself.
func (p *ArticlePublisher) PublishArticle(ctx context.Context, in ArticleRequest) (ArticleStatus, error) {
	return p.deliverArticle(ctx, in, "")
}

// PrepareArticle creates or updates only the Telegraph page of the saved review.
// The journal verifies its current token and payload; this cannot send to a channel.
func (p *ArticlePublisher) PrepareArticle(ctx context.Context, in ArticleRequest, token string) (ArticleStatus, error) {
	if token == "" {
		return ArticleStatus{}, Code("invalid_review")
	}
	return p.deliverArticle(ctx, in, token)
}

func (p *ArticlePublisher) deliverArticle(ctx context.Context, in ArticleRequest, token string) (ArticleStatus, error) {
	if !ValidID(in.PublicationID) {
		return ArticleStatus{}, Code("invalid_publication_id")
	}
	preview, err := PreviewArticle(in.ArticleInput)
	if err != nil {
		return ArticleStatus{}, err
	}
	if p.pages == nil || (token == "" && p.sender == nil) {
		return ArticleStatus{}, Code("article_publishing_not_configured")
	}
	content, err := preview.TelegraphContent()
	if err != nil {
		return ArticleStatus{}, err
	}
	// Omitting an empty image preserves the identity of pre-image journal entries.
	raw, err := json.Marshal(in.ArticleInput)
	if err != nil {
		return ArticleStatus{}, err
	}
	hash := sha256.Sum256(raw)
	const formatVersion = 1
	var status ArticleStatus
	if token == "" {
		status, err = p.journal.ReserveArticle(ctx, in.PublicationID, p.channel, hex.EncodeToString(hash[:]), formatVersion, p.hourlyLimit)
	} else {
		status, err = p.journal.ReserveReviewArticle(ctx, in.PublicationID, token, p.channel, hex.EncodeToString(hash[:]), formatVersion, p.hourlyLimit)
	}
	if err != nil {
		return ArticleStatus{}, err
	}
	for status.Status == ArticlePending || status.Status == ArticleFailed {
		if token != "" && status.Stage != PageStage {
			return status, nil
		}
		if err := ctx.Err(); err != nil {
			return ArticleStatus{}, err
		}
		claimed, err := p.journal.ClaimArticleStage(ctx, status)
		if err != nil {
			return ArticleStatus{}, err
		}
		if !claimed {
			return p.ArticleStatus(ctx, in.PublicationID)
		}
		outcome := p.callStage(ctx, status, preview, content)
		// Even if the caller disconnects after the external write, record the
		// outcome. A failed durable acknowledgement leaves the claim for recovery.
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), journalTimeout)
		err = p.journal.FinishArticleStage(saveCtx, in.PublicationID, status.Stage, outcome)
		cancel()
		if err != nil {
			return ArticleStatus{}, err
		}
		status, err = p.ArticleStatus(ctx, in.PublicationID)
		if err != nil {
			return ArticleStatus{}, err
		}
		// Only creation of a page may advance directly to another external write.
		if outcome.State != ArticlePublished || status.Status != ArticlePending || status.Stage != AnnouncementStage {
			return status, nil
		}
	}
	return status, nil
}

func (p *ArticlePublisher) callStage(ctx context.Context, status ArticleStatus, preview ArticlePreview, content []byte) ArticleOutcome {
	switch status.Stage {
	case PageStage:
		var path, pageURL string
		var err error
		if status.ArticlePath == "" {
			path, pageURL, err = p.pages.CreatePage(ctx, preview.Title, content)
		} else {
			path, pageURL, err = p.pages.EditPage(ctx, status.ArticlePath, preview.Title, content)
		}
		if err != nil {
			return articleFailure(err)
		}
		if !ValidArticlePage(path, pageURL) || (status.ArticlePath != "" && path != status.ArticlePath) {
			return ArticleOutcome{State: ArticleNeedsReview, Error: "invalid_page_receipt"}
		}
		return ArticleOutcome{State: ArticlePublished, Path: path, URL: pageURL}
	case AnnouncementStage:
		if !ValidArticlePage(status.ArticlePath, status.ArticleURL) {
			return ArticleOutcome{State: ArticleNeedsReview, Error: "invalid_saved_page"}
		}
		photo := preview.PhotoSource()
		if photo != "" && status.ImageFileID != "" {
			photo = status.ImageFileID
		}
		id, err := p.sender.SendAnnouncement(ctx, preview.Announcement, status.ArticleURL, photo)
		if err != nil {
			return articleFailure(err)
		}
		if id <= 0 {
			return ArticleOutcome{State: ArticleNeedsReview, Error: "invalid_message_receipt"}
		}
		return ArticleOutcome{State: ArticlePublished, MessageID: id}
	default:
		return ArticleOutcome{State: ArticleNeedsReview, Error: "invalid_article_stage"}
	}
}

func articleFailure(err error) ArticleOutcome {
	failure := classifyFailure(err)
	state := ArticleNeedsReview
	if failure.Outcome == PartFailed {
		state = ArticleFailed
	}
	return ArticleOutcome{State: state, Error: failure.Code}
}

// ValidArticlePage checks that the receipt links to the exact Telegraph page
// named by path. Both the adapter and offline reconciliation use this rule.
func ValidArticlePage(path, rawURL string) bool {
	segment, err := url.PathUnescape(path)
	if err != nil || segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "/\\?#%") ||
		strings.IndexFunc(segment, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return false
	}
	u, err := url.Parse(rawURL)
	return err == nil && u.Scheme == "https" && u.Host == "telegra.ph" && u.User == nil &&
		u.RawQuery == "" && !u.ForceQuery && !strings.Contains(rawURL, "#") && u.Path == "/"+segment
}
