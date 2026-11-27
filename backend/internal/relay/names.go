package relay

import (
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

// fallbackName is used when no usable file name can be derived (D-04).
const fallbackName = "download"

// invalidNameRunes are replaced with '_' by SanitizeFileName: the characters
// Windows forbids in file names, plus both path separators.
const invalidNameRunes = `<>:"|?*\`

// parseContentDisposition extracts a file name from a Content-Disposition
// header value, preferring the RFC 5987 encoded form filename*= over the
// plain filename= form (D-04 source priority). It returns "" when absent.
func parseContentDisposition(v string) string {
	if v == "" {
		return ""
	}
	segments := strings.Split(v, ";")
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if len(seg) >= 10 && strings.EqualFold(seg[:10], "filename*=") {
			val := strings.TrimSpace(seg[10:])
			// charset'lang'percent-encoded-value
			parts := strings.SplitN(val, "'", 3)
			if len(parts) != 3 {
				continue
			}
			if dec, err := url.PathUnescape(parts[2]); err == nil {
				return dec
			}
		}
	}
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if len(seg) >= 9 && strings.EqualFold(seg[:9], "filename=") {
			val := strings.TrimSpace(seg[9:])
			if unq, err := strconv.Unquote(val); err == nil {
				return unq
			}
			return strings.Trim(val, `"`)
		}
	}
	return ""
}

// nameFromURL returns the last path segment of u, URL-decoded, or "".
func nameFromURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	s := strings.TrimRight(u.Path, "/")
	if i := strings.LastIndexAny(s, `/\`); i >= 0 {
		s = s[i+1:]
	}
	return s
}

// SanitizeFileName applies the D-04 rules and always returns a non-empty,
// separator-free name safe to join onto a directory.
func SanitizeFileName(name string) string {
	// 1. Keep only the last path component.
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	// 2. Replace forbidden characters and control characters.
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(invalidNameRunes, r) {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	// 3. Windows forbids trailing spaces and dots; leading ones are confusing.
	name = strings.Trim(b.String(), " .")
	// 4. Cap the length in bytes without splitting a rune.
	if len(name) > MaxFileNameBytes {
		cut := MaxFileNameBytes
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = strings.TrimRight(name[:cut], " .")
	}
	// 5. No separators remain, so no traversal segment can exist; only the
	// degenerate names need the fallback.
	if name == "" || name == "." || name == ".." {
		return fallbackName
	}
	return name
}

// pickFileName resolves the file name for a new task per D-04: an explicit
// user-supplied name wins, then Content-Disposition, then the URL path of the
// original and the final (post-redirect) request, then the fallback. It
// returns the sanitized name and the raw source name it came from.
func pickFileName(explicit, contentDisposition string, originalURL, finalURL *url.URL) (picked, original string) {
	for _, c := range []string{
		strings.TrimSpace(explicit),
		parseContentDisposition(contentDisposition),
		nameFromURL(originalURL),
		nameFromURL(finalURL),
		fallbackName,
	} {
		if c != "" {
			original = c
			break
		}
	}
	return SanitizeFileName(original), original
}

// baseNameOfPart strips a trailing .partNNNN from a part file name and reports
// whether name was a part file at all (FR-20 / FR-21).
func baseNameOfPart(name string) (string, bool) {
	i, ok := partSuffixStart(name)
	if !ok {
		return "", false
	}
	return name[:i], true
}

// partSuffixStart returns the index of ".partNNNN" at the end of name.
func partSuffixStart(name string) (int, bool) {
	const suffixLen = len(".part") + 4 // .partNNNN
	i := len(name) - suffixLen
	if i <= 0 || name[i:i+5] != ".part" {
		return 0, false
	}
	for _, r := range name[i+5:] {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	return i, true
}

// partIndexOfPart returns the 1-based part number encoded in a .partNNNN name.
func partIndexOfPart(name string) int {
	i, ok := partSuffixStart(name)
	if !ok {
		return 0
	}
	n := 0
	for _, r := range name[i+5:] {
		n = n*10 + int(r-'0')
	}
	return n
}
