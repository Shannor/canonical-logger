package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	clog "github.com/Shannor/canonical-logger"
)

func main() {
	ctx := context.Background()

	fmt.Println("=== 1. Colorized Tree View (clog.NewTreeHandler) ===")
	treeHandler := clog.NewTreeHandler(os.Stdout, &clog.ConsoleHandlerOptions{
		Level:   clog.LevelDebug,
		NoColor: false,
	})
	slog.SetDefault(slog.New(treeHandler))
	runSampleWorkloads(ctx)

	fmt.Println("\n=== 2. Pretty-Printed JSON (clog.NewPrettyJSONHandler) ===")
	prettyJSONHandler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: clog.LevelDebug,
	})
	slog.SetDefault(slog.New(prettyJSONHandler))
	runSampleWorkloads(ctx)

	fmt.Println("\n=== 3. LoopRollup with NewTreeHandler (100 items, 3 failures, MaxFailures=2) ===")
	slog.SetDefault(slog.New(treeHandler))
	runBatchWithRollup(ctx)

	fmt.Println("\n=== 4. LoopEmit with 25% Representative Sampling (8 items, 1 in 4 emitted) ===")
	sampledTree := clog.NewSamplingHandler(treeHandler, 0.25)
	slog.SetDefault(slog.New(sampledTree))
	runBatchWithEmit(ctx)
}

func runSampleWorkloads(ctx context.Context) {
	// 1. Successful Unit of Work across Boundary, Service, and DAO layers
	_ = clog.Run(ctx, "create-campaign", func(ctx context.Context) error {
		clog.WithGroupFields(ctx, "actor", clog.Fields{
			"requestorId": "usr_42",
			"isAdmin":     true,
		})
		clog.WithGroupFields(ctx, "request", clog.Fields{
			"name":       "Spring Launch",
			"recipients": 250,
		})

		campaignID, err := createCampaignService(ctx)
		if err != nil {
			return err
		}
		_ = campaignID
		return nil
	})

	// 2. Failed Unit of Work preserving accumulated context and error group
	_ = clog.Run(ctx, "charge-card", func(ctx context.Context) error {
		clog.WithGroupFields(ctx, "actor", clog.Fields{
			"requestorId": "usr_99",
		})
		clog.WithGroupFields(ctx, "request", clog.Fields{
			"orderId":  "ord_778",
			"amountCt": 4999,
		})

		return chargeCardService(ctx, "ord_778")
	})
}

func createCampaignService(ctx context.Context) (string, error) {
	campaignID := "cmp_1001"
	if err := insertCampaignDAO(ctx, campaignID); err != nil {
		return "", fmt.Errorf("campaignService.Create: %w", err)
	}

	clog.WithGroupFields(ctx, "campaignService.create", clog.Fields{
		"campaignId": campaignID,
		"status":     "scheduled",
	})
	return campaignID, nil
}

func insertCampaignDAO(ctx context.Context, campaignID string) error {
	clog.WithGroupFields(ctx, "campaignDAO.insert", clog.Fields{
		"campaignId": campaignID,
		"table":      "campaigns",
		"durationMs": 3,
	})
	return nil
}

func chargeCardService(ctx context.Context, orderID string) error {
	clog.WithGroupFields(ctx, "billingService.charge", clog.Fields{
		"orderId":  orderID,
		"provider": "stripe",
	})
	return fmt.Errorf("billingService.Charge: %w", errors.New("insufficient funds"))
}

func runBatchWithRollup(ctx context.Context) {
	items := make([]string, 100)
	for i := range items {
		items[i] = fmt.Sprintf("itm_%03d", i)
	}

	_ = clog.Run(ctx, "sync-catalog-batch", func(ctx context.Context) error {
		clog.WithGroupField(ctx, "actor", "requestorId", "usr_batch_worker")
		clog.WithGroupField(ctx, "request", "batchSize", len(items))

		return clog.LoopRollupWithOptions(ctx, "catalogService.syncItem", items, clog.LoopOptions{
			MaxFailures: 2,
		}, func(iterCtx context.Context, i int, itemID string) error {
			clog.WithGroupField(iterCtx, "item", "itemId", itemID)
			if i == 14 || i == 52 || i == 89 {
				return fmt.Errorf("catalogDAO.Upsert: %w", errors.New("lock timeout"))
			}
			return nil
		})
	})
}

func runBatchWithEmit(ctx context.Context) {
	items := []string{"itm_0", "itm_1", "itm_2", "itm_3", "itm_4", "itm_5", "itm_6", "itm_7"}

	_ = clog.Run(ctx, "dispatch-webhooks", func(ctx context.Context) error {
		clog.WithGroupField(ctx, "actor", "requestorId", "usr_webhook_dispatcher")

		return clog.LoopEmit(ctx, "send-webhook", items, func(iterCtx context.Context, i int, itemID string) error {
			clog.WithGroupField(iterCtx, "request", "itemId", itemID)
			if i == 3 || i == 7 || i == 2 || i == 5 {
				return errors.New("webhook endpoint returned 503")
			}
			return nil
		})
	})
}
