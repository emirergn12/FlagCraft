package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"flagcraft/internal/domain"

	"github.com/lib/pq"
)

const (
	defaultTenantUUID = "00000000-0000-0000-0000-000000000001"
	prodEnvUUID       = "00000000-0000-0000-0000-000000000010"
	stagingEnvUUID    = "00000000-0000-0000-0000-000000000011"
	devEnvUUID        = "00000000-0000-0000-0000-000000000012"
)

func resolveTenantUUID(tenantID string) string {
	if tenantID == "" || tenantID == "default-tenant" {
		return defaultTenantUUID
	}
	return tenantID
}

func resolveEnvUUID(envID string) string {
	switch envID {
	case "", "production", "prod":
		return prodEnvUUID
	case "staging":
		return stagingEnvUUID
	case "dev", "development":
		return devEnvUUID
	default:
		return envID
	}
}

// PostgresFlagRepo implements FlagRepository for PostgreSQL
type PostgresFlagRepo struct {
	db *sql.DB
}

func NewPostgresFlagRepo(db *sql.DB) *PostgresFlagRepo {
	return &PostgresFlagRepo{db: db}
}

func (r *PostgresFlagRepo) GetByKey(ctx context.Context, tenantID, envID, key string) (*domain.Flag, error) {
	tenantID = resolveTenantUUID(tenantID)
	envID = resolveEnvUUID(envID)
	query := `
		SELECT id, tenant_id, environment_id, key, name, description, type,
		       enabled, rollout_percentage, rollout_attribute, default_value,
		       status, tags, metadata, created_at, updated_at
		FROM flags
		WHERE tenant_id = $1 AND environment_id = $2 AND key = $3
	`
	var f domain.Flag
	var defaultValueJSON []byte
	var metadataJSON []byte

	err := r.db.QueryRowContext(ctx, query, tenantID, envID, key).Scan(
		&f.ID, &f.TenantID, &f.EnvironmentID, &f.Key, &f.Name, &f.Description,
		&f.Type, &f.Enabled, &f.RolloutPercentage, &f.RolloutAttribute,
		&defaultValueJSON, &f.Status, pq.Array(&f.Tags), &metadataJSON,
		&f.CreatedAt, &f.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrFlagNotFound
		}
		return nil, err
	}

	_ = json.Unmarshal(defaultValueJSON, &f.DefaultValue)
	f.Metadata = metadataJSON

	// Load associated rules
	rulesQuery := `
		SELECT id, flag_id, priority, attribute, operator, values, serve_value, percentage, enabled
		FROM rules
		WHERE flag_id = $1
		ORDER BY priority ASC
	`
	rows, err := r.db.QueryContext(ctx, rulesQuery, f.ID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var rule domain.Rule
			var valuesJSON, serveValueJSON []byte
			var pct sql.NullInt64
			if err := rows.Scan(
				&rule.ID, &rule.FlagID, &rule.Order, &rule.Attribute,
				&rule.Operator, &valuesJSON, &serveValueJSON, &pct, &rule.Enabled,
			); err == nil {
				_ = json.Unmarshal(valuesJSON, &rule.Values)
				_ = json.Unmarshal(serveValueJSON, &rule.ServeValue)
				if pct.Valid {
					rule.Percentage = int(pct.Int64)
				}
				f.Rules = append(f.Rules, rule)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	return &f, nil
}

func (r *PostgresFlagRepo) List(ctx context.Context, tenantID, envID string) ([]*domain.Flag, error) {
	tenantID = resolveTenantUUID(tenantID)
	envID = resolveEnvUUID(envID)
	query := `
		SELECT id, tenant_id, environment_id, key, name, description, type,
		       enabled, rollout_percentage, rollout_attribute, default_value,
		       status, tags, metadata, created_at, updated_at
		FROM flags
		WHERE tenant_id = $1 AND environment_id = $2
		ORDER BY key ASC
	`
	rows, err := r.db.QueryContext(ctx, query, tenantID, envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFlagRows(rows)
}

func (r *PostgresFlagRepo) ListAll(ctx context.Context) ([]*domain.Flag, error) {
	query := `
		SELECT id, tenant_id, environment_id, key, name, description, type,
		       enabled, rollout_percentage, rollout_attribute, default_value,
		       status, tags, metadata, created_at, updated_at
		FROM flags
		ORDER BY updated_at ASC
	`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFlagRows(rows)
}

func scanFlagRows(rows *sql.Rows) ([]*domain.Flag, error) {
	var flags []*domain.Flag
	for rows.Next() {
		var f domain.Flag
		var defaultValueJSON []byte
		var metadataJSON []byte
		if err := rows.Scan(
			&f.ID, &f.TenantID, &f.EnvironmentID, &f.Key, &f.Name, &f.Description,
			&f.Type, &f.Enabled, &f.RolloutPercentage, &f.RolloutAttribute,
			&defaultValueJSON, &f.Status, pq.Array(&f.Tags), &metadataJSON,
			&f.CreatedAt, &f.UpdatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(defaultValueJSON, &f.DefaultValue)
		f.Metadata = metadataJSON
		flags = append(flags, &f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return flags, nil
}

func (r *PostgresFlagRepo) Create(ctx context.Context, flag *domain.Flag) error {
	tenantUUID := resolveTenantUUID(flag.TenantID)
	envUUID := resolveEnvUUID(flag.EnvironmentID)
	defaultValJSON, err := json.Marshal(flag.DefaultValue)
	if err != nil {
		return err
	}
	metadataJSON, _ := json.Marshal(flag.Metadata)
	if len(metadataJSON) == 0 {
		metadataJSON = []byte("{}")
	}

	query := `
		INSERT INTO flags (
			id, tenant_id, environment_id, key, name, description, type,
			enabled, rollout_percentage, rollout_attribute, default_value,
			status, tags, metadata, created_at, updated_at
		) VALUES (
			COALESCE(NULLIF($1, '')::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12, $13, $14, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
		) RETURNING id, created_at, updated_at
	`
	err = r.db.QueryRowContext(ctx, query,
		flag.ID, tenantUUID, envUUID, flag.Key, flag.Name, flag.Description, flag.Type,
		flag.Enabled, flag.RolloutPercentage, flag.RolloutAttribute, defaultValJSON,
		flag.Status, pq.Array(flag.Tags), metadataJSON,
	).Scan(&flag.ID, &flag.CreatedAt, &flag.UpdatedAt)
	if err != nil {
		return fmt.Errorf("failed to create flag: %w", err)
	}

	// Insert rules if present
	for _, rule := range flag.Rules {
		rValues, _ := json.Marshal(rule.Values)
		rServe, _ := json.Marshal(rule.ServeValue)
		ruleQuery := `
			INSERT INTO rules (id, flag_id, priority, attribute, operator, values, serve_value, percentage, enabled)
			VALUES (COALESCE(NULLIF($1, '')::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, $9)
		`
		_, _ = r.db.ExecContext(ctx, ruleQuery,
			rule.ID, flag.ID, rule.Order, rule.Attribute, rule.Operator, rValues, rServe, rule.Percentage, rule.Enabled,
		)
	}

	return nil
}

func (r *PostgresFlagRepo) Update(ctx context.Context, flag *domain.Flag) error {
	tenantUUID := resolveTenantUUID(flag.TenantID)
	envUUID := resolveEnvUUID(flag.EnvironmentID)
	defaultValJSON, err := json.Marshal(flag.DefaultValue)
	if err != nil {
		return err
	}
	metadataJSON, _ := json.Marshal(flag.Metadata)

	query := `
		UPDATE flags
		SET name = $1, description = $2, type = $3, enabled = $4,
		    rollout_percentage = $5, rollout_attribute = $6, default_value = $7,
		    status = $8, tags = $9, metadata = $10, updated_at = CURRENT_TIMESTAMP
		WHERE tenant_id = $11 AND environment_id = $12 AND key = $13
		RETURNING updated_at
	`
	res := r.db.QueryRowContext(ctx, query,
		flag.Name, flag.Description, flag.Type, flag.Enabled,
		flag.RolloutPercentage, flag.RolloutAttribute, defaultValJSON,
		flag.Status, pq.Array(flag.Tags), metadataJSON,
		tenantUUID, envUUID, flag.Key,
	)
	if err := res.Scan(&flag.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrFlagNotFound
		}
		return err
	}
	return nil
}

func (r *PostgresFlagRepo) Delete(ctx context.Context, tenantID, envID, key string) error {
	tenantID = resolveTenantUUID(tenantID)
	envID = resolveEnvUUID(envID)
	query := `DELETE FROM flags WHERE tenant_id = $1 AND environment_id = $2 AND key = $3`
	res, err := r.db.ExecContext(ctx, query, tenantID, envID, key)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrFlagNotFound
	}
	return nil
}

// PostgresAuditRepo implements AuditRepository
type PostgresAuditRepo struct {
	db *sql.DB
}

func NewPostgresAuditRepo(db *sql.DB) *PostgresAuditRepo {
	return &PostgresAuditRepo{db: db}
}

func (r *PostgresAuditRepo) Create(ctx context.Context, log *domain.AuditLog) error {
	tenantUUID := resolveTenantUUID(log.TenantID)
	oldJSON, _ := json.Marshal(log.OldState)
	newJSON, _ := json.Marshal(log.NewState)

	query := `
		INSERT INTO audit_logs (id, tenant_id, flag_key, action, actor, old_state, new_state, reason, created_at)
		VALUES (COALESCE(NULLIF($1, '')::uuid, gen_random_uuid()), $2, $3, $4, $5, $6, $7, $8, CURRENT_TIMESTAMP)
		RETURNING id, created_at
	`
	return r.db.QueryRowContext(ctx, query,
		log.ID, tenantUUID, log.FlagKey, log.Action, log.Actor, oldJSON, newJSON, log.Reason,
	).Scan(&log.ID, &log.CreatedAt)
}

func (r *PostgresAuditRepo) ListByFlag(ctx context.Context, tenantID, flagKey string, limit int) ([]*domain.AuditLog, error) {
	tenantID = resolveTenantUUID(tenantID)
	if limit <= 0 {
		limit = 50
	}
	query := `
		SELECT id, tenant_id, flag_key, action, actor, old_state, new_state, reason, created_at
		FROM audit_logs
		WHERE tenant_id = $1 AND flag_key = $2
		ORDER BY created_at DESC
		LIMIT $3
	`
	rows, err := r.db.QueryContext(ctx, query, tenantID, flagKey, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var logs []*domain.AuditLog
	for rows.Next() {
		var l domain.AuditLog
		var oldJSON, newJSON []byte
		if err := rows.Scan(
			&l.ID, &l.TenantID, &l.FlagKey, &l.Action, &l.Actor,
			&oldJSON, &newJSON, &l.Reason, &l.CreatedAt,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(oldJSON, &l.OldState)
		_ = json.Unmarshal(newJSON, &l.NewState)
		logs = append(logs, &l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return logs, nil
}
