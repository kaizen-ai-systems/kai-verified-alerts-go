// Save, verify and run a report without generating SQL with a model.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/kaizen-ai-systems/sdk-go/kaizen"
)

func main() {
	if err := report(context.Background()); err != nil {
		var api *kaizen.KaizenError
		if errors.As(err, &api) {
			switch {
			case api.Status == 403 || api.Status == 404:
				fmt.Fprintln(os.Stderr, "Check source ownership and feature access.", api.Status)
			case api.Status == 409 && api.Data["code"] == "sql_changed":
				fmt.Fprintln(os.Stderr, "sql_changed. Review the new SQL before verifying again.")
			}
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func report(ctx context.Context) error {
	source := os.Getenv("KAIZEN_SOURCE_ID")
	if source == "" || os.Getenv("KAIZEN_API_KEY") == "" {
		return errors.New("set KAIZEN_API_KEY and KAIZEN_SOURCE_ID")
	}
	client := kaizen.NewClient(&kaizen.ClientConfig{BaseURL: os.Getenv("KAIZEN_API_BASE_URL")})
	kai := client.Akuma
	draft, err := kai.CreateSavedQuery(ctx, source, &kaizen.AkumaCreateSavedQueryRequest{
		Name: "Order count", SQL: "SELECT COUNT(*) AS total FROM orders",
	})
	if err != nil {
		return err
	}
	fmt.Println("Saved query", draft.ID)

	// Pin both operations to this draft. A concurrent SQL edit returns 409 sql_changed.
	if draft.SQLDigest == "" {
		return errors.New("missing SQL digest")
	}
	_, err = kai.VerifySavedQuery(ctx, source, draft.ID, &kaizen.AkumaVerifySavedQueryRequest{
		ExpectedSQLDigest: draft.SQLDigest,
	})
	if err != nil {
		return err
	}
	yes := true
	run, err := kai.RunSavedQuery(ctx, source, draft.ID, &kaizen.AkumaRunSavedQueryRequest{
		RequireVerified: &yes, ExpectedSQLDigest: draft.SQLDigest,
	})
	if err != nil {
		return err
	}
	fmt.Println("Verified report", run.Rows)

	endpoint := os.Getenv("WEBHOOK_ENDPOINT_ID")
	if endpoint == "" {
		return nil
	}
	// Creation schedules a real alert. Pause it even if the dry run fails.
	threshold := 100.0
	rule, err := kai.CreateAlert(ctx, source, &kaizen.AkumaCreateAlertRequest{
		Name: "Over 100 orders", TargetType: "verified_query", SavedQueryID: draft.ID,
		EndpointID: endpoint, Schedule: "daily", ConditionType: "threshold_gt",
		ValueColumn: "total", ThresholdValue: &threshold,
	})
	if err != nil {
		return err
	}
	fmt.Println("Scheduled alert", rule.ID)
	event, evalErr := kai.EvaluateAlert(ctx, source, rule.ID, &kaizen.AkumaEvaluateAlertRequest{DryRun: &yes})
	paused, pauseErr := kai.UpdateAlert(ctx, source, rule.ID, &kaizen.AkumaUpdateAlertRequest{Status: "paused"})
	// A successful call is not enough. The reply must show this alert as paused.
	if pauseErr == nil && (paused.ID != rule.ID || paused.Status != "paused") {
		pauseErr = fmt.Errorf("pause not confirmed: got alert %s with status %q", paused.ID, paused.Status)
	}
	if pauseErr != nil {
		fmt.Fprintln(os.Stderr, "Check the alert now. It may still send scheduled webhooks.")
	}
	if evalErr == nil {
		if event.Status != "dry_run" {
			return errors.Join(fmt.Errorf("unexpected evaluation status %s", event.Status), pauseErr)
		}
		fmt.Println("Evaluation", event.Status, "matched", event.Matched)
	}
	return errors.Join(evalErr, pauseErr)
}
