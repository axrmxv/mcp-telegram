package approval_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"reflect"
	"strings"
	"testing"

	"mcp-telegram/internal/approval"
	"mcp-telegram/internal/publication"
)

func TestAttachedPhotoSurvivesEditsRestartAndApproval(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(map[bool]string{true: "remove", false: "publish"}[remove], func(t *testing.T) {
			f := fixture(t)
			in := reviewInput()
			var data bytes.Buffer
			if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
				t.Fatal(err)
			}
			in.ImageBase64 = base64.StdEncoding.EncodeToString(data.Bytes())
			d := f.submit(t, in)
			if f.bot.images[0] != "upload:"+in.ImageBase64 || d.ImageFileID == "" {
				t.Fatal("attachment not pinned")
			}
			f.restart(t)
			if remove {
				handle(t, f.service, callback(d, "image"))
				edit, err := f.store.GetEdit(t.Context(), reviewEditor)
				if err != nil {
					t.Fatal(err)
				}
				handle(t, f.service, editorMessage("-", edit.PromptID))
				d = f.draft(t, in.PublicationID)
				if d.Request.HasImage() || d.ImageFileID != "" {
					t.Fatal("attachment was not removed")
				}
			} else {
				f.service.SetRewriter(&fakeRewriter{result: rewrittenInput()})
				handle(t, f.service, instructionMessage(801, "Сократи пост", d.MessageID))
				d = f.draft(t, in.PublicationID)
				if d.Request.ImageBase64 != in.ImageBase64 || d.ImageFileID != "reviewed-photo-file" {
					t.Fatal("text edit lost image")
				}
			}
			handle(t, f.service, callback(d, "approve"))
			f.public.calls(t, 1)
			if !remove && f.public.image != "reviewed-photo-file" {
				t.Fatal("approval reuploaded a photo instead of its saved file")
			}
			if remove && f.public.image != "" {
				t.Fatal("removed attachment was published")
			}
		})
	}
}

func TestReviewShowsOnlyPostAndPinsApprovedImage(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	in.ImageURL = "https://example.com/photo.jpg"
	d := f.submit(t, in)
	f.public.calls(t, 0)
	if f.bot.sent() != 2 || f.bot.messages[0].text != in.Announcement {
		t.Fatal("review must contain the exact post and its controls")
	}
	for _, row := range f.bot.messages[1].buttons {
		for _, b := range row {
			if strings.HasPrefix(b.Data, "article:") || strings.HasPrefix(b.Data, "title:") {
				t.Fatal("obsolete control", b)
			}
		}
	}
	if d.ImageFileID != "reviewed-photo-file" || f.bot.images[0] != in.ImageURL {
		t.Fatal("preview did not persist its photo receipt")
	}
	f.restart(t)
	handle(t, f.service, callback(d, "approve"))
	f.public.calls(t, 1)
	if f.public.image != d.ImageFileID {
		t.Fatal("channel delivery fetched a mutable URL instead of the reviewed photo")
	}
	changed := in
	changed.ImageURL = "https://example.com/other.jpg"
	if _, err := f.service.PublishArticle(t.Context(), changed); !errors.Is(err, publication.Code("publication_conflict")) {
		t.Fatal("a changed photo under the same ID was accepted", err)
	}
}

func TestEditorCanReplaceAndRemoveImage(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	in.ImageURL = "https://example.com/first.jpg"
	d := f.submit(t, in)
	for _, image := range []string{"https://example.com/second.jpg", "-"} {
		old := d
		handle(t, f.service, callback(d, "image"))
		edit, err := f.store.GetEdit(t.Context(), reviewEditor)
		if err != nil {
			t.Fatal(err)
		}
		// An unsupported attachment must not silently remove the current image.
		attachment := editorMessage("", edit.PromptID)
		attachment.Message.Document = &approval.Document{FileID: "attached-photo", Name: "photo.jpg"}
		handle(t, f.service, attachment)
		if unchanged := f.draft(t, in.PublicationID); !reflect.DeepEqual(unchanged.Request, old.Request) || unchanged.Token != old.Token {
			t.Fatal("an attachment silently changed the image")
		}
		handle(t, f.service, editorMessage(image, edit.PromptID))
		d = f.draft(t, in.PublicationID)
		if d.State != "pending" || d.Token == old.Token {
			t.Fatal("image change did not require a new decision")
		}
		if image == "-" {
			if d.Request.ImageURL != "" || d.ImageFileID != "" {
				t.Fatal("removed image survived")
			}
		} else if f.bot.images[len(f.bot.images)-1] != image {
			t.Fatal("old Telegram file was reused for a different image")
		}
		handle(t, f.service, callback(old, "approve"))
	}
	f.public.calls(t, 0)

	handle(t, f.service, callback(d, "approve"))
	if f.public.image != "" {
		t.Fatal("removed image was sent")
	}
}

func TestPhotoReplySurvivesRestartTextEditsAndApproval(t *testing.T) {
	for _, originalImage := range []bool{false, true} {
		t.Run(map[bool]string{false: "add", true: "change"}[originalImage], func(t *testing.T) {
			f := fixture(t)
			in := reviewInput()
			if originalImage {
				in.ImageURL = "https://example.com/old.jpg"
			}
			old := f.submit(t, in)
			handle(t, f.service, callback(old, "image"))
			edit, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil {
				t.Fatal(err)
			}
			f.restart(t) // An outstanding photo prompt survives restart too.
			u := editorMessage("", edit.PromptID)
			u.Message.Photo = []approval.Photo{
				{FileID: "large-photo", Width: 1080, Height: 720},
				{FileID: "thumbnail", Width: 90, Height: 60},
			}
			handle(t, f.service, u)
			d := f.draft(t, in.PublicationID)
			if d.State != "pending" || d.Revision != old.Revision+1 || d.Token == old.Token || d.Request.ImageFileID != "large-photo" || d.Request.ImageURL != "" || d.Request.ImageBase64 != "" {
				t.Fatal("photo reply did not create an independent review revision", d)
			}
			if f.bot.images[len(f.bot.images)-1] != "large-photo" || d.ImageFileID != "reviewed-photo-file" {
				t.Fatal("new source was not shown and pinned")
			}

			handle(t, f.service, callback(old, "approve"))
			f.public.calls(t, 0)
			f.restart(t)
			f.service.SetRewriter(&fakeRewriter{result: rewrittenInput()})
			handle(t, f.service, instructionMessage(805, "Сократи пост", d.MessageID))
			d = f.draft(t, in.PublicationID)
			if d.Request.ImageFileID != "large-photo" || d.ImageFileID != "reviewed-photo-file" {
				t.Fatal("text edit lost attached Telegram photo")
			}
			f.submit(t, in) // Original retry cannot overwrite the editor's photo.
			if !reflect.DeepEqual(f.draft(t, in.PublicationID).Request, d.Request) {
				t.Fatal("retry overwrote editor's photo")
			}
			handle(t, f.service, callback(d, "approve"))
			f.public.calls(t, 1)
			if f.public.image != "reviewed-photo-file" {
				t.Fatal("approved post used a different photo")
			}
		})
	}
}

func TestPhotoReplyMustMatchEditorPromptAndCaptionLimit(t *testing.T) {
	for _, mode := range []string{"wrong_editor", "group", "wrong_reply", "no_reply", "invalid_photo", "long_caption"} {
		t.Run(mode, func(t *testing.T) {
			f := fixture(t)
			in := reviewInput()
			if mode == "long_caption" {
				in.Announcement = strings.Repeat("a", 1025)
			}
			d := f.submit(t, in)
			handle(t, f.service, callback(d, "image"))
			edit, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil {
				t.Fatal(err)
			}
			u := editorMessage("", edit.PromptID)
			u.Message.Photo = []approval.Photo{{FileID: "photo", Width: 1080, Height: 720}}
			switch mode {
			case "wrong_editor":
				u.Message.From.ID++
			case "group":
				u.Message.Chat.Type = "group"
			case "wrong_reply":
				u.Message.Reply.ID++
			case "no_reply":
				u.Message.Reply = nil
			case "invalid_photo":
				u.Message.Photo[0].FileID = ""
			}
			handle(t, f.service, u)
			if got := f.draft(t, in.PublicationID); !reflect.DeepEqual(got, d) {
				t.Fatal("invalid photo reply changed the draft", got)
			}
			if got, err := f.store.GetEdit(t.Context(), reviewEditor); err != nil || got != edit {
				t.Fatal("invalid input consumed edit prompt", got, err)
			}
			f.public.calls(t, 0)
		})
	}
}

func TestEditorCanReplaceOrRemoveTelegramPhoto(t *testing.T) {
	for _, replacement := range []string{"https://example.com/new.jpg", "-"} {
		t.Run(replacement, func(t *testing.T) {
			f := fixture(t)
			in := reviewInput()
			in.ImageFileID = "old-photo"
			d := f.submit(t, in)
			handle(t, f.service, callback(d, "image"))
			edit, err := f.store.GetEdit(t.Context(), reviewEditor)
			if err != nil {
				t.Fatal(err)
			}
			handle(t, f.service, editorMessage(replacement, edit.PromptID))
			d = f.draft(t, in.PublicationID)
			if d.Request.ImageFileID != "" {
				t.Fatal("old photo source survived replacement")
			}
			if replacement == "-" && (d.Request.HasImage() || d.ImageFileID != "") {
				t.Fatal("removed photo was retained")
			}
			if replacement != "-" && f.bot.images[len(f.bot.images)-1] != replacement {
				t.Fatal("old pinned photo reused")
			}
		})
	}
}

func TestModelEditsPreserveImage(t *testing.T) {
	f := fixture(t)
	in := reviewInput()
	in.ImageURL = "https://example.com/photo.jpg"
	d := f.submit(t, in)
	r := &fakeRewriter{result: rewrittenInput()}
	r.result.ImageURL = "https://example.com/unrequested.jpg"
	f.service.SetRewriter(r)
	handle(t, f.service, instructionMessage(800, "Сократи пост", d.MessageID))
	updated := f.draft(t, in.PublicationID)
	if updated.Request.ImageURL != in.ImageURL || updated.ImageFileID != d.ImageFileID || updated.Token == d.Token {
		t.Fatal("model changed or lost the photo", updated)
	}
}
