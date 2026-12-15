package report

import (
	"fmt"
	"regexp"
	"strings"
)

const maxSummaryRunes = 120

var (
	reANSI             = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	reBearer           = regexp.MustCompile(`(?i)(\bBearer\s+)[^\s,"')\];>]+`)
	reSKSecret         = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}\b`)
	reQuerySecret      = regexp.MustCompile(`(?i)([?&](?:api[_-]?key|access_token|token|key)=)[^&#\s,"')\];>]+`)
	reReconnectLine    = regexp.MustCompile(`^Reconnecting\.\.\.\s+\d+/\d+\s+\((.+)\)$`)
	reReconnectStart   = regexp.MustCompile(`Reconnecting\.\.\.\s+\d+/\d+\s+\(`)
	reRequestID        = regexp.MustCompile(`(?i)\b(?:request[_-]?id|trace[_-]?id|req[_-]?id)\s*[:=]\s*[^\s,)\]"']+`)
	reStandaloneReqID  = regexp.MustCompile(`\breq_[A-Za-z0-9_-]{4,}\b`)
	reUUID             = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	reISOTimestamp     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?`)
	reWhitespace       = regexp.MustCompile(`\s+`)
	reParenRequestID   = regexp.MustCompile(`(?i)\s*\(\s*(?:request[_-]?id|trace[_-]?id|req[_-]?id)\s*[:=]\s*[^)]*\)`)
	reTrailingReqID    = regexp.MustCompile(`(?i)[,;\s]*(?:request[_-]?id|trace[_-]?id|req[_-]?id)\s*[:=]\s*[^\s,)\]"']+$`)
	reHTTPStatusPrefix = regexp.MustCompile(`(?i)\b(?:HTTP\s+\d{3}|status(?:\s+code)?\s*[:=]?\s*\d{3})\b`)
)

// CleanText strips ANSI escapes and control characters (preserving tabs and newlines),
// normalizes CRLF and standalone CR to LF, and trims surrounding whitespace.
func CleanText(s string) string {
	s = reANSI.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' || r == '\n' || (r >= 0x20 && r != 0x7f) {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// RedactSecrets masks bearer tokens, sk- keys, and secret query parameters.
func RedactSecrets(s string) string {
	s = reBearer.ReplaceAllString(s, "${1}[REDACTED]")
	s = reSKSecret.ReplaceAllString(s, "[REDACTED]")
	s = reQuerySecret.ReplaceAllString(s, "${1}[REDACTED]")
	return s
}

// DeduplicateReconnectLines removes duplicate lines preserving order and drops
// "Reconnecting... N/M (<reason>)" lines when <reason> is already present.
func DeduplicateReconnectLines(lines []string) []string {
	unique := make([]string, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	seenTrimmed := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		if _, ok := seen[line]; ok {
			continue
		}
		seen[line] = struct{}{}
		seenTrimmed[strings.TrimSpace(line)] = struct{}{}
		unique = append(unique, line)
	}

	out := make([]string, 0, len(unique))
	for _, line := range unique {
		if m := reReconnectLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			reason := strings.TrimSpace(m[1])
			if _, ok := seenTrimmed[reason]; ok {
				continue
			}
		}
		out = append(out, line)
	}
	return out
}

// StripReconnectPrefix removes redundant "Reconnecting... N/M (<reason>)" segments
// when the inner reason already appears elsewhere in the same error string.
func StripReconnectPrefix(s string) string {
	if strings.Contains(s, "\n") {
		rawLines := strings.Split(s, "\n")
		trimmed := make([]string, 0, len(rawLines))
		for _, line := range rawLines {
			if t := strings.TrimSpace(line); t != "" {
				trimmed = append(trimmed, t)
			}
		}
		s = strings.Join(DeduplicateReconnectLines(trimmed), "\n")
	}

	offset := 0
	for offset < len(s) {
		loc := reReconnectStart.FindStringIndex(s[offset:])
		if loc == nil {
			break
		}
		start := offset + loc[0]
		openIdx := offset + loc[1] - 1

		closeIdx := findMatchingParen(s, openIdx)
		if closeIdx < 0 {
			break
		}

		inner := strings.TrimSpace(s[openIdx+1 : closeIdx])
		before := strings.TrimSpace(s[:start])
		after := strings.TrimSpace(s[closeIdx+1:])

		var rest string
		switch {
		case before == "":
			rest = after
		case after == "":
			rest = before
		case strings.Contains(s, "\n"):
			rest = before + "\n" + after
		default:
			rest = before + " " + after
		}

		if inner != "" && rest != "" && containsNormalized(rest, inner) {
			s = rest
			offset = 0
			continue
		}
		offset = closeIdx + 1
	}

	return strings.TrimSpace(s)
}

func findMatchingParen(s string, openIdx int) int {
	depth := 0
	for i := openIdx; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func normalizeDynamicTokens(s string) string {
	s = reRequestID.ReplaceAllString(s, "request_id=[ID]")
	s = reStandaloneReqID.ReplaceAllString(s, "[REQ_ID]")
	s = reUUID.ReplaceAllString(s, "[UUID]")
	s = reISOTimestamp.ReplaceAllString(s, "[TIME]")
	s = reWhitespace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func containsCollapsed(haystack, needle string) bool {
	if strings.Contains(haystack, needle) {
		return true
	}
	normHaystack := strings.TrimSpace(reWhitespace.ReplaceAllString(haystack, " "))
	normNeedle := strings.TrimSpace(reWhitespace.ReplaceAllString(needle, " "))
	return normNeedle != "" && strings.Contains(normHaystack, normNeedle)
}

func containsNormalized(haystack, needle string) bool {
	if containsCollapsed(haystack, needle) {
		return true
	}
	normHaystack := strings.ToLower(normalizeDynamicTokens(haystack))
	normNeedle := strings.ToLower(normalizeDynamicTokens(needle))
	return normNeedle != "" && strings.Contains(normHaystack, normNeedle)
}

func unwrapReconnectWrappers(s string) string {
	offset := 0
	for offset < len(s) {
		loc := reReconnectStart.FindStringIndex(s[offset:])
		if loc == nil {
			break
		}
		start := offset + loc[0]
		openIdx := offset + loc[1] - 1
		closeIdx := findMatchingParen(s, openIdx)
		if closeIdx < 0 {
			break
		}
		inner := strings.TrimSpace(s[openIdx+1 : closeIdx])
		before := strings.TrimSpace(s[:start])
		after := strings.TrimSpace(s[closeIdx+1:])

		parts := make([]string, 0, 3)
		if before != "" {
			parts = append(parts, before)
		}
		if inner != "" {
			parts = append(parts, inner)
		}
		if after != "" {
			parts = append(parts, after)
		}
		s = strings.Join(parts, " ")
		offset = 0
	}
	return strings.TrimSpace(s)
}

// NormalizeErrorKey produces a canonical grouping key by cleaning, redacting,
// stripping redundant reconnect prefixes, and replacing dynamic IDs/timestamps.
func NormalizeErrorKey(msg string) string {
	return normalizeCleanedErrorKey(RedactSecrets(CleanText(msg)))
}

func normalizeCleanedErrorKey(cleaned string) string {
	s := StripReconnectPrefix(cleaned)
	return strings.ToLower(normalizeDynamicTokens(s))
}

// SummarizeError extracts a concise single-line summary capped at 120 runes.
func SummarizeError(msg string) string {
	return summarizeCleanedError(RedactSecrets(CleanText(msg)))
}

func summarizeCleanedError(cleaned string) string {
	s := StripReconnectPrefix(cleaned)

	candidate := ""
	lines := strings.Split(s, "\n")
	nonEmpty := make([]string, 0, len(lines))
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if unwrapped := unwrapReconnectWrappers(t); unwrapped != "" {
			t = unwrapped
		}
		nonEmpty = append(nonEmpty, t)
		if candidate == "" {
			if loc := reHTTPStatusPrefix.FindStringIndex(t); loc != nil {
				candidate = strings.TrimSpace(t[loc[0]:])
			}
		}
	}
	if candidate == "" {
		candidate = strings.Join(nonEmpty, " ")
	}

	candidate = reWhitespace.ReplaceAllString(candidate, " ")
	candidate = reParenRequestID.ReplaceAllString(candidate, "")
	candidate = reTrailingReqID.ReplaceAllString(candidate, "")
	candidate = strings.TrimSpace(reWhitespace.ReplaceAllString(candidate, " "))

	runes := []rune(candidate)
	if len(runes) > maxSummaryRunes {
		candidate = strings.TrimSpace(string(runes[:maxSummaryRunes-1])) + "…"
	}
	return candidate
}

// GroupSampleErrors groups sample errors by their normalized key while preserving
// first-appearance order and retaining each sample's full redacted error message.
func GroupSampleErrors(samples []SampleReport) []ErrorGroup {
	var groups []ErrorGroup
	indexByKey := make(map[string]int)

	for _, sample := range samples {
		cleaned := RedactSecrets(CleanText(sample.Error))
		if cleaned == "" {
			continue
		}
		key := normalizeCleanedErrorKey(cleaned)
		detail := SampleErrorDetail{
			SampleIndex: sample.Index,
			Message:     cleaned,
		}
		if idx, ok := indexByKey[key]; ok {
			groups[idx].SampleIndices = append(groups[idx].SampleIndices, sample.Index)
			groups[idx].Details = append(groups[idx].Details, detail)
			continue
		}
		indexByKey[key] = len(groups)
		groups = append(groups, ErrorGroup{
			SampleIndices: []int{sample.Index},
			Summary:       summarizeCleanedError(cleaned),
			Details:       []SampleErrorDetail{detail},
		})
	}
	return groups
}

// FormatSampleIndices formats sample indices such as [1, 2, 3] as "#1, #2, #3".
func FormatSampleIndices(indices []int) string {
	if len(indices) == 0 {
		return ""
	}
	parts := make([]string, len(indices))
	for i, idx := range indices {
		parts[i] = fmt.Sprintf("#%d", idx)
	}
	return strings.Join(parts, ", ")
}
