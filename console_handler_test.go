package clog

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConsoleHandler_BasicAndCanonicalGroups(t *testing.T) {
	var buf bytes.Buffer
	h := NewConsoleHandler(&buf, &ConsoleHandlerOptions{
		Level:   LevelTrace,
		NoColor: true,
	})
	logger := slog.New(h)

	ctx := NewContext(context.Background())
	WithField(ctx, "status", 200)
	WithGroupFields(ctx, "actor", Fields{
		"requestorId": "usr_123",
	})
	WithGroupField(ctx, "db.queryOrders", "rows", 5)
	recordResult(ctx, "list-orders", nil)

	bag := BagFromContext(ctx)
	logger.LogAttrs(ctx, LevelInfo, bag.Message(), bag.Attrs()...)

	out := buf.String()
	assert.Contains(t, out, "INF list-orders-success")
	assert.Contains(t, out, "status=200")
	assert.Contains(t, out, "actor={requestorId=usr_123}")
	assert.Contains(t, out, "db={queryOrders={rows=5}}")
}

func TestConsoleHandler_ColorOutputAndErrors(t *testing.T) {
	var buf bytes.Buffer
	h := NewConsoleHandler(&buf, &ConsoleHandlerOptions{
		Level:   LevelDebug,
		NoColor: false,
	})
	logger := slog.New(h)

	ctx := NewContext(context.Background())
	recordResult(ctx, "charge-card", errors.New("card declined"))

	bag := BagFromContext(ctx)
	logger.LogAttrs(ctx, LevelError, bag.Message(), bag.Attrs()...)

	out := buf.String()
	require.Contains(t, out, ansiRed+"ERR"+ansiReset)
	assert.Contains(t, out, ansiBold+"charge-card-failure"+ansiReset)
	assert.Contains(t, out, `"card declined"`)
}

func TestConsoleHandler_WithAttrsAndWithGroup(t *testing.T) {
	var buf bytes.Buffer
	h := NewConsoleHandler(&buf, &ConsoleHandlerOptions{NoColor: true})
	logger := slog.New(h).With(slog.String("service", "billing")).WithGroup("req")

	logger.Info("processed", slog.String("id", "req_1"))

	out := buf.String()
	assert.Contains(t, out, "INF processed")
	assert.Contains(t, out, "service=billing")
	assert.Contains(t, out, "req={id=req_1}")
}

func TestConsoleHandler_LevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	h := NewConsoleHandler(&buf, &ConsoleHandlerOptions{
		Level:   LevelWarn,
		NoColor: true,
	})
	logger := slog.New(h)

	logger.Info("ignored info")
	assert.Empty(t, buf.String())

	logger.Warn("emitted warning")
	assert.Contains(t, buf.String(), "WRN emitted warning")
}

func TestConsoleHandler_TreeFormat_NoColor(t *testing.T) {
	var buf bytes.Buffer
	h := NewTreeHandler(&buf, &ConsoleHandlerOptions{
		Level:   LevelTrace,
		NoColor: true,
	})
	logger := slog.New(h)

	ctx := NewContext(t.Context())
	WithField(ctx, "status", 201)
	WithGroupAttrs(ctx, "actor",
		slog.String("requestorId", "usr_42"),
		slog.Bool("isAdmin", true),
	)
	WithGroupAttrs(ctx, "campaignService.create",
		slog.String("campaignId", "cmp_1001"),
		slog.String("status", "scheduled"),
	)
	recordResult(ctx, "create-campaign", nil)

	bag := BagFromContext(ctx)
	logger.LogAttrs(ctx, LevelInfo, bag.Message(), bag.Attrs()...)

	out := buf.String()
	assert.Contains(t, out, "INF create-campaign-success  (status=201)\n")
	assert.Contains(t, out, "actor\n")
	assert.Contains(t, out, "requestorId:  usr_42\n")
	assert.Contains(t, out, "isAdmin:      true\n")
	assert.Contains(t, out, "campaignService.create\n")
	assert.Contains(t, out, "campaignId:  cmp_1001\n")
	assert.Contains(t, out, "status:      scheduled\n")
}

func TestConsoleHandler_TreeFormat_ColorAndErrors(t *testing.T) {
	var buf bytes.Buffer
	h := NewTreeHandler(&buf, &ConsoleHandlerOptions{
		Level:   LevelDebug,
		NoColor: false,
	})
	logger := slog.New(h)

	ctx := NewContext(t.Context())
	WithGroupField(ctx, "request", "orderId", "ord_778")
	recordResult(ctx, "charge-card", errors.New("insufficient funds"))

	bag := BagFromContext(ctx)
	logger.LogAttrs(ctx, LevelError, bag.Message(), bag.Attrs()...)

	out := buf.String()
	assert.Contains(t, out, ansiBold+ansiRed+"charge-card-failure"+ansiReset)
	assert.Contains(t, out, ansiBold+ansiCyan+"request"+ansiReset)
	assert.Contains(t, out, ansiBold+ansiRed+"error"+ansiReset)
	assert.Contains(t, out, ansiRed+"\"insufficient funds\""+ansiReset)
}

func TestConsoleHandler_TreeFormat_RendersLoopRollupFailuresSlice(t *testing.T) {
	var buf bytes.Buffer
	h := NewTreeHandler(&buf, &ConsoleHandlerOptions{NoColor: true})
	slog.SetDefault(slog.New(h))

	items := []string{"itm_0", "itm_1", "itm_2"}
	_ = Run(t.Context(), "sync-items", func(ctx context.Context) error {
		return LoopRollup(ctx, "catalogService.sync", items, func(iterCtx context.Context, i int, itemID string) error {
			WithGroupField(iterCtx, "item", "itemId", itemID)
			if i == 1 {
				return errors.New("db timeout")
			}
			return nil
		})
	})

	out := buf.String()
	assert.Contains(t, out, "ERR sync-items-failure")
	assert.Contains(t, out, "catalogService.sync\n")
	assert.Contains(t, out, "failures\n")
	assert.Contains(t, out, "└─ [0]\n")
	assert.Contains(t, out, "itemId:  itm_1\n")
	assert.Contains(t, out, "err:  \"db timeout\"\n")
}
