package clog

import (
	"context"
	"log/slog"
	"math"
	"math/rand/v2"
	"sync"
)

// SampleEvaluator determines whether a log record should be sampled based on
// the request/task context and accumulated FieldBag.
type SampleEvaluator func(ctx context.Context, bag *FieldBag) bool

// LevelSampler determines whether a log record should be sampled based on SampleRate.
// All log levels are sampled uniformly at SampleRate (0.0 to 1.0) using stratified
// random window sampling, or via Evaluator if provided.
type LevelSampler struct {
	// SampleRate is the probability of a log being sampled (0.0 to 1.0),
	// applied uniformly across all log levels.
	SampleRate float64
	// Evaluator is an optional callback for contextual sampling decisions.
	// When non-nil, Evaluator is called instead of rate-based sampling.
	Evaluator SampleEvaluator

	mu     sync.Mutex
	step   uint64
	target uint64
}

// Sample reports whether a record at lvl should be emitted.
// Within each window of N = round(1/SampleRate) records, exactly one random index
// in [0, N) is chosen so each window yields a predictable sample count while every
// position has an equal 1/N probability of being selected.
func (s *LevelSampler) Sample(_ slog.Level) bool {
	if s.SampleRate >= 1.0 {
		return true
	}
	if s.SampleRate <= 0.0 {
		return false
	}
	n := uint64(math.Round(1.0 / s.SampleRate))
	if n <= 1 {
		return true
	}

	s.mu.Lock()
	pos := s.step
	if pos == 0 {
		s.target = rand.Uint64N(n)
	}
	target := s.target
	s.step = (pos + 1) % n
	s.mu.Unlock()

	return pos == target
}

// SampleContext reports whether a record at lvl should be emitted, evaluating
// the optional Evaluator with the context and its FieldBag before rate sampling.
// If any child Unit of Work (such as a LoopEmit iteration) under this FieldBag was
// already sampled and emitted, the parent FieldBag is always emitted so child logs
// are never orphaned without their parent summary.
func (s *LevelSampler) SampleContext(ctx context.Context, lvl slog.Level) bool {
	bag := BagFromContext(ctx)
	if bag != nil && bag.hasEmittedChild() {
		return true
	}
	var sampled bool
	if s.Evaluator != nil {
		sampled = s.Evaluator(ctx, bag)
	} else {
		sampled = s.Sample(lvl)
	}
	if sampled && bag != nil {
		bag.markParentChildEmitted()
	}
	return sampled
}

// SamplingHandler wraps an slog.Handler with uniform representative sampling.
type SamplingHandler struct {
	handler slog.Handler
	sampler *LevelSampler
}

// NewSamplingHandler creates a SamplingHandler wrapping the given slog.Handler.
func NewSamplingHandler(h slog.Handler, sampleRate float64) *SamplingHandler {
	return &SamplingHandler{
		handler: h,
		sampler: &LevelSampler{SampleRate: sampleRate},
	}
}

// NewSamplingHandlerWithEvaluator creates a SamplingHandler with a custom contextual SampleEvaluator.
func NewSamplingHandlerWithEvaluator(h slog.Handler, sampleRate float64, evaluator SampleEvaluator) *SamplingHandler {
	return &SamplingHandler{
		handler: h,
		sampler: &LevelSampler{
			SampleRate: sampleRate,
			Evaluator:  evaluator,
		},
	}
}

// Enabled implements slog.Handler.Enabled, checking the underlying handler first
// before applying level and contextual sampling.
func (h *SamplingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if !h.handler.Enabled(ctx, level) {
		return false
	}
	return h.sampler.SampleContext(ctx, level)
}

// Handle implements slog.Handler.Handle.
func (h *SamplingHandler) Handle(ctx context.Context, r slog.Record) error {
	return h.handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.WithAttrs, sharing the underlying sampler state.
func (h *SamplingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &SamplingHandler{
		handler: h.handler.WithAttrs(attrs),
		sampler: h.sampler,
	}
}

// WithGroup implements slog.Handler.WithGroup, sharing the underlying sampler state.
func (h *SamplingHandler) WithGroup(name string) slog.Handler {
	return &SamplingHandler{
		handler: h.handler.WithGroup(name),
		sampler: h.sampler,
	}
}
