package telegraph

import (
	"errors"
	"net/http"
	"testing"

	"mcp-telegram/internal/publication"
)

func TestEditPagePreservesPathAndRejectsMismatchedReceipt(t *testing.T) {
	for _, receiptPath := range []string{"Saved-12-09", "Other-12-09"} {
		t.Run(receiptPath, func(t *testing.T) {
			client := New(&http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/editPage" || r.Method != http.MethodPost || r.FormValue("path") != "Saved-12-09" || r.FormValue("title") != "Changed" || r.FormValue("content") != `[{"tag":"p","children":["New"]}]` || r.FormValue("access_token") != "synthetic-token" {
					t.Fatal("invalid edit request")
				}
				return response(200, `{"ok":true,"result":{"path":"`+receiptPath+`","url":"https://telegra.ph/`+receiptPath+`"}}`), nil
			})}, "synthetic-token")
			path, _, err := client.EditPage(t.Context(), "Saved-12-09", "Changed", []byte(`[{"tag":"p","children":["New"]}]`))
			if receiptPath == "Saved-12-09" {
				if err != nil || path != receiptPath {
					t.Fatal(path, err)
				}
			} else {
				var failure *publication.SendFailure
				if !errors.As(err, &failure) || failure.Code != "telegraph_outcome_unknown" || failure.Outcome != publication.PartUnknown {
					t.Fatal("wrong edit receipt accepted", err)
				}
			}
		})
	}
}
