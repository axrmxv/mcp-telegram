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

// Version 1 receipts may include a legacy page. Version 2 sends only the Telegram post.
const PostFormatVersion = 2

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
	AlbumSize       int          `json:"album_size,omitempty"`
	MessageIDs      []int64      `json:"message_ids,omitempty"`
	MessageThreadID int64        `json:"message_thread_id,omitempty"`
	PublicationID   string       `json:"publication_id"`
	Type            string       `json:"type"`
	Status          ArticleState `json:"status"`
	Stage           ArticleStage `json:"stage"`
	ChatID          string       `json:"chat_id"`
	ArticlePath     string       `json:"article_path,omitempty"`
	ArticleURL      string       `json:"article_url,omitempty"`
	MessageID       int64        `json:"message_id,omitempty"`
	Error           string       `json:"error,omitempty"`
	NextAction      string       `json:"next_action"`
	Revision        int64        `json:"-"`
	ImageFileID     string       `json:"-"`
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
	MessageIDs []int64
	State      ArticleState
	Path       string
	URL        string
	MessageID  int64
	Error      string
}

type ArticleJournal interface {
	ReserveArticle(ctx context.Context, id, channel, hash string, formatVersion, hourlyLimit int) (ArticleStatus, error)
	ReserveReviewArticle(ctx context.Context, id, token, channel, hash string, formatVersion, hourlyLimit int) (ArticleStatus, error)
	ArticleStatus(context.Context, string) (ArticleStatus, error)
	ClaimArticleStage(context.Context, ArticleStatus) (bool, error)
	FinishArticleStage(context.Context, string, ArticleStage, ArticleOutcome) error
}

type AnnouncementSender interface {
	SendAnnouncement(ctx context.Context, text, image string) (int64, error)
}

type ArticlePublisher struct {
	targets     *Targets
	journal     ArticleJournal
	sender      AnnouncementSender
	channel     string
	hourlyLimit int
}

func NewArticlePublisher(j ArticleJournal, sender AnnouncementSender, channel string, hourlyLimit int) *ArticlePublisher {
	return &ArticlePublisher{journal: j, sender: sender, channel: channel, hourlyLimit: hourlyLimit}
}

func (p *ArticlePublisher) ArticleStatus(ctx context.Context, id string) (ArticleStatus, error) {
	if !ValidID(id) {
		return ArticleStatus{}, Code("invalid_publication_id")
	}
	return p.journal.ArticleStatus(ctx, id)
}

// PrepareArticle reserves the review's ID and quota without contacting any external service.
func (p *ArticlePublisher) PrepareArticle(ctx context.Context, in ArticleRequest, token string) (ArticleStatus, error) {
	if token == "" {
		return ArticleStatus{}, Code("invalid_review")
	}
	return p.reserve(ctx, in, token)
}

func (p *ArticlePublisher) SetTargets(t *Targets) { p.targets = t }

// A journal supporting multiple destinations must resolve the first route in
// the transaction that claims the ID. Retries reuse it even after a restart.
func (p *ArticlePublisher) reserve(ctx context.Context, in ArticleRequest, token string) (ArticleStatus, error) {
	if p.targets != nil {
		j, ok := p.journal.(interface {
			ReserveRoutedArticle(context.Context, ArticleRequest, string, int) (ArticleStatus, error)
		})
		if !ok {
			return ArticleStatus{}, Code("target_not_allowed")
		}
		return j.ReserveRoutedArticle(ctx, in, token, p.hourlyLimit)
	}
	if in.TargetChatID != "" || in.MessageThreadID != 0 {
		return ArticleStatus{}, Code("target_not_allowed")
	}
	if token != "" {
		return p.journal.ReserveReviewArticle(ctx, in.PublicationID, token, p.channel, in.Hash(), PostFormatVersion, p.hourlyLimit)
	}
	return p.journal.ReserveArticle(ctx, in.PublicationID, p.channel, in.Hash(), PostFormatVersion, p.hourlyLimit)
}

// Hash covers the original field values before newline normalization.
func (in ArticleInput) Hash() string {
	raw, _ := json.Marshal(in)
	if in.Extended() {
		raw = append([]byte("content-v1:"), raw...)
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func (p *ArticlePublisher) PublishArticle(ctx context.Context, in ArticleRequest) (ArticleStatus, error) {
	if !ValidID(in.PublicationID) {
		return ArticleStatus{}, Code("invalid_publication_id")
	}
	preview, err := PreviewArticle(in.ArticleInput)
	if err != nil {
		return ArticleStatus{}, err
	}
	if p.sender == nil {
		return ArticleStatus{}, Code("article_publishing_not_configured")
	}
	status, err := p.reserve(ctx, in, "")
	if err != nil || status.Stage != AnnouncementStage || (status.Status != ArticlePending && status.Status != ArticleFailed) {
		return status, err
	}
	if p.targets != nil {
		route, err := p.targets.Check(status.ChatID, status.MessageThreadID)
		if err != nil {
			return ArticleStatus{}, err
		}
		ctx = WithRoute(ctx, route)
	}
	if len(preview.Media) > 1 {
		status.AlbumSize = len(preview.Media)
	}
	claimed, err := p.journal.ClaimArticleStage(ctx, status)
	if err != nil {
		return ArticleStatus{}, err
	}
	if !claimed {
		return p.ArticleStatus(ctx, in.PublicationID)
	}

	photo := preview.PhotoSource()
	if photo != "" && status.ImageFileID != "" {
		photo = status.ImageFileID
	}
	var id int64
	var ids []int64
	if preview.Extended() {
		if sender, ok := p.sender.(interface {
			SendContent(context.Context, ArticlePreview, string) ([]int64, error)
		}); ok {
			ids, err = sender.SendContent(ctx, preview, status.ImageFileID)
			if len(ids) > 0 {
				id = ids[0]
			}
			if err == nil && len(ids) != max(1, len(preview.Media)) {
				err = &SendFailure{Outcome: PartUnknown, Code: "invalid_message_receipt"}
			}
		} else {
			err = &SendFailure{Outcome: PartFailed, Code: "content_not_supported"}
		}
	} else {
		id, err = p.sender.SendAnnouncement(ctx, preview.Announcement, photo)
	}
	outcome := ArticleOutcome{State: ArticlePublished, MessageID: id}
	if err != nil {
		outcome = articleFailure(err)
	} else if id <= 0 {
		outcome = ArticleOutcome{State: ArticleNeedsReview, Error: "invalid_message_receipt"}
	}
	if len(preview.Media) > 1 {
		outcome.MessageIDs = ids
	}
	// Persist the receipt even if the client disconnected during the send.
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), journalTimeout)
	defer cancel()
	if err = p.journal.FinishArticleStage(save, in.PublicationID, AnnouncementStage, outcome); err != nil {
		return ArticleStatus{}, err
	}
	return p.ArticleStatus(ctx, in.PublicationID)
}

func articleFailure(err error) ArticleOutcome {
	failure := classifyFailure(err)
	state := ArticleNeedsReview
	if failure.Outcome == PartFailed {
		state = ArticleFailed
	}
	return ArticleOutcome{State: state, Error: failure.Code}
}

// ValidArticlePage validates old receipts for offline reconciliation only.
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
