package adapter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

type Target struct {
	Tool    string // e.g. "codex", "claude"
	Name    string // display name, e.g. "my-provider", "default", "work.json"
	Profile string // Codex profile name or Claude settings path
	Detail  string // optional description (e.g. config file path)
}

type SampleOptions struct {
	Model     string
	Effort    string
	Strict    bool
	Timeout   time.Duration
	Transport string // "auto" | "cli" | future transports
	Extra     map[string]string
}

type SampleProgress struct {
	State              string // queued | waiting | streaming | complete | truncated | failed | cancelled
	Text               string
	RawText            string
	Count              int
	ExpectedCount      int
	FirstByteMs        *int64
	ElapsedMs          int64
	Error              string
	Transport          string
	TransportSessionID string
	TransportWarning   string
}

type Transport interface {
	Name() string
	RunSample(ctx context.Context, target Target, challenge lmfpd.Challenge, opts SampleOptions, onUpdate func(SampleProgress)) SampleProgress
}

type Adapter interface {
	Name() string
	DisplayName() string
	Discover(ctx context.Context) ([]Target, error)
	Validate(ctx context.Context, targets []Target, opts SampleOptions) error
	Transports() []string
	RunSample(ctx context.Context, target Target, challenge lmfpd.Challenge, opts SampleOptions, onUpdate func(SampleProgress)) SampleProgress
}

type Registry struct {
	mu       sync.RWMutex
	adapters map[string]Adapter
}

func NewRegistry() *Registry {
	return &Registry{
		adapters: make(map[string]Adapter),
	}
}

func normalizeAdapterKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func (r *Registry) Register(a Adapter) error {
	if r == nil {
		return errors.New("adapter registry is nil")
	}
	if a == nil {
		return errors.New("adapter cannot be nil")
	}
	key := normalizeAdapterKey(a.Name())
	if key == "" {
		return errors.New("adapter name cannot be empty")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.adapters == nil {
		r.adapters = make(map[string]Adapter)
	}
	if _, exists := r.adapters[key]; exists {
		return fmt.Errorf("adapter %q is already registered", strings.TrimSpace(a.Name()))
	}
	r.adapters[key] = a
	return nil
}

func (r *Registry) Get(name string) (Adapter, bool) {
	if r == nil {
		return nil, false
	}
	key := normalizeAdapterKey(name)
	if key == "" {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[key]
	return a, ok
}

func (r *Registry) List() []Adapter {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	list := make([]Adapter, 0, len(r.adapters))
	for _, a := range r.adapters {
		list = append(list, a)
	}
	r.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool {
		return list[i].Name() < list[j].Name()
	})
	return list
}

func (r *Registry) Names() []string {
	list := r.List()
	if len(list) == 0 {
		return nil
	}
	names := make([]string, len(list))
	for i, a := range list {
		names[i] = a.Name()
	}
	return names
}

func MinimumNumbers(expected int) int {
	if expected <= 0 {
		return 80
	}
	return max(80, int(math.Ceil(float64(expected)*0.55)))
}

func JoinNumbers(numbers []int) string {
	if len(numbers) == 0 {
		return ""
	}
	var b strings.Builder
	for i, n := range numbers {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Itoa(n))
	}
	return b.String()
}

func FinalizeNumbers(numbers []int, rawText string, expected int, strict bool) (text string, count int, state string, err error) {
	if !strict && expected > 0 && len(numbers) > expected {
		text = JoinNumbers(numbers[:expected])
		count = expected
		state = "truncated"
	} else if !strict && expected > 0 && len(numbers) == expected {
		text = JoinNumbers(numbers)
		count = expected
		state = "complete"
	} else {
		text = rawText
		count = len(numbers)
		state = "complete"
	}
	if minCount := MinimumNumbers(expected); count < minCount {
		return text, count, "failed", fmt.Errorf("Too few valid numbers: %d; need at least %d.", count, minCount)
	}
	return text, count, state, nil
}
