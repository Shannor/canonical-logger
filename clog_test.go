package clog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewJSONHandler_MessageKeyReplacement(t *testing.T) {
	var buf bytes.Buffer
	h := NewJSONHandler(&buf, nil)
	logger := slog.New(h)

	logger.Info("hello world")

	var m map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &m))
	assert.Equal(t, "hello world", m["message"])
	assert.NotContains(t, m, "msg")
}

func TestNewJSONHandler_RedactsWarningDetails(t *testing.T) {
	var buf bytes.Buffer
	h := NewJSONHandler(&buf, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			switch {
			case a.Key == "upstreamDetail" && slices.Equal(groups, []string{"itemService", "sync"}):
				return slog.Attr{}
			case a.Key == "reason" && slices.Equal(groups, []string{"itemService", "sync", "cause"}):
				return slog.String("reason", "redacted")
			default:
				return a
			}
		},
	})
	ctx := NewContextWithLogger(t.Context(), slog.New(h))
	details := Fields{
		"upstreamDetail": "internal diagnostic text",
		"cause":          Fields{"reason": "internal upstream message", "category": "timeout"},
	}
	assertRedactedWarning := func(fields Fields) {
		t.Helper()
		group := fields["itemService"].(Fields)["sync"].(Fields)
		assert.Equal(t, []any{Fields{
			"code":  "itemMetadataUnavailable",
			"cause": Fields{"reason": "redacted", "category": "timeout"},
		}}, group["warnings"])
	}
	require.NoError(t, Run(ctx, "sync-item", func(ctx context.Context) error {
		Group(ctx, "itemService.sync").Fields(details).Warning("itemMetadataUnavailable", details)
		return nil
	}))
	var line Fields
	require.NoError(t, json.Unmarshal(buf.Bytes(), &line))
	ordinary := line["itemService"].(Fields)["sync"].(Fields)
	assert.NotContains(t, ordinary, "upstreamDetail")
	assert.Equal(t, Fields{"reason": "redacted", "category": "timeout"}, ordinary["cause"])
	assertRedactedWarning(line)

	buf.Reset()
	require.NoError(t, Run(ctx, "sync-items", func(ctx context.Context) error {
		return LoopRollup(ctx, "items", []int{1}, func(ctx context.Context, _ int, _ int) error {
			Group(ctx, "itemService.sync").Warning("itemMetadataUnavailable", details)
			return nil
		})
	}))
	var rollupLine Fields
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rollupLine))
	samples := rollupLine["items"].(Fields)["warningSamples"].([]any)
	require.Len(t, samples, 1)
	assertRedactedWarning(samples[0].(Fields))
	assert.NotContains(t, buf.String(), "internal diagnostic text")
	assert.NotContains(t, buf.String(), "internal upstream message")
}

func TestNewJSONHandler_ExtendedLevels(t *testing.T) {
	tests := []struct {
		level    slog.Level
		expected string
	}{
		{LevelTrace, "TRACE"},
		{LevelDebug, "DEBUG"},
		{LevelInfo, "INFO"},
		{LevelWarn, "WARN"},
		{LevelError, "ERROR"},
		{LevelFatal, "FATAL"},
		{LevelPanic, "PANIC"},
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			var buf bytes.Buffer
			h := NewJSONHandler(&buf, &slog.HandlerOptions{Level: LevelTrace})
			logger := slog.New(h)

			logger.Log(context.Background(), tt.level, "test level")

			var m map[string]any
			require.NoError(t, json.Unmarshal(buf.Bytes(), &m))
			assert.Equal(t, tt.expected, m["level"])
			assert.Equal(t, "test level", m["message"])
		})
	}
}

func TestGCPReplaceAttr(t *testing.T) {
	var buf bytes.Buffer
	h := slog.NewJSONHandler(&buf, &slog.HandlerOptions{
		ReplaceAttr: GCPReplaceAttr,
	})
	logger := slog.New(h)

	logger.Warn("gcp alert")

	var m map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &m))
	assert.Equal(t, "WARNING", m["severity"])
	assert.Equal(t, "gcp alert", m["message"])
}

func TestNewPrettyJSONHandler_ColorByDefault(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyJSONHandler(&buf, nil)
	slog.SetDefault(slog.New(h))

	err := Run(t.Context(), "charge-card", func(ctx context.Context) error {
		Group(ctx, "request").Fields(Fields{
			"orderId":  "ord_900",
			"amountCt": 2500,
			"isRetry":  true,
		})
		return errors.New("billingService.Charge: card declined")
	})
	require.Error(t, err)

	out := buf.String()
	// Keys colored in cyan, ERROR level in bold red, error group in bold red, numbers in magenta, booleans in yellow
	assert.Contains(t, out, ansiCyan+`"level"`+ansiReset)
	assert.Contains(t, out, ansiBold+ansiRed+`"ERROR"`+ansiReset)
	assert.Contains(t, out, ansiBold+`"charge-card-failure"`+ansiReset)
	assert.Contains(t, out, ansiBold+ansiRed+`"error"`+ansiReset)
	assert.Contains(t, out, ansiRed+`"billingService.Charge: card declined"`+ansiReset)
	assert.Contains(t, out, ansiMagenta+`2500`+ansiReset)
	assert.Contains(t, out, ansiYellow+`true`+ansiReset)
}

func TestNewPrettyJSONHandler_CanonicalWideEvent(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyJSONHandler(&buf, nil).WithNoColor(true)
	logger := slog.New(h)
	slog.SetDefault(logger)

	err := Run(t.Context(), "create-campaign", func(ctx context.Context) error {
		Group(ctx, "actor").Fields(Fields{
			"requestorId": "usr_101",
			"isAdmin":     true,
		})
		Group(ctx, "request").Fields(Fields{
			"campaignId": "cmp_202",
			"recipients": 42,
		})
		Group(ctx, "campaignService.create").Fields(Fields{
			"campaignId": "cmp_202",
			"status":     "scheduled",
		})
		Group(ctx, "campaignDAO.insert").Fields(Fields{
			"table":      "campaigns",
			"durationMs": 5,
		})
		return nil
	})
	require.NoError(t, err)

	out := buf.String()
	// Verify multi-line 2-space and 4-space indentation
	assert.Contains(t, out, "\n  \"level\": \"INFO\",\n")
	assert.Contains(t, out, "\n  \"message\": \"create-campaign-success\",\n")
	assert.Contains(t, out, "  \"actor\": {\n")
	assert.Contains(t, out, "    \"isAdmin\": true")
	assert.Contains(t, out, "    \"requestorId\": \"usr_101\"")
	assert.Contains(t, out, "  \"campaignService\": {\n    \"create\": {\n")
	assert.Contains(t, out, "      \"campaignId\": \"cmp_202\"")
	assert.Contains(t, out, "      \"status\": \"scheduled\"")

	// Verify it remains valid JSON matching production schema
	var parsed map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &parsed))
	assert.Equal(t, "INFO", parsed["level"])
	assert.Equal(t, "create-campaign-success", parsed["message"])
}

func TestNewPrettyJSONHandler_FailureOutput(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyJSONHandler(&buf, nil).WithNoColor(true)
	slog.SetDefault(slog.New(h))

	err := Run(t.Context(), "charge-card", func(ctx context.Context) error {
		Group(ctx, "request").Fields(Fields{
			"orderId": "ord_900",
		})
		return errors.New("billingService.Charge: card declined")
	})
	require.Error(t, err)

	out := buf.String()
	assert.Contains(t, out, "\n  \"level\": \"ERROR\",\n")
	assert.Contains(t, out, "\n  \"message\": \"charge-card-failure\",\n")
	assert.Contains(t, out, "  \"error\": {\n    \"err\": \"billingService.Charge: card declined\"\n  }")
}

func TestNewPrettyJSONHandler_WithAttrsAndWithGroup(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyJSONHandler(&buf, &slog.HandlerOptions{Level: LevelTrace}).WithNoColor(true)
	logger := slog.New(h).
		With(slog.String("service", "billing")).
		WithGroup("http")

	logger.Log(t.Context(), LevelTrace, "trace-check", slog.Int("status", 200))

	out := buf.String()
	assert.Contains(t, out, "  \"level\": \"TRACE\",\n")
	assert.Contains(t, out, "  \"service\": \"billing\",\n")
	assert.Contains(t, out, "  \"http\": {\n    \"status\": 200\n  }")

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &parsed))
	assert.Equal(t, "TRACE", parsed["level"])
}

func TestNewPrettyJSONHandler_WithIndent(t *testing.T) {
	var buf bytes.Buffer
	h := NewPrettyJSONHandler(&buf, nil).WithIndent("", "    ").WithNoColor(true)
	logger := slog.New(h)

	logger.Info("custom-indent", slog.Group("request", slog.String("userId", "usr_1")))

	out := buf.String()
	assert.Contains(t, out, "\n    \"level\": \"INFO\",\n")
	assert.Contains(t, out, "\n    \"request\": {\n        \"userId\": \"usr_1\"\n    }\n")
}
