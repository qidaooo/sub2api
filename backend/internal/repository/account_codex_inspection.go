package repository

import (
	"context"
	"encoding/json"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *accountRepository) UpdateCodexInspectionState(ctx context.Context, expected *service.Account, mapping, extra map[string]any) (bool, error) {
	if expected == nil {
		return false, service.ErrAccountNilInput
	}
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.UpdateCodexInspectionState(ctx, expected, mapping, extra)
	}
	if dbent.TxFromContext(ctx) != nil {
		return r.updateCodexInspectionStateInTx(ctx, clientFromContext(ctx, r.client), expected, mapping, extra)
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	applied, err := r.updateCodexInspectionStateInTx(dbent.NewTxContext(ctx, tx), tx.Client(), expected, mapping, extra)
	if err != nil || !applied {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, expected.ID)
	return true, nil
}

func (r *accountRepository) updateCodexInspectionStateInTx(ctx context.Context, client *dbent.Client, expected *service.Account, mapping, extra map[string]any) (bool, error) {
	credentials, err := json.Marshal(normalizeJSONMap(expected.Credentials))
	if err != nil {
		return false, err
	}
	updates := map[string]any{}
	for _, key := range []string{"codex_eval_inspection_removed_models", "codex_eval_inspection_verdict"} {
		if value, ok := extra[key]; ok {
			updates[key] = value
		}
	}
	payload, err := json.Marshal(updates)
	if err != nil {
		return false, err
	}
	var proxyID any
	if expected.ProxyID != nil {
		proxyID = *expected.ProxyID
	}
	args := []any{string(payload), expected.ID, expected.Platform, expected.Type, string(credentials), proxyID}
	credentialsSet := ""
	if mapping != nil {
		mappingJSON, err := json.Marshal(mapping)
		if err != nil {
			return false, err
		}
		credentialsSet = ", credentials = jsonb_set(COALESCE(credentials, '{}'::jsonb), '{model_mapping}', $7::jsonb)"
		args = append(args, string(mappingJSON))
	}
	result, err := client.ExecContext(ctx, `UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb`+credentialsSet+`, updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL AND platform = $3 AND type = $4
		AND COALESCE(credentials, '{}'::jsonb) = $5::jsonb AND proxy_id IS NOT DISTINCT FROM $6
		AND COALESCE(extra -> 'codex_eval_inspection_enabled', 'true'::jsonb) <> 'false'::jsonb`, args...)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return false, err
	}
	if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &expected.ID, nil, nil); err != nil {
		return false, err
	}
	return true, nil
}
