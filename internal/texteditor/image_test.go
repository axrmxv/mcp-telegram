package texteditor

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"net/http"
	"testing"
)

func TestTextModelNeverReceivesAttachedImage(t *testing.T) {
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	in := inputDraft()
	in.ImageBase64 = base64.StdEncoding.EncodeToString(imageData.Bytes())
	result := inputDraft()
	result.Announcement = "Короткий пост"
	client := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte(in.ImageBase64)) || bytes.Contains(body, []byte("image_base64")) {
			t.Fatal("attachment was sent to text model")
		}
		return rawResponse(200, successfulResponse(t, result)), nil
	})}, testKey, "gpt-5-mini")
	got, err := client.Rewrite(t.Context(), in, "Сократи пост")
	if err != nil || got.ImageBase64 != in.ImageBase64 || got.Announcement != result.Announcement {
		t.Fatal("text rewrite lost the attachment", err)
	}
}

func TestTextModelPreservesTelegramPhotoWithoutReceivingItsID(t *testing.T) {
	in := inputDraft()
	in.ImageFileID = "private-photo-reference"
	result := inputDraft()
	result.Announcement = "Короткий пост"
	client := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte(in.ImageFileID)) || bytes.Contains(body, []byte("image_file_id")) || !bytes.Contains(body, []byte("has_image")) {
			t.Fatal("text model received file ID or lost the photo constraint")
		}
		return rawResponse(200, successfulResponse(t, result)), nil
	})}, testKey, "gpt-5-mini")
	got, err := client.Rewrite(t.Context(), in, "Сократи пост")
	if err != nil || got.ImageFileID != in.ImageFileID || got.Announcement != result.Announcement {
		t.Fatal("text rewrite lost Telegram photo", err)
	}
}

func TestProvidersNeverReceivePhotoURL(t *testing.T) {
	for _, provider := range []string{"openai", "compatible", "anthropic"} {
		t.Run(provider, func(t *testing.T) {
			in := inputDraft()
			in.ImageURL = "https://example.com/image.jpg?signature=test-marker"
			result := inputDraft()
			result.Announcement = "Новый пост"
			client, err := NewProvider(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(body, []byte("image_url")) || bytes.Contains(body, []byte("test-marker")) ||
					bytes.Contains(body, []byte("example.com/image.jpg")) || !bytes.Contains(body, []byte(`has_image\":true`)) {
					t.Fatal("provider received photo URL or lost photo constraint")
				}
				return rawResponse(200, providerResponse(t, provider, result)), nil
			})}, providerConfig(provider))
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.Rewrite(t.Context(), in, "Измени пост")
			if err != nil || got.ImageURL != in.ImageURL || got.Announcement != result.Announcement {
				t.Fatal("rewrite lost photo or edited text", err)
			}
		})
	}
}
