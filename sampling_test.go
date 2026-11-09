package clog

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLevelSampler(t *testing.T) {
	tests := []struct {
		name       string
		sampleRate float64
		level      slog.Level
		expected   bool
	}{
		{"Sampling 100% Info", 1.0, LevelInfo, true},
		{"Sampling 100% Warn", 1.0, LevelWarn, true},
		{"Sampling 100% Error", 1.0, LevelError, true},
		{"Sampling 0% Info", 0.0, LevelInfo, false},
		{"Sampling 0% Warn", 0.0, LevelWarn, false},
		{"Sampling 0% Error", 0.0, LevelError, false},
		{"Sampling 0% Fatal", 0.0, LevelFatal, false},
		{"Sampling 0% Panic", 0.0, LevelPanic, false},
		{"Sampling 0% Debug", 0.0, LevelDebug, false},
		{"Sampling 0% Trace", 0.0, LevelTrace, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := LevelSampler{SampleRate: tt.sampleRate}
			assert.Equal(t, tt.expected, s.Sample(tt.level))
		})
	}
}

func TestSamplingHandler(t *testing.T) {
	var buf bytes.Buffer
	inner := slog.NewJSONHandler(&buf, nil)
	sampler := NewSamplingHandler(inner, 0.0)

	logger := slog.New(sampler)
	logger.Error("dropped error at 0%")
	logger.Info("dropped info at 0%")
	assert.Empty(t, buf.String())

	fullSampler := NewSamplingHandler(inner, 1.0)
	fullLogger := slog.New(fullSampler)
	fullLogger.Info("kept at 100%")
	assert.Contains(t, buf.String(), "kept at 100%")
}

func TestSamplingHandler_SharesStateAcrossDerivedLoggers(t *testing.T) {
	var buf bytes.Buffer
	inner := slog.NewJSONHandler(&buf, nil)
	// Sample 1 out of every 5 logs (20%): 10 logs = 2 windows of 5 -> exactly 2 logs emitted
	sampler := NewSamplingHandler(inner, 0.2)
	baseLogger := slog.New(sampler)

	for i := range 10 {
		reqLogger := baseLogger.With(slog.Int("req", i)).WithGroup("meta")
		reqLogger.Info("request completed")
	}

	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	require.Len(t, lines, 2, "expected exactly 2 of 10 logs to be emitted across 2 windows of 5")
}

func TestSamplingHandler_UnbiasedDistributionAcrossItems(t *testing.T) {
	// Verify that a 25% sample rate over a repeating 4-item loop emits 1 per window of 4
	// and shifts fairly across all 4 positions rather than locking onto index 3.
	seenIndex := make(map[int]int)
	s := LevelSampler{SampleRate: 0.25}

	const rounds = 200
	totalSampled := 0
	for range rounds {
		for idx := range 4 {
			if s.Sample(LevelInfo) {
				seenIndex[idx]++
				totalSampled++
			}
		}
	}

	// Exactly 1 per window of 4 across 200 rounds = 200 total sampled
	assert.Equal(t, rounds, totalSampled)
	for idx := range 4 {
		assert.Greater(t, seenIndex[idx], 20, "expected every loop position %d to be sampled fairly", idx)
	}
}

func TestSamplingHandler_DisabledInnerLevelShortCircuits(t *testing.T) {
	var buf bytes.Buffer
	inner := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	sampler := NewSamplingHandler(inner, 1.0)
	logger := slog.New(sampler)

	logger.Debug("debug disabled by inner handler")
	assert.Empty(t, buf.String())

	logger.Info("info enabled by inner handler")
	assert.Contains(t, buf.String(), "info enabled by inner handler")
}

func TestSamplingHandlerWithEvaluator(t *testing.T) {
	var buf bytes.Buffer
	inner := NewJSONHandler(&buf, nil)
	sampler := NewSamplingHandlerWithEvaluator(inner, 0.0, func(ctx context.Context, bag *FieldBag) bool {
		if bag == nil {
			return false
		}
		actor := bag.getGroup("actor")
		return actor["tier"] == "premium"
	})
	logger := slog.New(sampler)

	// Free tier should be dropped
	freeCtx := NewContext(context.Background())
	WithGroupField(freeCtx, "actor", "tier", "free")
	logger.InfoContext(freeCtx, "free request")
	assert.Empty(t, buf.String())

	// Premium tier should be sampled
	premiumCtx := NewContext(context.Background())
	WithGroupField(premiumCtx, "actor", "tier", "premium")
	logger.InfoContext(premiumCtx, "premium request")
	assert.Contains(t, buf.String(), "premium request")

	// Warn is also evaluated uniformly via the evaluator
	buf.Reset()
	logger.WarnContext(freeCtx, "free warning")
	assert.Empty(t, buf.String())

	logger.WarnContext(premiumCtx, "premium warning")
	assert.Contains(t, buf.String(), "premium warning")
}

func TestSamplingHandler_ParentAlwaysEmittedWhenChildSampled(t *testing.T) {
	// Across 50 runs at 25% sampling, whenever a child LoopEmit iteration is emitted,
	// the enclosing parent Run must also be emitted 100% of the time (never orphaned).
	for range 50 {
		var buf bytes.Buffer
		handler := NewSamplingHandler(NewJSONHandler(&buf, nil), 0.25)
		slog.SetDefault(slog.New(handler))

		items := []string{"itm_0", "itm_1", "itm_2", "itm_3"}
		_ = Run(t.Context(), "parent-batch", func(ctx context.Context) error {
			return LoopEmit(ctx, "child-item", items, func(iterCtx context.Context, i int, item string) error {
				WithGroupField(iterCtx, "request", "itemId", item)
				return nil
			})
		})

		lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
		require.Len(t, lines, 2, "expected 1 sampled child + 1 parent on every run")
		assert.Contains(t, string(lines[0]), "child-item-success")
		assert.Contains(t, string(lines[1]), "parent-batch-success")
	}
}
