package publication

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var boundaries = []*regexp.Regexp{regexp.MustCompile(`\r?\n\r?\n`), regexp.MustCompile(`\r?\n`)}

// Split preserves every byte and never cuts through a URL or an unbroken token.
func Split(text string) ([]string, error) {
	var parts []string
	for text != "" {
		if strings.TrimSpace(text) == "" {
			return nil, Code("oversized_trailing_whitespace")
		}
		units, end := 0, len(text)
		for i, r := range text {
			weight := 1
			if r > 0xffff {
				weight = 2
			}
			if units+weight > MaxPartUnits {
				end = i
				break
			}
			units += weight
		}
		if end < len(text) {
			cut := 0
			for _, re := range boundaries {
				for _, match := range re.FindAllStringIndex(text[:end], -1) {
					if strings.TrimSpace(text[:match[1]]) != "" {
						cut = match[1]
					}
				}
				if cut > 0 {
					break
				}
			}
			if cut == 0 {
				for i, r := range text[:end] {
					if unicode.IsSpace(r) && strings.TrimSpace(text[:i]) != "" {
						cut = i + utf8.RuneLen(r)
					}
				}
			}
			if cut == 0 {
				return nil, Code("unsplittable_block_or_url")
			}
			end = cut
		}
		if strings.TrimSpace(text[:end]) == "" {
			return nil, Code("oversized_trailing_whitespace")
		}
		parts = append(parts, text[:end])
		text = text[end:]
		if len(parts) > MaxParts {
			return nil, Code("too_many_parts")
		}
	}
	return parts, nil
}
