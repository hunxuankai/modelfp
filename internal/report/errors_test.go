package report

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactSecrets(t *testing.T) {
	in := "Authorization: Bearer sk-abc12345678901234567890 " +
		"header=bearer my_secret_tok_99 " +
		"raw=sk-proj_0123456789abcdefABCDEF " +
		"url=https://api.example.test/v1?api_key=secret99&token=xyz&access_token=acc123&key=k456&model=gpt-5"

	got := RedactSecrets(in)

	leaked := []string{
		"sk-abc12345678901234567890",
		"my_secret_tok_99",
		"sk-proj_0123456789abcdefABCDEF",
		"secret99",
		"xyz",
		"acc123",
		"k456",
	}
	for _, secret := range leaked {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked in %q", secret, got)
		}
	}

	expected := []string{
		"Bearer [REDACTED]",
		"bearer [REDACTED]",
		"raw=[REDACTED]",
		"api_key=[REDACTED]",
		"token=[REDACTED]",
		"access_token=[REDACTED]",
		"key=[REDACTED]",
		"model=gpt-5",
	}
	for _, marker := range expected {
		if !strings.Contains(got, marker) {
			t.Fatalf("expected %q in %q", marker, got)
		}
	}
}

func TestDeduplicateReconnectLines(t *testing.T) {
	lines := []string{
		"Reconnecting... 1/3 (HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111))",
		"Reconnecting... 2/3 (HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111))",
		"Reconnecting... 1/3 (HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111))",
		"HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111)",
		"HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111)",
		"Reconnecting... 1/3 (transient reset without final line)",
	}

	got := DeduplicateReconnectLines(lines)
	want := []string{
		"HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111)",
		"Reconnecting... 1/3 (transient reset without final line)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DeduplicateReconnectLines mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestGroupErrorsMergesDifferentRequestIDs(t *testing.T) {
	samples := []SampleReport{
		{
			Index: 1,
			State: "failed",
			Error: "\x1b[31mReconnecting... 1/3 (HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111)) HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111)\x1b[0m",
		},
		{
			Index: 2,
			State: "failed",
			Error: "HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_bbb222)",
		},
		{
			Index: 3,
			State: "failed",
			Error: "HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_ccc333)",
		},
	}

	groups := GroupSampleErrors(samples)
	if len(groups) != 1 {
		t.Fatalf("expected 1 merged group, got %d: %+v", len(groups), groups)
	}
	if !reflect.DeepEqual(groups[0].SampleIndices, []int{1, 2, 3}) {
		t.Fatalf("expected sample indices [1 2 3], got %v", groups[0].SampleIndices)
	}
	if FormatSampleIndices(groups[0].SampleIndices) != "#1, #2, #3" {
		t.Fatalf("unexpected formatted indices: %q", FormatSampleIndices(groups[0].SampleIndices))
	}
	if !strings.Contains(groups[0].Summary, "HTTP 403 Forbidden") {
		t.Fatalf("unexpected summary: %q", groups[0].Summary)
	}
	if strings.Contains(groups[0].Summary, "req_aaa111") || strings.Contains(groups[0].Summary, "Reconnecting...") {
		t.Fatalf("summary should strip reconnect noise and request_id: %q", groups[0].Summary)
	}
	if len(groups[0].Details) != 3 {
		t.Fatalf("expected 3 preserved raw details, got %d", len(groups[0].Details))
	}
	if strings.Contains(groups[0].Details[0].Message, "\x1b[") {
		t.Fatalf("expected ANSI codes stripped from detail: %q", groups[0].Details[0].Message)
	}

	// Also verify UUID and ISO timestamp normalization merge across samples.
	dynamicSamples := []SampleReport{
		{
			Index: 1,
			State: "failed",
			Error: "2026-12-15T10:00:01.123Z upstream failed trace_id=550e8400-e29b-41d4-a716-446655440000 req_alpha01",
		},
		{
			Index: 2,
			State: "failed",
			Error: "2026-12-15T10:00:09Z upstream failed trace_id=123e4567-e89b-12d3-a456-426614174000 req_beta02",
		},
	}
	dynGroups := GroupSampleErrors(dynamicSamples)
	if len(dynGroups) != 1 {
		t.Fatalf("expected dynamic timestamps/UUIDs/req IDs to merge into 1 group, got %d: %+v", len(dynGroups), dynGroups)
	}
}

func TestGroupErrorsKeepsDistinctErrorsSeparate(t *testing.T) {
	samples := []SampleReport{
		{Index: 1, State: "complete", Text: "1, 2, 3"},
		{Index: 2, State: "failed", Error: "HTTP 429 Too Many Requests: rate limit exceeded (request_id: req_1111)"},
		{Index: 3, State: "failed", Error: "context deadline exceeded after 60s"},
		{Index: 4, State: "failed", Error: "HTTP 429 Too Many Requests: rate limit exceeded (request_id: req_2222)"},
	}

	groups := GroupSampleErrors(samples)
	if len(groups) != 2 {
		t.Fatalf("expected 2 distinct groups, got %d: %+v", len(groups), groups)
	}
	if !reflect.DeepEqual(groups[0].SampleIndices, []int{2, 4}) {
		t.Fatalf("expected first group indices [2 4], got %v", groups[0].SampleIndices)
	}
	if !reflect.DeepEqual(groups[1].SampleIndices, []int{3}) {
		t.Fatalf("expected second group indices [3], got %v", groups[1].SampleIndices)
	}
}

func TestSummarizeErrorLongChinese(t *testing.T) {
	longChinese := "\x1b[31m上游服务返回异常：" + strings.Repeat("请求被上游网关策略拦截请检查账号额度与接口权限设置", 8) + " Bearer sk-secret1234567890123456\x1b[0m"
	summary := SummarizeError(longChinese)

	if !utf8.ValidString(summary) {
		t.Fatalf("summary is not valid UTF-8: %q", summary)
	}
	if strings.Contains(summary, "\x1b[") {
		t.Fatalf("summary still contains ANSI escapes: %q", summary)
	}
	if strings.Contains(summary, "sk-secret") {
		t.Fatalf("summary leaked secret: %q", summary)
	}
	if !strings.HasSuffix(summary, "…") {
		t.Fatalf("expected truncated summary to end with ellipsis, got %q", summary)
	}
	if runeCount := utf8.RuneCountInString(summary); runeCount > 120 {
		t.Fatalf("expected summary <= 120 runes, got %d: %q", runeCount, summary)
	}
}

func TestStripAndGroupRetriedErrorWithDifferentRequestIDs(t *testing.T) {
	retried := "Reconnecting... 1/3 (HTTP 403 Forbidden: blocked (request_id: req_111)) HTTP 403 Forbidden: blocked (request_id: req_222)"
	stripped := StripReconnectPrefix(retried)
	wantStripped := "HTTP 403 Forbidden: blocked (request_id: req_222)"
	if stripped != wantStripped {
		t.Fatalf("StripReconnectPrefix mismatch:\ngot:  %q\nwant: %q", stripped, wantStripped)
	}

	multilineRetried := "Reconnecting... 1/3 (HTTP 403 Forbidden: blocked (request_id: req_111))\n" +
		"Reconnecting... 2/3 (HTTP 403 Forbidden: blocked (request_id: req_222))\n" +
		"HTTP 403 Forbidden: blocked (request_id: req_333)"
	if got := StripReconnectPrefix(multilineRetried); got != "HTTP 403 Forbidden: blocked (request_id: req_333)" {
		t.Fatalf("StripReconnectPrefix multiline mismatch: %q", got)
	}

	samples := []SampleReport{
		{Index: 1, State: "failed", Error: retried},
		{Index: 2, State: "failed", Error: "HTTP 403 Forbidden: blocked (request_id: req_444)"},
		{Index: 3, State: "failed", Error: multilineRetried},
	}
	groups := GroupSampleErrors(samples)
	if len(groups) != 1 {
		t.Fatalf("expected 1 merged group, got %d: %+v", len(groups), groups)
	}
	if !reflect.DeepEqual(groups[0].SampleIndices, []int{1, 2, 3}) {
		t.Fatalf("expected indices [1 2 3], got %v", groups[0].SampleIndices)
	}
	wantSummary := "HTTP 403 Forbidden: blocked"
	if groups[0].Summary != wantSummary {
		t.Fatalf("unexpected group summary:\ngot:  %q\nwant: %q", groups[0].Summary, wantSummary)
	}
	if got := SummarizeError(retried); got != wantSummary {
		t.Fatalf("unexpected SummarizeError:\ngot:  %q\nwant: %q", got, wantSummary)
	}
}

func TestSummarizeReconnectOnlyWrapperNoDanglingParen(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   "Reconnecting... 1/3 (HTTP 403 Forbidden: Provider blocked)",
			want: "HTTP 403 Forbidden: Provider blocked",
		},
		{
			in:   "Reconnecting... 2/3 (HTTP 403 Forbidden: Provider blocked (request_id: req_111))",
			want: "HTTP 403 Forbidden: Provider blocked",
		},
		{
			in:   "WARN: Reconnecting... 1/3 (HTTP 502 Bad Gateway)",
			want: "HTTP 502 Bad Gateway",
		},
	}
	for _, tc := range cases {
		got := SummarizeError(tc.in)
		if got != tc.want {
			t.Fatalf("SummarizeError(%q):\ngot:  %q\nwant: %q", tc.in, got, tc.want)
		}
	}
}

func TestRedactSecretsPreservesDelimiters(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   "(Bearer sk-secret12345678901234)",
			want: "(Bearer [REDACTED])",
		},
		{
			in:   "(GET https://a.test?api_key=secret)",
			want: "(GET https://a.test?api_key=[REDACTED])",
		},
		{
			in:   "[Bearer tok_abc]; <https://a.test?token=tok_xyz>",
			want: "[Bearer [REDACTED]]; <https://a.test?token=[REDACTED]>",
		},
	}
	for _, tc := range cases {
		got := RedactSecrets(tc.in)
		if got != tc.want {
			t.Fatalf("RedactSecrets(%q):\ngot:  %q\nwant: %q", tc.in, got, tc.want)
		}
	}
}

func TestDeduplicateReconnectLinesTrimmedConsistency(t *testing.T) {
	lines := []string{
		"Reconnecting... 1/3 (err)",
		"  err  ",
	}
	got := DeduplicateReconnectLines(lines)
	want := []string{"  err  "}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DeduplicateReconnectLines mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestCleanTextStandaloneCR(t *testing.T) {
	if got := CleanText("foo\rbar\r\nbaz"); got != "foo\nbar\nbaz" {
		t.Fatalf("CleanText standalone CR mismatch: %q", got)
	}
}

func TestGroupSampleErrorsSkipsANSIOnly(t *testing.T) {
	samples := []SampleReport{
		{Index: 1, State: "failed", Error: "\x1b[31m\x1b[0m"},
		{Index: 2, State: "failed", Error: "\x1b[31m   \r\n\t\x1b[0m"},
	}
	groups := GroupSampleErrors(samples)
	if len(groups) != 0 {
		t.Fatalf("expected ANSI-only errors to be skipped, got %+v", groups)
	}
}
