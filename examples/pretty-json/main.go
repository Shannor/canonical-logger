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
	// Configure PrettyJSONHandler for local development to inspect the exact
	// nested JSON structure emitted per unit of work.
	handler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: clog.LevelDebug,
	})
	slog.SetDefault(slog.New(handler))

	ctx := context.Background()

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
