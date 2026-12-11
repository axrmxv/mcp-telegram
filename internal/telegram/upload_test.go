package telegram

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"testing"
)

func TestPhotoUploadsOriginalBytesDirectlyToTelegram(t *testing.T) {
	var photo bytes.Buffer
	if err := png.Encode(&photo, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	source := "upload:" + base64.StdEncoding.EncodeToString(photo.Bytes())
	for _, private := range []bool{false, true} {
		t.Run(map[bool]string{true: "review", false: "channel"}[private], func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "api.telegram.org" || r.URL.Path != "/bot"+testToken+"/sendPhoto" {
					t.Fatal("upload went to another service")
				}
				reader, err := r.MultipartReader()
				if err != nil {
					t.Fatal(err)
				}
				fields := map[string]string{}
				photos := 0
				for {
					part, err := reader.NextPart()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					data, err := io.ReadAll(part)
					if err != nil {
						t.Fatal(err)
					}
					if part.FormName() == "photo" {
						photos++
						if !bytes.Equal(data, photo.Bytes()) || part.Header.Get("Content-Type") != "image/png" || part.FileName() != "photo.png" {
							t.Fatal("photo bytes changed")
						}
					} else {
						fields[part.FormName()] = string(data)
					}
				}
				var entities []messageEntity
				if photos != 1 || fields["caption"] != "Post\n\nЧитать статью" || json.Unmarshal([]byte(fields["caption_entities"]), &entities) != nil || len(entities) != 1 || entities[0].URL != "https://telegra.ph/Test-12-09" {
					t.Fatal("invalid multipart caption")
				}
				if private {
					if fields["chat_id"] != "123456789" {
						t.Fatal("wrong reviewer")
					}
					result := reviewMessage(99).(map[string]any)
					result["photo"] = []map[string]string{{"file_id": "saved-upload"}}
					return reviewResponse(result), nil
				}
				if fields["chat_id"] != testChannel {
					t.Fatal("wrong channel")
				}
				return response(200, `{"ok":true,"result":{"message_id":88,"chat":{"id":-100123456,"type":"channel"}}}`), nil
			})}
			if private {
				id, err := NewReviewBot(client, testToken, reviewEditor).SendPost(t.Context(), "Post\n\nЧитать статью", "https://telegra.ph/Test-12-09", source)
				if err != nil || id != "saved-upload" {
					t.Fatal(id, err)
				}
			} else {
				id, err := New(client, testToken, testChannel).SendAnnouncement(t.Context(), "Post\n\nЧитать статью", "https://telegra.ph/Test-12-09", source)
				if err != nil || id != 88 {
					t.Fatal(id, err)
				}
			}
		})
	}
}
