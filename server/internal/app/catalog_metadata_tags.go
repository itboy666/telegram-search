package app

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	catalogMetadataTagLimit     = 255
	catalogMetadataHashtagLimit = 64
)

func catalogHashtagCharacter(c rune) bool {
	return unicode.IsLetter(c) || unicode.IsDigit(c) || unicode.IsMark(c) || c == '_'
}

func catalogHashtagSegmentBoundary(c rune) bool {
	// URL paths may contain parentheses, commas and semicolons. Even
	// full-width punctuation can normalize into legal URL characters, so
	// conservatively keep URL context until an unambiguous text boundary.
	return unicode.IsSpace(c) || strings.ContainsRune("<>\"'", c)
}

// catalogMetadataHashtags extracts complete hashtags, including Chinese,
// full-width spellings and adjacent labels (#甲#乙). It intentionally does not
// treat C#, words containing a hash, or URL fragments as labels.
func catalogMetadataHashtags(values ...string) []string {
	tags := make([]string, 0)
	seen := map[string]bool{}
	for _, value := range values {
		text := []rune(norm.NFKC.String(value))
		previousEnd := -1
		urlFragment := false
		for i := 0; i < len(text); i++ {
			// Track URL context in a single pass rather than repeatedly scanning
			// back through potentially thousands of adjacent hashtags.
			if catalogHashtagSegmentBoundary(text[i]) {
				urlFragment = false
			} else if strings.ContainsRune("/?=&", text[i]) ||
				(text[i] == '.' && i >= 3 && strings.EqualFold(string(text[i-3:i]), "www")) {
				urlFragment = true
			}
			if text[i] != '#' {
				continue
			}
			if i != previousEnd && i > 0 && catalogHashtagCharacter(text[i-1]) {
				continue
			}
			if urlFragment {
				continue
			}
			if i+1 >= len(text) || unicode.IsMark(text[i+1]) {
				continue
			}
			end := i + 1
			for end < len(text) && catalogHashtagCharacter(text[end]) {
				end++
			}
			length := end - i - 1
			previousEnd = end
			if length > 0 && length <= catalogMetadataHashtagLimit {
				tag := string(text[i+1 : end])
				key := strings.ToLower(tag)
				if !seen[key] {
					seen[key] = true
					tags = append(tags, tag)
				}
			}
			// Do not truncate an oversized hashtag into a different label.
			i = end - 1
		}
	}
	return tags
}

// catalogMetadataTags preserves manual tags and appends explicit labels from
// the title and description. The database limit is in Unicode characters;
// labels are only added whole, never sliced to fit the remaining space.
func catalogMetadataTags(title, description, existingTags string) string {
	tags := make([]string, 0)
	seen := map[string]bool{}
	total := 0
	add := func(tag string) {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			return
		}
		key := strings.ToLower(norm.NFKC.String(tag))
		if seen[key] {
			return
		}
		seen[key] = true
		added := utf8.RuneCountInString(tag)
		if len(tags) > 0 {
			added++ // comma separator
		}
		if total+added > catalogMetadataTagLimit {
			return
		}
		tags = append(tags, tag)
		total += added
	}
	for _, tag := range strings.FieldsFunc(existingTags, func(c rune) bool {
		return c == ',' || c == '，' || c == '\n' || c == '\r'
	}) {
		add(tag)
	}
	for _, tag := range catalogMetadataHashtags(title, description) {
		add(tag)
	}
	return strings.Join(tags, ",")
}
