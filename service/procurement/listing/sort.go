package listing

import (
	"unicode"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// TextSortKey preserves the public Russian loose, numeric and script ordering in SQL BYTES comparisons.
func TextSortKey(value string) []byte {
	key := []byte{byte(scriptRank(value))}
	var buffer collate.Buffer
	return append(key, collate.New(language.Russian, collate.Loose, collate.Numeric).KeyFromString(&buffer, value)...)
}

func scriptRank(value string) int {
	for _, symbol := range value {
		switch {
		case unicode.IsDigit(symbol):
			return 0
		case unicode.Is(unicode.Cyrillic, symbol):
			return 1
		case unicode.Is(unicode.Latin, symbol):
			return 2
		}
	}
	return 3
}
