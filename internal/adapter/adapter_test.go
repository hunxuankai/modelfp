package adapter

import (
	"context"
	"reflect"
	"strings"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

type stubAdapter struct {
	name        string
	displayName string
	transports  []string
}

func (s *stubAdapter) Name() string        { return s.name }
func (s *stubAdapter) DisplayName() string { return s.displayName }
func (s *stubAdapter) Discover(context.Context) ([]Target, error) {
	return nil, nil
}
func (s *stubAdapter) Validate(context.Context, []Target, SampleOptions) error {
	return nil
}
func (s *stubAdapter) Transports() []string { return s.transports }
func (s *stubAdapter) RunSample(context.Context, Target, lmfpd.Challenge, SampleOptions, func(SampleProgress)) SampleProgress {
	return SampleProgress{}
}

func TestMinimumNumbersMatchesLMFPD(t *testing.T) {
	cases := []struct {
		expected int
		want     int
	}{
		{expected: -10, want: 80},
		{expected: 0, want: 80},
		{expected: 100, want: 80},
		{expected: 150, want: 83},
		{expected: 300, want: 165},
		{expected: 311, want: 172},
	}
	for _, tc := range cases {
		if got := MinimumNumbers(tc.expected); got != tc.want {
			t.Fatalf("MinimumNumbers(%d) = %d, want %d", tc.expected, got, tc.want)
		}
	}
}

func TestJoinNumbers(t *testing.T) {
	if got := JoinNumbers(nil); got != "" {
		t.Fatalf("JoinNumbers(nil) = %q, want empty", got)
	}
	if got := JoinNumbers([]int{42}); got != "42" {
		t.Fatalf("JoinNumbers([42]) = %q, want %q", got, "42")
	}
	if got := JoinNumbers([]int{1, 2, 3}); got != "1, 2, 3" {
		t.Fatalf("JoinNumbers([1,2,3]) = %q, want %q", got, "1, 2, 3")
	}
}

func TestFinalizeNumbersStrictAndRelaxed(t *testing.T) {
	nums := make([]int, 305)
	for i := range nums {
		nums[i] = (i % 355) + 1
	}

	t.Run("relaxed over-count truncates to expected", func(t *testing.T) {
		text, count, state, err := FinalizeNumbers(nums, "raw", 300, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if state != "truncated" || count != 300 {
			t.Fatalf("got state=%q count=%d, want state=truncated count=300", state, count)
		}
		wantText := JoinNumbers(nums[:300])
		if text != wantText {
			t.Fatalf("text mismatch: got len=%d want len=%d", len(text), len(wantText))
		}
	})

	t.Run("relaxed exact count completes with joined numbers", func(t *testing.T) {
		text, count, state, err := FinalizeNumbers(nums[:300], "raw", 300, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if state != "complete" || count != 300 {
			t.Fatalf("got state=%q count=%d, want state=complete count=300", state, count)
		}
		if text != JoinNumbers(nums[:300]) {
			t.Fatalf("expected joined numbers for exact relaxed match")
		}
	})

	t.Run("relaxed under expected but above minimum keeps raw text", func(t *testing.T) {
		text, count, state, err := FinalizeNumbers(nums[:200], "raw-200", 300, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if state != "complete" || count != 200 || text != "raw-200" {
			t.Fatalf("got state=%q count=%d text=%q, want complete/200/raw-200", state, count, text)
		}
	})

	t.Run("strict over-count completes with full raw text", func(t *testing.T) {
		text, count, state, err := FinalizeNumbers(nums, "raw-305", 300, true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if state != "complete" || count != 305 || text != "raw-305" {
			t.Fatalf("got state=%q count=%d text=%q, want complete/305/raw-305", state, count, text)
		}
	})

	t.Run("under minimum returns failed and error", func(t *testing.T) {
		text, count, state, err := FinalizeNumbers(nums[:10], "raw-short", 300, false)
		if err == nil {
			t.Fatal("expected error for too few numbers")
		}
		if state != "failed" || count != 10 || text != "raw-short" {
			t.Fatalf("got state=%q count=%d text=%q, want failed/10/raw-short", state, count, text)
		}
		if !strings.Contains(err.Error(), "Too few valid numbers: 10; need at least 165.") {
			t.Fatalf("unexpected error message: %q", err.Error())
		}
	})

	t.Run("zero expected enforces minimum of 80", func(t *testing.T) {
		_, count, state, err := FinalizeNumbers(nums[:79], "raw-79", 0, false)
		if err == nil || state != "failed" || count != 79 {
			t.Fatalf("got state=%q count=%d err=%v, want failed/79/non-nil", state, count, err)
		}
		text, count, state, err := FinalizeNumbers(nums[:80], "raw-80", 0, false)
		if err != nil || state != "complete" || count != 80 || text != "raw-80" {
			t.Fatalf("got state=%q count=%d text=%q err=%v, want complete/80/raw-80/nil", state, count, text, err)
		}
	})
}

func TestRegistryRegisterGetListAndErrors(t *testing.T) {
	t.Run("nil receiver safety", func(t *testing.T) {
		var r *Registry
		if err := r.Register(&stubAdapter{name: "codex"}); err == nil {
			t.Fatal("expected error when registering on nil registry")
		}
		if a, ok := r.Get("codex"); ok || a != nil {
			t.Fatalf("Get on nil registry = (%v, %v), want (nil, false)", a, ok)
		}
		if got := r.List(); len(got) != 0 {
			t.Fatalf("List on nil registry = %v, want empty", got)
		}
		if got := r.Names(); len(got) != 0 {
			t.Fatalf("Names on nil registry = %v, want empty", got)
		}
	})

	t.Run("register validation, sorted order, and case-insensitive lookup", func(t *testing.T) {
		r := NewRegistry()

		if err := r.Register(nil); err == nil {
			t.Fatal("expected error registering nil adapter")
		}
		if err := r.Register(&stubAdapter{name: "   "}); err == nil {
			t.Fatal("expected error registering empty name adapter")
		}

		codex := &stubAdapter{name: "codex", displayName: "Codex"}
		claude := &stubAdapter{name: "claude", displayName: "Claude Code"}
		aider := &stubAdapter{name: "aider", displayName: "Aider"}

		for _, a := range []Adapter{codex, claude, aider} {
			if err := r.Register(a); err != nil {
				t.Fatalf("Register(%q) failed: %v", a.Name(), err)
			}
		}

		if err := r.Register(&stubAdapter{name: "codex"}); err == nil {
			t.Fatal("expected error for duplicate exact name")
		}
		if err := r.Register(&stubAdapter{name: "  CODEX "}); err == nil {
			t.Fatal("expected error for duplicate case-insensitive trimmed name")
		}

		got, ok := r.Get("  ClAuDe ")
		if !ok || got != claude {
			t.Fatalf("Get case-insensitive trimmed failed: (%v, %v)", got, ok)
		}
		if got, ok := r.Get(""); ok || got != nil {
			t.Fatalf("Get empty = (%v, %v), want (nil, false)", got, ok)
		}
		if got, ok := r.Get("missing"); ok || got != nil {
			t.Fatalf("Get missing = (%v, %v), want (nil, false)", got, ok)
		}

		wantNames := []string{"aider", "claude", "codex"}
		if names := r.Names(); !reflect.DeepEqual(names, wantNames) {
			t.Fatalf("Names() = %v, want %v", names, wantNames)
		}

		list := r.List()
		if len(list) != 3 || list[0] != aider || list[1] != claude || list[2] != codex {
			t.Fatalf("List() order mismatch: %v", list)
		}
	})

	t.Run("zero-value registry works safely", func(t *testing.T) {
		var r Registry
		if err := r.Register(&stubAdapter{name: "codex"}); err != nil {
			t.Fatalf("Register on zero-value registry failed: %v", err)
		}
		if a, ok := r.Get("codex"); !ok || a == nil {
			t.Fatalf("Get on zero-value registry failed: (%v, %v)", a, ok)
		}
	})
}
