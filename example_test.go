package clog_test

import (
	"context"
	"errors"
	"log/slog"
	"os"

	clog "github.com/Shannor/canonical-logger"
)

func ExampleNewPrettyJSONHandler() {
	handler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			// Omit dynamic timestamp and latency so example output is deterministic.
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == "latency") {
				return slog.Attr{}
			}
			return a
		},
	})
	slog.SetDefault(slog.New(handler))

	_ = clog.Run(context.Background(), "create-campaign", func(ctx context.Context) error {
		clog.WithGroupAttrs(ctx, "request",
			slog.String("campaignId", "cmp_99"),
			slog.Int("recipients", 250),
		)
		return nil
	})

	// Output:
	// {
	//   "level": "INFO",
	//   "message": "create-campaign-success",
	//   "job": "create-campaign",
	//   "request": {
	//     "campaignId": "cmp_99",
	//     "recipients": 250
	//   }
	// }
}

func ExampleNewPrettyJSONHandler_failure() {
	handler := clog.NewPrettyJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == "latency") {
				return slog.Attr{}
			}
			return a
		},
	})
	slog.SetDefault(slog.New(handler))

	_ = clog.Run(context.Background(), "charge-card", func(ctx context.Context) error {
		return errors.New("billingService.Charge: card declined")
	})

	// Output:
	// {
	//   "level": "ERROR",
	//   "message": "charge-card-failure",
	//   "job": "charge-card",
	//   "error": {
	//     "err": "billingService.Charge: card declined"
	//   }
	// }
}
