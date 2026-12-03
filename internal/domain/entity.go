package domain

import (
	"encoding/json"
	"time"
)

// FlagType defines the payload type of the feature flag
type FlagType string

const (
	FlagTypeBoolean FlagType = "BOOLEAN"
	FlagTypeString  FlagType = "STRING"
	FlagTypeNumber  FlagType = "NUMBER"
	FlagTypeJSON    FlagType = "JSON"
)

// FlagStatus defines the lifecycle status of a flag (governance)
type FlagStatus string

const (
	FlagStatusActive   FlagStatus = "ACTIVE"
	FlagStatusStale    FlagStatus = "STALE"    // Untouched for a long period
	FlagStatusDead     FlagStatus = "DEAD"     // 100% rollout for >= 14 days, ready for cleanup
	FlagStatusArchived FlagStatus = "ARCHIVED"
)

// Tenant represents an organization or project space in a multi-tenant setup
type Tenant struct {
	ID        string    `json:"id" db:"id"`
	Name      string    `json:"name" db:"name"`
	APIKey    string    `json:"api_key" db:"api_key"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// Environment represents deployment environments (e.g. dev, staging, prod)
type Environment struct {
	ID        string    `json:"id" db:"id"`
	TenantID  string    `json:"tenant_id" db:"tenant_id"`
	Key       string    `json:"key" db:"key"`
	Name      string    `json:"name" db:"name"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// RuleOperator defines supported comparison operators for targeting rules
type RuleOperator string

const (
	OpEquals         RuleOperator = "EQUALS"
	OpNotEquals      RuleOperator = "NOT_EQUALS"
	OpIn             RuleOperator = "IN"
	OpNotIn          RuleOperator = "NOT_IN"
	OpContains       RuleOperator = "CONTAINS"
	OpStartsWith     RuleOperator = "STARTS_WITH"
	OpEndsWith       RuleOperator = "ENDS_WITH"
	OpGreaterThan    RuleOperator = "GREATER_THAN"
	OpLessThan       RuleOperator = "LESS_THAN"
	OpGreaterOrEqual RuleOperator = "GREATER_OR_EQUAL"
	OpLessOrEqual    RuleOperator = "LESS_OR_EQUAL"
	OpPercentage     RuleOperator = "PERCENTAGE"
)

// Rule represents a targeting rule evaluated against user context
type Rule struct {
	ID          string       `json:"id" db:"id"`
	FlagID      string       `json:"flag_id" db:"flag_id"`
	Order       int          `json:"order" db:"order"` // Ascending priority
	Attribute   string       `json:"attribute" db:"attribute"` // "userId", "ip", "country", "role", or custom
	Operator    RuleOperator `json:"operator" db:"operator"`
	Values      []string     `json:"values" db:"values"`
	ServeValue  any          `json:"serve_value" db:"serve_value"`
	Percentage  int          `json:"percentage,omitempty" db:"percentage"` // 0-100 for rule-level percentage splits
	Enabled     bool         `json:"enabled" db:"enabled"`
}

// Flag represents a feature flag with its configuration and targeting rules
type Flag struct {
	ID                string          `json:"id" db:"id"`
	TenantID          string          `json:"tenant_id" db:"tenant_id"`
	EnvironmentID     string          `json:"environment_id" db:"environment_id"`
	Key               string          `json:"key" db:"key"`
	Name              string          `json:"name" db:"name"`
	Description       string          `json:"description" db:"description"`
	Type              FlagType        `json:"type" db:"type"`
	Enabled           bool            `json:"enabled" db:"enabled"`
	RolloutPercentage int             `json:"rollout_percentage" db:"rollout_percentage"` // 0 to 100
	RolloutAttribute  string          `json:"rollout_attribute" db:"rollout_attribute"`   // default "userId"
	DefaultValue      any             `json:"default_value" db:"default_value"`
	Status            FlagStatus      `json:"status" db:"status"`
	Tags              []string        `json:"tags" db:"tags"`
	Rules             []Rule          `json:"rules" db:"-"`
	Metadata          json.RawMessage `json:"metadata,omitempty" db:"metadata"`
	CreatedAt         time.Time       `json:"created_at" db:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at" db:"updated_at"`
}

// AuditLog tracks every modification to flags, rules, and configurations
type AuditLog struct {
	ID        string    `json:"id" db:"id"`
	TenantID  string    `json:"tenant_id" db:"tenant_id"`
	FlagKey   string    `json:"flag_key" db:"flag_key"`
	Action    string    `json:"action" db:"action"` // e.g. "FLAG_CREATED", "AUTO_ROLLBACK", "RULE_UPDATED"
	Actor     string    `json:"actor" db:"actor"`   // e.g. "user:admin@flagcraft.io", "system:auto-rollback"
	OldState  any       `json:"old_state,omitempty" db:"old_state"`
	NewState  any       `json:"new_state,omitempty" db:"new_state"`
	Reason    string    `json:"reason" db:"reason"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
}

// EvaluationContext contains the contextual attributes for evaluating rules
type EvaluationContext struct {
	UserID     string         `json:"user_id"`
	IP         string         `json:"ip"`
	Country    string         `json:"country"`
	Role       string         `json:"role"`
	Email      string         `json:"email"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// GetAttribute safely extracts a value from standard or custom attributes
func (ctx *EvaluationContext) GetAttribute(attrName string) (any, bool) {
	switch attrName {
	case "userId", "user_id", "id":
		return ctx.UserID, ctx.UserID != ""
	case "ip", "client_ip":
		return ctx.IP, ctx.IP != ""
	case "country", "country_code":
		return ctx.Country, ctx.Country != ""
	case "role", "user_role":
		return ctx.Role, ctx.Role != ""
	case "email":
		return ctx.Email, ctx.Email != ""
	default:
		if ctx.Attributes == nil {
			return nil, false
		}
		val, exists := ctx.Attributes[attrName]
		return val, exists
	}
}

// EvaluationResult represents the output of evaluating a flag for a given context
type EvaluationResult struct {
	FlagKey              string `json:"flag_key"`
	Enabled              bool   `json:"enabled"`
	Value                any    `json:"value"`
	MatchedRuleID        string `json:"matched_rule_id,omitempty"`
	Reason               string `json:"reason"`
	EvaluationDurationNs int64  `json:"evaluation_duration_ns"`
}

