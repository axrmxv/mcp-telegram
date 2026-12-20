package publication

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func digest() Digest {
	return Digest{PublicationID: "edition:2026-10-02", PublicationDate: "2026-10-02", Text: "Дайджест\nhttps://go.dev/"}
}

func checkCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || SafeError(err) != want {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestSplitPreservesText(t *testing.T) {
	for name, text := range map[string]string{"short": "<b>Текст</b> & https://go.dev/?a=1&b=2", "blocks": strings.Repeat("Блок 😀\r\nhttps://go.dev/\r\n\r\n", 400), "emoji": strings.Repeat("😀 ", 5000), "spaces": strings.Repeat("x ", 20000)} {
		t.Run(name, func(t *testing.T) {
			parts, err := Split(text)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(parts, "") != text {
				t.Fatal("text changed")
			}
			for _, part := range parts {
				if len(utf16.Encode([]rune(part))) > 4000 {
					t.Fatal("UTF-16 overflow")
				}
			}
		})
	}
}

func TestSplitBoundariesAndLongURL(t *testing.T) {
	first := strings.Repeat("a", 3500) + "\r\n\r\n"
	url := "https://example.com/" + strings.Repeat("b", 600)
	parts, err := Split(first + url)
	if err != nil || len(parts) != 2 || parts[0] != first || parts[1] != url {
		t.Fatalf("bad split: %v", err)
	}
	_, err = Split("https://example.com/" + strings.Repeat("x", 4000))
	checkCode(t, err, "unsplittable_block_or_url")
	_, err = Split("ok" + strings.Repeat(" ", 8000))
	checkCode(t, err, "oversized_trailing_whitespace")
}

func TestValidation(t *testing.T) {
	for _, text := range []string{"", " \n", "source \ue200cite\ue202turn0search0\ue201", "turn1view0", "contentReference[oaicite]", "zero\x00", strings.Repeat("a", 40001), string([]byte{255})} {
		d := digest()
		d.Text = text
		checkCode(t, d.Validate(), "invalid_digest")
	}
	for _, date := range []string{"2026-02-30", "02-10-2026", "2026-1-1"} {
		d := digest()
		d.PublicationDate = date
		checkCode(t, d.Validate(), "invalid_digest")
	}
	d := digest()
	d.PublicationID = "../bad"
	checkCode(t, d.Validate(), "invalid_digest")
}
