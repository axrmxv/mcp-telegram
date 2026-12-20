package reader

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mcp-telegram/internal/config"
	"mcp-telegram/internal/publication"
)

type stub struct {
	page  Page
	last  HistoryInput
	calls int
}

func (d *stub) List(context.Context, ListInput) (Sources, error) {
	return Sources{Sources: []Source{{ID: "channel:18", Username: "other"}, {ID: "channel:17", Username: "some_chat"}}}, nil
}

func (d *stub) History(_ context.Context, in HistoryInput) (Page, error) {
	d.last = in
	d.calls++
	p := d.page
	p.Messages = append([]Message(nil), d.page.Messages...)
	return p, nil
}
func (d *stub) Download(_ context.Context, in FileInput) (Chunk, error) {
	d.calls++
	return Chunk{Attachment: Attachment{ID: in.AttachmentID, Size: 3}, Data: []byte("abc")}, nil
}

func TestBoundedIncremental(t *testing.T) {
	ctx := t.Context()
	src := Source{ID: "channel:17"}
	d := &stub{page: Page{Source: src, AccountID: "private", UpperID: 100, LastID: 32}}
	svc := NewService(d, config.Reader{Sources: config.SourceSet{"*": true}, ResponseMaxBytes: 1024})
	after := 23
	in := HistoryInput{SourceID: src.ID, AfterID: &after, Detail: "full"}
	first, err := svc.History(ctx, in)
	if err != nil || len(first.Messages) > 0 || first.NextCursor == "" || first.CompletedAfterID != nil {
		t.Fatal(first, err)
	}
	in.Cursor = first.NextCursor
	changed := in
	changed.SourceID = "channel:18"
	if _, err = svc.History(ctx, changed); err != badCursor || d.calls != 1 {
		t.Fatal(err)
	}
	changed = in
	changed.TopicID = 2
	if _, err = svc.History(ctx, changed); err != badCursor {
		t.Fatal(err)
	}
	changed = in
	changed.Cursor += "A"
	if _, err = svc.History(ctx, changed); err != badCursor {
		t.Fatal(err)
	}
	d.page.AccountID = "changed"
	if _, err = svc.History(ctx, in); err != badCursor {
		t.Fatal(err)
	}
	d.page.AccountID = "private"
	d.page.LastID = 100
	d.page.Messages = []Message{{ID: 44, AuthorID: "user:42", Text: strings.Repeat("x", 450)}, {ID: 99, AuthorID: "user:43", Text: strings.Repeat("y", 450)}}
	p, err := svc.History(ctx, in)
	if err != nil || d.last.ResumeID != 32 || d.last.UpperID != 100 || len(p.Messages) != 1 || p.NextCursor == "" || p.Messages[0].ID != 44 {
		t.Fatal(p, err)
	}
	b, _ := json.Marshal(p)
	if len(b) > 1024 || strings.Contains(string(b), "user:43") || strings.Contains(string(b), "private") {
		t.Fatal(string(b))
	}
	same, err := svc.History(ctx, in)
	if err != nil || same.NextCursor != p.NextCursor {
		t.Fatal(same, err)
	}
	in.Cursor = p.NextCursor
	d.page.Messages = d.page.Messages[1:]
	p, err = svc.History(ctx, in)
	if err != nil || d.last.ResumeID != 44 || p.CompletedAfterID == nil || *p.CompletedAfterID != 100 || p.NextCursor != "" || len(p.Messages) != 1 {
		t.Fatal(p, err)
	}
}

func TestPeriodAndBatchBudget(t *testing.T) {
	d := &stub{page: Page{Source: Source{ID: "chat:1"}, Messages: []Message{{ID: 8, Text: strings.Repeat("a", 650)}, {ID: 3, Text: strings.Repeat("b", 650)}}}}
	s := NewService(d, config.Reader{Sources: config.SourceSet{"*": true}, ResponseMaxBytes: 1024})
	p, err := s.History(t.Context(), HistoryInput{SourceID: "chat:1", From: "2038-01-19T03:14:04Z", To: "2038-01-19T03:14:07Z"})
	if err != nil || len(p.Messages) != 1 || p.NextBeforeID != 8 {
		t.Fatal(p, err)
	}
	batch := HistoryInput{SourceID: "chat:1", MessageIDs: []int{3, 8}}
	p, err = s.History(t.Context(), batch)
	if err != nil || len(p.RemainingIDs) != 1 || p.RemainingIDs[0] != 3 {
		t.Fatal(p, err)
	}
	d.page.Messages[0].Text = strings.Repeat("x", 1024)
	if _, err = s.History(t.Context(), batch); err != oversized {
		t.Fatal(err)
	}
	for _, in := range []HistoryInput{
		{AfterID: new(int), BeforeID: 8}, {MessageIDs: []int{}}, {MessageIDs: []int{1, 1}},
		{MessageIDs: []int{2}, From: "x"}, {Cursor: "only"}, {AfterID: new(int), MessageIDs: []int{3}},
		{From: "2038-01-19T03:14:04Z", To: "2038-01-19T03:14:08Z"},
	} {
		if err := in.Validate(); err == nil {
			t.Fatal(in)
		}
	}
}

func TestPolicyAndResource(t *testing.T) {
	ctx := t.Context()
	d := &stub{page: Page{Source: Source{ID: "channel:17"}, Messages: []Message{{ID: 1, AuthorPhone: "private", Attachment: &Attachment{ID: "photo:2"}}}}}
	cfg := config.Reader{Sources: config.SourceSet{"*": true}, AllowPhone: true}
	svc := NewService(d, cfg)
	limited := svc.Restricted(false, false)
	get := GetInput{URL: "https://t.me/Some_Chat/1"}
	m, err := limited.Get(ctx, get)
	if err != nil || m.AuthorPhone != "" || m.Attachment.URI != "telegram-media://attachment/channel:17/1/photo:2" {
		t.Fatal(m, err)
	}
	for _, url := range []string{"http://t.me/c/17/1", "https://t.me/c/17/1?x", "https://other.invalid/c/17/1", "https://t.me/+invite"} {
		if _, err = svc.Get(ctx, GetInput{URL: url}); err == nil {
			t.Fatal(url)
		}
	}
	req, err := ParseResource(m.Attachment.URI + "?offset=0")
	if err != nil {
		t.Fatal(err)
	}
	for _, uri := range []string{m.Attachment.URI + "?offset=1", m.Attachment.URI + "?offset=0&offset=0", m.Attachment.URI + "#x", m.Attachment.URI + "/extra"} {
		if _, err = ParseResource(uri); err == nil {
			t.Fatal(uri)
		}
	}
	calls := d.calls
	if _, err = limited.Download(ctx, req); err != denied {
		t.Fatal(err)
	}
	if _, err = svc.History(ctx, HistoryInput{SourceID: "user:777000", MessageIDs: []int{1}}); err != denied {
		t.Fatal(err)
	}
	phone := HistoryInput{SourceID: "channel:17", MessageIDs: []int{1}, IncludeAuthorPhone: true}
	if _, err = limited.History(ctx, phone); err != publication.Code("telegram_phone_not_allowed") {
		t.Fatal(err)
	}
	if d.calls != calls {
		t.Fatal("policy after driver call")
	}
	if _, err = svc.Download(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Search(ctx, SearchInput{Query: "test"}); err != denied {
		t.Fatal(err)
	}
	cfg.AllowGlobalSearch = true
	p, err := NewService(d, cfg).Search(ctx, SearchInput{Query: "test"})
	if err != nil || p.NextGlobalSource != "channel:18" {
		t.Fatal(p, err)
	}
}
