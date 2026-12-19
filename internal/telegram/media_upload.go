package telegram

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"

	"mcp-telegram/internal/publication"
)

type upload struct {
	key  string
	item publication.MediaItem
}

func (o Options) openMedia(ctx context.Context, m publication.MediaItem) (io.ReadCloser, error) {
	switch {
	case m.LocalPath != "":
		if o.MediaRoot == "" {
			return nil, publication.Code("local_media_disabled")
		}
		root, err := os.OpenRoot(o.MediaRoot)
		if err != nil {
			return nil, publication.Code("invalid_media_root")
		}
		defer root.Close()
		info, err := root.Stat(m.LocalPath)
		if err != nil || !info.Mode().IsRegular() {
			return nil, publication.Code("invalid_media_path")
		}
		f, err := root.Open(m.LocalPath)
		if err != nil {
			return nil, publication.Code("invalid_media_path")
		}
		current, err := f.Stat()
		if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
			f.Close()
			return nil, publication.Code("invalid_media_path")
		}
		return f, nil
	case m.ResourceURI != "":
		if o.Reader == nil {
			return nil, publication.Code("reader_media_disabled")
		}
		r, err := o.Reader(ctx, m.ResourceURI)
		if err != nil || r == nil {
			return nil, publication.Code("reader_media_unavailable")
		}
		return r, nil
	default:
		if int64(len(m.Base64)) > 4*((o.MaxInlineBytes+2)/3) {
			return nil, publication.Code("media_too_large")
		}
		data, err := base64.StdEncoding.Strict().DecodeString(m.Base64)
		if err != nil || int64(len(data)) > o.MaxInlineBytes || len(data) == 0 {
			return nil, publication.Code("invalid_media_base64")
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

type cancellableSource struct {
	ctx context.Context
	r   io.Reader
}

func (s cancellableSource) Read(b []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	return s.r.Read(b)
}

func (o Options) copyMedia(ctx context.Context, dst io.Writer, m publication.MediaItem) error {
	input, err := o.openMedia(ctx, m)
	if err != nil {
		return err
	}
	defer input.Close()
	limit := int64(50 << 20)
	if o.BaseURL != "" && o.apiURL() != "https://api.telegram.org" {
		limit = 2000 << 20
	}
	if m.Type == "photo" {
		limit = 10 << 20
	}
	h := sha256.New()
	source := &io.LimitedReader{R: cancellableSource{ctx, input}, N: limit + 1}
	output := io.MultiWriter(dst, h)
	if m.Type == "photo" {
		if _, err = publication.CheckPhoto(io.TeeReader(source, output)); err != nil {
			return err
		}
	}
	_, err = io.Copy(output, source)
	n := limit + 1 - source.N
	if err != nil || n < 1 {
		return publication.Code("media_upload_failed")
	}
	if n > limit {
		return publication.Code("media_too_large")
	}
	if m.SHA256 != "" && m.SHA256 != hex.EncodeToString(h.Sum(nil)) {
		return publication.Code("media_changed")
	}
	return nil
}

// Build a private, bounded snapshot on disk. A changed digest fails BEFORE
// the request is sent. The transport streams this same snapshot, never reopens
// a user-controlled path and never buffers a large upload in memory.
func (o Options) contentRequest(ctx context.Context, endpoint string, fields map[string]any, files []upload) (*http.Request, func(), error) {
	cleanup := func() {}
	var body io.Reader
	var size int64
	mime := "application/json"
	if len(files) == 0 {
		raw, err := json.Marshal(fields)
		if err != nil {
			return nil, cleanup, publication.Code("invalid_telegram_payload")
		}
		body = bytes.NewReader(raw)
	} else {
		tmp, err := os.CreateTemp("", "telegram-media-*")
		if err != nil {
			return nil, cleanup, publication.Code("media_storage_failed")
		}
		cleanup = func() { tmp.Close(); os.Remove(tmp.Name()) }
		buf := bufio.NewWriterSize(tmp, 64<<10)
		w := multipart.NewWriter(buf)
		mime = w.FormDataContentType()
		for k, v := range fields {
			s, ok := v.(string)
			if !ok {
				raw, e := json.Marshal(v)
				if e != nil {
					return nil, cleanup, publication.Code("invalid_telegram_payload")
				}
				s = string(raw)
			}
			if err = w.WriteField(k, s); err != nil {
				return nil, cleanup, publication.Code("media_storage_failed")
			}
		}
		for _, f := range files {
			name := f.item.Filename
			if name == "" {
				ext := map[string]string{"photo": ".jpg", "video": ".mp4", "audio": ".mp3", "document": ".bin", "animation": ".gif", "voice": ".ogg", "video_note": ".mp4", "sticker": ".webp"}[f.item.Type]
				name = f.item.Type + ext
			}
			part, err := w.CreateFormFile(f.key, name)
			if err != nil {
				return nil, cleanup, publication.Code("media_storage_failed")
			}
			if err = o.copyMedia(ctx, part, f.item); err != nil {
				return nil, cleanup, err
			}
		}
		if w.Close() != nil || buf.Flush() != nil {
			return nil, cleanup, publication.Code("media_storage_failed")
		}
		size, err = tmp.Seek(0, io.SeekCurrent)
		if err != nil {
			return nil, cleanup, publication.Code("media_storage_failed")
		}
		body = io.NewSectionReader(tmp, 0, size)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, cleanup, publication.Code("invalid_telegram_configuration")
	}
	req.Header.Set("Content-Type", mime)
	if size > 0 {
		req.ContentLength = size
	}
	return req, cleanup, nil
}

func (o Options) prepareMedia(ctx context.Context, p publication.ArticlePreview, pinned string) ([]publication.MediaItem, []upload, error) {
	items := append([]publication.MediaItem(nil), p.Files...)
	if len(items) != len(p.Media) {
		return nil, nil, publication.Code("invalid_media")
	}
	if p.PhotoSource() != "" {
		items = []publication.MediaItem{{Type: "photo", URL: p.ImageURL, FileID: p.ImageFileID, Base64: p.ImageBase64}}
	}
	var ids []string
	var err error
	if pinned != "" {
		ids, err = publication.ReviewFileIDs(pinned, len(p.Files))
		if err != nil || len(ids) != len(items) {
			return nil, nil, publication.Code("invalid_review_media")
		}
	}
	var files []upload
	for i, m := range items {
		if len(ids) > 0 {
			// Reader access and file identity must still hold after approval.
			if m.ResourceURI != "" {
				if err = o.copyMedia(ctx, io.Discard, m); err != nil {
					return nil, nil, err
				}
			}
			items[i].FileID = ids[i]
			continue
		}
		if m.FileID != "" {
			continue
		}
		if m.URL != "" {
			items[i].FileID = m.URL
			continue
		}
		key := fmt.Sprintf("attachment%d", i)
		files = append(files, upload{key, m})
		items[i].FileID = "attach://" + key
	}
	return items, files, nil
}
