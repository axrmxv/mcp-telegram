package mcpserver

import (
	"context"
	"encoding/base64"
	"errors"
	"mcp-telegram/internal/publication"
)

// Check access and inline limits before a request can reserve an ID or contact an editor.
func (c Config) validateMedia(ctx context.Context, in publication.ArticleInput, p *Publications) error {
	if in.HasReaderMedia() && (!rights(ctx).media || p == nil || p.Reader == nil) {
		return errors.New("reader_media_not_allowed")
	}
	limit := c.MaxInlineBytes
	if limit <= 0 {
		limit = publication.MaxInlineImageBytes
	}
	if in.ImageBase64 != "" && limit < publication.MaxInlineImageBytes {
		if len(in.ImageBase64) > base64.StdEncoding.EncodedLen(limit) {
			return errors.New("media_too_large")
		}
		if data, err := base64.StdEncoding.Strict().DecodeString(in.ImageBase64); err == nil && len(data) > limit {
			return errors.New("media_too_large")
		}
	}
	for _, m := range in.Media {
		if m.Base64 == "" {
			continue
		}
		if len(m.Base64) > base64.StdEncoding.EncodedLen(limit) {
			return errors.New("media_too_large")
		}
		b, err := base64.StdEncoding.Strict().DecodeString(m.Base64)
		if err != nil || len(b) == 0 {
			return errors.New("invalid_media_base64")
		}
		if len(b) > limit {
			return errors.New("media_too_large")
		}
	}
	return nil
}
