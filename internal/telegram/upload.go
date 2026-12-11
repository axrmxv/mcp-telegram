package telegram

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/textproto"
	"strings"

	"mcp-telegram/internal/publication"
)

// All API methods normally use JSON. Only an explicit validated photo upload
// uses multipart; file paths are never accepted or opened by the adapter.
func encodePayload(payload any) ([]byte, string, error) {
	fields, ok := payload.(map[string]any)
	photo, _ := fields["photo"].(string)
	if !ok || !strings.HasPrefix(photo, "upload:") {
		body, err := json.Marshal(payload)
		return body, "application/json", err
	}
	data, mime, err := publication.DecodeInlineImage(strings.TrimPrefix(photo, "upload:"))
	if err != nil {
		return nil, "", err
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range fields {
		if key == "photo" {
			continue
		}
		text, isString := value.(string)
		if !isString {
			raw, err := json.Marshal(value)
			if err != nil {
				return nil, "", err
			}
			text = string(raw)
		}
		if err = writer.WriteField(key, text); err != nil {
			return nil, "", err
		}
	}
	filename := "photo.jpg"
	if mime == "image/png" {
		filename = "photo.png"
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="photo"; filename="`+filename+`"`)
	header.Set("Content-Type", mime)
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, "", err
	}
	if _, err = part.Write(data); err != nil {
		return nil, "", err
	}
	if err = writer.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), writer.FormDataContentType(), nil
}
