// Package approval owns private Telegram review and durable editor decisions.
package approval

import (
	"context"
	"mcp-telegram/internal/publication"
)

type Draft struct {
	ChatID          string
	MessageThreadID int64
	Request         publication.ArticleRequest
	Original        string
	Editor          int64
	Token           string
	State           string
	Revision        int
	MessageID       int64
	Finished        bool
	ImageFileID     string
}

type Edit struct {
	PublicationID, Token, Field string
	// Zero for a one-off instruction without a bot prompt or saved edit session.
	PromptID int64
}
type Button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}
type Update struct {
	ID       int64     `json:"update_id"`
	Callback *Callback `json:"callback_query,omitempty"`
	Message  *Message  `json:"message,omitempty"`
}
type User struct {
	ID    int64 `json:"id"`
	IsBot bool  `json:"is_bot"`
}
type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}
type Message struct {
	ID       int64     `json:"message_id"`
	From     User      `json:"from"`
	Chat     Chat      `json:"chat"`
	Text     string    `json:"text"`
	Reply    *Message  `json:"reply_to_message,omitempty"`
	Document *Document `json:"document,omitempty"`
	Photo    []Photo   `json:"photo,omitempty"`
}
type Photo struct {
	FileID string `json:"file_id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// LargestPhotoFileID works regardless of the order of Telegram's photo sizes.
func (m Message) LargestPhotoFileID() string {
	var fileID string
	var area int64
	for _, photo := range m.Photo {
		size := int64(photo.Width) * int64(photo.Height)
		if publication.ValidImageFileID(photo.FileID) && (fileID == "" || size >= area) {
			fileID, area = photo.FileID, size
		}
	}
	return fileID
}

type Document struct {
	FileID string `json:"file_id"`
	Name   string `json:"file_name"`
	Size   int64  `json:"file_size"`
}
type Callback struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

type Journal interface {
	CreateReview(context.Context, publication.ArticleRequest, int64, string) (Draft, bool, error)
	Review(context.Context, string) (Draft, error)
	ReviewByToken(context.Context, string) (Draft, error)
	DeliverReview(context.Context, string, string, int64, bool) error
	ReopenReview(context.Context, string) (Draft, bool, error)
	SaveReviewImage(context.Context, string, string, string) error
	DecideReview(context.Context, string, int64, int64, bool) (Draft, bool, error)
	FinishReview(context.Context, string) error
	ListReviews(context.Context, int64, bool) ([]Draft, error)
	SaveEdit(context.Context, int64, Edit) error
	GetEdit(context.Context, int64) (Edit, error)
	CancelEdit(context.Context, int64) error
	ReplaceReview(context.Context, int64, Edit, publication.ArticleRequest, string) (Draft, error)
	ReviewOffset(context.Context) (int64, error)
	SaveReviewOffset(context.Context, int64) error
	RewriteState(context.Context, int64, int64) (string, error)
	BeginRewrite(context.Context, int64, Edit, int64) (bool, error)
	FailRewrite(context.Context, int64, int64, string) error
	ApplyRewrite(context.Context, int64, Edit, int64, publication.ArticleRequest, string) (Draft, error)
	EditorModel(context.Context, int64) (string, error)
	SetEditorModel(context.Context, int64, string) error
}

// Rewriter changes draft text only. It cannot publish or choose recipients.
type Rewriter interface {
	Rewrite(context.Context, publication.ArticleInput, string) (publication.ArticleInput, error)
}

type ModelOption struct {
	ID, Label string
	Rewriter  Rewriter
}
type Publisher interface {
	PrepareArticle(context.Context, publication.ArticleRequest, string) (publication.ArticleStatus, error)
	PublishArticle(context.Context, publication.ArticleRequest) (publication.ArticleStatus, error)
	ArticleStatus(context.Context, string) (publication.ArticleStatus, error)
}
type Bot interface {
	SendPost(context.Context, string, string) (string, error)
	Send(context.Context, string, [][]Button, bool) (int64, error)
	Edit(context.Context, int64, string) error
	EditMenu(context.Context, int64, string, [][]Button) error
	Answer(context.Context, string, string) error
	Poll(context.Context, int64) ([]Update, error)
	SetMenu(context.Context) error
	ReadTextFile(context.Context, Document) (string, error)
}
